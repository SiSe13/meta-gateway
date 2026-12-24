package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
)

func TestRequestReplayRiskMatrix(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
		want replayRisk
	}{
		{"plain chat", "chat/completions", `{"messages":[{"role":"user","content":"tool_use is just text"}]}`, ordinaryRequest},
		{"tool definition", "chat/completions", `{"tools":[{"type":"function","function":{"name":"lookup"}}]}`, toolRequest},
		{"tool call history", "chat/completions", `{"messages":[{"role":"assistant","tool_calls":[{"id":"call_1"}]}]}`, toolRequest},
		{"anthropic tool result", "messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1"}]}]}`, toolRequest},
		{"responses tool call", "responses", `{"input":[{"type":"function_call","call_id":"call_1"}]}`, toolRequest},
		{"stored response", "responses", `{"previous_response_id":"resp_1","input":"next"}`, accountRequest},
		{"stored conversation", "responses", `{"conversation":"conv_1","input":"next"}`, accountRequest},
		{"responses compaction", "responses/compact", `{"model":"m","input":[]}`, accountRequest},
		{"background response", "responses", `{"background":true,"input":"next"}`, accountRequest},
		{"persistent response marker", "responses", `{"reasoning":{"experimental":{"persistent":true}}}`, accountRequest},
		{"stored item reference", "responses", `{"input":[{"type":"item_reference","id":"msg_1"}]}`, accountRequest},
		{"stored file", "responses", `{"input":[{"type":"input_file","file_id":"file_1"}]}`, accountRequest},
		{"malformed stateful protocol body", "responses", `not-json`, accountRequest},
		{"unrelated custom path", "systemone", `not-json`, ordinaryRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestReplayRisk(tc.path, []byte(tc.body)); got != tc.want {
				t.Fatalf("requestReplayRisk(%q, %s) = %v, want %v", tc.path, tc.body, got, tc.want)
			}
		})
	}
}

func TestReplayRiskStopReasonMatrix(t *testing.T) {
	cases := []struct {
		name          string
		risk          replayRisk
		result        *relay.Result
		inputMismatch bool
		want          string
	}{
		{"missing result", toolRequest, nil, false, "missing_result"},
		{"account bound regardless of refusal", accountRequest, response(http.StatusTooManyRequests, ""), false, "account_bound"},
		{"tool transport ambiguity", toolRequest, &relay.Result{Err: io.ErrUnexpectedEOF, WrittenWithoutReply: true}, false, "tool_execution_uncertain"},
		{"tool dial failure before write is safe", toolRequest, &relay.Result{Err: errors.New("dial tcp: connection refused")}, false, ""},
		{"tool local adapter failure is not a transport failover", toolRequest, &relay.Result{Err: adapters.ErrInvalidURL}, false, "tool_execution_uncertain"},
		{"tool canceled before write can fail over", toolRequest, &relay.Result{Err: context.Canceled}, false, ""},
		{"tool canceled after write remains uncertain", toolRequest, &relay.Result{Err: context.Canceled, WrittenWithoutReply: true}, false, "tool_execution_uncertain"},
		{"account-bound cancellation cannot migrate", accountRequest, &relay.Result{Err: context.Canceled}, false, "account_bound"},
		{"tool 500 ambiguity", toolRequest, response(http.StatusInternalServerError, ""), false, "tool_execution_uncertain"},
		{"tool timeout ambiguity", toolRequest, response(http.StatusGatewayTimeout, ""), false, "tool_execution_uncertain"},
		{"accepted stream timed out before first byte", ordinaryRequest, &relay.Result{StatusCode: http.StatusOK, Err: errFirstByteTimeout}, false, "upstream_accepted_stream_failed"},
		{"accepted stream ended empty", ordinaryRequest, &relay.Result{StatusCode: http.StatusOK, Err: ErrEmptyCompletion}, false, "upstream_accepted_stream_failed"},
		{"tool payment required refusal", toolRequest, response(http.StatusPaymentRequired, `{"error":{"message":"insufficient balance"}}`), false, ""},
		{"tool 429 refusal", toolRequest, response(http.StatusTooManyRequests, ""), false, ""},
		{"tool auth refusal", toolRequest, response(http.StatusUnauthorized, ""), false, ""},
		{"tool 400 explicit validation refusal", toolRequest, response(http.StatusBadRequest, `{"error":{"code":"invalid_request","message":"missing required parameter"}}`), false, ""},
		{"tool 400 unsupported prompt cache key", toolRequest, response(http.StatusBadRequest, `{"error":{"code":"invalid_request_error","message":"Responses field 'prompt_cache_key' requires unsupported platform state"}}`), false, ""},
		{"tool 422 validation refusal", toolRequest, response(http.StatusUnprocessableEntity, `{"error":{"code":"invalid_parameter","message":"invalid tools shape"}}`), false, ""},
		{"tool 415 media refusal", toolRequest, response(http.StatusUnsupportedMediaType, `{"error":{"message":"unsupported content type"}}`), false, ""},
		{"tool 503 no available accounts refusal", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"No available accounts"}}`), false, ""},
		{"tool 503 service closed refusal", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"service_closed"}}`), false, ""},
		{"tool 503 wrapped upstream summary stays ambiguous", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"upstream returned HTTP 503"}}`), false, "tool_execution_uncertain"},
		{"tool 503 replayed request body text is not a refusal", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"upstream failed"},"request":{"messages":[{"content":"invalid request quota exhausted"}]}}`), false, "tool_execution_uncertain"},
		{"tool cloudflare 524 timeout stays ambiguous", toolRequest, response(524, `{"error":{"message":"upstream returned HTTP 524"}}`), false, "tool_execution_uncertain"},
		{"tool 400 plain bad request stays ambiguous", toolRequest, response(http.StatusBadRequest, `{"error":{"message":"bad request"}}`), false, "tool_execution_uncertain"},
		{"tool structured overload refusal", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"type":"overloaded_error"}}`), false, ""},
		{"tool generic 503 is ambiguous", toolRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"Service temporarily unavailable, please retry later"}}`), false, "tool_execution_uncertain"},
		{"account-bound service unavailable", accountRequest, response(http.StatusServiceUnavailable, `{"error":{"message":"temporarily unavailable"}}`), false, "account_bound"},
		{"tool recognized format refusal", toolRequest, response(http.StatusBadRequest, ""), true, ""},
		{"tool generic 400 ambiguity", toolRequest, response(http.StatusBadRequest, ""), false, "tool_execution_uncertain"},
		{"ordinary requests retain existing retry policy", ordinaryRequest, &relay.Result{Err: io.ErrUnexpectedEOF}, false, ""},
		{"successful response needs no refusal", toolRequest, response(http.StatusOK, "{}"), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.risk.stopReason(tc.result, tc.inputMismatch)
			if got != tc.want {
				t.Fatalf("stopReason() = %q, want %q", got, tc.want)
			}
		})
	}

	body := `{"error":{"type":"overloaded_error"}}`
	result := response(http.StatusServiceUnavailable, body)
	if got := toolRequest.stopReason(result, false); got != "" {
		t.Fatalf("structured overload refusal returned %q", got)
	}
	if got, err := io.ReadAll(result.Body); err != nil || string(got) != body {
		t.Fatalf("body after policy check = %q, err=%v", got, err)
	}
}

// TestToolRequestPreWriteTransportFailureFailsOver 验证 relay 确认未写出请求时可安全切换渠道。
func TestToolRequestPreWriteTransportFailureFailsOver(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		{RequestStarted: true, Err: errors.New("dial tcp 10.0.0.1:443: connect: connection refused")},
		response(http.StatusOK, `{"choices":[{"message":{"content":"backup answer"}}]}`),
	}}
	service, _, _, lowMemberID := setupProxy(t, upstream)
	service.SetChannelRetryTimes(0)

	result, meta := service.ForwardWithMeta(context.Background(), Request{
		RequestID: "tool-prewrite-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.Err != nil || result.StatusCode != http.StatusOK || meta == nil {
		t.Fatalf("result=%+v meta=%+v, want backup success", result, meta)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
	if len(upstream.calls) != 2 || !strings.Contains(upstream.calls[1], "low.example") ||
		meta.ChannelID != channelOfMember(t, service.db, lowMemberID) {
		t.Fatalf("calls=%v meta=%+v, want failover to the backup channel", upstream.calls, meta)
	}
}

// 普通 503 不得盲目重放工具请求，结构化拒绝或精确规则才可放行。
func TestToolRequestServiceUnavailableRequiresExplicitRefusalOrRule(t *testing.T) {
	for _, tc := range []struct {
		name         string
		body         string
		errorBody    string
		rule         bool
		wantFailover bool
	}{
		{
			name:      "generic 503 without rule",
			body:      `{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`,
			errorBody: `{"error":{"message":"Service temporarily unavailable, please retry later"}}`,
		},
		{
			name:         "generic 503 with explicit rule",
			body:         `{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`,
			errorBody:    `{"error":{"message":"Service temporarily unavailable, please retry later"}}`,
			rule:         true,
			wantFailover: true,
		},
		{
			name:         "structured overload refusal",
			body:         `{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`,
			errorBody:    `{"error":{"type":"overloaded_error"}}`,
			wantFailover: true,
		},
		{
			name:         "no available accounts refusal",
			body:         `{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`,
			errorBody:    `{"error":{"message":"No available accounts"}}`,
			wantFailover: true,
		},
		{
			name:         "stateless response no available accounts refusal",
			body:         `{"model":"model","input":"run"}`,
			errorBody:    `{"error":{"message":"No available accounts"}}`,
			wantFailover: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, protocol := "chat/completions", "chat"
			if strings.HasPrefix(tc.body, `{"model":"model","input"`) {
				path, protocol = "responses", "responses"
			}
			upstream := &queuedRelay{results: []*relay.Result{
				response(http.StatusServiceUnavailable, tc.errorBody),
				response(http.StatusOK, `{"choices":[{"message":{"content":"ok"}}]}`),
			}}
			service, db, _, _ := setupProxy(t, upstream)
			service.SetChannelRetryTimes(0)
			if tc.rule {
				if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
					Name: "service unavailable", StatusCode: http.StatusServiceUnavailable,
					Keyword: "temporarily unavailable", Action: store.ErrorRuleFailover, Enabled: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			result, _ := service.ForwardWithMeta(t.Context(), Request{
				RequestID: "tool-503-" + strings.ReplaceAll(tc.name, " ", "-"),
				Method:    http.MethodPost, Model: "model", OpenAIPath: path,
				DownstreamProtocol: protocol, Body: []byte(tc.body),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if tc.wantFailover {
				if result == nil || result.StatusCode != http.StatusOK || len(upstream.calls) != 2 {
					t.Fatalf("result=%+v calls=%v, want backup channel success", result, upstream.calls)
				}
				return
			}
			if result == nil || result.StatusCode != http.StatusServiceUnavailable || len(upstream.calls) != 1 {
				t.Fatalf("result=%+v calls=%v, want one ambiguous 503 without replay", result, upstream.calls)
			}
		})
	}
}

func TestToolRequestDoesNotReplayAmbiguousFailureWithIdempotencyKey(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusInternalServerError, `{"error":{"message":"uncertain"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"unexpected"}}]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	service.SetChannelRetryTimes(3)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "tool-ambiguous-no-replay", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run this"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
		Headers:    map[string]string{"Idempotency-Key": "caller-key"},
	})
	if result == nil || result.StatusCode != http.StatusInternalServerError {
		t.Fatalf("result = %+v, want original 500", result)
	}
	if len(upstream.calls) != 1 || len(upstream.auths) != 1 {
		t.Fatalf("tool request sends=%d auths=%v, want one send", len(upstream.calls), upstream.auths)
	}
	if got := string(bodyBytes(t, result)); !strings.Contains(got, "uncertain") {
		t.Fatalf("client response lost the original refusal: %s", got)
	}
	snapshot, err := db.DecisionSnapshotForAttempt("tool-ambiguous-no-replay", 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 1 {
		t.Fatalf("replay decisions = %+v, want one", audit.ReplayDecisions)
	}
	decision := audit.ReplayDecisions[0]
	if decision.Stage != "upstream_response_received_downstream_not_started" ||
		decision.ErrorClass != "replay_stopped_tool_execution_uncertain" ||
		decision.ReasonCode != "tool_execution_uncertain" ||
		decision.AllowSameKeyRetry || decision.AllowKeyRotation || decision.AllowCrossChannelFailover {
		t.Fatalf("unexpected replay audit: %+v", decision)
	}
}

// TestAmbiguousToolFailureCoolsChannelWithoutReplaying 保障当前请求不重放，但后续请求会避开故障渠道。
func TestAmbiguousToolFailureCoolsChannelWithoutReplaying(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusInternalServerError, `{"error":{"message":"uncertain"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"backup answer"}}]}`),
	}}
	service, db, highMemberID, lowMemberID := setupProxy(t, upstream)

	req := Request{
		RequestID: "tool-ambiguous-cooldown", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	}
	first, _ := service.ForwardWithMeta(context.Background(), req)
	if first == nil || first.StatusCode != http.StatusInternalServerError || len(upstream.calls) != 1 {
		t.Fatalf("first result=%+v calls=%v, want one non-replayed upstream failure", first, upstream.calls)
	}
	if first.Body != nil {
		_ = first.Body.Close()
	}

	high, err := db.RouteMember.GetByID(highMemberID)
	if err != nil {
		t.Fatal(err)
	}
	if high.CooldownUntil == nil || !high.CooldownUntil.After(service.now()) {
		t.Fatalf("ambiguous upstream failure must cool the member: %+v", high)
	}
	low, err := db.RouteMember.GetByID(lowMemberID)
	if err != nil {
		t.Fatal(err)
	}
	if low.CooldownUntil != nil {
		t.Fatalf("unused backup member was cooled: %+v", low)
	}

	req.RequestID += "-next"
	second, meta := service.ForwardWithMeta(context.Background(), req)
	if second == nil || second.Err != nil || second.StatusCode != http.StatusOK {
		t.Fatalf("next request result=%+v, want backup success", second)
	}
	if second.Body != nil {
		_ = second.Body.Close()
	}
	if len(upstream.calls) != 2 || !strings.Contains(upstream.calls[1], "low.example") ||
		meta == nil || meta.ChannelID != low.ChannelID {
		t.Fatalf("next request calls=%v meta=%+v, want the cooled channel's backup", upstream.calls, meta)
	}
}

func TestToolRateLimitRotatesKeyAfterExplicitRefusal(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"ok"}}]}`),
	}}
	service, db, memberID, _ := setupProxy(t, upstream)
	service.SetChannelRetryTimes(3)
	addSecondKey(t, service, db, memberID, "second-tool-key")

	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "tool-explicit-refusal-key-rotation", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want second key's 200", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] != upstream.calls[1] {
		t.Fatalf("key rotation calls = %v, want two requests to the same channel", upstream.calls)
	}
	if len(upstream.auths) != 2 || upstream.auths[0] == upstream.auths[1] {
		t.Fatalf("authorization headers = %v, want distinct keys", upstream.auths)
	}
	snapshot, err := db.DecisionSnapshotForAttempt("tool-explicit-refusal-key-rotation", 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) < 2 || !audit.ReplayDecisions[0].AllowKeyRotation ||
		audit.ReplayDecisions[0].ReasonCode != "explicit_refusal" {
		t.Fatalf("key rotation audit = %+v", audit.ReplayDecisions)
	}
}

// 额度/余额不足是执行前的明确拒绝，工具请求也应换渠道。
func TestToolQuotaExhaustionFailsOverToAnotherChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, `{"error":{"code":"insufficient_user_quota","message":"预扣费额度失败，用户剩余额度不足"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "tool-quota-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want backup channel's 200", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("quota failover calls = %v, want distinct channels", upstream.calls)
	}
}

// 明确的上游账号/服务容量拒绝要允许工具请求跨渠道；普通 503 仍不可重放。
func TestToolServiceRefusalBodyFailsOverToAnotherChannel(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"no available accounts", `{"error":{"message":"No available accounts"}}`, true},
		{"service closed", `{"error":{"message":"service_closed"}}`, true},
		{"upstream returned summary", `{"error":{"message":"upstream returned HTTP 503"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				response(http.StatusServiceUnavailable, tc.body),
				response(http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`),
			}}
			service, db, _, _ := setupProxy(t, upstream)
			requestID := "tool-service-refusal-" + strings.ReplaceAll(tc.name, " ", "-")
			result, _ := service.ForwardWithMeta(t.Context(), Request{
				RequestID: requestID, Model: "model", Method: http.MethodPost,
				OpenAIPath: "chat/completions",
				Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if tc.want {
				if result == nil || result.StatusCode != http.StatusOK || len(upstream.calls) != 2 {
					t.Fatalf("result=%+v calls=%v, want backup success", result, upstream.calls)
				}
				snapshot, err := db.DecisionSnapshotForAttempt(requestID, 1)
				if err != nil || snapshot == nil {
					t.Fatalf("snapshot=%v err=%v", snapshot, err)
				}
				var audit struct {
					ReplayDecisions []ReplayDecision `json:"replay_decisions"`
				}
				if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
					t.Fatal(err)
				}
				if len(audit.ReplayDecisions) != 1 || !audit.ReplayDecisions[0].AllowCrossChannelFailover ||
					audit.ReplayDecisions[0].ReasonCode != "explicit_refusal" {
					t.Fatalf("audit=%+v, want explicit refusal failover", audit.ReplayDecisions)
				}
				return
			}
			if result == nil || result.StatusCode != http.StatusServiceUnavailable || len(upstream.calls) != 1 {
				t.Fatalf("result=%+v calls=%v, want one ambiguous 503", result, upstream.calls)
			}
		})
	}
}

// 402 是执行前的计费拒绝，工具请求也必须切换到下一个渠道。
func TestToolPaymentRequiredFailsOverToAnotherChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusPaymentRequired, `{"error":{"message":"payment required"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	requestID := "tool-payment-required-failover"
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: requestID, Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want backup channel's 200", result)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("payment-required failover calls = %v, want distinct channels", upstream.calls)
	}

	snapshot, err := db.DecisionSnapshotForAttempt(requestID, 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 1 || !audit.ReplayDecisions[0].AllowCrossChannelFailover ||
		audit.ReplayDecisions[0].ReasonCode != "explicit_refusal" {
		t.Fatalf("payment-required cross-channel audit = %+v", audit.ReplayDecisions)
	}
}

func TestToolFailoverWithoutAlternativeRecordsNoAlternativeCandidate(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusPaymentRequired, `{"error":{"message":"payment required"}}`),
	}}
	service, db, highMemberID, lowMemberID := setupProxy(t, upstream)
	// 删除备用成员，保留单条路由，模拟只有一个绑定渠道的真实配置。
	if _, err := db.Exec(`DELETE FROM route_members WHERE id=?`, lowMemberID); err != nil {
		t.Fatal(err)
	}
	_ = highMemberID
	requestID := "tool-no-alternative-candidate"
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: requestID, Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if result == nil || result.StatusCode != http.StatusPaymentRequired || len(upstream.calls) != 1 {
		t.Fatalf("result=%+v calls=%v, want one refusal without a second channel", result, upstream.calls)
	}
	snapshot, err := db.DecisionSnapshotForAttempt(requestID, 1)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot=%v err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 1 || !audit.ReplayDecisions[0].AllowCrossChannelFailover ||
		audit.ReplayDecisions[0].ReasonCode != "no_alternative_candidate" {
		t.Fatalf("audit=%+v, want no_alternative_candidate while policy allows failover", audit.ReplayDecisions)
	}
}

// Codex Responses 携带工具时，402 也必须沿用明确拒绝的跨渠道策略。
func TestResponsesToolPaymentRequiredFailsOverToAnotherChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusPaymentRequired, `{"error":{"message":"insufficient balance"}}`),
		response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "responses-tool-payment-required-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"run","tools":[{"type":"function","name":"run"}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want backup channel's 200", result)
	}
	if result.Body != nil {
		_ = result.Body.Close()
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("Responses payment-required failover calls = %v, want distinct channels", upstream.calls)
	}
}

// 控制台配置的 failover 规则是运营者授权，可以覆盖工具请求的保守拦截。
func TestToolConfiguredFailoverRuleOverridesUncertainty(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadGateway, `{"error":{"message":"upstream connect error"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
		Name: "gateway outage failover", StatusCode: http.StatusBadGateway,
		Keyword: "upstream connect error", Action: store.ErrorRuleFailover, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "tool-rule-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want backup channel's 200", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("rule failover calls = %v, want distinct channels", upstream.calls)
	}
}

func TestToolAuthRefusalFailsOverToAnotherChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"ok"}}]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "tool-explicit-refusal-channel-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want backup channel's 200", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("channel failover calls = %v, want distinct channels", upstream.calls)
	}
	snapshot, err := db.DecisionSnapshotForAttempt("tool-explicit-refusal-channel-failover", 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 1 || !audit.ReplayDecisions[0].AllowCrossChannelFailover ||
		audit.ReplayDecisions[0].ReasonCode != "explicit_refusal" {
		t.Fatalf("cross-channel audit = %+v", audit.ReplayDecisions)
	}
}

func TestMappedToolRequestDoesNotReplayAmbiguousFailure(t *testing.T) {
	results := make([]*relay.Result, 24)
	for i := range results {
		results[i] = response(http.StatusInternalServerError, `{"error":{"message":"uncertain"}}`)
	}
	upstream := &queuedRelay{results: results}
	service, db, memberID, _ := setupProxy(t, upstream)
	addSecondKey(t, service, db, memberID, "second-mapped-tool-key")
	member, err := db.RouteMember.GetByID(memberID)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(member.ChannelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.UpstreamRequestMap = `[{"from":"messages","to":"tools"}]`
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}

	requestBody := []byte(`{"model":"model","messages":[{"role":"user","content":"run this"}]}`)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "mapped-tool-no-replay", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions", Body: requestBody,
	})
	if result == nil || result.StatusCode != http.StatusInternalServerError {
		t.Fatalf("result = %+v, want original 500", result)
	}
	if len(upstream.calls) != 1 || len(upstream.auths) != 1 || len(upstream.bodies) != 1 {
		t.Fatalf("mapped tool sends=%d auths=%d bodies=%d, want one send", len(upstream.calls), len(upstream.auths), len(upstream.bodies))
	}
	if upstream.calls[0] != "https://high.example/v1/chat/completions" ||
		!strings.Contains(string(upstream.bodies[0]), `"tools"`) {
		t.Fatalf("sent URL/body = %q / %s, want mapped tool request to high channel", upstream.calls[0], upstream.bodies[0])
	}
	if got := string(bodyBytes(t, result)); !strings.Contains(got, "uncertain") {
		t.Fatalf("client response lost the original error: %s", got)
	}
}

func TestToolErrorPassthroughStopsBeforeRetry(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		keyword string
		body    string
	}{
		{"unauthorized", http.StatusUnauthorized, "invalid key", `{"error":{"message":"invalid key"}}`},
		{"rate limited", http.StatusTooManyRequests, "rate limited", `{"error":{"message":"rate limited"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := make([]*relay.Result, 24)
			for i := range results {
				results[i] = response(tc.status, tc.body)
			}
			upstream := &queuedRelay{results: results}
			service, db, memberID, _ := setupProxy(t, upstream)
			service.SetChannelRetryTimes(3)
			addSecondKey(t, service, db, memberID, "second-passthrough-key")
			if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
				Name: "tool error passthrough", StatusCode: tc.status, Keyword: tc.keyword,
				Action: store.ErrorRulePassthrough, Enabled: true,
			}); err != nil {
				t.Fatal(err)
			}

			requestBody := []byte(`{"model":"model","messages":[{"role":"user","content":"run"}],"tools":[{"type":"function","function":{"name":"run"}}]}`)
			requestID := "tool-error-passthrough-" + tc.name
			result, _ := service.ForwardWithMeta(t.Context(), Request{
				RequestID: requestID, Model: "model", Method: http.MethodPost,
				OpenAIPath: "chat/completions", Body: requestBody,
			})
			if result == nil || result.StatusCode != tc.status {
				t.Fatalf("result = %+v, want upstream status %d", result, tc.status)
			}
			if len(upstream.calls) != 1 || upstream.calls[0] != "https://high.example/v1/chat/completions" ||
				len(upstream.auths) != 1 || len(upstream.bodies) != 1 {
				t.Fatalf("passthrough sent calls=%v auths=%v bodies=%d, want one high-channel send", upstream.calls, upstream.auths, len(upstream.bodies))
			}
			if string(upstream.bodies[0]) != string(requestBody) {
				t.Fatalf("sent body = %s, want original tool request %s", upstream.bodies[0], requestBody)
			}
			if got := string(bodyBytes(t, result)); !strings.Contains(got, tc.keyword) {
				t.Fatalf("client response lost the upstream error: %s", got)
			}
			snapshot, err := db.DecisionSnapshotForAttempt(requestID, 1)
			if err != nil || snapshot == nil {
				t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
			}
			var audit struct {
				ReplayDecisions []ReplayDecision `json:"replay_decisions"`
			}
			if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
				t.Fatal(err)
			}
			if len(audit.ReplayDecisions) != 1 {
				t.Fatalf("replay decisions = %+v, want one", audit.ReplayDecisions)
			}
			decision := audit.ReplayDecisions[0]
			if decision.AllowSameKeyRetry || decision.AllowKeyRotation || decision.AllowCrossChannelFailover ||
				decision.ReasonCode != "error_rule_passthrough" {
				t.Fatalf("passthrough audit still allows replay: %+v", decision)
			}
		})
	}
}

func TestResponsesEndpointRefusalFailsOverForForcedServerTool(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusNotFound, `{"error":{"message":"responses endpoint unsupported"}}`),
		response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "responses-forced-server-tool-endpoint-failover", Model: "model", Method: http.MethodPost,
		OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body: []byte(`{"model":"model","input":"search","tools":[{"type":"web_search","name":"web_search"}],"tool_choice":{"name":"web_search"}}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want native Responses backup's 200", result)
	}
	if len(upstream.calls) != 2 ||
		upstream.calls[0] != "https://high.example/v1/responses" ||
		upstream.calls[1] != "https://low.example/v1/responses" {
		t.Fatalf("calls = %v, want a native Responses request on each channel", upstream.calls)
	}
}

func TestOrdinaryRetryAuditAllowsSameKeyReplay(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusServiceUnavailable, `{"error":{"message":"busy"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"ok"}}]}`),
	}}
	service, db, _, _ := setupProxy(t, upstream)
	service.SetChannelRetryTimes(1)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "ordinary-same-key-retry-audit", Model: "model", Method: http.MethodPost,
		OpenAIPath: "chat/completions",
		Body:       []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
	})
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want 200 after same-key retry", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] != upstream.calls[1] ||
		len(upstream.auths) != 2 || upstream.auths[0] != upstream.auths[1] {
		t.Fatalf("calls=%v auths=%v, want two sends on the same channel and key", upstream.calls, upstream.auths)
	}
	snapshot, err := db.DecisionSnapshotForAttempt("ordinary-same-key-retry-audit", 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 2 {
		t.Fatalf("replay decisions = %+v, want one entry per send", audit.ReplayDecisions)
	}
	first, last := audit.ReplayDecisions[0], audit.ReplayDecisions[1]
	if !first.AllowSameKeyRetry || first.ReasonCode != "existing_retry_policy" ||
		last.AllowSameKeyRetry || last.ReasonCode != "upstream_succeeded" {
		t.Fatalf("same-key retry decisions = %+v", audit.ReplayDecisions)
	}
}

func TestAccountBoundResponsesNeverSwitchAccountWithIdempotencyKey(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`),
		response(http.StatusOK, `{"object":"response","status":"completed","output":[]}`),
	}}
	service, db, memberID, _ := setupProxy(t, upstream)
	service.SetChannelRetryTimes(3)
	addSecondKey(t, service, db, memberID, "second-responses-key")
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "responses-bound-no-replay", Model: "model", Method: http.MethodPost,
		OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body:    []byte(`{"model":"model","previous_response_id":"resp_1","input":"continue"}`),
		Headers: map[string]string{"Idempotency-Key": "caller-key"},
	})
	if result == nil || result.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("result = %+v, want original 429", result)
	}
	if len(upstream.calls) != 1 || len(upstream.auths) != 1 {
		t.Fatalf("stateful Responses sends=%d auths=%v, want one account-bound send", len(upstream.calls), upstream.auths)
	}
	snapshot, err := db.DecisionSnapshotForAttempt("responses-bound-no-replay", 1)
	if err != nil || snapshot == nil {
		t.Fatalf("decision snapshot = %v, err=%v", snapshot, err)
	}
	var audit struct {
		ReplayDecisions []ReplayDecision `json:"replay_decisions"`
	}
	if err := json.Unmarshal(snapshot.Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.ReplayDecisions) != 1 || audit.ReplayDecisions[0].ReasonCode != "account_bound" {
		t.Fatalf("account-bound replay audit = %+v", audit.ReplayDecisions)
	}
}

func TestResponsesFallbackUsesLatestChatOutcome(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusBadRequest, responsesInputRejection),
		response(http.StatusInternalServerError, `{"error":{"message":"uncertain tool execution"}}`),
		response(http.StatusOK, `{"choices":[{"message":{"content":"must not retry"}}]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetAdapterRegistry(adapters.NewRegistry(nil))
	service.SetChannelRetryTimes(2)
	result, _ := service.ForwardWithMeta(t.Context(), Request{
		RequestID: "responses-fallback-latest-outcome", Model: "model", Method: http.MethodPost,
		OpenAIPath: "responses", DownstreamProtocol: "responses",
		Body:    []byte(`{"model":"model","input":"hello","tools":[{"type":"function","name":"run"}]}`),
		Headers: map[string]string{"Idempotency-Key": "caller-key"},
	})
	if result == nil || result.StatusCode != http.StatusInternalServerError {
		t.Fatalf("result = %+v, want Chat fallback's original 500", result)
	}
	if len(upstream.calls) != 2 || upstream.calls[0] != "https://high.example/v1/responses" ||
		upstream.calls[1] != "https://high.example/v1/chat/completions" {
		t.Fatalf("fallback calls = %v, want native Responses then Chat on the same channel", upstream.calls)
	}
}

func TestNonIdempotentWriteDoesNotRotateAPIKeys(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusServiceUnavailable, `{"error":"uncertain delivery"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, db, highMemberID, _ := setupProxy(t, upstream)
	service.SetChannelRetryTimes(3)
	member, err := db.RouteMember.GetByID(highMemberID)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(member.ChannelID)
	if err != nil || channel.SiteID == nil {
		t.Fatalf("channel=%+v err=%v", channel, err)
	}
	route, err := db.Route.GetByID(member.RouteID)
	if err != nil {
		t.Fatal(err)
	}
	retries := 3
	route.RetryTimes = &retries
	if err := db.Route.Update(route); err != nil {
		t.Fatal(err)
	}
	secondSecret, err := service.enc.Encrypt([]byte("second-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Credential.Create(&domain.Credential{
		SiteID:    *channel.SiteID,
		Kind:      "api_key",
		SecretEnc: []byte(secondSecret),
		Status:    domain.StatusEnabled,
	}); err != nil {
		t.Fatal(err)
	}

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "unsafe-image-generation",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/generations",
		Body:       []byte(`{"model":"model","prompt":"draw"}`),
	})
	if result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 1 {
		t.Fatalf("non-idempotent write was replayed %d times, want exactly one", len(upstream.calls))
	}
}

func TestImageWritesNeverReplayAfterRefreshOrIdempotencyHeader(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				response(status, `{"error":"image request failed"}`),
				response(http.StatusOK, `{"data":[]}`),
			}}
			service, db, memberID, _ := setupProxy(t, upstream)
			if status == http.StatusServiceUnavailable {
				if _, err := db.ErrorRule.Create(&store.ErrorPassRule{
					Name: "image service unavailable", StatusCode: status,
					Keyword: "image request failed", Action: store.ErrorRuleFailover, Enabled: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			member, err := db.RouteMember.GetByID(memberID)
			if err != nil {
				t.Fatal(err)
			}
			channel, err := db.Channel.GetByID(member.ChannelID)
			if err != nil {
				t.Fatal(err)
			}
			credential, err := db.Credential.GetByID(*channel.CredentialID)
			if err != nil {
				t.Fatal(err)
			}
			credential.Kind = "session"
			if err := db.Credential.Update(credential); err != nil {
				t.Fatal(err)
			}
			refresher := &fakeRefresher{ok: true}
			service.SetCredentialRefresher(refresher)
			service.SetChannelRetryTimes(3)
			result := service.ChatCompletions(context.Background(), Request{
				RequestID: "image-no-replay", Model: "model", Method: http.MethodPost,
				OpenAIPath: "images/edits", Body: []byte(`{"model":"model","prompt":"edit"}`),
				Headers: map[string]string{"Idempotency-Key": "image-operation"},
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if len(upstream.calls) != 1 || refresher.calls != 0 {
				t.Fatalf("image request replayed: requests=%d refreshes=%d", len(upstream.calls), refresher.calls)
			}
		})
	}
}

// addSecondKey registers one more enabled API key on the member's channel, so a
// test can tell key rotation apart from channel failover: same channel = same
// upstream URL in queuedRelay.calls.
func addSecondKey(t *testing.T, service *Service, db *store.DB, memberID int64, secret string) {
	t.Helper()
	channel, err := db.Channel.GetByID(channelOfMember(t, db, memberID))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := service.enc.Encrypt([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Credential.Create(&domain.Credential{
		SiteID:    *channel.SiteID,
		Kind:      "api_key",
		SecretEnc: []byte(encrypted),
		Status:    domain.StatusEnabled,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestImageFailoverOptInRotatesKeysOnRateLimit covers the escape hatch the
// operator asked for: with images failover on, a channel that answers 429 is
// walked to its next key instead of failing the client's request. 429 is safe
// to replay because the upstream refused before generating (and billing)
// anything.
func TestImageFailoverOptInRotatesKeysOnRateLimit(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":"rate limited"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, db, memberID, _ := setupProxy(t, upstream)
	service.SetImagesFailoverEnabled(true)
	addSecondKey(t, service, db, memberID, "second-secret")

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-429-failover",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 2 {
		t.Fatalf("upstream calls = %d, want 2: a 429 must move to the next key", len(upstream.calls))
	}
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want the second key's 200", result)
	}
}

// TestImageFailoverOptInMovesToAnotherChannel is the other half of the same
// request: when the channel's single key is rate-limited, the walk continues on
// the next channel instead of returning the 429 to the client.
func TestImageFailoverOptInMovesToAnotherChannel(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":"rate limited"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetImagesFailoverEnabled(true)

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-429-channel",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 2 {
		t.Fatalf("upstream calls = %d, want 2: a 429 must move to the next channel", len(upstream.calls))
	}
	if upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("both attempts hit %s: the walk stayed on the rate-limited channel", upstream.calls[0])
	}
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want the second channel's 200", result)
	}
}

// TestImageFailoverOptInStopsOnAmbiguousFailures pins the half of the contract
// that protects the operator's money: 5xx, 504 and a dead transport may all be
// answers to a generation the upstream already charged for, so they end the
// request after one attempt even with the opt-in on.
func TestImageFailoverOptInStopsOnAmbiguousFailures(t *testing.T) {
	cases := []struct {
		name   string
		result *relay.Result
	}{
		{"504 gateway timeout", response(http.StatusGatewayTimeout, `{"error":"timeout"}`)},
		{"500 upstream error", response(http.StatusInternalServerError, `{"error":"boom"}`)},
		{"502 bad gateway", response(http.StatusBadGateway, `{"error":"bad gateway"}`)},
		// A 4xx that is not on the whitelist must not slip out through the
		// generic "4xx means try another channel" branch.
		{"409 conflict", response(http.StatusConflict, `{"error":"conflict"}`)},
		{"transport timeout", &relay.Result{Err: context.DeadlineExceeded}},
		{"dead stream", &relay.Result{StatusCode: http.StatusOK, Err: ErrEmptyCompletion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				tc.result,
				response(http.StatusOK, `{"data":[]}`),
			}}
			service, db, memberID, _ := setupProxy(t, upstream)
			service.SetImagesFailoverEnabled(true)
			addSecondKey(t, service, db, memberID, "second-secret")

			result := service.ChatCompletions(context.Background(), Request{
				RequestID:  "image-ambiguous",
				Model:      "model",
				Method:     http.MethodPost,
				OpenAIPath: "images/edits",
				Body:       []byte(`{"model":"model","prompt":"edit"}`),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if len(upstream.calls) != 1 {
				t.Fatalf("upstream calls = %d, want 1: %s may already be billed", len(upstream.calls), tc.name)
			}
		})
	}
}

// TestImageFailoverWarnedTierRetriesServerErrors covers the second, warned
// tier: with it on, a 500/502 is walked to the next key and then to the next
// channel instead of ending the request, because the operator accepted that a
// server error may arrive after the picture was generated and charged.
func TestImageFailoverWarnedTierRetriesServerErrors(t *testing.T) {
	cases := []struct {
		name   string
		result *relay.Result
	}{
		{"500 upstream error", response(http.StatusInternalServerError, `{"error":"boom"}`)},
		{"502 bad gateway", response(http.StatusBadGateway, `{"error":"bad gateway"}`)},
		{"507 insufficient storage", response(http.StatusInsufficientStorage, `{"error":"full"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				tc.result,
				response(http.StatusOK, `{"data":[]}`),
			}}
			service, db, memberID, _ := setupProxy(t, upstream)
			service.SetImagesFailoverEnabled(true)
			service.SetImagesFailoverIncludeAmbiguous(true)
			addSecondKey(t, service, db, memberID, "second-secret")

			result := service.ChatCompletions(context.Background(), Request{
				RequestID:  "image-warned-tier",
				Model:      "model",
				Method:     http.MethodPost,
				OpenAIPath: "images/edits",
				Body:       []byte(`{"model":"model","prompt":"edit"}`),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if len(upstream.calls) != 2 {
				t.Fatalf("upstream calls = %d, want 2: the warned tier must replay %s", len(upstream.calls), tc.name)
			}
			if result == nil || result.StatusCode != http.StatusOK {
				t.Fatalf("result = %+v, want the second attempt's 200", result)
			}
		})
	}
}

// TestImageFailoverWarnedTierStillStopsOnLostAnswers is the boundary the
// operator cannot buy away: 504, a transport timeout, a dead stream and an
// empty 2xx all mean "it may already exist", so even the warned tier stops
// after one attempt.
func TestImageFailoverWarnedTierStillStopsOnLostAnswers(t *testing.T) {
	cases := []struct {
		name   string
		result *relay.Result
	}{
		{"504 gateway timeout", response(http.StatusGatewayTimeout, `{"error":"timeout"}`)},
		{"transport timeout", &relay.Result{Err: context.DeadlineExceeded}},
		{"dead stream", &relay.Result{StatusCode: http.StatusOK, Err: ErrEmptyCompletion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				tc.result,
				response(http.StatusOK, `{"data":[]}`),
			}}
			service, db, memberID, _ := setupProxy(t, upstream)
			service.SetImagesFailoverEnabled(true)
			service.SetImagesFailoverIncludeAmbiguous(true)
			addSecondKey(t, service, db, memberID, "second-secret")

			result := service.ChatCompletions(context.Background(), Request{
				RequestID:  "image-warned-tier-stop",
				Model:      "model",
				Method:     http.MethodPost,
				OpenAIPath: "images/edits",
				Body:       []byte(`{"model":"model","prompt":"edit"}`),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if len(upstream.calls) != 1 {
				t.Fatalf("upstream calls = %d, want 1: %s may already be billed", len(upstream.calls), tc.name)
			}
		})
	}
}

// TestImageFailoverWarnedTierRetriesTheSameKeyFirst is the case that makes the
// tier useful at all: one upstream, nothing to walk to. A 500 must be re-sent on
// the same key before the channel walk, otherwise "retry until a picture comes
// back" would do nothing on the most common self-hosted setup.
func TestImageFailoverWarnedTierRetriesTheSameKeyFirst(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusInternalServerError, `{"error":"boom"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetImagesFailoverEnabled(true)
	service.SetImagesFailoverIncludeAmbiguous(true)
	service.SetChannelRetryTimes(1)

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-warned-tier-single",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 2 {
		t.Fatalf("upstream calls = %d, want 2: the warned tier must re-send", len(upstream.calls))
	}
	if upstream.calls[0] != upstream.calls[1] {
		t.Fatalf("attempts hit %s then %s: a 5xx must be re-sent on the same key before the walk",
			upstream.calls[0], upstream.calls[1])
	}
	if result == nil || result.StatusCode != http.StatusOK {
		t.Fatalf("result = %+v, want the re-send's 200", result)
	}
}

// TestImageFailoverRefusalsStillWalkKeys keeps the same-key budget scoped to
// 5xx: a rate limit cannot heal in a millisecond, so it must move to the next
// key/channel instead of being hammered — even in the warned tier.
func TestImageFailoverRefusalsStillWalkKeys(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":"rate limited"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetImagesFailoverEnabled(true)
	service.SetImagesFailoverIncludeAmbiguous(true)
	service.SetChannelRetryTimes(2)

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-refusal-walks",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(upstream.calls))
	}
	if upstream.calls[0] == upstream.calls[1] {
		t.Fatalf("a 429 was re-sent to %s: refusals must walk, not hammer", upstream.calls[0])
	}
}

// TestImageFailoverBluntTierReplaysLostAnswers is the tier the operator asked
// for by name: "if it timed out, just send it again". 504, a transport timeout
// and an empty 2xx are exactly the answers the two safer tiers refuse to replay,
// because the picture may already exist — here the operator has decided a usable
// picture beats a dead request, so the walk continues.
func TestImageFailoverBluntTierReplaysLostAnswers(t *testing.T) {
	cases := []struct {
		name   string
		result *relay.Result
	}{
		{"504 gateway timeout", response(http.StatusGatewayTimeout, `{"error":"timeout"}`)},
		{"transport timeout", &relay.Result{Err: context.DeadlineExceeded}},
		{"empty 2xx", &relay.Result{StatusCode: http.StatusOK, Err: ErrEmptyCompletion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedRelay{results: []*relay.Result{
				tc.result,
				response(http.StatusOK, `{"data":[]}`),
			}}
			service, _, _, _ := setupProxy(t, upstream)
			service.SetImagesFailoverEnabled(true)
			service.SetImagesFailoverIncludeUncertain(true)
			service.SetChannelRetryTimes(1)

			result := service.ChatCompletions(context.Background(), Request{
				RequestID:  "image-blunt-tier",
				Model:      "model",
				Method:     http.MethodPost,
				OpenAIPath: "images/edits",
				Body:       []byte(`{"model":"model","prompt":"edit"}`),
			})
			if result != nil && result.Body != nil {
				defer result.Body.Close()
			}
			if len(upstream.calls) != 2 {
				t.Fatalf("upstream calls = %d, want 2: the blunt tier must re-send a %s", len(upstream.calls), tc.name)
			}
			if result == nil || result.StatusCode != http.StatusOK {
				t.Fatalf("result = %+v, want the re-send's 200", result)
			}
		})
	}
}

// TestImageFailoverBluntTierIsInertWithoutTheMainSwitch keeps the three tiers
// ordered: the blunt flag alone re-opens nothing.
func TestImageFailoverBluntTierIsInertWithoutTheMainSwitch(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusGatewayTimeout, `{"error":"timeout"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, _, _, _ := setupProxy(t, upstream)
	service.SetImagesFailoverIncludeUncertain(true)
	service.SetChannelRetryTimes(2)

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-blunt-inert",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 1 {
		t.Fatalf("upstream calls = %d, want 1: the blunt tier is a sub-option, not a switch of its own", len(upstream.calls))
	}
}

// TestImageFailoverWarnedTierIsInertWithoutTheMainSwitch keeps the two tiers
// ordered: the warned flag alone must not re-open anything, because the console
// only offers it as a sub-option of image failover.
func TestImageFailoverWarnedTierIsInertWithoutTheMainSwitch(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusInternalServerError, `{"error":"boom"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, db, memberID, _ := setupProxy(t, upstream)
	service.SetImagesFailoverIncludeAmbiguous(true)
	addSecondKey(t, service, db, memberID, "second-secret")

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "image-warned-tier-inert",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "images/edits",
		Body:       []byte(`{"model":"model","prompt":"edit"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 1 {
		t.Fatalf("upstream calls = %d, want 1: the warned tier must not act alone", len(upstream.calls))
	}
}

// TestImageFailoverOptInLeavesOtherWritesAlone keeps the hatch narrow: audio,
// video and the rest of the non-idempotent families keep their own matrix,
// where only an Idempotency-Key re-opens retries.
func TestImageFailoverOptInLeavesOtherWritesAlone(t *testing.T) {
	upstream := &queuedRelay{results: []*relay.Result{
		response(http.StatusTooManyRequests, `{"error":"rate limited"}`),
		response(http.StatusOK, `{"data":[]}`),
	}}
	service, db, memberID, _ := setupProxy(t, upstream)
	service.SetImagesFailoverEnabled(true)
	addSecondKey(t, service, db, memberID, "second-secret")

	result := service.ChatCompletions(context.Background(), Request{
		RequestID:  "audio-429",
		Model:      "model",
		Method:     http.MethodPost,
		OpenAIPath: "audio/speech",
		Body:       []byte(`{"model":"model","input":"hi"}`),
	})
	if result != nil && result.Body != nil {
		defer result.Body.Close()
	}
	if len(upstream.calls) != 1 {
		t.Fatalf("upstream calls = %d, want 1: the image hatch must not cover audio", len(upstream.calls))
	}
}

// TestImageFailureMayReplayMatrix pins which answers count as "the upstream
// refused before doing any work". Getting this list wrong is invisible in
// production until a bill shows up twice.
//
// Three tiers: the conservative one replays only answers that provably preceded
// generation, the warned one (includeAmbiguous) also replays 5xx that answered,
// and the blunt one (includeUncertain) replays everything except a local
// adapter bug — it stops being an argument about safety and becomes "try again
// until a picture comes back".
func TestImageFailureMayReplayMatrix(t *testing.T) {
	cases := []struct {
		name     string
		result   *relay.Result
		want     bool
		wantWide bool
		wantAll  bool
	}{
		{"429", response(http.StatusTooManyRequests, ""), true, true, true},
		{"503", response(http.StatusServiceUnavailable, ""), true, true, true},
		{"529", response(529, ""), true, true, true},
		{"530", response(530, ""), true, true, true},
		{"400", response(http.StatusBadRequest, ""), true, true, true},
		{"401", response(http.StatusUnauthorized, ""), true, true, true},
		{"404", response(http.StatusNotFound, ""), true, true, true},
		{"415", response(http.StatusUnsupportedMediaType, ""), true, true, true},
		{"500", response(http.StatusInternalServerError, ""), false, true, true},
		{"502", response(http.StatusBadGateway, ""), false, true, true},
		{"507", response(http.StatusInsufficientStorage, ""), false, true, true},
		{"504", response(http.StatusGatewayTimeout, ""), false, false, true},
		{"408", response(http.StatusRequestTimeout, ""), false, false, true},
		{"2xx", response(http.StatusOK, `{"data":[]}`), true, true, true},
		{"2xx but empty", &relay.Result{StatusCode: http.StatusOK, Err: ErrEmptyCompletion}, false, false, true},
		{"transport error", &relay.Result{Err: context.DeadlineExceeded}, false, false, true},
		{"stream broke", &relay.Result{Err: io.ErrUnexpectedEOF}, false, false, true},
		// A local adapter failure is our bug, not an upstream answer: re-sending
		// it just burns the retry budget on every channel in turn.
		{"local adapter failure", &relay.Result{Err: adapters.ErrUnsupportedPath}, false, false, false},
		{"nil", nil, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageFailureMayReplay(tc.result, false, false); got != tc.want {
				t.Fatalf("imageFailureMayReplay(%s, safe) = %v, want %v", tc.name, got, tc.want)
			}
			if got := imageFailureMayReplay(tc.result, true, false); got != tc.wantWide {
				t.Fatalf("imageFailureMayReplay(%s, includeAmbiguous) = %v, want %v", tc.name, got, tc.wantWide)
			}
			if got := imageFailureMayReplay(tc.result, false, true); got != tc.wantAll {
				t.Fatalf("imageFailureMayReplay(%s, includeUncertain) = %v, want %v", tc.name, got, tc.wantAll)
			}
		})
	}
}

// TestRetrySafeRequestMatrix pins the whole non-idempotent-write contract in
// one place. The behaviour tests above prove the proxy honours it for images; this
// one proves *which* paths are on the list, because the failure mode of getting
// it wrong is a silently replayed generation and a second charge.
func TestRetrySafeRequestMatrix(t *testing.T) {
	cases := []struct {
		path          string
		idempotency   bool
		wantRetrySafe bool
		why           string
	}{
		// Generation families are billed on acceptance, so they are never replayed.
		{"images/generations", false, false, "image generation is charged on acceptance"},
		{"images/edits", false, false, "image edit is charged on acceptance"},
		{"images/variations", false, false, "image variation is charged on acceptance"},
		{"audio/speech", false, false, "speech synthesis is charged on acceptance"},
		{"audio/transcriptions", false, false, "transcription is charged on acceptance"},
		{"audio/translations", false, false, "translation is charged on acceptance"},
		// Video and music have no registered endpoint; they reach the gateway
		// through the /v1/* passthrough, so nothing else knows to protect them.
		{"videos/generations", false, false, "video generation arrives via the /v1/* passthrough"},
		{"video/generations", false, false, "same family, singular spelling"},
		{"music/generations", false, false, "music generation is charged on acceptance"},
		{"responses", false, false, "the Responses API is not replayable"},
		{"responses/compact", false, false, "compaction is tied to upstream session state"},

		// An Idempotency-Key is the caller's promise that the upstream can dedupe,
		// so it re-opens retries for everything except images.
		{"audio/speech", true, true, "an idempotency key re-opens retries for audio"},
		{"videos/generations", true, true, "an idempotency key re-opens retries for video"},
		{"responses", true, true, "an idempotency key re-opens retries for responses"},
		{"responses/compact", true, false, "compaction stays bound even with an idempotency key"},
		{"images/generations", true, false, "a header cannot dedupe an image across channels"},

		// Read-like calls keep their retries.
		{"chat/completions", false, true, "chat is read-like"},
		{"completions", false, true, "completions is read-like"},
		{"embeddings", false, true, "embeddings is read-like"},
		{"moderations", false, true, "moderations is read-like"},
		{"systemone", false, true, "an unknown custom path is read-like until proven otherwise"},
		{"v1/chat/completions", false, true, "a path that still carries the v1/ prefix is normalised"},
	}

	for _, tc := range cases {
		name := tc.path
		if tc.idempotency {
			name += "+idempotency-key"
		}
		t.Run(name, func(t *testing.T) {
			req := Request{Method: http.MethodPost, OpenAIPath: tc.path, Headers: map[string]string{}}
			if tc.idempotency {
				req.Headers["Idempotency-Key"] = "abc"
			}
			if got := retrySafeRequest(req); got != tc.wantRetrySafe {
				t.Fatalf("retrySafeRequest(%q) = %v, want %v — %s", tc.path, got, tc.wantRetrySafe, tc.why)
			}
		})
	}

	// A read is always replayable, whatever the path says.
	if !retrySafeRequest(Request{Method: http.MethodGet, OpenAIPath: "images/generations"}) {
		t.Fatal("GET images/generations must stay retry-safe: it is a read, not a write")
	}
	// Header lookup is case-insensitive, so a client spelling it differently
	// still gets the escape hatch.
	req := Request{
		Method:     http.MethodPost,
		OpenAIPath: "videos/generations",
		Headers:    map[string]string{"idempotency-key": "abc"},
	}
	if !retrySafeRequest(req) {
		t.Fatal("a lower-case idempotency-key header must be honoured")
	}
}
