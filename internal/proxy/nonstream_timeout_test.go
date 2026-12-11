package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

// TestNonStreamRequestTimeoutBoundsStalledUpstream verifies a non-streaming
// attempt cannot be pinned by an upstream that answers headers and then never
// delivers a body: the per-attempt context deadline fires and the request
// fails promptly instead of hanging until the client disconnects.
func TestNonStreamRequestTimeoutBoundsStalledUpstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	service, db, highMember, _ := setupProxy(t, relay.NewWithClient(server.Client()))
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.nonStreamTimeout = 300 * time.Millisecond

	member, err := db.RouteMember.GetByID(highMember)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(member.ChannelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.BaseURL = server.URL
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	result := service.ChatCompletions(context.Background(), Request{
		RequestID: "req-nonstream-timeout",
		Model:     "model",
		Body:      []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}]}`),
	})
	elapsed := time.Since(start)
	if result.Err == nil {
		t.Fatalf("expected timeout error, got result=%+v", result)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("stalled upstream held the goroutine for %v, want ~300ms", elapsed)
	}
}

// TestNonStreamRequestTimeoutDoesNotAffectHealthyUpstream verifies the timeout
// wrapper is transparent for normal fast responses.
func TestNonStreamRequestTimeoutDoesNotAffectHealthyUpstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	}))
	t.Cleanup(server.Close)

	service, db, highMember, _ := setupProxy(t, relay.NewWithClient(server.Client()))
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.nonStreamTimeout = 5 * time.Second

	member, err := db.RouteMember.GetByID(highMember)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(member.ChannelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.BaseURL = server.URL
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}

	result := service.ChatCompletions(context.Background(), Request{
		RequestID: "req-nonstream-healthy",
		Model:     "model",
		Body:      []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}]}`),
	})
	if result.Err != nil {
		t.Fatalf("healthy upstream failed: %v", result.Err)
	}
	if result.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", result.StatusCode)
	}
	body, err := io.ReadAll(result.Body)
	if err != nil || !strings.Contains(string(body), "hi") {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

// TestNonStreamToolTimeoutCoolsAndUnbindsStickyChannel 验证慢工具请求不重放，后续同会话请求改走备用渠道。
func TestNonStreamToolTimeoutCoolsAndUnbindsStickyChannel(t *testing.T) {
	var primaryCalls, backupCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.HasPrefix(r.URL.Path, "/primary/") {
			primaryCalls.Add(1)
			<-r.Context().Done()
			return
		}
		backupCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"backup answer"}}]}`)
	}))
	t.Cleanup(server.Close)

	service, sticky, now := setupStickyProxyWithRetries(t, relay.NewWithClient(server.Client()), 2)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.nonStreamTimeout = 80 * time.Millisecond
	channels, err := service.db.Channel.ListOverviews(now)
	if err != nil {
		t.Fatal(err)
	}
	var primaryID, backupID, primaryMemberID int64
	for _, overview := range channels {
		switch overview.Channel.Name {
		case "a":
			primaryID = overview.Channel.ID
			pointChannelAt(t, service.db, primaryID, server.URL+"/primary")
		case "b":
			backupID = overview.Channel.ID
			pointChannelAt(t, service.db, backupID, server.URL+"/backup")
		}
	}
	route, err := service.db.Route.GetByModel("model")
	if err != nil || route == nil {
		t.Fatalf("route=%+v err=%v", route, err)
	}
	members, err := service.db.RouteMember.ListByRoute(route.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		if member.ChannelID == primaryID {
			primaryMemberID = member.ID
		}
	}
	if primaryID == 0 || backupID == 0 || primaryMemberID == 0 {
		t.Fatalf("channels or primary member missing: primary=%d backup=%d member=%d", primaryID, backupID, primaryMemberID)
	}

	const sessionKey = "timeout-tool-session"
	sticky.Bind(sessionKey, primaryID, now)
	req := Request{
		RequestID: "tool-attempt-timeout", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions", SessionKey: sessionKey,
		Body: []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	}
	first, meta := service.ForwardWithMeta(context.Background(), req)
	if first == nil || !errors.Is(first.Err, context.DeadlineExceeded) || meta == nil || meta.ChannelID != primaryID {
		t.Fatalf("first result=%+v meta=%+v, want primary timeout", first, meta)
	}
	if first.Body != nil {
		_ = first.Body.Close()
	}
	if primaryCalls.Load() != 1 || backupCalls.Load() != 0 {
		t.Fatalf("timeout request calls: primary=%d backup=%d, want primary only", primaryCalls.Load(), backupCalls.Load())
	}
	if _, ok := sticky.Lookup(sessionKey, now); ok {
		t.Fatal("failed channel remains bound to the session")
	}
	primaryMember, err := service.db.RouteMember.GetByID(primaryMemberID)
	if err != nil {
		t.Fatal(err)
	}
	if primaryMember.CooldownUntil == nil || !primaryMember.CooldownUntil.After(now) {
		t.Fatalf("timed-out member is not cooling down: %+v", primaryMember)
	}

	req.RequestID += "-next"
	second, meta := service.ForwardWithMeta(context.Background(), req)
	if second == nil || second.Err != nil || second.StatusCode != http.StatusOK || meta == nil || meta.ChannelID != backupID {
		t.Fatalf("next result=%+v meta=%+v, want backup success", second, meta)
	}
	if second.Body != nil {
		_ = second.Body.Close()
	}
	if primaryCalls.Load() != 1 || backupCalls.Load() != 1 {
		t.Fatalf("next request calls: primary=%d backup=%d, want backup only", primaryCalls.Load(), backupCalls.Load())
	}
}
