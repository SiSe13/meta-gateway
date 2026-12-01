package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	chimw "github.com/go-chi/chi/v5/middleware"
)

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
