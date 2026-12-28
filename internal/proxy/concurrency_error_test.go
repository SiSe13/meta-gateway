package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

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
