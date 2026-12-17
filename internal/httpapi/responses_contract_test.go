package httpapi_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesLogPersistentReasoning(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","output":[]}`)
	}))
	defer upstream.Close()
	base, token, _, _ := setupImageRelayWithStore(t, upstream.URL, "public")
	for _, tc := range []struct {
		reasoning  string
		effort     string
		persistent bool
	}{
		{`{"experimental":{"persistent":{"deadline":1900000000}}}`, "", true},
		{`{"experimental":{"persistent":true}}`, "", true},
		{`{"effort":"disabled","experimental":{"persistent":{}}}`, "disabled", true},
		{`{"effort":"disabled","experimental":{"persistent":true}}`, "disabled", true},
		{`{"effort":"xhigh","experimental":{"persistent":{}}}`, "xhigh", true},
		{`{"effort":"disabled","experimental":{"persistent":null}}`, "disabled", false},
		{`{"effort":"disabled","experimental":{"persistent":false}}`, "disabled", false},
		{`{"effort":"xhigh"}`, "xhigh", false},
		{`{"effort":"high","experimental":{"persistent":false}}`, "high", false},
	} {
		payload := `{"model":"public","input":"hi","reasoning":` + tc.reasoning + `}`
		resp, body := postWithToken(t, base+"/v1/responses", token, payload)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", tc.reasoning, resp.StatusCode, body)
		}
		var logs []struct {
			Effort     string `json:"reasoning_effort"`
			Persistent bool   `json:"reasoning_persistent"`
		}
		if err := json.Unmarshal(get(t, base+"/admin/proxy-logs?limit=1"), &logs); err != nil {
			t.Fatal(err)
		}
		if len(logs) != 1 || logs[0].Effort != tc.effort || logs[0].Persistent != tc.persistent {
			t.Fatalf("%s: 推理日志不符 %+v", tc.reasoning, logs)
		}
	}
}

// The shape and identity a real coding agent sends, end to end: an upstream with
// no native Responses surface, and a request carrying server-side tools.
//
// The payload mirrors a captured Codex 0.155.1 request (client_metadata, include,
// prompt_cache_key, reasoning, store, parallel_tool_calls, and a tool list mixing
// function / web_search / namespace entries). Before this, the non-function tools
// made the translation refuse, so the upstream's 404 was passed to the client and
// the agent retried every two seconds without ever working.
func TestResponsesCodexShapeAndIdentityReachAChatOnlyUpstream(t *testing.T) {
	type capturedRequest struct {
		body   []byte
		header http.Header
	}
	captured := make(chan capturedRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses") {
			http.Error(w, "404 page not found", http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		captured <- capturedRequest{body: body, header: r.Header.Clone()}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chat-1","model":"public","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`)
	}))
	defer upstream.Close()
	base, token, _, _ := setupImageRelayWithStore(t, upstream.URL, "public")

	payload := map[string]any{
		"model":               "public",
		"stream":              false,
		"store":               false,
		"include":             []string{"reasoning.encrypted_content"},
		"prompt_cache_key":    "session-1",
		"reasoning":           map[string]any{"summary": "auto"},
		"parallel_tool_calls": true,
		"instructions":        "You are a coding agent.",
		"tool_choice":         "auto",
		"input":               []map[string]any{{"role": "user", "content": "say hi"}},
		"tools": []map[string]any{
			{"type": "function", "name": "exec_command", "parameters": map[string]any{"type": "object"}},
			{"type": "web_search"},
			{"type": "namespace", "name": "multi_agent_v1"},
		},
	}
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/responses", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "codex_cli_rs/0.80.0")
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	req.Header.Set("Session_id", "codex-session-1")
	req.Header.Set("Conversation_id", "codex-conversation-1")
	req.Header.Set("Cookie", "private-gateway-session")
	req.Header.Set("X-Api-Key", "private-downstream-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"object":"response"`) {
		t.Fatalf("the client did not get a Responses object: %s", body)
	}
	// The drop is reported, so "the model did not search the web" is explainable.
	if dropped := resp.Header.Get("X-Meta-Dropped-Tools"); dropped != "web_search,namespace:multi_agent_v1" {
		t.Fatalf("X-Meta-Dropped-Tools = %q", dropped)
	}
	sent := <-captured
	for name, want := range map[string]string{
		"User-Agent":      "codex_cli_rs/0.80.0",
		"Originator":      "codex_cli_rs",
		"OpenAI-Beta":     "responses=experimental",
		"Session_id":      "codex-session-1",
		"Conversation_id": "codex-conversation-1",
	} {
		if got := sent.header.Get(name); got != want {
			t.Fatalf("upstream %s = %q, want %q", name, got, want)
		}
	}
	if sent.header.Get("Cookie") != "" || sent.header.Get("X-Api-Key") != "" {
		t.Fatalf("gateway credentials leaked upstream: %v", sent.header)
	}
	if strings.Contains(string(sent.body), "web_search") || strings.Contains(string(sent.body), "namespace") {
		t.Fatalf("a server-side tool reached a chat upstream: %s", sent.body)
	}
	if !strings.Contains(string(sent.body), `"name":"exec_command"`) {
		t.Fatalf("the function tool was lost: %s", sent.body)
	}
	// The instructions survive as the system message, and the input as the user turn.
	if !strings.Contains(string(sent.body), "coding agent") || !strings.Contains(string(sent.body), "say hi") {
		t.Fatalf("conversation lost: %s", sent.body)
	}
}

// 验证 Codex 的会话头到达原生 Responses 上游，同一轮可以带回上游发出的状态值。
func TestResponsesCodexHeadersAndTurnStateRoundTrip(t *testing.T) {
	const turnState = "upstream-turn-state"
	identityHeaders := map[string]string{
		"User-Agent":               "codex_cli_rs/0.155.1",
		"Originator":               "codex_cli_rs",
		"Session-id":               "session-current",
		"Thread-id":                "thread-current",
		"X-Client-Request-Id":      "client-request",
		"X-Codex-Parent-Thread-Id": "parent-thread",
		"X-Codex-Window-Id":        "window",
		"X-Codex-Turn-Metadata":    `{"thread_source":"user"}`,
		"X-OpenAI-Subagent":        "collab_spawn",
	}
	privateHeaders := []string{"Cookie", "X-Api-Key", "X-Oai-Attestation", "X-OpenAI-Agent-Assertion", "X-Codex-Installation-Id", "X-Private"}
	captured := make(chan http.Header, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("upstream path = %q", r.URL.Path)
		}
		select {
		case captured <- r.Header.Clone():
		default:
			t.Error("unexpected extra upstream call")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Codex-Turn-State", turnState)
		_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"+
			"event: response.completed\ndata: "+`{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}}`+"\n\n")
	}))
	defer upstream.Close()
	base, token, _, _ := setupImageRelayWithStore(t, upstream.URL, "public")

	var state string
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/v1/responses",
			strings.NewReader(`{"model":"public","stream":true,"store":false,"input":"hi"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		for name, value := range identityHeaders {
			req.Header.Set(name, value)
		}
		for _, name := range privateHeaders {
			req.Header.Set(name, "downstream-only")
		}
		if state != "" {
			req.Header.Set("X-Codex-Turn-State", state)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "response.completed") {
			t.Fatalf("request %d: status=%d body=%s err=%v", attempt+1, resp.StatusCode, body, err)
		}
		select {
		case sent := <-captured:
			for name, want := range identityHeaders {
				if got := sent.Get(name); got != want {
					t.Errorf("upstream %s = %q, want %q", name, got, want)
				}
			}
			for _, name := range privateHeaders {
				if sent.Get(name) != "" {
					t.Errorf("upstream received private header %s", name)
				}
			}
			if sent.Get("Authorization") != "Bearer test-image-key-abcdefgh" {
				t.Error("upstream did not receive its own credential")
			}
			if got := sent.Get("X-Codex-Turn-State"); got != state {
				t.Errorf("upstream turn state = %q, want %q", got, state)
			}
		default:
			t.Fatal("no upstream request")
		}
		state = resp.Header.Get("X-Codex-Turn-State")
		if state != turnState {
			t.Fatalf("downstream turn state = %q, want %q", state, turnState)
		}
	}
}

func TestResponsesCompactPassesThroughNativeResultAndErrors(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			const compactBody = `{"model":"public","input":[{"role":"user","content":"summarize this session"}]}`
			const compactResult = `{"id":"resp_compact_1","object":"response.compaction","output":[{"type":"compaction","encrypted_content":"opaque"}]}`
			const upstreamError = `{"error":{"type":"invalid_request_error","message":"compaction is unavailable"}}`
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/responses/compact" {
					t.Errorf("upstream path=%q", r.URL.Path)
				}
				body, _ := io.ReadAll(r.Body)
				if string(body) != compactBody {
					t.Errorf("upstream body=%s", body)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = io.WriteString(w, compactResult)
					return
				}
				_, _ = io.WriteString(w, upstreamError)
			}))
			defer upstream.Close()
			base, token, _, _ := setupImageRelayWithStore(t, upstream.URL, "public")

			req, _ := http.NewRequest(http.MethodPost, base+"/v1/responses/compact", strings.NewReader(compactBody))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			wantBody := compactResult
			if status != http.StatusOK {
				wantBody = upstreamError
			}
			if resp.StatusCode != status || string(body) != wantBody {
				t.Fatalf("status=%d body=%s, want status=%d body=%s", resp.StatusCode, body, status, wantBody)
			}
		})
	}
}

// A Responses request that needs a native upstream (stored conversation, or
// tools that are not functions) cannot be replayed as a chat completion. The
// channel has no /v1/responses surface, so all the gateway holds is the
// upstream's 404 — and passing that through is worse than useless: the client
// reads "404 page not found" as "this gateway has no Responses endpoint" and
// retries forever (production, 2026-10-07: a client retried every 2s). The
// gateway has to say what it actually knows.
func TestResponsesRefusalReplacesTheUpstreamNotFound(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/responses") {
			http.Error(w, "not supported", http.StatusNotFound)
			return
		}
		t.Fatalf("the fallback must not run for a refused request, got %s", r.URL.Path)
	}))
	defer upstream.Close()
	base, token, _, _ := setupImageRelayWithStore(t, upstream.URL, "public")

	payload := map[string]any{
		"model":                "public",
		"previous_response_id": "resp_123",
		"input":                []map[string]any{{"role": "user", "content": "hello"}},
	}
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/responses", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		t.Fatalf("status=404 body=%s: the upstream's page-not-found was passed through", body)
	}
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("status=%d body=%s, want 501 for an unsupported feature", resp.StatusCode, body)
	}
	// The console's error catalog owns the wording; what matters here is that the
	// client is told the gateway could not serve it, not that a page was missing.
	if !strings.Contains(string(body), "not supported") || strings.Contains(string(body), "page not found") {
		t.Fatalf("body=%s, want the gateway's own reason", body)
	}
}

func TestResponsesHTTPFallbackPreservesArgumentsAndUsage(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "json"
		if stream {
			name = "sse"
		}
		t.Run(name, func(t *testing.T) {
			captured := make(chan []byte, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/responses") {
					http.Error(w, "not supported", 404)
					return
				}
				body, _ := io.ReadAll(r.Body)
				captured <- body
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: {\"id\":\"chat-1\",\"model\":\"public\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")
					io.WriteString(w, "data: {\"id\":\"chat-1\",\"model\":\"public\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":0,\"total_tokens\":1000}}\n\ndata: [DONE]\n\n")
				} else {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"id":"chat-1","model":"public","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":0,"total_tokens":1000}}`)
				}
			}))
			defer upstream.Close()
			base, token, routeID, db := setupImageRelayWithStore(t, upstream.URL, "public")
			members, err := db.RouteMember.ListByRoute(routeID)
			if err != nil || len(members) == 0 {
				t.Fatal(err)
			}
			member := members[0]
			member.PricePromptPer1k = 3
			if err = db.RouteMember.Update(&member); err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"model": "public", "stream": stream, "input": []map[string]any{
				{"role": "user", "content": "hello"},
				{"type": "function_call", "call_id": "call-1", "name": "tool", "arguments": `{"x":1}`},
				{"type": "function_call_output", "call_id": "call-1", "output": "done"},
			}}
			raw, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPost, base+"/v1/responses", strings.NewReader(string(raw)))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 200 {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if stream && (!strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(body), "response.completed")) {
				t.Fatalf("bad SSE: %s %s", resp.Header, body)
			}
			if !stream && !strings.Contains(string(body), `"object":"response"`) {
				t.Fatalf("bad JSON: %s", body)
			}
			upstreamBody := <-captured
			if !strings.Contains(string(upstreamBody), `"arguments":"{\"x\":1}"`) {
				t.Fatalf("arguments lost: %s", upstreamBody)
			}
			var count int
			var cost float64
			if err = db.QueryRow(`SELECT count(*),COALESCE(sum(cost),0) FROM usage_records`).Scan(&count, &cost); err != nil {
				t.Fatal(err)
			}
			if count != 1 || cost != 3 {
				t.Fatalf("bill: count=%d cost=%v", count, cost)
			}
		})
	}
}
