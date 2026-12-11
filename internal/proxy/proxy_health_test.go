package proxy

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/relay"
)

// TestAttemptErrorDetailNeverPersistsUpstreamSecrets 验证日志不保存上游秘密且响应体保持原样。
func TestAttemptErrorDetailNeverPersistsUpstreamSecrets(t *testing.T) {
	const secret = "sk-live-upstream-secret"
	body := `{"error":{"message":"invalid key sk-live-upstream-secret"}}`
	result := &relay.Result{
		StatusCode: 401,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	detail := attemptErrorDetail(result)
	if detail != "upstream returned HTTP 401" || strings.Contains(detail, secret) {
		t.Fatalf("error detail = %q, want a credential-free HTTP status", detail)
	}
	original, err := io.ReadAll(result.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != body {
		t.Fatalf("response body changed while preparing log detail: %q", original)
	}

	transport := &relay.Result{Err: errors.New("request failed with credential " + secret)}
	if got := attemptErrorDetail(transport); got != "" {
		t.Fatalf("transport error detail = %q, want empty", got)
	}
}
