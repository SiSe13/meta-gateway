package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/lan/meta-gateway/internal/discovery"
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
