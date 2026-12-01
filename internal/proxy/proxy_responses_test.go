package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/lan/meta-gateway/internal/adapters"
	"github.com/lan/meta-gateway/internal/relay"
	"github.com/lan/meta-gateway/internal/store"
)

// responsesBody is a minimal Responses API request document.
const responsesBody = `{"model":"model","instructions":"sys","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`

const responsesInputRejection = `{"error":{"code":"json_parse_error","message":"Invalid JSON data: Failed to deserialize the JSON body into the target type: input: data did not match any variant of untagged enum ResponseInput at line 1 column 589460"}}`

const responsesMissingCallIDRejection = `{"error":{"message":"function_call_output requires call_id on HTTP requests; continuation via previous_response_id is only supported on Responses WebSocket v2"}}`

// 上游拒绝缺少 call_id 的空页面快照时，仅剔除该占位项并在原渠道重发一次。
func TestResponsesEmptyPageSnapshotWithoutCallIDIsRepaired(t *testing.T) {
	const body = `{"model":"model","instructions":"keep","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call_output","namespace":"agent","name":"codex_apps_open_page","output":"{\"page_id\":null}"},{"type":"function_call_output","namespace":"agent","name":"codex_apps_selected_page_part_1_of_1","output":"Companion Page snapshot part 1 of 1:\n{\"page_id\":null,\"document_view\":null}"}]}`
	const success = `{"object":"response","status":"completed","output":[]}`
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, responsesMissingCallIDRejection),
		response(http.StatusOK, success),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		Method: http.MethodPost, Model: "model", OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(body),
	})
	if got := string(bodyBytes(t, result)); result.StatusCode != http.StatusOK || got != success {
		t.Fatalf("status=%d body=%s calls=%v", result.StatusCode, got, upstream.calls)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] != upstream.calls[1] {
		t.Fatalf("repair must retry the same endpoint once: %v", upstream.calls)
	}
	var repaired struct {
		Model        string
		Instructions string
		Input        []struct {
			Type string `json:"type"`
		} `json:"input"`
	}
	if err := json.Unmarshal(upstream.bodies[1], &repaired); err != nil {
		t.Fatal(err)
	}
	if repaired.Model != "model" || repaired.Instructions != "keep" || len(repaired.Input) != 1 || repaired.Input[0].Type != "message" {
		t.Fatalf("only the empty uncorrelated snapshot should be removed: %s", upstream.bodies[1])
	}
}

// 有实际内容的无 call_id 输出与已存储的会话不能被自动删改。
func TestResponsesMissingCallIDDoesNotDropRealOrStoredOutput(t *testing.T) {
	for _, body := range []string{
		`{"model":"model","input":[{"type":"function_call_output","output":"actual page content"}]}`,
		`{"model":"model","previous_response_id":"resp_1","input":[{"type":"function_call_output","output":"Companion Page snapshot part 1 of 1:\n{\"page_id\":null,\"document_view\":null}"}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				response(http.StatusBadRequest, responsesMissingCallIDRejection),
				response(http.StatusOK, `{"unexpected":true}`),
			}}
			service, _, _, _ := setupProxy(t, upstream)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))
			result, _ := service.ForwardWithMeta(t.Context(), Request{
				Method: http.MethodPost, Model: "model", OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(body),
			})
			if result.StatusCode != http.StatusBadRequest || len(upstream.calls) != 1 {
				t.Fatalf("real or stored output must not be replayed: status=%d calls=%v", result.StatusCode, upstream.calls)
			}
		})
	}
}

// 同一会话的原通道拒绝输入时，完整请求应转到另一通道，后续会话跟随成功通道。
func TestResponsesInputRejectionMovesStickySession(t *testing.T) {
	const success = `{"object":"response","status":"completed","output":[]}`
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusOK, success), response(http.StatusBadRequest, responsesInputRejection),
		response(http.StatusNotFound, `{"error":{"message":"no chat endpoint"}}`),
		response(http.StatusOK, success), response(http.StatusOK, success),
	}}
	service, _, _ := setupStickyProxyWithRetries(t, upstream, 2)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.SetFaultProtection(false) // 保证原通道仍可选，验证成功后的粘性重绑。
	for _, id := range []string{"first", "rejected", "next"} {
		result, _ := service.ForwardWithMeta(t.Context(), Request{
			RequestID: id, SessionKey: "same-session", Model: "model",
			OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(responsesBody),
		})
		if got := string(bodyBytes(t, result)); result.StatusCode != http.StatusOK || got != success {
			t.Fatalf("%s: status=%d body=%s calls=%v", id, result.StatusCode, got, upstream.calls)
		}
	}
	want := []string{"https://a.example/v1/responses", "https://a.example/v1/responses", "https://a.example/v1/chat/completions", "https://b.example/v1/responses", "https://b.example/v1/responses"}
	if !slices.Equal(upstream.calls, want) {
		t.Fatalf("calls=%v, want %v", upstream.calls, want)
	}
	if string(upstream.bodies[3]) != responsesBody {
		t.Fatalf("new channel must receive the native request, got %s", upstream.bodies[3])
	}
}

// 带幂等键的重试应继续使用 Chat 报文，并保留工具降级提示。
func TestResponsesInputRejectionRetriesTranslatedChat(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(400, responsesInputRejection), response(503, `{"error":"busy"}`),
		response(200, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.SetChannelRetryTimes(1)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		Model: "model", OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"hi","tools":[{"type":"web_search"}]}`), Headers: map[string]string{"Idempotency-Key": "once"},
	})
	body := bodyBytes(t, result)
	if result.StatusCode != 200 || result.Header.Get(DroppedToolsEchoHeader) != "web_search" || !strings.Contains(string(body), `"output_text"`) {
		t.Fatalf("translated retry status=%d headers=%v body=%s", result.StatusCode, result.Header, body)
	}
	if len(upstream.calls) != 3 || upstream.calls[2] != "https://high.example/v1/chat/completions" || string(upstream.bodies[1]) != string(upstream.bodies[2]) {
		t.Fatalf("wrong chat retry: %v", upstream.calls)
	}
}

// 普通 400、上游存储的会话、透传规则和不能判定是否计费的 Chat 失败都不能触发额外发送。
func TestResponsesInputRejectionLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string
		first       string
		chatStatus  int
		nextChannel bool
		limit       string
	}{
		{"generic 400", responsesBody, `{"error":{"code":"json_parse_error","message":"invalid JSON"}}`, 0, false, ""},
		{"stored response", `{"model":"model","input":"next","previous_response_id":"resp_1"}`, responsesInputRejection, 0, false, ""},
		{"stored conversation", `{"model":"model","input":"next","conversation":"conv_1"}`, responsesInputRejection, 0, false, ""},
		{"stored item", `{"model":"model","input":[{"type":"item_reference","id":"msg_1"}]}`, responsesInputRejection, 0, false, ""},
		{"stored image", `{"model":"model","input":[{"role":"user","content":[{"type":"input_image","file_id":"file_1"}]}]}`, responsesInputRejection, 0, false, ""},
		{"native-only tool history", `{"model":"model","input":[{"type":"custom_tool_call","name":"patch","input":"text"}]}`, responsesInputRejection, 0, true, ""},
		{"error rule", responsesBody, responsesInputRejection, 0, false, "rule"},
		{"chat timeout", responsesBody, responsesInputRejection, 504, false, ""},
		{"failover disabled", responsesBody, responsesInputRejection, 404, false, "disabled"},
		{"zero budget", responsesBody, responsesInputRejection, 404, false, "zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := []*relay.Result{response(http.StatusBadRequest, tc.first)}
			wantStatus, wantBody := http.StatusBadRequest, tc.first
			if tc.chatStatus != 0 {
				wantStatus, wantBody = tc.chatStatus, `{"error":{"message":"chat failed"}}`
				results = append(results, response(wantStatus, wantBody))
			}
			if tc.nextChannel {
				wantStatus, wantBody = http.StatusOK, `{"object":"response","status":"completed","output":[]}`
				results = append(results, response(wantStatus, wantBody))
			}
			wantCalls := len(results)
			upstream := &queuedRelay{results: append(results, response(http.StatusOK, `{"unexpected":true}`))}
			service, db, _, _ := setupProxy(t, upstream)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))
			service.SetChannelRetryTimes(0)
			switch tc.limit {
			case "rule":
				_, err := db.ErrorRule.Create(&store.ErrorPassRule{Name: "keep parse error", StatusCode: 400, Keyword: "ResponseInput", Action: store.ErrorRulePassthrough, Enabled: true})
				if err != nil {
					t.Fatal(err)
				}
			case "disabled":
				service.SetCrossChannelFailoverEnabled(false)
			case "zero":
				service.SetRetryPolicy(0, 0)
			}
			result, _ := service.ForwardWithMeta(t.Context(), Request{
				Model: "model", OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(tc.body),
			})
			if got := string(bodyBytes(t, result)); result.StatusCode != wantStatus || got != wantBody || len(upstream.calls) != wantCalls {
				t.Fatalf("status=%d body=%s calls=%v", result.StatusCode, got, upstream.calls)
			}
			if tc.nextChannel && (upstream.calls[1] != "https://low.example/v1/responses" || string(upstream.bodies[1]) != tc.body) {
				t.Fatalf("native backup did not receive the original input: %v", upstream.calls)
			}
		})
	}
}

// TestResponsesNativePassthrough verifies an OpenAI-compatible upstream that
// DOES expose /v1/responses receives the native body untouched (no
// translation) — existing behavior preserved.
func TestResponsesNativePassthrough(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`)}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	if _, err := db.RouteMember.GetByID(highMemberID); err != nil {
		t.Fatal(err)
	}
	req := Request{
		RequestID:          "resp-native",
		Model:              "model",
		Body:               []byte(responsesBody),
		Stream:             false,
		Method:             http.MethodPost,
		OpenAIPath:         "responses",
		DownstreamProtocol: "responses",
	}
	result, meta := service.ForwardWithMeta(context.Background(), req)
	if result == nil || result.Err != nil {
		t.Fatalf("result=%+v err=%v", result, result.Err)
	}
	if meta == nil || meta.MemberID != highMemberID {
		t.Fatalf("meta=%+v", meta)
	}
	if len(upstream.calls) != 1 || !strings.HasSuffix(upstream.calls[0], "/responses") {
		t.Fatalf("native passthrough must hit /responses, calls=%v", upstream.calls)
	}
	if len(upstream.bodies) != 1 || strings.TrimSpace(string(upstream.bodies[0])) != strings.TrimSpace(responsesBody) {
		t.Fatalf("native body must pass verbatim, got %s", upstream.bodies[0])
	}
	// Body return must be the Responses contract, not a chat completion.
	var probe struct {
		Object string `json:"object"`
	}
	if err := json.Unmarshal(bodyBytes(t, result), &probe); err != nil {
		t.Fatalf("response body: %v", err)
	}
	if probe.Object != "response" {
		t.Fatalf("passthrough must keep the Responses contract, got object=%q", probe.Object)
	}
}

// TestResponsesNativeProbeIsPaidOncePerChannel pins the cost side of the
// native-first rule: an upstream that 404s /v1/responses is asked ONCE, and the
// channel is translated from then on.
//
// Production, 2026-10-07: channel 98 (openai-compatible) answered 404 to
// /v1/responses, and all 44 Responses requests in the log uploaded their whole
// body to that endpoint first (the captured client body was 77 KB) before the
// translation ran. The answer never changes, so asking once is enough.
func TestResponsesNativeProbeIsPaidOncePerChannel(t *testing.T) {
	chatAnswer := `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"model",` +
		`"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],` +
		`"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusNotFound, `{"error":{"message":"not found"}}`),
		response(http.StatusOK, chatAnswer),
		response(http.StatusOK, chatAnswer),
	}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	call := func(id string) *relay.Result {
		result, meta := service.ForwardWithMeta(context.Background(), Request{
			RequestID:          id,
			Model:              "model",
			Body:               []byte(responsesBody),
			Method:             http.MethodPost,
			OpenAIPath:         "responses",
			DownstreamProtocol: "responses",
		})
		if result == nil || result.Err != nil {
			t.Fatalf("%s: result=%+v", id, result)
		}
		if meta == nil || meta.MemberID != highMemberID {
			t.Fatalf("%s: meta=%+v", id, meta)
		}
		return result
	}

	call("probe-first")
	if len(upstream.calls) != 2 {
		t.Fatalf("first request must probe then translate, calls=%v", upstream.calls)
	}
	call("probe-second")
	if len(upstream.calls) != 3 {
		t.Fatalf("the native probe was paid again, calls=%v", upstream.calls)
	}
	if !strings.HasSuffix(upstream.calls[0], "/responses") {
		t.Fatalf("calls[0]=%q, want the native probe first", upstream.calls[0])
	}
	for _, call := range upstream.calls[1:] {
		if !strings.HasSuffix(call, "/chat/completions") {
			t.Fatalf("call=%q, want the translated endpoint", call)
		}
	}
	// The mark is per channel: another one still gets its own probe.
	if !service.nativeResponsesUnsupported(channelOfMember(t, db, highMemberID)) {
		t.Fatal("the probed channel was not remembered")
	}
	if service.nativeResponsesUnsupported(channelOfMember(t, db, highMemberID) + 1000) {
		t.Fatal("the mark leaked to another channel")
	}
}

// TestResponsesFallbackTranslatesOn404 verifies the in-place fallback: the
// upstream 404s on /v1/responses, so the SAME channel is replayed with the
// request pivoted to chat/completions and the chat answer converts back to
// the Responses contract.
func TestResponsesFallbackTranslatesOn404(t *testing.T) {
	chatAnswer := `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"model",` +
		`"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"pivoted answer"}}],` +
		`"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusNotFound, `{"error":{"message":"not found"}}`),
		response(http.StatusOK, chatAnswer),
	}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	if _, err := db.RouteMember.GetByID(highMemberID); err != nil {
		t.Fatal(err)
	}
	req := Request{
		RequestID:          "resp-fallback",
		Model:              "model",
		Body:               []byte(responsesBody),
		Stream:             false,
		Method:             http.MethodPost,
		OpenAIPath:         "responses",
		DownstreamProtocol: "responses",
	}
	result, meta := service.ForwardWithMeta(context.Background(), req)
	if result == nil || result.Err != nil {
		t.Fatalf("result=%+v err=%v", result, result.Err)
	}
	if meta == nil || meta.MemberID != highMemberID {
		t.Fatalf("fallback must stay on the same channel, meta=%+v", meta)
	}
	// Two upstream calls: native 404, then translated chat/completions.
	if len(upstream.calls) != 2 {
		t.Fatalf("expected native + translated calls, got %v", upstream.calls)
	}
	if !strings.HasSuffix(upstream.calls[1], "/chat/completions") {
		t.Fatalf("fallback must hit /chat/completions, calls=%v", upstream.calls)
	}
	// The pivoted replay is the endpoint that answered, so the echoed url and
	// the log row must name it — not the /responses endpoint that 404'd.
	if echoed := result.Header.Get(UpstreamURLEchoHeader); !strings.HasSuffix(echoed, "/chat/completions") {
		t.Fatalf("echoed upstream url = %q, want the translated replay", echoed)
	}
	logs, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Model: "model", Limit: 10})
	if err != nil {
		t.Fatalf("proxy logs: %v", err)
	}
	if len(logs) == 0 || !strings.HasSuffix(logs[0].UpstreamURL, "/chat/completions") {
		t.Fatalf("log row must record the translated replay url, got %+v", logs)
	}
	var chat struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(upstream.bodies[1], &chat); err != nil {
		t.Fatalf("fallback body not chat JSON: %v (%s)", err, upstream.bodies[1])
	}
	if len(chat.Messages) != 2 || chat.Messages[0].Role != "system" || chat.Messages[1].Content != "hi" {
		t.Fatalf("fallback chat body wrong: %+v", chat.Messages)
	}
	// The client receives the Responses contract.
	var doc struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(bodyBytes(t, result), &doc); err != nil {
		t.Fatalf("converted body: %v", err)
	}
	if doc.Object != "response" || doc.Status != "completed" || len(doc.Output) != 1 || doc.Output[0].Content[0].Text != "pivoted answer" {
		t.Fatalf("responses contract wrong: %+v", doc)
	}
	if doc.Usage.InputTokens != 7 || doc.Usage.OutputTokens != 2 {
		t.Fatalf("usage not mapped: %+v", doc.Usage)
	}
}

// TestResponsesFallbackOnceOnly guards the fallback against loops: a 404 on
// the translated attempt is a channel failure, not another fallback.
func TestResponsesFallbackOnceOnly(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusNotFound, `{"error":{"message":"no responses"}}`),
		response(http.StatusNotFound, `{"error":{"message":"no chat either"}}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.SetCrossChannelFailoverEnabled(false)
	service.SetRetryPolicy(0, 0)

	req := Request{
		RequestID:          "resp-fallback-once",
		Model:              "model",
		Body:               []byte(responsesBody),
		Stream:             false,
		Method:             http.MethodPost,
		OpenAIPath:         "responses",
		DownstreamProtocol: "responses",
	}
	result, _ := service.ForwardWithMeta(context.Background(), req)
	if len(upstream.calls) != 2 {
		t.Fatalf("expected exactly 2 calls (native + one fallback), got %d %v", len(upstream.calls), upstream.calls)
	}
	if result == nil || result.Err != nil || result.StatusCode != http.StatusNotFound {
		t.Fatalf("the translated 404 must surface, result=%+v", result)
	}
}

// TestResponsesStreamFallbackReshapes exercises the stream reshape through
// the fallback path via the proxy-level stream wrapper of the matrix pair.
func TestResponsesStreamFallbackReshapes(t *testing.T) {
	chatStream := "data: {\"id\":\"c\",\"model\":\"model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"streamed\"}}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"model\",\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1,\"total_tokens\":3}}\n\n" +
		"data: [DONE]\n\n"
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, responsesInputRejection),
		{StatusCode: http.StatusOK, Body: nopCloser(strings.NewReader(chatStream)), Header: make(http.Header), LatencyMs: 2},
	}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	if _, err := db.RouteMember.GetByID(highMemberID); err != nil {
		t.Fatal(err)
	}
	streamReq := `{"model":"model","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	req := Request{
		RequestID:          "resp-stream",
		Model:              "model",
		Body:               []byte(streamReq),
		Stream:             true,
		Method:             http.MethodPost,
		OpenAIPath:         "responses",
		DownstreamProtocol: "responses",
	}
	result, meta := service.ForwardWithMeta(context.Background(), req)
	if result == nil || result.Err != nil {
		t.Fatalf("result err=%v", result.Err)
	}
	if meta == nil || meta.MemberID != highMemberID {
		t.Fatalf("meta=%+v", meta)
	}
	body := bodyBytes(t, result)
	if len(upstream.calls) != 2 || upstream.calls[1] != "https://high.example/v1/chat/completions" || service.nativeResponsesUnsupported(meta.ChannelID) {
		t.Fatalf("input-specific rejection must pivot only this request: calls=%v", upstream.calls)
	}
	for _, want := range []string{"event: response.created", "event: response.output_text.delta", "\"delta\":\"streamed\"", "event: response.completed", "\"input_tokens\":2"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("stream reshape missing %q in:\n%s", want, body)
		}
	}
	// The terminal answer must repeat what was streamed: Responses clients
	// replace the rendered message with response.completed's output, so an
	// empty text there wipes the reply the user just watched arrive.
	if !strings.Contains(string(body), `"text":"streamed"`) {
		t.Fatalf("response.completed must carry the streamed text in:\n%s", body)
	}
	completed := string(body[strings.Index(string(body), "event: response.completed"):])
	if !strings.Contains(completed, `"output":[{"content":[{"annotations":[],"text":"streamed","type":"output_text"}`) {
		t.Fatalf("response.completed output item wrong in:\n%s", completed)
	}
}

func bodyBytes(t *testing.T, result *relay.Result) []byte {
	t.Helper()
	if result == nil || result.Body == nil {
		t.Fatal("missing response body")
	}
	raw, err := io.ReadAll(result.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	_ = result.Body.Close()
	return raw
}

type nopCloserReader struct{ r io.Reader }

func (n nopCloserReader) Read(p []byte) (int, error) { return n.r.Read(p) }
func (n nopCloserReader) Close() error               { return nil }

func nopCloser(r io.Reader) io.ReadCloser { return nopCloserReader{r} }
