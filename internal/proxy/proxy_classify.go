// Package proxy orchestrates routing, retries, upstream relay, and attempt logs.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
)

// upstreamRequestID reads the upstream x-request-id header for the attempt.
// A nil result header (adapter-local failures) yields an empty string.
func upstreamRequestID(result *relay.Result) string {
	if result == nil || result.Header == nil {
		return ""
	}
	return strings.TrimSpace(result.Header.Get("X-Request-Id"))
}

// classifyForChannel is classify plus the channel's retry_config: custom
// status codes and error-text patterns can make a non-default failure
// retryable (or keep a default one retryable).
func adapterErrorStatus(err error, fallback int) int {
	switch {
	case errors.Is(err, adapters.ErrUnsupportedPath), errors.Is(err, adapters.ErrUnsupportedFeature):
		return http.StatusNotImplemented
	case errors.Is(err, adapters.ErrContentBlocked):
		return http.StatusBadRequest
	default:
		return fallback
	}
}

func adapterErrorCategory(err error) string {
	switch {
	case errors.Is(err, adapters.ErrInvalidURL):
		return "invalid_url"
	case errors.Is(err, adapters.ErrUnsupportedPath):
		return "unsupported_path"
	case errors.Is(err, adapters.ErrUnsupportedFeature):
		return "unsupported_feature"
	case errors.Is(err, adapters.ErrContentBlocked):
		return "content_blocked"
	case errors.Is(err, adapters.ErrResponseTranslation):
		return "protocol_translation"
	default:
		return "adapter_request"
	}
}

func isAdapterError(err error) bool {
	return errors.Is(err, adapters.ErrInvalidURL) ||
		errors.Is(err, adapters.ErrUnsupportedPath) ||
		errors.Is(err, adapters.ErrUnsupportedFeature) ||
		errors.Is(err, adapters.ErrContentBlocked) ||
		errors.Is(err, adapters.ErrResponseTranslation)
}

// isLocalFailure identifies errors produced by gateway-side validation or
// response shaping. They must not poison upstream key/channel health metrics.
func isLocalFailure(err error) bool {
	return isAdapterError(err) || errors.Is(err, ErrResponseTooLarge)
}

func classifyForChannel(result *relay.Result, cfg domain.RetryConfig) (string, bool) {
	if result.Err != nil {
		if errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded) {
			return "cancelled", false
		}
		switch {
		case errors.Is(result.Err, ErrResponseTooLarge):
			return "response_too_large", false
		case errors.Is(result.Err, ErrEmptyCompletion):
			return "empty_response", true
		case errors.Is(result.Err, adapters.ErrInvalidURL):
			return "invalid_url", false
		case errors.Is(result.Err, adapters.ErrUnsupportedPath):
			return "unsupported_path", false
		case errors.Is(result.Err, adapters.ErrUnsupportedFeature):
			return "unsupported_feature", false
		case errors.Is(result.Err, adapters.ErrContentBlocked):
			return "content_blocked", false
		case errors.Is(result.Err, adapters.ErrResponseTranslation):
			return "protocol_translation", false
		}
		// Transport errors stay retryable; patterns may add text-matched cases.
		if isRetryableForChannel(0, result.Err.Error(), cfg) {
			return "transport", true
		}
		return "transport", true
	}
	category := fmt.Sprintf("upstream_status_%d", result.StatusCode)
	if isRetryableForChannel(result.StatusCode, upstreamErrorText(result), cfg) {
		return category, true
	}
	return category, false
}

// modelNotFoundText returns the error text used for model-not-found
// detection: the OpenAI-style error.code (e.g. model_not_found) joined with
// the message, so both structured codes and free-text messages match.
func modelNotFoundText(result *relay.Result) string {
	if result == nil || result.Body == nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(result.Body, 64<<10))
	_ = result.Body.Close()
	result.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	if payload.Error.Code != "" {
		return payload.Error.Code + " " + payload.Error.Message
	}
	if payload.Error.Message != "" {
		return payload.Error.Message
	}
	return payload.Message
}

// 仅把无状态输入结构拒绝协商为 Chat；存储会话与文件引用保留给原生 Responses 渠道。
func (s *Service) responsesInputFallback(req Request, channelID int64, result *relay.Result) bool {
	if result == nil || result.Err != nil || result.StatusCode != http.StatusBadRequest || req.Method != http.MethodPost {
		return false
	}
	text := modelNotFoundText(result)
	if !strings.Contains(strings.ToLower(text), "input: data did not match any variant of untagged enum responseinput") {
		return false
	}
	if replayRiskForRequest(req) == accountRequest {
		return false
	}
	rule, err := s.db.ErrorRule.MatchErrorRule(result.StatusCode, text, req.Model, channelID)
	if err != nil || (rule != nil && rule.Action != store.ErrorRuleIgnoreMonitor && rule.Action != store.ErrorRuleFailover) {
		return false
	}
	var body struct {
		PreviousResponseID string          `json:"previous_response_id"`
		Conversation       json.RawMessage `json:"conversation"`
		Background         bool            `json:"background"`
		Input              json.RawMessage `json:"input"`
	}
	if json.Unmarshal(req.Body, &body) != nil || body.PreviousResponseID != "" || body.Background ||
		(len(body.Conversation) > 0 && string(body.Conversation) != "null") || len(body.Input) == 0 {
		return false
	}
	if body.Input[0] == '"' {
		return true
	}
	var items []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(body.Input, &items) != nil || len(items) == 0 {
		return false
	}
	for _, item := range items {
		if item.Type == "item_reference" {
			return false
		}
		for _, raw := range [...]json.RawMessage{item.Content, item.Output} {
			if len(raw) == 0 || raw[0] != '[' {
				continue
			}
			var parts []struct {
				FileID string `json:"file_id"`
			}
			if json.Unmarshal(raw, &parts) != nil {
				return false
			}
			for _, part := range parts {
				if part.FileID != "" {
					return false
				}
			}
		}
	}
	return true
}

// Responses 字段被上游明确判定为当前平台不支持时，属于发送前的协议形状
// 拒绝；当请求本身可无损转为 Chat 时，应在同一渠道改走 Chat 兼容路径。
func responsesUnsupportedFieldRefusal(result *relay.Result) bool {
	if result == nil || result.Err != nil || result.StatusCode != http.StatusBadRequest {
		return false
	}
	text := strings.ToLower(modelNotFoundText(result))
	return strings.Contains(text, "prompt_cache_key") &&
		(strings.Contains(text, "unsupported platform state") ||
			strings.Contains(text, "unsupported platform") ||
			strings.Contains(text, "not supported"))
}

// 仅把上游明确拒绝 Responses 工具类型的无状态请求协商为 Chat。
func (s *Service) responsesToolVariantFallback(req Request, body []byte, channelID int64, result *relay.Result) bool {
	if result == nil || result.Err != nil || req.Method != http.MethodPost ||
		normalizedRelayPath(req.OpenAIPath) != "responses" ||
		(result.StatusCode != http.StatusBadRequest && result.StatusCode != http.StatusUnprocessableEntity) {
		return false
	}
	text := modelNotFoundText(result)
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "tools[") || !strings.Contains(lower, "]: unknown variant") ||
		!strings.Contains(lower, "expected one of") {
		return false
	}
	fallbackReq := req
	fallbackReq.Body = body
	if replayRiskForRequest(fallbackReq) == accountRequest {
		return false
	}
	_, dropped, err := adapters.ResponsesToChatReport(body)
	if err != nil || len(dropped) == 0 {
		return false
	}
	rule, err := s.db.ErrorRule.MatchErrorRule(result.StatusCode, text, req.Model, channelID)
	return err == nil && (rule == nil ||
		rule.Action == store.ErrorRuleIgnoreMonitor || rule.Action == store.ErrorRuleFailover)
}

// 仅把上游明确拒绝语法约束 custom 工具的请求标记为可跨渠道重放：
// 这是发送前的形状拒绝，原始 Responses 请求没有被执行，原样换渠道是安全的。
func (s *Service) responsesGrammarToolReplayable(req Request, channelID int64, result *relay.Result) bool {
	if result == nil || result.Err != nil || req.Method != http.MethodPost ||
		normalizedRelayPath(req.OpenAIPath) != "responses" ||
		(result.StatusCode != http.StatusBadRequest && result.StatusCode != http.StatusUnprocessableEntity) {
		return false
	}
	text := modelNotFoundText(result)
	if !strings.Contains(strings.ToLower(text), "custom tools are not supported") {
		return false
	}
	if replayRiskForRequest(req) == accountRequest {
		return false
	}
	var doc struct {
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
	}
	if json.Unmarshal(req.Body, &doc) != nil {
		return false
	}
	hasCustomTool := false
	for _, tool := range doc.Tools {
		if tool.Type == "custom" {
			hasCustomTool = true
			break
		}
	}
	if !hasCustomTool {
		return false
	}
	rule, err := s.db.ErrorRule.MatchErrorRule(result.StatusCode, text, req.Model, channelID)
	return err == nil && (rule == nil ||
		rule.Action == store.ErrorRuleIgnoreMonitor || rule.Action == store.ErrorRuleFailover)
}

// isModelNotFoundError reports whether the upstream said this model does not
// exist (OpenAI code/type identifiers plus common message shapes). Mirror of
// the identifiers used by CLIProxyAPI's isModelNotFoundIdentifier: codes like
// model_not_found / unknown_model / model_does_not_exist and messages like
// "no such model X" / "unknown model X".
func isModelNotFoundError(status int, text string) bool {
	if status < 400 || status > 499 {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	normalized := strings.NewReplacer("-", "_", " ", "_").Replace(lower)
	for _, marker := range []string{
		"model_not_found", "model_not_found_error", "unknown_model",
		"model_does_not_exist", "model_not_exist",
	} {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	for _, prefix := range []string{"no such model", "unknown model"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// upstreamErrorText extracts the upstream error message from a non-2xx relay
// result body (OpenAI-style {error:{message}}), for error-pattern matching.
// The body is restored after reading so the client still receives it.
func upstreamErrorText(result *relay.Result) string {
	raw := bufferedErrorBody(result)
	if len(raw) == 0 {
		return ""
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
		Code    string `json:"code"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return string(raw)
	}
	parts := make([]string, 0, 4)
	for _, value := range []string{
		payload.Error.Code, payload.Error.Type, payload.Error.Message,
		payload.Code, payload.Type, payload.Message,
	} {
		value = strings.TrimSpace(value)
		if value != "" {
			parts = append(parts, value)
		}
	}
	if len(parts) == 0 {
		return string(raw)
	}
	return strings.Join(parts, " ")
}

// 限量读取并还原错误正文，供结构化拒绝判断和既有文本分类共同使用。
func bufferedErrorBody(result *relay.Result) []byte {
	if result == nil || result.Body == nil || result.StatusCode >= 200 && result.StatusCode < 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(result.Body, 64<<10))
	// Close the live upstream body before swapping in the replay buffer so the
	// connection returns to the pool.
	_ = result.Body.Close()
	// Restore the body for downstream consumers.
	result.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return raw
}

func isRetryableStatus(status int) bool {
	// AxonHub default set: 429 (rate limit) and 5xx (transient upstream
	// failures) are retryable. Other 4xx are NOT retried by default — a bad
	// request (auth, missing model, malformed payload) will not heal by
	// failing over. Channels can opt into additional codes/patterns via
	// retry_config.
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		// Cloudflare origin-down / overload codes.
		528, 529, 530:
		return true
	default:
		return status >= 500 && status < 600
	}
}

// isRetryableForChannel adds the channel's retry_config on top of the
// global default set (mirrors AxonHub retry.go): custom status codes and
// error-message patterns (substring or regex). Regex patterns arrive
// pre-compiled from ParseRetryConfig; nil entries are skipped.
func isRetryableForChannel(status int, errMsg string, cfg domain.RetryConfig) bool {
	if isRetryableStatus(status) {
		return true
	}
	for _, code := range cfg.StatusCodes {
		if code == status {
			return true
		}
	}
	if errMsg == "" {
		return false
	}
	for i, pattern := range cfg.ErrorPatterns {
		if pattern.Pattern == "" {
			continue
		}
		if pattern.Regex {
			compiled := cfg.CompiledPatterns()
			if i < len(compiled) && compiled[i] != nil && compiled[i].MatchString(errMsg) {
				return true
			}
			continue
		}
		if strings.Contains(errMsg, pattern.Pattern) {
			return true
		}
	}
	return false
}

// retryAfterCooldown extends the base cool-down with the upstream's Retry-After
// header when present (whole seconds or an HTTP-date). It never shrinks the base.
func retryAfterCooldown(header http.Header, now time.Time, base time.Duration) time.Duration {
	if header == nil {
		return base
	}
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return base
	}
	var penalty time.Duration
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		penalty = time.Duration(seconds) * time.Second
	} else if when, err := http.ParseTime(value); err == nil {
		penalty = when.Sub(now)
	}
	if penalty > base {
		return penalty
	}
	return base
}
