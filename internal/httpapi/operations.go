package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/lan/balbo/internal/observability"
	"github.com/lan/balbo/internal/ratelimit"
	"github.com/lan/balbo/internal/store"
)

// 为每个请求生成独立的内部 ID，避免客户端重复提交 X-Request-Id 串扰日志和计费关联。
func internalRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		requestID := "req_" + hex.EncodeToString(random[:])
		w.Header().Set(chimw.RequestIDHeader, requestID)
		ctx := context.WithValue(r.Context(), chimw.RequestIDKey, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func requestTelemetry(logger *slog.Logger, metrics *observability.Registry) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wrapped := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
			started := time.Now()
			next.ServeHTTP(wrapped, r)
			route := chi.RouteContext(r.Context()).RoutePattern()
			if route == "" {
				route = "unmatched"
			}
			status := wrapped.Status()
			if status == 0 {
				status = http.StatusOK
			}
			elapsed := time.Since(started)
			metrics.ObserveHTTP(r.Method, route, status, elapsed)
			requestID := chimw.GetReqID(r.Context())
			if canonical := wrapped.Header().Get("X-Request-ID"); strings.HasPrefix(canonical, "team-") {
				requestID = canonical
			}
			logger.InfoContext(r.Context(), "http request",
				"request_id", requestID, "method", r.Method, "route", route,
				"status", status, "duration_ms", elapsed.Milliseconds(), "client_ip", ClientIP(r).String())
		})
	}
}

func recoverMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if recover() != nil {
					logger.ErrorContext(r.Context(), "request panic", "category", "panic", "request_id", chimw.GetReqID(r.Context()))
					writeError(w, http.StatusInternalServerError, "internal server error")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// auditRequestIDLimit caps request IDs stored in audit rows as a final storage guard.
const auditRequestIDLimit = 128

type auditFailureKey struct{}

type auditFailure struct {
	category     string
	recorded     bool
	resourceKind string
	resourceID   *int64
}

// setDiscoveryAuditFailure 仅记录固定错误码，不把上游响应或凭据写入审计。
func setDiscoveryAuditFailure(r *http.Request, category string) {
	switch category {
	case "channel_disabled", "site_unavailable", "unsupported_adapter", "credential_unavailable", "invalid_base_url":
		if detail, ok := r.Context().Value(auditFailureKey{}).(*auditFailure); ok {
			detail.category = category
		}
	}
}

func markAuditRecorded(r *http.Request) {
	if detail, ok := r.Context().Value(auditFailureKey{}).(*auditFailure); ok {
		detail.recorded = true
	}
}

func markAuditResource(r *http.Request, kind string, id int64) {
	if detail, ok := r.Context().Value(auditFailureKey{}).(*auditFailure); ok && kind != "" && id > 0 {
		detail.resourceKind = kind
		detail.resourceID = &id
	}
}

func auditRequestID(value string) string {
	if len(value) <= auditRequestIDLimit {
		return value
	}
	return value[:auditRequestIDLimit]
}

// auditAdmin records admin mutations and failed reads.
// 身份失败与管理员限流产生的 429 按客户端限制审计写入，避免拒绝流量放大存储。
func auditAdmin(logger *slog.Logger, events *store.AuditEventStore, failureLimiter *ratelimit.Limiter, metrics *observability.Registry) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wrapped := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
			detail := &auditFailure{}
			r = r.WithContext(context.WithValue(r.Context(), auditFailureKey{}, detail))
			next.ServeHTTP(wrapped, r)
			status := wrapped.Status()
			if status == 0 {
				status = http.StatusOK
			}
			// 手工审计的团队/更新操作已记录更具体的对象，不再重复写通用请求事件。
			if status < http.StatusBadRequest && detail.recorded {
				return
			}
			// 只跳过成功读取；失败读取同样需要进入系统日志。
			if r.Method == http.MethodGet && status < http.StatusBadRequest {
				return
			}
			if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests {
				allowed, _ := failureLimiter.Allow(hashLoginKey("audit:" + ClientIP(r).String()))
				if !allowed {
					metrics.RateLimited("admin_audit")
					return
				}
			}
			route := chi.RouteContext(r.Context()).RoutePattern()
			action := auditAction(r.Method, route, status)
			resourceKind, resourceID := auditResource(r)
			if detail.resourceKind != "" {
				resourceKind, resourceID = detail.resourceKind, detail.resourceID
			}
			outcome := "success"
			category := ""
			if status >= 400 {
				outcome = "failure"
				category = auditCategory(status)
				if detail.category != "" {
					category = detail.category
				}
			}
			event := &store.AuditEvent{RequestID: auditRequestID(chimw.GetReqID(r.Context())), ActorKind: "admin", Action: action,
				ResourceKind: resourceKind, ResourceID: resourceID, Outcome: outcome, StatusCode: status, Category: category}
			if principal := teamActor(r); principal != nil && principal.User != nil {
				event.ActorKind = "user"
				event.ActorID = &principal.User.ID
			}
			if err := events.Insert(event); err != nil {
				logger.ErrorContext(r.Context(), "audit write failed", "category", "persistence")
			}
		})
	}
}

func auditAction(method, route string, status int) string {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "admin.auth"
	}
	if route == "" {
		return "admin.request"
	}
	if method == http.MethodPost && strings.HasSuffix(route, "/discovery/channels/{id}/refresh") {
		return "admin.discovery.refresh"
	}
	verb := map[string]string{http.MethodPost: "create", http.MethodPut: "update", http.MethodPatch: "update", http.MethodDelete: "delete"}[method]
	if verb == "" {
		verb = "request"
	}
	return "admin." + auditResourceKind(route) + "." + verb
}

func auditResource(r *http.Request) (string, *int64) {
	route := chi.RouteContext(r.Context()).RoutePattern()
	kind := auditResourceKind(route)
	param := func(name string) *int64 {
		if raw := chi.URLParam(r, name); raw != "" {
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
				return &id
			}
		}
		return nil
	}
	// 先取与资源类型对应的参数：嵌套路由（如 /sites/{siteId}/credentials）里
	// 父资源的 id 不能当成子资源的 id，否则系统日志会解析出错误的对象名。
	owned := map[string][]string{
		"credential":   {"id", "credentialId"},
		"site":         {"siteId", "id"},
		"route":        {"routeId", "id"},
		"channel":      {"channelId", "id"},
		"route_member": {"id"},
	}
	if names, ok := owned[kind]; ok {
		for _, name := range names {
			if id := param(name); id != nil {
				return kind, id
			}
		}
		// 子资源尚无 id（创建操作）：记到父资源上，保证类型与 id 一致。
		for _, parent := range []struct{ name, kind string }{{"siteId", "site"}, {"routeId", "route"}, {"channelId", "channel"}} {
			if id := param(parent.name); id != nil {
				return parent.kind, id
			}
		}
		return kind, nil
	}
	if id := param("id"); id != nil {
		return kind, id
	}
	return kind, nil
}

func auditResourceKind(route string) string {
	if strings.HasSuffix(route, "/discovery/channels/{id}/refresh") {
		return "channel"
	}
	for _, item := range []struct{ fragment, kind string }{
		{"route-members", "route_member"}, {"downstream-keys", "downstream_key"}, {"audit-events", "audit_event"},
		{"credentials", "credential"}, {"team", "team"}, {"discovery", "discovery"}, {"checkin", "checkin"}, {"exchange", "exchange"},
		{"backups", "backup"}, {"channels", "channel"}, {"routes", "route"}, {"sites", "site"},
	} {
		if strings.Contains(route, item.fragment) {
			return item.kind
		}
	}
	return "admin"
}

func auditCategory(status int) string {
	switch status {
	case 400:
		return "validation"
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not_found"
	case 409:
		return "conflict"
	case 413:
		return "body_too_large"
	case 422:
		return "unavailable"
	case 429:
		return "rate_limited"
	default:
		if status >= 500 {
			return "internal"
		}
		return "rejected"
	}
}

func metricsAuthorized(token string, trusted []netip.Prefix, r *http.Request) bool {
	for _, prefix := range trusted {
		if prefix.Contains(ClientIP(r).Unmap()) {
			return true
		}
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(values[0]), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	presented := strings.TrimSpace(parts[1])
	if presented == "" {
		return false
	}
	return token != "" && len(presented) == len(token) && subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
}

func parsePrefixes(values []string) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		if prefix, err := netip.ParsePrefix(value); err == nil {
			result = append(result, prefix.Masked())
		}
	}
	return result
}

func pingReady(db *store.DB, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return db.PingContext(ctx) == nil
}
