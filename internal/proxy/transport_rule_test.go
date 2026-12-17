package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
)

func TestTransportRuleClassification(t *testing.T) {
	for _, tc := range []struct {
		result relay.Result
		want   string
	}{
		{relay.Result{Err: context.DeadlineExceeded, WrittenWithoutReply: true}, store.ErrorTypeHeaderTimeout},
		{relay.Result{Err: &net.OpError{Op: "dial", Err: context.DeadlineExceeded}}, store.ErrorTypeConnect},
		{relay.Result{Err: io.ErrUnexpectedEOF, StatusCode: 200}, store.ErrorTypeDisconnect},
		{relay.Result{Err: errFirstByteTimeout, StatusCode: 200}, store.ErrorTypeFirstByteTimeout},
		{relay.Result{Err: context.Canceled, WrittenWithoutReply: true}, ""},
		{relay.Result{Err: io.EOF, StatusCode: 502}, ""},
		{relay.Result{Err: errors.New("unclassified")}, ""},
	} {
		if got := attemptErrorDetail(&tc.result); got != tc.want {
			t.Errorf("detail for %v = %q, want %q", tc.result.Err, got, tc.want)
		}
	}
}

func TestTransportRuleResponsesFailover(t *testing.T) {
	const tools = `{"input":"run","tools":[{"type":"mcp"}]}`
	for _, tc := range []struct {
		name, body, action  string
		move, pin, disabled bool
	}{
		{name: "explicit", body: tools, action: store.ErrorRuleFailover, move: true},
		{name: "disabled", body: tools, action: store.ErrorRuleFailover, disabled: true},
		{name: "pinned", body: tools, action: store.ErrorRuleFailover, pin: true},
		{name: "stop", body: `{"input":"hi"}`, action: store.ErrorRulePassthrough},
		{name: "background", body: `{"input":"hi","background":true}`, action: store.ErrorRuleFailover},
		{name: "persistent", body: `{"input":"hi","reasoning":{"experimental":{"persistent":{"deadline":1900000000}}},"tools":[{"type":"clock"}]}`, action: store.ErrorRuleFailover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				{Err: context.DeadlineExceeded, WrittenWithoutReply: true},
				response(200, `{"object":"response","status":"completed","output":[]}`),
			}}
			service, db, member, _ := setupProxy(t, upstream)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))
			service.SetChannelRetryTimes(2)
			service.SetCrossChannelFailoverEnabled(!tc.disabled)
			addSecondKey(t, service, db, member, "second")
			if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
				Name: tc.name, ErrorType: store.ErrorTypeHeaderTimeout, ModelGlob: "mod*", ChannelID: channelOfMember(t, db, member), Action: tc.action, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}
			req := Request{RequestID: tc.name, Model: "model", Method: http.MethodPost, OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(tc.body)}
			if tc.pin {
				req.PreferMemberID = member
			}
			result, _ := service.ForwardWithMeta(t.Context(), req)
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if !tc.move {
				if result == nil || !errors.Is(result.Err, context.DeadlineExceeded) || len(upstream.calls) != 1 {
					t.Fatalf("result=%+v sends=%v", result, upstream.calls)
				}
				return
			}
			if result == nil || result.StatusCode != 200 || len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
				t.Fatalf("result=%+v sends=%v", result, upstream.calls)
			}
			snapshot, err := db.DecisionSnapshotForAttempt(req.RequestID, 1)
			if err != nil || snapshot == nil {
				t.Fatalf("snapshot=%+v err=%v", snapshot, err)
			}
			var audit decisionSnapshotPayload
			if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
				t.Fatal(err)
			}
			if len(audit.ReplayDecisions) != 1 || audit.ReplayDecisions[0].ReasonCode != "transport_rule_failover" {
				t.Fatalf("audit=%+v", audit.ReplayDecisions)
			}
		})
	}
}

type deadlineRelay struct {
	queuedRelay
	remaining time.Duration
}

func (r *deadlineRelay) ForwardWithHeaders(ctx context.Context, method, url string, headers http.Header, body []byte) *relay.Result {
	deadline, _ := ctx.Deadline()
	r.remaining = time.Until(deadline)
	return r.queuedRelay.ForwardWithHeaders(ctx, method, url, headers, body)
}

func TestLongReasoningRelay(t *testing.T) {
	for _, tc := range []struct {
		path, body string
		long       bool
	}{
		{"responses", `{"input":"xhigh","reasoning":{"effort":"high"}}`, false},
		{"responses", `{"input":"hi","reasoning":{"effort":"xhigh"}}`, true},
		{"responses", `{"input":"hi","reasoning":{"experimental":{"persistent":{"deadline":1900000000}}},"tools":[{"type":"clock"}]}`, true},
		{"responses", `{"input":"hi","reasoning":{"experimental":{"persistent":true}}}`, true},
		{"responses", `{"input":"hi","background":true}`, true},
		{"chat/completions", `{"messages":[],"reasoning_effort":"max"}`, true},
	} {
		t.Run(tc.body, func(t *testing.T) {
			regular, slow := &deadlineRelay{}, &deadlineRelay{}
			svc, db, member, _ := setupProxy(t, regular)
			channel, err := db.Channel.GetByID(channelOfMember(t, db, member))
			if err != nil {
				t.Fatal(err)
			}
			channel.NonStreamTimeoutSeconds = 45
			if err := db.Channel.Update(channel); err != nil {
				t.Fatal(err)
			}
			svc.SetAdapterRegistry(adapters.NewRegistry(nil))
			svc.SetReasoningRelay(slow, 300*time.Second)
			svc.SetReasoningTimeout(900 * time.Second)
			for _, r := range []*deadlineRelay{regular, slow} {
				r.results = []*relay.Result{response(200, `{"object":"response","status":"completed","output":[],"choices":[{"message":{"content":"ok"}}]}`)}
			}
			req := Request{RequestID: "long", Model: "model", Method: http.MethodPost, OpenAIPath: tc.path, Body: []byte(tc.body)}
			if tc.path == "responses" {
				req.DownstreamProtocol = "responses"
			}
			result, _ := svc.ForwardWithMeta(t.Context(), req)
			if result == nil || result.Err != nil || len(regular.calls)+len(slow.calls) != 1 || (len(slow.calls) == 1) != tc.long {
				t.Fatalf("result=%+v regular=%v slow=%v", result, regular.calls, slow.calls)
			}
			_ = result.Body.Close()
			used, want := regular, 45*time.Second
			if tc.long {
				used, want = slow, 900*time.Second
			}
			if used.remaining < want-time.Second || used.remaining > want {
				t.Fatalf("request deadline in %s, want %s", used.remaining, want)
			}
			if requestReplayRisk(tc.path, req.Body) == accountRequest && requestReplayRisk(tc.path, used.bodies[0]) != accountRequest {
				t.Fatal("lost execution mode on the wire")
			}
		})
	}
}

type stalledUpload struct{ calls int }

func (s *stalledUpload) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	defer req.Body.Close()
	trace := httptrace.ContextClientTrace(req.Context())
	if trace.WroteHeaders != nil {
		trace.WroteHeaders()
	}
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: context.DeadlineExceeded})
	return nil, context.DeadlineExceeded
}

func TestTransportRuleHeaderTimeoutExcludesUpload(t *testing.T) {
	transport := &stalledUpload{}
	svc, db, _, _ := setupProxy(t, relay.NewWithClient(&http.Client{Transport: transport}))
	svc.SetAdapterRegistry(adapters.NewRegistry(nil))
	if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
		Name: "timeout", ErrorType: store.ErrorTypeHeaderTimeout, Action: store.ErrorRuleFailover, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	result, _ := svc.ForwardWithMeta(t.Context(), Request{
		RequestID: "upload-timeout", Model: "model", Method: http.MethodPost, OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"run","tools":[{"type":"mcp"}]}`),
	})
	if !result.WrittenWithoutReply || transport.calls != 1 || transportErrorType(result) == store.ErrorTypeHeaderTimeout {
		t.Fatalf("detail=%q written=%t calls=%d", transportErrorType(result), result.WrittenWithoutReply, transport.calls)
	}
}

func TestTransportRuleLongReasoningDeadline(t *testing.T) {
	var primary, backup atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.HasPrefix(r.URL.Path, "/primary/") {
			primary.Add(1)
			<-r.Context().Done()
			return
		}
		backup.Add(1)
		_, _ = io.WriteString(w, `{"object":"response","status":"completed","output":[]}`)
	}))
	defer server.Close()
	// 模拟长推理的默认配置：总时限和响应头时限相等，前者先开始计时。
	const wait = 150 * time.Millisecond
	transport := &http.Transport{ResponseHeaderTimeout: wait}
	defer transport.CloseIdleConnections()
	upstream := relay.NewWithClient(&http.Client{Transport: transport})
	svc, db, high, low := setupProxy(t, upstream)
	svc.SetAdapterRegistry(adapters.NewRegistry(nil))
	svc.nonStreamTimeout = wait
	svc.SetReasoningRelay(upstream, wait)
	pointChannelAt(t, db, channelOfMember(t, db, high), server.URL+"/primary")
	pointChannelAt(t, db, channelOfMember(t, db, low), server.URL+"/backup")
	if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
		Name: "timeout", ErrorType: store.ErrorTypeHeaderTimeout, Action: store.ErrorRuleFailover, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	result, _ := svc.ForwardWithMeta(t.Context(), Request{
		RequestID: "long-timeout", Model: "model", Method: http.MethodPost, OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"run","reasoning":{"effort":"xhigh"},"tools":[{"type":"mcp"}]}`),
	})
	if result.Body != nil {
		defer result.Body.Close()
	}
	if result.Err != nil || result.StatusCode != 200 || primary.Load() != 1 || backup.Load() != 1 {
		t.Fatalf("detail=%q err=%v primary=%d backup=%d", attemptErrorDetail(result), result.Err, primary.Load(), backup.Load())
	}
}

func TestTransportRuleStopReleasesStickyChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{response(200, ""), response(200, "data: {}\n\n")}}
	svc, sticky, now := setupStickyProxyWithRetries(t, upstream, 2)
	svc.SetAdapterRegistry(adapters.NewRegistry(nil))
	channels, err := svc.db.Channel.ListOverviews(now)
	if err != nil || len(channels) != 2 {
		t.Fatalf("channels=%v err=%v", channels, err)
	}
	sticky.Bind("session", channels[0].Channel.ID, now)
	if _, err := svc.db.ErrorRule.Create(&store.ErrorPassRule{
		Name: "stop", ErrorType: store.ErrorTypeDisconnect, Action: store.ErrorRulePassthrough, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	req := Request{RequestID: "stop", Model: "model", SessionKey: "session", Method: http.MethodPost,
		OpenAIPath: "chat/completions", Stream: true, Body: []byte(`{"model":"model","messages":[],"stream":true}`)}
	result, meta := svc.ForwardWithMeta(t.Context(), req)
	if !errors.Is(result.Err, io.EOF) || len(upstream.calls) != 1 || meta.ChannelID != channels[0].Channel.ID {
		t.Fatalf("result=%+v calls=%v", result, upstream.calls)
	}
	if _, ok := sticky.Lookup(req.SessionKey, now); ok {
		t.Error("failed channel is still bound")
	}
	logs, err := svc.db.ProxyLog.List(1)
	if err != nil || len(logs) != 1 || logs[0].Status < 400 || logs[0].ErrorDetail != store.ErrorTypeDisconnect {
		t.Errorf("failed stream log=%+v err=%v", logs, err)
	}
	req.RequestID = "next"
	next, nextMeta := svc.ForwardWithMeta(t.Context(), req)
	if next.Body != nil {
		defer next.Body.Close()
	}
	if next.Err != nil || nextMeta.ChannelID == meta.ChannelID {
		t.Fatalf("next err=%v calls=%v", next.Err, upstream.calls)
	}
}

func TestTransportErrorTypesMatchConfiguredRule(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, kind := range []string{
		store.ErrorTypeHeaderTimeout,
		store.ErrorTypeConnect,
		store.ErrorTypeDisconnect,
		store.ErrorTypeFirstByteTimeout,
	} {
		rule := &store.ErrorPassRule{
			Name: kind, ErrorType: kind, ModelGlob: "gpt-*",
			Action: store.ErrorRuleFailover, Enabled: true,
		}
		if _, err := db.ErrorRule.Create(rule); err != nil {
			t.Fatal(err)
		}
		got, err := db.ErrorRule.MatchTransportRule(kind, "GPT-6.3-ASTRA", 1)
		if err != nil || got == nil || got.Action != store.ErrorRuleFailover {
			t.Fatalf("%s match = %+v, err=%v", kind, got, err)
		}
		got, err = db.ErrorRule.MatchTransportRule(kind, "claude-sonnet", 1)
		if err != nil || got != nil {
			t.Fatalf("%s matched unrelated model: %+v, err=%v", kind, got, err)
		}
	}
}
