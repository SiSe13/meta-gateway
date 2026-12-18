package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

func TestExplicitUpstreamProtocolMapsClientResponse(t *testing.T) {
	translation, ok := adapters.NewTranslationRegistry().Lookup("openai", "responses")
	if !ok {
		t.Fatal("missing Chat to Responses translation")
	}
	raw := `{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}`
	result := convertSuccessBody(&relay.Result{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, convertInput{
		effectivePath: "chat/completions",
		translation:   &translation,
		adapter:       adapters.OpenAIPassthroughAdapter{},
		channelMap:    ParseUpstreamMap("", "", "", `[{"from":"choices.0.message.content","to":"echo"}]`),
	})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	defer result.Body.Close()
	data, err := io.ReadAll(result.Body)
	if err != nil || !strings.Contains(string(data), `"echo":"hello"`) {
		t.Fatalf("expected mapped Chat response: %s %v", data, err)
	}
}

func TestExplicitUpstreamProtocolSelectsTargetAndConversion(t *testing.T) {
	service := &Service{registry: adapters.NewRegistry(nil)}
	request := Request{
		DownstreamProtocol: "responses",
		OpenAIPath:         "responses",
		Method:             http.MethodPost,
	}
	for _, test := range []struct {
		mode     string
		adapter  string
		wantPath string
	}{
		{mode: "responses", adapter: "openai-compatible", wantPath: "responses"},
		{mode: "chat", adapter: "openai-compatible", wantPath: "chat/completions"},
		{mode: "messages", adapter: "anthropic", wantPath: "messages"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			plan := service.planProtocol(adapters.OpenAIPassthroughAdapter{}, request, "", test.mode)
			if plan.unsupported || plan.adapter.Name() != test.adapter || plan.nativeFallback {
				t.Fatalf("unexpected protocol plan: %+v", plan)
			}
			if test.mode == "responses" {
				if plan.translation != nil {
					t.Fatal("expected native Responses")
				}
				return
			}
			path, _, err := plan.translation.Body("responses", []byte(`{"model":"upstream","input":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			if path != test.wantPath || !plan.translateResponses {
				t.Fatalf("path=%q, want %q", path, test.wantPath)
			}
		})
	}
}

func TestUpstreamProtocolLeavesOtherEndpointsAlone(t *testing.T) {
	service := &Service{registry: adapters.NewRegistry(nil)}
	for _, path := range []string{"images/generations", "embeddings", "responses/compact", "messages/count_tokens"} {
		plan := service.planProtocol(adapters.OpenAIPassthroughAdapter{}, Request{OpenAIPath: path, Method: http.MethodPost}, "", "messages")
		if plan.unsupported || plan.translation != nil || plan.adapter.Name() != "openai-compatible" {
			t.Fatalf("unexpected override for %s: %+v", path, plan)
		}
	}
}
