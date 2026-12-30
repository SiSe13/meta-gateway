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
		// 只放行能确认发生在执行前的请求/额度/路由/能力拒绝；普通 4xx/5xx
		// 仍可能在上游已经执行工具之后才返回，不能仅凭状态码重放。
		if explicitToolRefusal(result, inputMismatch) {
			return ""
		}
	}
	return "tool_execution_uncertain"
}

// explicitToolRefusal 识别上游在进入模型执行前给出的明确拒绝。返回 true 只
// 表示当前请求可以换候选，不代表同一渠道应当重复发送。
func explicitToolRefusal(result *relay.Result, inputMismatch bool) bool {
	if result == nil || result.Err != nil {
		return false
	}
	// 同一渠道不会因为工具请求而重复发送；这里只决定能否进入下一候选。
	switch result.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	case http.StatusBadRequest:
		if inputMismatch {
			return true
		}
		// custom 工具的拒绝必须与真实请求形状匹配；错误正文本身可能被上游
		// 错配返回，不能仅凭这句文案放行。
		return explicitRefusalBody(result) && !strings.Contains(strings.ToLower(modelNotFoundText(result)), "custom tools are not supported")
	case http.StatusUnprocessableEntity:
		return explicitRefusalBody(result) && !strings.Contains(strings.ToLower(modelNotFoundText(result)), "custom tools are not supported")
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return inputMismatch || explicitRefusalBody(result)
	case http.StatusUnsupportedMediaType:
		return true
	case http.StatusServiceUnavailable:
		return explicitRefusalBody(result)
	}
	return explicitRefusalBody(result)
}

// explicitRefusalBody 只接受强语义的供应商错误码/类型或执行前拒绝文案。
// 例如 503 "upstream returned HTTP 503" 只是摘要，必须继续保守拦截；
// 而 insufficient_quota、no_available_accounts、service_closed 可以安全换渠道。
func explicitRefusalBody(result *relay.Result) bool {
	raw := bufferedErrorBody(result)
	if len(raw) == 0 {
		return false
	}
	// 上游并发上限是进入模型执行前的容量拒绝，不是工具已经执行后的失败；
	// 复用同一套识别文案，避免工具请求在这里被误判为结果不确定。
	if isUpstreamConcurrencyLimit(result) {
		return true
	}
	identifiers, messages := refusalSignals(raw)
	normalizedIdentifiers := normalizeRefusalText(identifiers)
	normalizedMessages := normalizeRefusalText(messages)
	for _, marker := range []string{
		"invalid_request", "invalid_parameter", "invalid_value",
		"missing_required_parameter", "missing_required_field",
		"unsupported_parameter", "unsupported_value", "unknown_parameter",
		"model_not_found", "unknown_model", "model_does_not_exist",
		"context_length_exceeded", "request_too_large", "invalid_prompt",
		"content_policy_violation", "malformed_json", "invalid_json",
		"insufficient_quota", "insufficient_user_quota", "insufficient_balance",
		"insufficient_funds", "quota_exhausted", "quota_exceeded",
		"credit_exhausted", "billing_hard_limit_reached", "billing_not_active",
		"overloaded_error", "capacity_exceeded", "no_available_accounts",
		"no_available_account", "no_available_channel", "no_available_channels",
		"no_available_provider", "no_available_providers", "service_closed",
		"rate_limit_exceeded", "rate_limited",
	} {
		if strings.Contains(normalizedIdentifiers, marker) ||
			(marker == "service_closed" && strings.Contains(normalizedMessages, marker)) {
			return true
		}
	}
	for _, marker := range []string{
		"invalid request", "invalid parameter", "invalid value",
		"missing required", "unsupported parameter", "unsupported value",
		"unknown parameter", "model not found", "unknown model", "no such model",
		"requires unsupported platform state",
		"context length", "request too large",
		"tools are not supported", "function calling is not supported",
		"tool is not supported", "method not allowed", "endpoint not found",
		"route not found", "unsupported endpoint",
		"insufficient quota", "insufficient balance", "insufficient funds",
		"quota exhausted", "quota exceeded", "credit exhausted",
		"billing hard limit", "billing not active", "overloaded", "capacity exceeded",
		"no available account", "no available channel", "no available provider",
		"service closed", "余额不足", "额度不足", "预扣费额度失败",
	} {
		if strings.Contains(strings.ToLower(messages), marker) {
			return true
		}
	}
	return false
}

// refusalSignals 只收集错误结构中的安全字段，不能扫描整个 JSON：上游可能
// 把请求体或工具参数回显在错误对象里，其中的文本不能证明本次请求未执行。
func refusalSignals(raw []byte) (identifiers, messages string) {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return "", strings.ToLower(string(raw))
	}
	var idBuilder, messageBuilder strings.Builder
	// 顶层结构是包装层，从这里进入业务错误字段；跳过请求体/工具回显。
	collectRefusalSignals(root, &idBuilder, &messageBuilder, true)
	return idBuilder.String(), messageBuilder.String()
}

func collectRefusalSignals(value any, identifiers, messages *strings.Builder, allowErrorBody bool) {
	switch current := value.(type) {
	case map[string]any:
		for key, child := range current {
			key = strings.ToLower(strings.TrimSpace(key))
			switch key {
			case "code", "type", "error_code", "error_type":
				appendRefusalSignal(identifiers, child)
			case "message", "error_message", "detail", "description", "reason":
				appendRefusalSignal(messages, child)
			case "error":
				if text, ok := child.(string); ok {
					appendRefusalSignal(messages, text)
					continue
				}
				collectRefusalSignals(child, identifiers, messages, false)
			case "data", "response", "result", "body":
				if nested, ok := child.(map[string]any); ok && isErrorContainer(nested) {
					collectRefusalSignals(nested, identifiers, messages, false)
				}
			default:
				if allowErrorBody && key == "error" {
					collectRefusalSignals(child, identifiers, messages, false)
				}
			}
		}
	case []any:
		for _, child := range current {
			if mapChild, ok := child.(map[string]any); ok && isErrorContainer(mapChild) {
				collectRefusalSignals(mapChild, identifiers, messages, false)
			}
		}
	case string:
		if allowErrorBody {
			appendRefusalSignal(messages, current)
		}
	}
}

func isErrorContainer(value map[string]any) bool {
	for key := range value {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "code", "type", "error_code", "error_type", "message", "error_message",
			"detail", "description", "reason", "error":
			return true
		}
	}
	return false
}

func appendRefusalSignal(builder *strings.Builder, value any) {
	switch current := value.(type) {
	case string:
		builder.WriteByte(' ')
		builder.WriteString(strings.ToLower(strings.TrimSpace(current)))
	case []any:
		for _, child := range current {
			appendRefusalSignal(builder, child)
		}
	}
}

func normalizeRefusalText(text string) string {
	text = strings.ToLower(text)
	text = strings.NewReplacer("-", "_", " ", "_", "\t", "_", "\n", "_", "\r", "_", ".", "_", "/", "_", ":", "_").Replace(text)
	return strings.TrimSpace(text)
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
