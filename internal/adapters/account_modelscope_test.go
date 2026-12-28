package adapters

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestModelScopeAccountReadsMagicubeBalanceAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "m_session_id=ms-token" {
			t.Fatalf("cookie=%q", r.Header.Get("Cookie"))
		}
		switch r.URL.Path {
		case modelScopeAccountLoginInfoPath:
			_, _ = io.WriteString(w, `{"success":true,"data":{"NickName":"demo","id":42}}`)
		case modelScopeAccountBalancePath:
			_, _ = io.WriteString(w, `{"success":true,"data":{"available_balance":200,"total_balance":260,"frozen_amount":60}}`)
		case modelScopeAccountRateLimitPath:
			_, _ = io.WriteString(w, `{"success":true,"data":{"currentUsagePerDay":7}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewModelScopeAccountAdapter(server.Client())
	self, err := adapter.ProbeSelf(context.Background(), AccountInput{
		BaseURL: server.URL, Secret: "ms-token", AuthMode: AuthAccessToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	if self.Username != "demo" || self.ProviderSummary != "可用魔粒 200 · 总额 260 · 冻结 60 · 今日调用 7" {
		t.Fatalf("self=%+v", self)
	}
	if !strings.Contains(self.ProviderSummary, "可用魔粒 200") {
		t.Fatalf("summary=%q", self.ProviderSummary)
	}
}
