package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/lan/balbo/internal/discovery"
	"github.com/lan/balbo/internal/observability"
	"github.com/lan/balbo/internal/ratelimit"
	"github.com/lan/balbo/internal/store"
)

func TestDiscoveryAuditNamesChannelAndRedactsUnknownErrors(t *testing.T) {
	route := "/admin/discovery/channels/{id}/refresh"
	if action := auditAction(http.MethodPost, route, 422); action != "admin.discovery.refresh" {
		t.Fatalf("action=%q", action)
	}
	if kind := auditResourceKind(route); kind != "channel" {
		t.Fatalf("resource kind=%q", kind)
	}
	for _, category := range []string{"channel_disabled", "site_unavailable", "credential_unavailable", "unsupported_adapter", "invalid_base_url", "secret-sensitive-value"} {
		detail := &auditFailure{}
		r := httptest.NewRequest(http.MethodPost, "/admin/discovery/channels/19/refresh", nil)
		r = r.WithContext(context.WithValue(r.Context(), auditFailureKey{}, detail))
		w := httptest.NewRecorder()
		writeDiscoveryError(w, r, &discovery.Error{Kind: discovery.ErrorUnavailable, Category: category})
		if w.Code != 422 {
			t.Fatalf("status=%d", w.Code)
		}
		if category == "secret-sensitive-value" {
			if detail.category != "" {
				t.Fatal("unrecognized category leaked into audit")
			}
		} else if detail.category != category {
			t.Fatalf("category=%q, want %q", detail.category, category)
		}
	}
}

// 测试内部请求 ID 不受客户端重复值影响。
func TestInternalRequestIDIgnoresClientValue(t *testing.T) {
	var ids []string
	handler := internalRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := chimw.GetReqID(r.Context())
		ids = append(ids, requestID)
		if got := r.Header.Get("X-Request-Id"); got != "same-client-id" {
			t.Errorf("client header changed: %q", got)
		}
		if got := w.Header().Get(chimw.RequestIDHeader); got != requestID {
			t.Errorf("response request ID = %q, want %q", got, requestID)
		}
	}))
	for range 2 {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("X-Request-Id", "same-client-id")
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	if len(ids) != 2 || ids[0] == "" || ids[1] == "" || ids[0] == ids[1] ||
		ids[0] == "same-client-id" || ids[1] == "same-client-id" {
		t.Fatalf("internal IDs must be unique and independent of the client header: %q", ids)
	}
}

func TestAuditMiddlewareSkipsAlreadyRecordedSuccess(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	router := chi.NewRouter()
	router.Use(auditAdmin(nil, db.AuditEvent, ratelimit.New(30, 10), nil))
	router.Post("/team/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := int64(7)
		if err := db.AuditEvent.Insert(&store.AuditEvent{
			ActorKind: "user", Action: "team.user.update", ResourceKind: "team",
			ResourceID: &id, Outcome: "success", StatusCode: http.StatusOK,
		}); err != nil {
			t.Fatal(err)
		}
		markAuditRecorded(r)
		w.WriteHeader(http.StatusOK)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/team/users/7", nil))

	events, err := db.AuditEvent.List(10, 0, store.AuditFilter{})
	if err != nil || len(events) != 1 || events[0].Action != "team.user.update" {
		t.Fatalf("events=%+v err=%v, want only the detailed event", events, err)
	}
}

// 管理员限流后的 429 只保留少量样本，避免重复拒绝请求撑大审计表。
func TestAuditRateLimitResponsesHaveBoundedAuditWrites(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	metrics := observability.NewRegistry()
	router := chi.NewRouter()
	router.Use(auditAdmin(slog.Default(), db.AuditEvent, ratelimit.New(auditFailureRatePerMinute, auditFailureBurst), metrics))
	router.Use(rateLimitMiddleware(ratelimit.New(1, 1), func(*http.Request) int64 { return 0 }, "admin", metrics))
	router.Post("/admin/test", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for i := 0; i < 100; i++ {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/admin/test", nil))
		wantStatus := http.StatusTooManyRequests
		if i == 0 {
			wantStatus = http.StatusOK
		}
		if response.Code != wantStatus {
			t.Fatalf("request %d status=%d, want %d", i, response.Code, wantStatus)
		}
	}

	events, err := db.AuditEvent.List(500, 0, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	failures := 0
	for _, event := range events {
		if event.StatusCode == http.StatusTooManyRequests {
			failures++
		}
	}
	if failures == 0 || failures > auditFailureBurst+2 {
		t.Fatalf("audited %d rate-limit failures from 99 rejected requests, want a small bounded sample", failures)
	}
}
