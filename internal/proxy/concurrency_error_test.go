package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

func TestUpstreamConcurrencyLimitStoresOnlySafeCategory(t *testing.T) {
	body := `{"error":{"message":"您已达到并发上限 (request id: private)"}}`
	result := &relay.Result{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	if !isUpstreamConcurrencyLimit(result) {
		t.Fatal("concurrency refusal was not recognized")
	}
	if got := attemptErrorDetail(result); got != "upstream reported that its concurrency limit was reached" {
		t.Fatalf("stored detail=%q", got)
	}
	readBack, err := io.ReadAll(result.Body)
	if err != nil || string(readBack) != body {
		t.Fatalf("upstream error body was not restored: body=%q err=%v", readBack, err)
	}
}

func TestUpstreamConcurrencyLimitDoesNotMatchUnrelatedBadRequest(t *testing.T) {
	result := &relay.Result{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"invalid request schema"}}`)),
	}
	if isUpstreamConcurrencyLimit(result) {
		t.Fatal("unrelated 400 was classified as concurrency")
	}
}

func TestUpstreamConcurrencyLimit400FailsOverToHealthyCandidate(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, `{"error":{"message":"您已达到并发上限"}}`),
		response(http.StatusOK, `{"ok":true}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.retryTimes.Store(1)
	result, _ := service.ForwardWithMeta(context.Background(), Request{
		RequestID: "concurrency-failover", Model: "model",
		Body:       []byte(`{"model":"model","messages":[]}`),
		OpenAIPath: "chat/completions", Method: http.MethodPost,
	})
	if result == nil || result.StatusCode != http.StatusOK || result.Err != nil {
		t.Fatalf("result=%+v calls=%v", result, upstream.calls)
	}
}

// 截图场景：Codex 的带工具 Responses 请求遇到上游 400 并发上限，
// 应识别为执行前的容量拒绝并切到下一个渠道，不能被工具重放安全门拦下。
func TestToolResponsesConcurrencyLimitFailsOverToHealthyCandidate(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, `{"error":{"message":"您已达到并发上限 (request id: 202612250240421951799568268d9d6Hw6ZEWxb)"}}`),
		response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	requestID := "tool-responses-concurrency-failover"
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: requestID, Method: http.MethodPost, Model: "model",
		OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK || result.Err != nil {
		t.Fatalf("result=%+v calls=%v", result, upstream.calls)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("calls=%v, want two distinct channels", upstream.calls)
	}
	snapshot, err := db.DecisionSnapshotForAttempt(requestID, 1)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) == 0 ||
		!audit.ReplayDecisions[0].AllowCrossChannelFailover ||
		audit.ReplayDecisions[0].ReasonCode != "explicit_refusal" {
		t.Fatalf("audit=%+v, want explicit refusal failover", audit.ReplayDecisions)
	}
}
