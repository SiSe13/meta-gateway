package proxy

import (
	"context"
	"encoding/json"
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

// 复现真实 HTTP/2 响应头超时：粘性渠道只等待一次，备用渠道成功后重新绑定会话。
func TestResponsesHeaderTimeoutMovesStickySession(t *testing.T) {
	for _, tools := range []string{"", `,"tools":[{"type":"function","name":"lookup"}]`,
		`,"tools":[{"type":"web_search"},{"type":"namespace","name":"local","tools":[{"type":"function","name":"lookup"},{"type":"custom","name":"patch"}]},{"type":"tool_search","execution":"client"}]`} {
		t.Run("tools="+tools, func(t *testing.T) {
			var primaryCalls, backupCalls, protocol atomic.Int32
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if strings.HasPrefix(r.URL.Path, "/primary/") {
					primaryCalls.Add(1)
					protocol.Store(int32(r.ProtoMajor))
					<-r.Context().Done()
					return
				}
				backupCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"backup answer\"}\n\n"+
					"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"backup answer\"}]}]}}\n\n")
			}))
			upstream.EnableHTTP2 = true
			upstream.StartTLS()
			defer upstream.Close()
			transport := upstream.Client().Transport.(*http.Transport).Clone()
			transport.ResponseHeaderTimeout = 150 * time.Millisecond
			defer transport.CloseIdleConnections()
			service, sticky, now := setupStickyProxyWithRetries(t, relay.NewWithClient(&http.Client{Transport: transport}), 2)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))
			service.SetChannelRetryTimes(3)
			channels, err := service.db.Channel.ListOverviews(now)
			if err != nil || len(channels) != 2 {
				t.Fatalf("channels=%+v err=%v", channels, err)
			}
			var primaryID, backupID int64
			for _, overview := range channels {
				if overview.Channel.Name == "a" {
					primaryID = overview.Channel.ID
					pointChannelAt(t, service.db, primaryID, upstream.URL+"/primary")
				} else {
					backupID = overview.Channel.ID
					pointChannelAt(t, service.db, backupID, upstream.URL+"/backup")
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
					addSecondKey(t, service, service.db, member.ID, "second-timeout-key")
				}
			}
			sticky.Bind("timeout-session", primaryID, now)
			req := Request{
				RequestID: "responses-header-timeout", Model: "model", Method: http.MethodPost,
				OpenAIPath: "responses", DownstreamProtocol: "responses", Stream: true,
				SessionKey: "timeout-session", Body: []byte(`{"model":"model","stream":true,"input":"hi"` + tools + `}`),
			}
			result, meta := service.ForwardWithMeta(t.Context(), req)
			if result == nil || result.Err != nil || result.StatusCode != http.StatusOK {
				t.Fatalf("result=%+v, want backup success", result)
			}
			body := bodyBytes(t, result)
			if !strings.Contains(string(body), "backup answer") || meta == nil || meta.ChannelID != backupID {
				t.Fatalf("meta=%+v body=%s", meta, body)
			}
			if primaryCalls.Load() != 1 || backupCalls.Load() != 1 || protocol.Load() != 2 {
				t.Fatalf("primary=%d backup=%d protocol=%d, want one HTTP/2 timeout and one backup", primaryCalls.Load(), backupCalls.Load(), protocol.Load())
			}
			if bound, ok := sticky.Lookup(req.SessionKey, now); !ok || bound != backupID {
				t.Fatalf("sticky channel=%d ok=%v, want backup %d", bound, ok, backupID)
			}
			snapshot, err := service.db.DecisionSnapshotForAttempt(req.RequestID, 1)
			if err != nil || snapshot == nil {
				t.Fatalf("snapshot=%+v err=%v", snapshot, err)
			}
			var audit decisionSnapshotPayload
			if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
				t.Fatal(err)
			}
			if len(audit.ReplayDecisions) != 1 {
				t.Fatalf("replay decisions=%+v", audit.ReplayDecisions)
			}
			decision := audit.ReplayDecisions[0]
			if decision.Stage != "request_written_without_response" || decision.ErrorClass != "transport" ||
				!decision.AllowCrossChannelFailover || decision.AllowSameKeyRetry || decision.AllowKeyRotation {
				t.Fatalf("timeout audit=%+v", decision)
			}
			req.RequestID += "-next"
			result, _ = service.ForwardWithMeta(t.Context(), req)
			if result == nil || result.Err != nil || result.StatusCode != http.StatusOK {
				t.Fatalf("next response=%+v", result)
			}
			_ = result.Body.Close()
			if primaryCalls.Load() != 1 || backupCalls.Load() != 2 {
				t.Fatalf("next request did not stay on backup: primary=%d backup=%d", primaryCalls.Load(), backupCalls.Load())
			}
		})
	}
}

// 超时例外不得绕过故障转移开关、指定渠道、调用方取消或上游状态与工具保护。
func TestResponsesTimeoutRetainsReplayBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		requestMap string
		disabled   bool
		pinned     bool
		canceled   bool
	}{
		{name: "failover disabled", body: `{"input":"hi"}`, disabled: true},
		{name: "pinned upstream", body: `{"input":"hi"}`, pinned: true},
		{name: "caller canceled", body: `{"input":"hi"}`, canceled: true},
		{name: "conversation", body: `{"input":"hi","conversation":"conv_1"}`},
		{name: "background", body: `{"input":"hi","background":true}`},
		{name: "stored file", body: `{"input":[{"type":"message","content":[{"type":"input_file","file_id":"file_1"}]}]}`},
		{name: "server tool", body: `{"input":"hi","tools":[{"type":"mcp"}]}`},
		{name: "server tool history", body: `{"input":[{"type":"mcp_call","id":"mcp_1"}]}`},
		{name: "server tool choice", body: `{"input":"hi","tool_choice":{"type":"mcp"}}`},
		{name: "namespace contains server tool", body: `{"input":"hi","tools":[{"type":"namespace","tools":[{"type":"mcp"}]}]}`},
		{name: "loaded server tool", body: `{"input":[{"type":"tool_search_output","tools":[{"type":"mcp"}]}]}`},
		{name: "additional server tool", body: `{"input":[{"type":"additional_tools","tools":[{"type":"code_interpreter"}]}]}`},
		{name: "unknown input", body: `{"input":[{"type":"future_tool"}]}`},
		{name: "unknown content", body: `{"input":[{"type":"message","content":[{"type":"server_tool_use"}]}]}`},
		{name: "mapping injects server tool", body: `{"input":"hi","injected":[{"type":"mcp"}]}`, requestMap: `[{"from":"injected","to":"tools"}]`},
		{name: "mapping removes original server tool", body: `{"input":"hi","tools":[{"type":"mcp"}],"local_tools":[{"type":"function","name":"lookup"}]}`, requestMap: `[{"from":"local_tools","to":"tools"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				{RequestStarted: true, Err: context.DeadlineExceeded, WrittenWithoutReply: true},
				response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`),
			}}
			service, _, highMemberID, _ := setupProxy(t, upstream)
			service.SetAdapterRegistry(adapters.NewRegistry(nil))
			service.SetCrossChannelFailoverEnabled(!tc.disabled)
			if tc.requestMap != "" {
				channel, err := service.db.Channel.GetByID(channelOfMember(t, service.db, highMemberID))
				if err != nil {
					t.Fatal(err)
				}
				channel.UpstreamRequestMap = tc.requestMap
				if err := service.db.Channel.Update(channel); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				upstream.cancel = cancel
			}
			req := Request{RequestID: tc.name, Method: http.MethodPost, Model: "model",
				OpenAIPath: "responses", DownstreamProtocol: "responses", Body: []byte(tc.body)}
			if tc.pinned {
				req.PreferMemberID = highMemberID
			}
			result, _ := service.ForwardWithMeta(ctx, req)
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if result == nil || !errors.Is(result.Err, context.DeadlineExceeded) || len(upstream.calls) != 1 {
				t.Fatalf("result=%+v calls=%v, want one send", result, upstream.calls)
			}
			if tc.pinned {
				snapshot, err := service.db.DecisionSnapshotForAttempt(req.RequestID, 1)
				if err != nil || snapshot == nil {
					t.Fatalf("pinned decision snapshot=%+v err=%v", snapshot, err)
				}
				var audit decisionSnapshotPayload
				if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
					t.Fatal(err)
				}
				if len(audit.ReplayDecisions) != 1 || audit.ReplayDecisions[0].AllowCrossChannelFailover {
					t.Fatalf("pinned replay audit=%+v, want cross-channel failover denied", audit.ReplayDecisions)
				}
			}
		})
	}
}

func TestAcceptedStreamFailureCoolsMemberWithoutReplaying(t *testing.T) {
	deadStream := response(http.StatusOK, "")
	backupStream := response(http.StatusOK, "data: {\"chunk\":1}\n\n")
	upstream := &queuedRelay{results: []*relay.Result{deadStream, backupStream}}
	service, sticky, now := setupStickyProxyWithRetries(t, upstream, 1)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))

	route, err := service.db.Route.GetByModel("model")
	if err != nil || route == nil {
		t.Fatalf("route=%+v err=%v", route, err)
	}
	members, err := service.db.RouteMember.ListByRoute(route.ID)
	if err != nil {
		t.Fatal(err)
	}
	var primaryID, backupID, primaryMemberID int64
	for _, member := range members {
		channel, err := service.db.Channel.GetByID(member.ChannelID)
		if err != nil {
			t.Fatal(err)
		}
		if channel.Name == "a" {
			primaryID, primaryMemberID = channel.ID, member.ID
		} else {
			backupID = channel.ID
		}
	}
	sticky.Bind("stream-session", primaryID, now)

	req := Request{
		RequestID: "accepted-stream-failure", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions", DownstreamProtocol: "openai", Stream: true,
		SessionKey: "stream-session", Body: []byte(`{"model":"model","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}
	result, meta := service.ForwardWithMeta(t.Context(), req)
	if result == nil || result.Err == nil || meta == nil || meta.ChannelID != primaryID || len(upstream.calls) != 1 {
		t.Fatalf("result=%+v meta=%+v calls=%v; accepted stream failure must not replay", result, meta, upstream.calls)
	}
	if _, ok := sticky.Lookup(req.SessionKey, now); ok {
		t.Fatal("failed sticky channel should be unbound")
	}
	primary, err := service.db.RouteMember.GetByID(primaryMemberID)
	if err != nil {
		t.Fatal(err)
	}
	if primary.CooldownUntil == nil {
		t.Fatalf("failed member should be cooled down: %+v", primary)
	}

	req.RequestID += "-next"
	result, meta = service.ForwardWithMeta(t.Context(), req)
	if result == nil || result.Err != nil || meta == nil || meta.ChannelID != backupID ||
		len(upstream.calls) != 2 || !strings.Contains(upstream.calls[1], "b.example") {
		t.Fatalf("next request did not leave the failed channel: result=%+v meta=%+v calls=%v", result, meta, upstream.calls)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
}

// 流式 2xx 后断流不应重放，但必须同时计入渠道连续失败，供自动禁用和告警使用。
func TestAcceptedStreamFailureCountsTowardChannelFailure(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusOK, `data: {"choices":[{"delta":{"content":"x"}}]}`),
	}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetAutoDisableThreshold(1)
	service.SetChannelRetryTimes(0)
	member, err := db.RouteMember.GetByID(highMemberID)
	if err != nil {
		t.Fatal(err)
	}
	channelID := member.ChannelID
	if _, err := db.Exec(`UPDATE channels SET consecutive_failures=0 WHERE id=?`, channelID); err != nil {
		t.Fatal(err)
	}
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "accepted-stream-counts", Model: "model", Method: http.MethodPost,
		OpenAIPath: "responses", DownstreamProtocol: "responses", Stream: true,
		Body: []byte(`{"model":"model","stream":true,"input":"hi"}`),
	})
	if result == nil || result.StatusCode != http.StatusOK || result.Err == nil || len(upstream.calls) != 1 {
		if result != nil && result.Body != nil {
			_ = result.Body.Close()
		}
		t.Fatalf("result=%+v calls=%v, want one accepted-but-empty Responses stream", result, upstream.calls)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
	service.RecordStreamFailure(highMemberID)
	channel, err := db.Channel.GetByID(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if channel.ConsecutiveFailures != 1 {
		t.Fatalf("channel consecutive_failures=%d, want 1", channel.ConsecutiveFailures)
	}
}
