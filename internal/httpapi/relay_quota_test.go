package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lan/balbo/internal/auth"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

// 验证分组额度读取失败时不会继续放行下游请求。
func TestEnsureQuotaFailsClosedWhenGroupLookupFails(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	tokenHash, token, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DownstreamKey.Create(&domain.DownstreamKey{
		TokenHash: tokenHash,
		Name:      "quota-test",
		Enabled:   true,
		Scopes:    auth.ScopeRelay,
		GroupName: "paid",
	}); err != nil {
		t.Fatal(err)
	}
	unconfiguredHash, unconfiguredToken, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DownstreamKey.Create(&domain.DownstreamKey{
		TokenHash: unconfiguredHash,
		Name:      "unconfigured-group-test",
		Enabled:   true,
		Scopes:    auth.ScopeRelay,
		GroupName: "not-configured",
	}); err != nil {
		t.Fatal(err)
	}

	handler := NewRelayHandler(db, nil, nil, nil, nil)
	downstreamAuth := auth.NewDownstreamAuth(db.DownstreamKey).Middleware()
	unconfiguredRecorder := httptest.NewRecorder()
	unconfiguredRequest := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	unconfiguredRequest.Header.Set("Authorization", "Bearer "+unconfiguredToken)
	downstreamAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handler.ensureQuota(w, r) {
			w.WriteHeader(http.StatusOK)
		}
	})).ServeHTTP(unconfiguredRecorder, unconfiguredRequest)
	if unconfiguredRecorder.Code != http.StatusOK {
		t.Fatalf("unconfigured group status = %d, want 200: %s", unconfiguredRecorder.Code, unconfiguredRecorder.Body.String())
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	downstreamAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handler.ensureQuota(w, r) {
			w.WriteHeader(http.StatusOK)
		}
	})).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("quota storage failure status = %d, want 503: %s", recorder.Code, recorder.Body.String())
	}
}
