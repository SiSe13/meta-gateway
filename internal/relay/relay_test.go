package relay_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lan/meta-gateway/internal/relay"
)

func TestErrorBodyDeadlineAfterHeaders(t *testing.T) {
	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(disconnected)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	result := relay.NewWithClient(server.Client()).ChatCompletionsContext(ctx, server.URL, "", nil, true)
	if result.Err != nil || result.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("result: %+v", result)
	}
	defer result.Body.Close()
	if _, err := io.ReadAll(result.Body); err == nil || ctx.Err() != nil {
		t.Fatalf("expected upstream read timeout before caller cancellation: %v", err)
	}
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("upstream connection still held")
	}
}

func TestWithSingleSendStopsRedirectReplay(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var original atomic.Int32
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				original.Add(1)
				w.Header().Set("Location", target.URL)
				w.WriteHeader(status)
			}))
			defer source.Close()

			ctx := relay.WithSingleSend(context.Background())
			result := relay.NewWithClient(source.Client()).ForwardWithHeaders(
				ctx,
				http.MethodPost,
				source.URL,
				http.Header{"Idempotency-Key": []string{"caller-key"}},
				[]byte(`{"operation":"mutate"}`),
			)
			if result.Err != nil || result.StatusCode != status {
				t.Fatalf("result = %+v, want original redirect status %d", result, status)
			}
			if result.Body != nil {
				_ = result.Body.Close()
			}
			if original.Load() != 1 || redirected.Load() != 0 {
				t.Fatalf("original requests=%d redirected requests=%d, want 1 and 0", original.Load(), redirected.Load())
			}
		})
	}
}

func TestSingleSendRecordsWrittenRequestWithoutReply(t *testing.T) {
	requestRead := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(requestRead)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()

	result := relay.NewWithClient(server.Client()).ForwardWithHeaders(
		relay.WithSingleSend(context.Background()),
		http.MethodPost,
		server.URL,
		http.Header{"Idempotency-Key": []string{"caller-key"}},
		[]byte(`{"operation":"mutate"}`),
	)
	select {
	case <-requestRead:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not receive the request")
	}
	if result.Err == nil || !result.WrittenWithoutReply {
		t.Fatalf("result = %+v, want a written request with no response", result)
	}
}

func TestSingleSendDoesNotRetryEmptyIdempotentBodyOnReusedConnection(t *testing.T) {
	var postRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			return
		}
		if postRequests.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := server.Client()
	warmup, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, warmup.Body)
	_ = warmup.Body.Close()

	result := relay.NewWithClient(client).ForwardWithHeaders(
		relay.WithSingleSend(context.Background()),
		http.MethodPost,
		server.URL,
		http.Header{"Idempotency-Key": []string{"caller-key"}},
		nil,
	)
	if postRequests.Load() != 1 {
		t.Fatalf("upstream received %d POST requests, want exactly one", postRequests.Load())
	}
	if result.Err == nil || !result.WrittenWithoutReply {
		t.Fatalf("result = %+v, want one written request with no response", result)
	}
}

// mockUpstream simulates an OpenAI-compatible chat completions endpoint.
func mockUpstream(t *testing.T, stream bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify auth
		if r.Header.Get("Authorization") != "Bearer test-api-key" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]interface{}
		json.Unmarshal(body, &req)

		model, _ := req["model"].(string)
		_ = model

		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-abc\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-3.5-turbo\",\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\ndata: [DONE]\n\n")
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"id":      "chatcmpl-abc",
				"object":  "chat.completion",
				"model":   "gpt-3.5-turbo",
				"choices": []map[string]interface{}{{"message": map[string]string{"role": "assistant", "content": "Hello!"}}},
			})
		}
	}))
}

func TestChatCompletionsNonStream(t *testing.T) {
	upstream := mockUpstream(t, false)
	defer upstream.Close()

	r := relay.New()
	reqBody := `{"model":"gpt-3.5-turbo","messages":[{"role":"user","content":"hi"}]}`
	result := r.ChatCompletions(upstream.URL+"/v1/chat/completions", "test-api-key", []byte(reqBody), false)

	if result.Err != nil {
		t.Fatal(result.Err)
	}
	defer result.Body.Close()

	if result.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", result.StatusCode)
	}
	if result.LatencyMs < 0 {
		t.Error("expected non-negative latency")
	}

	body, _ := io.ReadAll(result.Body)
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp["model"] != "gpt-3.5-turbo" {
		t.Fatalf("expected model gpt-3.5-turbo, got %v", resp["model"])
	}
}

func TestChatCompletionsStream(t *testing.T) {
	upstream := mockUpstream(t, true)
	defer upstream.Close()

	r := relay.New()
	reqBody := `{"model":"gpt-3.5-turbo","messages":[{"role":"user","content":"hi"}],"stream":true}`
	result := r.ChatCompletions(upstream.URL+"/v1/chat/completions", "test-api-key", []byte(reqBody), true)

	if result.Err != nil {
		t.Fatal(result.Err)
	}
	defer result.Body.Close()

	if result.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", result.StatusCode)
	}

	body, _ := io.ReadAll(result.Body)
	if !strings.Contains(string(body), "data:") {
		t.Fatalf("expected SSE data, got: %s", string(body))
	}
	if !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("expected [DONE] terminator")
	}
}

func TestModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"object": "list",
			"data": []map[string]interface{}{
				{"id": "gpt-3.5-turbo", "object": "model"},
				{"id": "gpt-4", "object": "model"},
			},
		})
	}))
	defer upstream.Close()

	r := relay.New()
	body, err := r.Models(upstream.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	data, ok := resp["data"].([]interface{})
	if !ok {
		t.Fatalf("expected data array, got %T", resp["data"])
	}
	if len(data) != 2 {
		t.Fatalf("expected 2 models, got %d", len(data))
	}
}

func TestModelsBoundsAndRedactsUpstreamErrors(t *testing.T) {
	secret := "upstream-secret-body"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.RequestURI, "large=true") {
			_, _ = io.WriteString(w, strings.Repeat("x", (2<<20)+1))
			return
		}
		http.Error(w, secret, http.StatusBadGateway)
	}))
	defer upstream.Close()

	_, err := relay.New().Models(upstream.URL+"?error=true", "test-key")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("error was not redacted: %v", err)
	}
	_, err = relay.New().Models(upstream.URL+"?large=true", "test-key")
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized response error=%v", err)
	}
}

func TestChatCompletionsPropagatesCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		upstream.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan *relay.Result, 1)
	go func() {
		resultCh <- relay.New().ChatCompletionsContext(ctx, upstream.URL, "key", []byte(`{}`), false)
	}()
	<-started
	cancel()
	select {
	case result := <-resultCh:
		if !errors.Is(result.Err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", result.Err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upstream request did not observe cancellation")
	}
}
