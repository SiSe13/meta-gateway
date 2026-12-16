package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

func TestResponsesForwardAppliesStreamGuard(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{response(http.StatusOK,
		"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_forward\",\"output\":[]}}\n\n")}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "responses-guard-forward", Method: http.MethodPost, Model: "model",
		OpenAIPath: "responses", DownstreamProtocol: "responses", Stream: true,
		Body: []byte(`{"model":"model","stream":true,"input":"hi"}`),
	})
	if result == nil || result.Err != nil || result.Body == nil {
		t.Fatalf("result=%+v", result)
	}
	defer result.Body.Close()
	body, err := io.ReadAll(result.Body)
	if !errors.Is(err, errResponsesStreamNoTerminal) {
		t.Fatalf("err=%v, want forwarding-path terminal guard\n%s", err, body)
	}
	if !strings.Contains(string(body), `"code":"upstream_stream_incomplete"`) {
		t.Fatalf("missing forwarded failure event:\n%s", body)
	}
}

func TestResponsesForwardLeavesNonSSEBodyAlone(t *testing.T) {
	const payload = `{"object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"json answer"}]}]}`
	for _, contentType := range []string{"application/json", ""} {
		t.Run("content-type="+contentType, func(t *testing.T) {
			upstreamResult := response(http.StatusOK, payload)
			if contentType != "" {
				upstreamResult.Header.Set("Content-Type", contentType)
			}
			upstream := &queuedRelay{results: []*relay.Result{upstreamResult}}
			service, _, _, _ := setupProxy(t, upstream)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))

			result, _ := service.ForwardWithMeta(t.Context(), Request{
				RequestID: "responses-json-passthrough", Method: http.MethodPost, Model: "model",
				OpenAIPath: "responses", DownstreamProtocol: "responses", Stream: true,
				Body: []byte(`{"model":"model","stream":true,"input":"hi"}`),
			})
			if result == nil || result.Err != nil || result.Body == nil {
				t.Fatalf("result=%+v", result)
			}
			defer result.Body.Close()
			body, err := io.ReadAll(result.Body)
			if err != nil {
				t.Fatalf("JSON compatibility response was guarded as SSE: %v\n%s", err, body)
			}
			if string(body) != payload {
				t.Fatalf("JSON compatibility response changed:\n%s", body)
			}
			if !strings.HasPrefix(result.Header.Get("Content-Type"), "application/json") {
				t.Fatalf("content-type=%q want application/json", result.Header.Get("Content-Type"))
			}
		})
	}
}

func TestResponsesBodyIsSSEDetection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header map[string][]string
		prefix string
		want   bool
	}{
		{name: "content type", header: map[string][]string{"Content-Type": {"text/event-stream; charset=utf-8"}}, prefix: "{", want: true},
		{name: "event prefix", prefix: "event: response.created\n", want: true},
		{name: "data prefix", prefix: "data: {\"type\":\"response.created\"}\n", want: true},
		{name: "keepalive prefix", prefix: ": keepalive\n", want: true},
		{name: "json body", header: map[string][]string{"Content-Type": {"application/json"}}, prefix: `{"object":"response"}`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := responsesBodyIsSSE(tc.header, []byte(tc.prefix)); got != tc.want {
				t.Fatalf("responsesBodyIsSSE=%v want %v", got, tc.want)
			}
		})
	}
}

func TestPeekStreamStartCommitsJSONResponse(t *testing.T) {
	const payload = `{"object":"response","status":"completed","output":[]}`
	prefix, silent, err := peekResponsesStreamStart(strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if silent {
		t.Fatal("complete JSON response was misclassified as an empty SSE stream")
	}
	if string(prefix) != payload {
		t.Fatalf("prefix=%q want %q", prefix, payload)
	}
}

func TestResponsesStreamGuardStopsMetadataAndKeepaliveOnlyStream(t *testing.T) {
	reader, writer := io.Pipe()
	guard := &responsesStreamGuard{ReadCloser: reader, timeout: 40 * time.Millisecond}
	defer guard.Close()

	go func() {
		defer writer.Close()
		_, _ = io.WriteString(writer,
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_slow\",\"output\":[]}}\n\n"+
				"event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"resp_slow\",\"output\":[]}}\n\n")
		for {
			if _, err := writer.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	body, err := readResponsesGuardWithin(t, guard, 2*time.Second)
	if !errors.Is(err, errResponsesStreamNoProgress) {
		t.Fatalf("err=%v, want semantic-progress timeout", err)
	}
	if !strings.Contains(body, "event: response.failed") ||
		!strings.Contains(body, `"code":"upstream_stream_stalled"`) ||
		!strings.Contains(body, `"id":"resp_slow"`) {
		t.Fatalf("missing diagnostic failure frame:\n%s", body)
	}
}

func TestResponsesStreamGuardResetsOnRealProgress(t *testing.T) {
	reader, writer := io.Pipe()
	guard := &responsesStreamGuard{ReadCloser: reader, timeout: 80 * time.Millisecond}
	defer guard.Close()

	go func() {
		defer writer.Close()
		_, _ = io.WriteString(writer, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"output\":[]}}\n\n")
		time.Sleep(40 * time.Millisecond)
		_, _ = io.WriteString(writer, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"sequence_number\":1,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"name\":\"shell\"}}\n\n")
		time.Sleep(40 * time.Millisecond)
		_, _ = io.WriteString(writer, "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"sequence_number\":2,\"delta\":\"x\"}\n\n")
		time.Sleep(40 * time.Millisecond)
		_, _ = io.WriteString(writer, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":3,\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"shell\",\"arguments\":\"{}\"}]}}\n\n")
	}()

	body, err := readResponsesGuardWithin(t, guard, 2*time.Second)
	if err != nil {
		t.Fatalf("valid slow stream failed: %v\n%s", err, body)
	}
	if !strings.Contains(body, "event: response.completed") {
		t.Fatalf("terminal event missing:\n%s", body)
	}
}

func TestResponsesStreamGuardRejectsEOFWithoutTerminal(t *testing.T) {
	guard := &responsesStreamGuard{
		ReadCloser: io.NopCloser(strings.NewReader(
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_eof\",\"output\":[]}}\n\n")),
		timeout: time.Minute,
	}

	body, err := readResponsesGuardWithin(t, guard, time.Second)
	if !errors.Is(err, errResponsesStreamNoTerminal) {
		t.Fatalf("err=%v, want missing-terminal error", err)
	}
	if !strings.Contains(body, `"code":"upstream_stream_incomplete"`) {
		t.Fatalf("missing incomplete failure frame:\n%s", body)
	}
}

func TestResponsesStreamGuardReportsUpstreamFailure(t *testing.T) {
	const failure = "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_failed\",\"status\":\"failed\",\"error\":{\"code\":\"api_error\",\"message\":\"upstream failed\"}}}\n\n"
	guard := &responsesStreamGuard{
		ReadCloser: io.NopCloser(strings.NewReader(
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_failed\",\"output\":[]}}\n\n" +
				failure)),
		timeout: time.Minute,
	}

	body, err := readResponsesGuardWithin(t, guard, time.Second)
	if !errors.Is(err, errResponsesStreamFailed) {
		t.Fatalf("err=%v, want upstream Responses failure", err)
	}
	if !strings.Contains(body, failure) {
		t.Fatalf("upstream failure event was not preserved:\n%s", body)
	}
}

func TestResponsesStreamGuardRejectsEmptyCompletedResponse(t *testing.T) {
	guard := &responsesStreamGuard{
		ReadCloser: io.NopCloser(strings.NewReader(
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_empty\",\"output\":[]}}\n\n" +
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_empty\",\"status\":\"completed\",\"output\":[]}}\n\n")),
		timeout: time.Minute,
	}

	body, err := readResponsesGuardWithin(t, guard, time.Second)
	if !errors.Is(err, errResponsesStreamEmpty) {
		t.Fatalf("err=%v, want empty-response error", err)
	}
	if strings.Contains(body, "event: response.completed") {
		t.Fatalf("empty completed event must be replaced:\n%s", body)
	}
	if !strings.Contains(body, `"code":"upstream_empty_response"`) || !strings.Contains(body, `"id":"resp_empty"`) {
		t.Fatalf("missing replacement failure frame:\n%s", body)
	}
}

func TestResponsesStreamGuardRejectsEmptyMessage(t *testing.T) {
	guard := &responsesStreamGuard{
		ReadCloser: io.NopCloser(strings.NewReader(
			"event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_blank\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"\"}]}]}}\r\n\r\n")),
		timeout: time.Minute,
	}

	body, err := readResponsesGuardWithin(t, guard, time.Second)
	if !errors.Is(err, errResponsesStreamEmpty) {
		t.Fatalf("err=%v, want empty-response error", err)
	}
	if !strings.Contains(body, "event: response.failed") {
		t.Fatalf("empty message was not replaced:\n%s", body)
	}
}

func TestResponsesStreamGuardPreservesUsableStream(t *testing.T) {
	input := "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\",\"output\":[]}}\r\n\r\n" +
		"event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\r\n\r\n" +
		"event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"hello\"}]}]}}\r\n\r\n"
	guard := &responsesStreamGuard{
		ReadCloser: io.NopCloser(&oneByteReader{data: []byte(input)}),
		timeout:    time.Minute,
	}

	body, err := readResponsesGuardWithin(t, guard, time.Second)
	if err != nil {
		t.Fatalf("usable stream failed: %v", err)
	}
	if body != input {
		t.Fatalf("usable stream changed:\n got %q\nwant %q", body, input)
	}
}

func readResponsesGuardWithin(t *testing.T, guard io.ReadCloser, limit time.Duration) (string, error) {
	t.Helper()
	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer guard.Close()
		var body bytes.Buffer
		buf := make([]byte, 97)
		for {
			n, err := guard.Read(buf)
			body.Write(buf[:n])
			if errors.Is(err, io.EOF) {
				done <- result{body: body.String()}
				return
			}
			if err != nil {
				done <- result{body: body.String(), err: err}
				return
			}
		}
	}()
	select {
	case result := <-done:
		return result.body, result.err
	case <-time.After(limit):
		_ = guard.Close()
		t.Fatal("responses stream guard did not finish")
		return "", nil
	}
}

type oneByteReader struct {
	data []byte
}

func (r *oneByteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}
