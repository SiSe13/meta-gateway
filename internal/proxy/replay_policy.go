package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

// 语义限制只收紧原有路径策略：工具只在明确拒绝后重放，账号状态不能迁移。
type replayRisk uint8

const (
	ordinaryRequest replayRisk = iota
	toolRequest
	accountRequest
)

// ReplayDecision is a body-free audit of one upstream send and the replay
// actions allowed by policy. An allowed action still needs remaining budget
// and an eligible key or channel; it does not guarantee that one was used.
type ReplayDecision struct {
	Stage                     string `json:"stage"`
	ErrorClass                string `json:"error_class"`
	AllowSameKeyRetry         bool   `json:"allow_same_key_retry"`
	AllowKeyRotation          bool   `json:"allow_key_rotation"`
	AllowCrossChannelFailover bool   `json:"allow_cross_channel_failover"`
	ReasonCode                string `json:"reason_code,omitempty"`
}

// 只按协议字段识别，不根据模型别名或提示词猜测推理模式。
func longReasoningRequest(path string, body []byte) bool {
	path = normalizedRelayPath(path)
	if path != "responses" && path != "chat/completions" {
		return false
	}
	var doc struct {
		Reasoning  adapters.ResponsesReasoning `json:"reasoning"`
		Effort     string                      `json:"reasoning_effort"`
		Background bool                        `json:"background"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	if path == "responses" {
		if doc.Background || doc.Reasoning.Experimental.PersistentEnabled() {
			return true
		}
		if doc.Reasoning.Effort != "" {
			doc.Effort = doc.Reasoning.Effort
		}
	}
	return doc.Effort == "xhigh" || doc.Effort == "max"
}

// 只检查协议字段；提示词、函数参数、工具结果里的同名文字不构成执行证据。
func requestReplayRisk(path string, body []byte) replayRisk {
	path = normalizedRelayPath(path)
	if path != "responses" && path != "chat/completions" && path != "messages" && path != "completions" {
		if strings.HasPrefix(path, "responses/") {
			return accountRequest
		}
		return ordinaryRequest
	}
	type message struct {
		Role         string            `json:"role"`
		Type         string            `json:"type"`
		ToolCalls    []json.RawMessage `json:"tool_calls"`
		FunctionCall json.RawMessage   `json:"function_call"`
		Content      json.RawMessage   `json:"content"`
		Output       json.RawMessage   `json:"output"`
		FileID       string            `json:"file_id"`
	}
	var doc struct {
		Previous     string            `json:"previous_response_id"`
		Conversation json.RawMessage   `json:"conversation"`
		Background   bool              `json:"background"`
		Reasoning    json.RawMessage   `json:"reasoning"`
		Tools        []json.RawMessage `json:"tools"`
		Functions    []json.RawMessage `json:"functions"`
		ToolChoice   json.RawMessage   `json:"tool_choice"`
		FunctionCall json.RawMessage   `json:"function_call"`
		Messages     []message         `json:"messages"`
		Input        json.RawMessage   `json:"input"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return accountRequest // 未识别的格式仍可透传一次，不能推断其可重放。
	}
	if path == "responses" && (doc.Previous != "" || doc.Background || nonNull(doc.Conversation)) {
		return accountRequest
	}
	if path == "responses" && nonNull(doc.Reasoning) {
		var settings adapters.ResponsesReasoning
		if json.Unmarshal(doc.Reasoning, &settings) == nil && settings.Experimental.PersistentEnabled() {
			return accountRequest
		}
	}
	risk := ordinaryRequest
	if len(doc.Tools)+len(doc.Functions) > 0 || nonNull(doc.FunctionCall) ||
		(nonNull(doc.ToolChoice) && !bytes.Equal(doc.ToolChoice, []byte(`"none"`))) {
		risk = toolRequest
	}
	items := doc.Messages
	if path == "responses" && len(doc.Input) > 0 && doc.Input[0] == '[' {
		if json.Unmarshal(doc.Input, &items) != nil {
			return accountRequest
		}
	}
	for _, m := range items {
		if m.Type == "item_reference" || m.FileID != "" {
			return accountRequest
		}
		if m.Role == "tool" || m.Role == "function" || len(m.ToolCalls) != 0 || nonNull(m.FunctionCall) ||
			strings.Contains(m.Type, "_call") || m.Type == "tool_result" {
			risk = toolRequest
		}
		for _, raw := range [...]json.RawMessage{m.Content, m.Output} {
			if len(raw) == 0 || raw[0] != '[' {
				continue
			}
			var parts []struct {
				Type   string `json:"type"`
				FileID string `json:"file_id"`
			}
			if json.Unmarshal(raw, &parts) != nil {
				return accountRequest
			}
			for _, part := range parts {
				if part.FileID != "" || part.Type == "item_reference" {
					return accountRequest
				}
				switch part.Type {
				case "tool_use", "tool_result", "server_tool_use":
					risk = toolRequest
				}
			}
		}
	}
	return risk
}

func stricterReplayRisk(left, right replayRisk) replayRisk {
	if right > left {
		return right
	}
	return left
}

func replayRiskForRequest(req Request) replayRisk {
	if !isWriteMethod(req.Method) {
		return ordinaryRequest
	}
	return requestReplayRisk(req.OpenAIPath, req.Body)
}

// requestDefinitelyNotSent 只在没有上游响应且传输未进入请求写出阶段时放行重放。
func requestDefinitelyNotSent(result *relay.Result) bool {
	return result != nil && result.StatusCode == 0 && result.Err != nil &&
		!result.WrittenWithoutReply && !isLocalFailure(result.Err)
}

// 缺失字段及 JSON null 都不携带状态。
func nonNull(raw json.RawMessage) bool { return len(raw) != 0 && string(raw) != "null" }

type responsesReplayTool struct {
	Type      string                `json:"type"`
	Execution string                `json:"execution"`
	Tools     []responsesReplayTool `json:"tools"`
}

// 客户端函数与只读网页/工具搜索不执行外部写入；名称空间和动态加载也必须逐项检查。
func responsesToolsMayReplay(tools []responsesReplayTool) bool {
	for len(tools) > 0 {
		tool := tools[0]
		tools = tools[1:]
		switch tool.Type {
		case "function", "custom", "web_search", "web_search_preview", "web_search_preview_2025_03_11":
		case "namespace", "allowed_tools":
			tools = append(tools, tool.Tools...)
		case "tool_search":
			if tool.Execution != "" && tool.Execution != "server" && tool.Execution != "client" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// 等待响应头超时时，上游可能已接受请求。仅默认迁移自包含的 Responses 推理。
func responsesTimeoutMayFailover(path string, body []byte, result *relay.Result) bool {
	var timeout net.Error
	if normalizedRelayPath(path) != "responses" || result == nil || result.StatusCode != 0 || result.WriteIncomplete ||
		!errors.As(result.Err, &timeout) || !timeout.Timeout() || isLocalFailure(result.Err) ||
		!responsesBodyMayReplay(path, body) {
		return false
	}
	return true
}

func responsesBodyMayReplay(path string, body []byte) bool {
	if requestReplayRisk(path, body) == accountRequest {
		return false
	}
	var doc struct {
		Tools      []responsesReplayTool `json:"tools"`
		Input      json.RawMessage       `json:"input"`
		ToolChoice json.RawMessage       `json:"tool_choice"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	if nonNull(doc.ToolChoice) {
		var mode string
		if json.Unmarshal(doc.ToolChoice, &mode) == nil {
			if mode != "auto" && mode != "none" && mode != "required" {
				return false
			}
		} else {
			var choice responsesReplayTool
			if json.Unmarshal(doc.ToolChoice, &choice) != nil {
				return false
			}
			doc.Tools = append(doc.Tools, choice)
		}
	}
	if len(doc.Input) == 0 || doc.Input[0] == '"' || bytes.Equal(doc.Input, []byte("null")) {
		return responsesToolsMayReplay(doc.Tools)
	}
	var items []struct {
		Type    string                `json:"type"`
		Content json.RawMessage       `json:"content"`
		Tools   []responsesReplayTool `json:"tools"`
	}
	if json.Unmarshal(doc.Input, &items) != nil {
		return false
	}
	for _, item := range items {
		switch item.Type {
		case "", "message":
			if len(item.Content) == 0 || item.Content[0] == '"' {
				continue
			}
			var parts []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(item.Content, &parts) != nil {
				return false
			}
			for _, part := range parts {
				switch part.Type {
				case "input_text", "output_text", "input_image", "input_file", "refusal":
				default:
					return false
				}
			}
		case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "reasoning", "web_search_call", "tool_search_call":
		case "tool_search_output", "additional_tools":
			doc.Tools = append(doc.Tools, item.Tools...)
		default:
			return false
		}
	}
	return responsesToolsMayReplay(doc.Tools)
}

// 返回禁止再次发送的原因；许可仅表示安全门放行，预算和错误规则仍须另行满足。
func (risk replayRisk) stopReason(result *relay.Result, inputMismatch bool) string {
	if result == nil {
		return "missing_result"
	}
	if result.StatusCode >= 200 && result.StatusCode < 300 &&
		(errors.Is(result.Err, errFirstByteTimeout) || errors.Is(result.Err, ErrEmptyCompletion)) {
		return "upstream_accepted_stream_failed"
	}
	if result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 {
		return ""
	}
	if risk == accountRequest {
		return "account_bound"
	}
	if requestDefinitelyNotSent(result) {
		return ""
	}
	if risk == ordinaryRequest {
		return ""
	}
	if result.StatusCode == 0 && result.Err != nil && !result.WrittenWithoutReply &&
		(errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded)) {
		return ""
	}
	if result.Err == nil {
		// 额度/余额不足是上游在执行前就拒绝的明确信号，换渠道是安全的。
		if isQuotaExhaustionText(modelNotFoundText(result)) {
			return ""
		}
		switch result.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
			return ""
		case 400, 404, 405, 415, 422:
			if inputMismatch {
				return ""
			}
		case http.StatusServiceUnavailable:
			// 普通 503 也可能发生在工具已执行之后；只有明确过载拒绝才可重放。
			if result.Body != nil {
				var refusal struct {
					Error struct{ Code, Type string } `json:"error"`
				}
				if json.Unmarshal(bufferedErrorBody(result), &refusal) == nil &&
					(refusal.Error.Code == "overloaded_error" || refusal.Error.Type == "overloaded_error") {
					return ""
				}
			}
		}
	}
	return "tool_execution_uncertain"
}

// 识别常见的额度/余额耗尽表述（中英文、各站不同的错误码）。
func isQuotaExhaustionText(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"insufficient_user_quota", "insufficient_quota", "insufficient balance",
		"quota exhausted", "credit exhausted", "余额不足", "额度不足", "预扣费额度失败",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func replayStage(result *relay.Result) string {
	switch {
	case result == nil:
		return "no_result"
	case result.StatusCode > 0:
		return "upstream_response_received_downstream_not_started"
	case result.Err != nil && result.WrittenWithoutReply:
		return "request_written_without_response"
	case result.Err != nil:
		return "transport_outcome_unknown"
	default:
		return "no_upstream_response"
	}
}

func replayErrorClass(result *relay.Result) string {
	if result == nil {
		return "missing_result"
	}
	if result.Err != nil {
		switch {
		case result.Err == http.ErrUseLastResponse:
			return "redirect_stopped"
		default:
			return "transport_or_processing_error"
		}
	}
	if result.StatusCode >= 200 && result.StatusCode < 300 {
		return "success"
	}
	if result.StatusCode > 0 {
		return "upstream_status"
	}
	return "no_response"
}

func newReplayDecision(risk replayRisk, result *relay.Result, inputMismatch bool) ReplayDecision {
	decision := ReplayDecision{
		Stage:      replayStage(result),
		ErrorClass: replayErrorClass(result),
		ReasonCode: risk.stopReason(result, inputMismatch),
	}
	if decision.ReasonCode == "" && result != nil && result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 {
		decision.ReasonCode = "upstream_succeeded"
	}
	return decision
}

// Responses 转 Chat 后，这些状态明确说明 Chat 端点拒绝了本次请求。
func responsesFallbackRejection(result *relay.Result) bool {
	if result == nil || result.Err != nil {
		return false
	}
	switch result.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusTooManyRequests, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}
