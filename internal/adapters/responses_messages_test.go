package adapters

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestResponsesToMessagesPreservesCodexToolRoundTrip(t *testing.T) {
	body := []byte(`{
		"model":"deepseek",
		"instructions":"you are an agent",
		"stream":true,
		"max_output_tokens":2048,
		"input":[
			{"role":"user","content":[{"type":"input_text","text":"list files"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"working"}]},
			{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
			{"type":"function_call","call_id":"call_2","name":"read","arguments":"{\"path\":\"a\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"a.txt"},
			{"type":"function_call_output","call_id":"call_2","output":"contents"}
		],
		"tools":[
			{"type":"function","name":"shell","description":"run a command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}},
			{"type":"function","name":"read","parameters":{"type":"object"}},
			{"type":"web_search"}
		],
		"tool_choice":"auto",
		"parallel_tool_calls":true
	}`)
	converted, err := ResponsesToMessages(body)
	if err != nil {
		t.Fatalf("ResponsesToMessages: %v", err)
	}
	var outbound struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    string `json:"system"`
		Stream    bool   `json:"stream"`
		Tools     []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(converted, &outbound); err != nil {
		t.Fatalf("decode %s: %v", converted, err)
	}
	if outbound.Model != "deepseek" || outbound.MaxTokens != 2048 || outbound.System != "you are an agent" || !outbound.Stream {
		t.Fatalf("envelope = %+v", outbound)
	}
	if len(outbound.Tools) != 2 || outbound.Tools[0].Name != "shell" || outbound.Tools[1].Name != "read" {
		t.Fatalf("function tools were not preserved: %+v", outbound.Tools)
	}
	if len(outbound.Messages) != 3 {
		t.Fatalf("messages = %d, want 3: %s", len(outbound.Messages), converted)
	}
	if outbound.Messages[0].Role != "user" || !strings.Contains(string(outbound.Messages[0].Content), "list files") {
		t.Fatalf("user = %s", outbound.Messages[0].Content)
	}
	var assistant []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(outbound.Messages[1].Content, &assistant); err != nil || outbound.Messages[1].Role != "assistant" || len(assistant) != 3 ||
		assistant[0].Text != "working" || assistant[1].Type != "tool_use" || assistant[1].ID != "call_1" || assistant[1].Name != "shell" ||
		assistant[2].Type != "tool_use" || assistant[2].ID != "call_2" {
		t.Fatalf("assistant turn = %s (%v)", outbound.Messages[1].Content, err)
	}
	var toolResults []struct {
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
		Content   string `json:"content"`
	}
	if err := json.Unmarshal(outbound.Messages[2].Content, &toolResults); err != nil || outbound.Messages[2].Role != "user" || len(toolResults) != 2 ||
		toolResults[0].Type != "tool_result" || toolResults[0].ToolUseID != "call_1" || toolResults[0].Content != "a.txt" ||
		toolResults[1].ToolUseID != "call_2" || toolResults[1].Content != "contents" {
		t.Fatalf("tool result turn = %s (%v)", outbound.Messages[2].Content, err)
	}
}

func TestResponsesMessagesStreamRoundTrip(t *testing.T) {
	request, err := ResponsesToMessages([]byte(`{
		"model":"m","stream":true,"input":[{"role":"user","content":"run it"}],
		"tools":[{"type":"function","name":"shell","parameters":{"type":"object"}}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if json.Unmarshal(request, &req) != nil || req["messages"] == nil || req["tools"] == nil {
		t.Fatalf("request = %s", request)
	}
	upstream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","model":"m","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
		"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"doing "}}` + "\n\n" +
		"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: content_block_start\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"shell","input":{}}}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":\"ls\"}"}}` + "\n\n" +
		"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":1}` + "\n\n" +
		"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	stream := NewMessagesToResponsesStream(io.NopCloser(strings.NewReader(upstream)))
	raw, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		`"type":"response.output_text.delta"`, `"delta":"doing "`,
		`"type":"response.output_item.added"`, `"name":"shell"`,
		`"type":"response.function_call_arguments.delta"`,
		`"type":"response.completed"`, `"input_tokens":10`, `"output_tokens":5`,
		`"id":"resp_1"`, `"model":"m"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("stream missing %q:\n%s", want, text)
		}
	}
}

func TestMessagesToResponsesStreamAllowsTextDeltaWithoutBlockStart(t *testing.T) {
	stream := NewMessagesToResponsesStream(io.NopCloser(strings.NewReader(
		"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_partial","model":"m"}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
			"event: message_stop\n" +
			`data: {"type":"message_stop"}` + "\n\n",
	)))
	raw, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	text := string(raw)
	for _, want := range []string{`"delta":"hello"`, `"type":"response.completed"`, `"text":"hello"`} {
		if !strings.Contains(text, want) {
			t.Errorf("stream missing %q:\n%s", want, text)
		}
	}
}

func TestResponsesToMessagesRejectsUnboundState(t *testing.T) {
	for _, request := range []string{
		`{"model":"m","input":"hi","previous_response_id":"resp_1"}`,
		`{"model":"m","input":"hi","background":true}`,
		`{"model":"m","input":"hi","conversation":"c1"}`,
		`{"model":"m","input":"hi","reasoning":{"experimental":{"persistent":true}}}`,
	} {
		if _, err := ResponsesToMessages([]byte(request)); err == nil {
			t.Fatalf("stateful request was silently converted: %s", request)
		}
	}
}

func TestResponsesToMessagesRejectsStructuredOutput(t *testing.T) {
	for _, format := range []string{`{"type":"json_object"}`, `{"type":"json_schema","name":"out","schema":{"type":"object"}}`} {
		body := []byte(`{"model":"m","input":"hi","text":{"format":` + format + `}}`)
		if _, err := ResponsesToMessages(body); !errors.Is(err, ErrUnsupportedFeature) {
			t.Fatalf("structured format %s: err=%v, want ErrUnsupportedFeature", format, err)
		}
	}
}

func TestResponsesToMessagesParallelToolChoiceNone(t *testing.T) {
	raw := []byte(`{"model":"m","input":"hi","parallel_tool_calls":false,"tool_choice":"none","tools":[{"type":"function","name":"lookup"}]}`)
	converted, err := ResponsesToMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		ToolChoice map[string]any `json:"tool_choice"`
	}
	if err := json.Unmarshal(converted, &out); err != nil {
		t.Fatal(err)
	}
	if out.ToolChoice["type"] != "none" {
		t.Fatalf("tool_choice=%v, want none", out.ToolChoice)
	}
	if _, exists := out.ToolChoice["disable_parallel_tool_use"]; exists {
		t.Fatalf("none must not carry disable_parallel_tool_use: %v", out.ToolChoice)
	}
}

func TestMessagesToResponsesStreamPreservesIncompleteReason(t *testing.T) {
	upstream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_cut","model":"m","usage":{"input_tokens":3,"output_tokens":0}}}` + "\n\n" +
		"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n" +
		"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"refusal"},"usage":{"output_tokens":2}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	raw, err := io.ReadAll(NewMessagesToResponsesStream(io.NopCloser(strings.NewReader(upstream))))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"status":"incomplete"`) ||
		!strings.Contains(string(raw), `"incomplete_details":{"reason":"content_filter"}`) ||
		strings.Contains(string(raw), `"max_output_tokens"`) {
		t.Fatalf("stream incomplete reason wrong:\n%s", raw)
	}
}

func TestMessagesToResponsesStreamSurfacesErrorEvent(t *testing.T) {
	upstream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_bad","model":"m"}}` + "\n\n" +
		"event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}` + "\n\n"
	raw, err := io.ReadAll(NewMessagesToResponsesStream(io.NopCloser(strings.NewReader(upstream))))
	if !strings.Contains(string(raw), "response.failed") {
		t.Fatalf("missing failed event:\n%s", raw)
	}
	if err == nil {
		t.Fatal("upstream error event must surface a read error")
	}
}

func TestResponsesToMessagesGroupsParallelToolResults(t *testing.T) {
	request := []byte(`{"model":"m","input":[
		{"role":"user","content":"run"},
		{"type":"function_call","call_id":"c1","name":"f1","arguments":"{}"},
		{"type":"function_call","call_id":"c2","name":"f2","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"one"},
		{"type":"function_call_output","call_id":"c2","output":"two"}
	]}`)
	converted, err := ResponsesToMessages(request)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(converted, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 3 || out.Messages[1].Role != "assistant" || out.Messages[2].Role != "user" ||
		!strings.Contains(string(out.Messages[1].Content), `"c1"`) ||
		!strings.Contains(string(out.Messages[1].Content), `"c2"`) ||
		!strings.Contains(string(out.Messages[2].Content), `"c1"`) ||
		!strings.Contains(string(out.Messages[2].Content), `"c2"`) {
		t.Fatalf("parallel turns were split: %s", converted)
	}
}

func TestMessagesToResponsesResponsePreservesToolUse(t *testing.T) {
	body := []byte(`{
		"id":"msg_abc","type":"message","role":"assistant","model":"deepseek",
		"content":[
			{"type":"text","text":"checking"},
			{"type":"tool_use","id":"toolu_1","name":"shell","input":{"cmd":"pwd"}}
		],
		"stop_reason":"tool_use",
		"usage":{"input_tokens":12,"output_tokens":3,"cache_read_input_tokens":4}
	}`)
	converted, err := MessagesToResponsesResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Output []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(converted, &response); err != nil {
		t.Fatalf("decode %s: %v", converted, err)
	}
	if response.Object != "response" || response.Status != "completed" || len(response.Output) != 2 ||
		response.Output[0].Type != "message" || response.Output[0].Content[0].Text != "checking" ||
		response.Output[1].Type != "function_call" || response.Output[1].CallID != "toolu_1" ||
		response.Output[1].Name != "shell" || response.Output[1].Arguments != `{"cmd":"pwd"}` {
		t.Fatalf("unexpected output: %s", converted)
	}
	if response.Usage.InputTokens != 16 || response.Usage.OutputTokens != 3 {
		t.Fatalf("usage = %+v, want input 16 output 3", response.Usage)
	}
}

func TestMessagesToResponsesStreamPreservesInitialToolInput(t *testing.T) {
	upstream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_tool","model":"m"}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"shell","input":{"cmd":"pwd"}}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":2}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	raw, err := io.ReadAll(NewMessagesToResponsesStream(io.NopCloser(strings.NewReader(upstream))))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		`"type":"response.function_call_arguments.delta"`, `"delta":"{\"cmd\":\"pwd\"}"`,
		`"type":"response.function_call_arguments.done"`, `"arguments":"{\"cmd\":\"pwd\"}"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("stream missing %q:\n%s", want, text)
		}
	}
}
