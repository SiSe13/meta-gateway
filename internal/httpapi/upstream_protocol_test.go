package httpapi_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestExplicitUpstreamProtocolPipeline(t *testing.T) {
	protocols := []struct {
		name, path, output, terminal, body, events string
	}{
		{"chat", "chat/completions", "choices", "[DONE]",
			`{"id":"chatcmpl-test","model":"gpt-test","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`,
			`data: {"choices":[{"delta":{"content":"hello"}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`},
		{"responses", "responses", "output", "response.completed",
			`{"id":"resp_test","object":"response","status":"completed","model":"gpt-test","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}`,
			`data: {"type":"response.created","response":{"id":"resp_test","model":"gpt-test"}}

data: {"type":"response.output_text.delta","delta":"hello"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":1}}}

`},
		{"messages", "messages", "content", "message_stop",
			`{"id":"msg_test","type":"message","role":"assistant","model":"gpt-test","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`,
			`event: message_start
data: {"type":"message_start","message":{"id":"msg_test","model":"gpt-test"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`},
	}
	for _, target := range protocols {
		t.Run(target.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != "gpt-test" || r.URL.Path != "/v1/"+target.path {
					t.Errorf("unexpected upstream request %s %v (%v)", r.URL.Path, body, err)
				}
				if (body["input"] != nil) != (target.name == "responses") || (body["messages"] != nil) != (target.name != "responses") {
					t.Errorf("unexpected upstream body %v", body)
				}
				if target.name == "messages" {
					if r.Header.Get("X-Api-Key") == "" || r.Header.Get("Anthropic-Version") == "" || body["max_tokens"] == nil {
						t.Error("missing Messages headers or max_tokens")
					}
				} else if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					t.Error("missing bearer header")
				}
				if body["stream"] == true {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, target.events)
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, target.body)
				}
			}))
			t.Cleanup(upstream.Close)
			base, token, db := setupServer(t, upstream.URL)
			var member, route int64
			if err := db.QueryRow("SELECT id, route_id FROM route_members LIMIT 1").Scan(&member, &route); err != nil {
				t.Fatal(err)
			}
			status, payload := adminJSONBody(t, base, "admin-secret", http.MethodPost, fmt.Sprintf("/admin/routes/%d/members/upstream-protocol", route), map[string]any{
				"member_ids": []int64{member}, "group_name": "default", "protocol": target.name,
			})
			if status != 200 {
				t.Fatalf("set protocol: %d %s", status, payload)
			}
			for _, client := range protocols {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("from_%s/stream=%t", client.name, stream), func(t *testing.T) {
						body := map[string]any{"model": "gpt-test", "stream": stream}
						if client.name == "responses" {
							body["input"] = "hi"
						} else {
							body["messages"] = []map[string]string{{"role": "user", "content": "hi"}}
							body["max_tokens"] = 64
						}
						status, payload := adminJSONBody(t, base, token, http.MethodPost, "/v1/"+client.path, body)
						if status != 200 || !strings.Contains(string(payload), "hello") {
							t.Fatalf("response: %d %.1800s", status, payload)
						}
						if stream {
							if !strings.Contains(string(payload), client.terminal) {
								t.Errorf("missing %s in %.600s", client.terminal, payload)
							}
						} else {
							var reply map[string]any
							if json.Unmarshal(payload, &reply) != nil || reply[client.output] == nil {
								t.Errorf("unexpected client response %.600s", payload)
							}
						}
					})
				}
			}
		})
	}
}

// 验证真实 HTTP 链路下，Responses 客户端直转 Messages：上游收到原生
// Anthropic 形状，客户端仍收到 Responses 对象与 SSE 事件。
func TestExplicitUpstreamProtocolResponsesToMessagesDirect(t *testing.T) {
	var received struct {
		path   string
		header http.Header
		body   map[string]any
	}
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		received.path, received.header, received.body = r.URL.Path, r.Header.Clone(), body
		mu.Unlock()
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\n"+
				`data: {"type":"message_start","message":{"id":"msg_direct","model":"deepseek-v4.1-flash-1017","usage":{"input_tokens":7,"output_tokens":0}}}`+"\n\n"+
				"event: content_block_start\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n"+
				"event: content_block_delta\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`+"\n\n"+
				"event: content_block_stop\n"+`data: {"type":"content_block_stop","index":0}`+"\n\n"+
				"event: message_delta\n"+`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`+"\n\n"+
				"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_direct","type":"message","role":"assistant","model":"deepseek-v4.1-flash-1017","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":1}}`)
	}))
	defer upstream.Close()
	base, token, db := setupServer(t, upstream.URL)
	var member, route int64
	if err := db.QueryRow("SELECT id, route_id FROM route_members LIMIT 1").Scan(&member, &route); err != nil {
		t.Fatal(err)
	}
	status, payload := adminJSONBody(t, base, "admin-secret", http.MethodPost, "/admin/routes/"+fmt.Sprint(route)+"/members/upstream-protocol", map[string]any{
		"member_ids": []int64{member}, "group_name": "default", "protocol": "messages",
	})
	if status != http.StatusOK {
		t.Fatalf("set protocol: %d %s", status, payload)
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			request := `{"model":"gpt-test","input":[` +
				`{"role":"user","content":"list files"},` +
				`{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},` +
				`{"type":"function_call","call_id":"call_2","name":"read","arguments":"{\"path\":\"a\"}"},` +
				`{"type":"function_call_output","call_id":"call_1","output":"a.txt"},` +
				`{"type":"function_call_output","call_id":"call_2","output":"contents"}` +
				`],"tools":[{"type":"function","name":"shell","parameters":{"type":"object"}},{"type":"function","name":"read","parameters":{"type":"object"}},{"type":"web_search"}],` +
				fmt.Sprintf(`"stream":%t}`, stream)
			httpResp, answer := postWithToken(t, base+"/v1/responses", token, request)
			code := httpResp.StatusCode
			if code != http.StatusOK || !strings.Contains(string(answer), "ok") {
				t.Fatalf("response: %d %.500s", code, answer)
			}
			if stream && !strings.Contains(string(answer), "response.completed") {
				t.Fatalf("missing response.completed: %.500s", answer)
			}
			if !stream {
				var result map[string]any
				if json.Unmarshal(answer, &result) != nil || result["object"] != "response" {
					t.Fatalf("unexpected response: %.500s", answer)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if received.path != "/v1/messages" {
				t.Fatalf("upstream path = %q, want /v1/messages", received.path)
			}
			if received.header.Get("X-Api-Key") == "" || received.header.Get("Anthropic-Version") == "" {
				t.Fatalf("missing Messages headers: %v", received.header)
			}
			tools, _ := received.body["tools"].([]any)
			if len(tools) != 2 || received.body["messages"] == nil {
				t.Fatalf("unexpected Messages body: %v", received.body)
			}
			var messages []map[string]any
			encoded, _ := json.Marshal(received.body["messages"])
			_ = json.Unmarshal(encoded, &messages)
			if len(messages) != 3 {
				t.Fatalf("messages = %d, want 3: %s", len(messages), encoded)
			}
		})
	}
}
