package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// responsesMessagesRequest 是 Responses 请求直转 Anthropic Messages 时用到的字段。
// 只读取可表达的协议字段，SSE 和状态型 Responses 扩展由上层明确拒绝。
type responsesMessagesRequest struct {
	PreviousResponseID string              `json:"previous_response_id"`
	Conversation       json.RawMessage     `json:"conversation"`
	Background         bool                `json:"background"`
	Model              string              `json:"model"`
	Instructions       json.RawMessage     `json:"instructions"`
	Input              json.RawMessage     `json:"input"`
	MaxOutputTokens    *int                `json:"max_output_tokens"`
	Temperature        *float64            `json:"temperature"`
	TopP               *float64            `json:"top_p"`
	Stop               json.RawMessage     `json:"stop"`
	Stream             bool                `json:"stream"`
	Tools              []responsesTool     `json:"tools"`
	ToolChoice         json.RawMessage     `json:"tool_choice"`
	ParallelCalls      *bool               `json:"parallel_tool_calls"`
	Reasoning          *ResponsesReasoning `json:"reasoning"`
	Text               *struct {
		Format json.RawMessage `json:"format"`
	} `json:"text"`
}

// ResponsesToMessages 将 /v1/responses 请求直接转换为 Anthropic Messages 请求。
//
// 这是为 Responses 客户端提供 Messages 上游的直连路径，不经过 Chat 中间格式：
// 同一轮的并行 function_call 会合并成同一个 assistant turn，工具结果会合并成
// 同一个 user turn，避免 Anthropic 因连续消息和工具配对不合法而拒绝请求。
func ResponsesToMessages(body []byte) ([]byte, error) {
	converted, _, err := ResponsesToMessagesReport(body)
	return converted, err
}

// ResponsesToMessagesReport 额外返回无法在 Messages 中表达并已丢弃的工具。
// 与 Responses→Chat 的降级策略一致：函数工具保留，站点工具要可解释地报告。
func ResponsesToMessagesReport(body []byte) ([]byte, []string, error) {
	var request responsesMessagesRequest
	if err := json.Unmarshal(body, &request); err != nil || strings.TrimSpace(request.Model) == "" {
		return nil, nil, errors.New("messages: invalid Responses request (model required)")
	}
	if request.PreviousResponseID != "" || request.Background ||
		(len(request.Conversation) > 0 && string(request.Conversation) != "null") {
		return nil, nil, fmt.Errorf("%w: stored conversation and background execution require a native Responses upstream", ErrUnsupportedFeature)
	}
	if request.Reasoning != nil && request.Reasoning.Experimental.PersistentEnabled() {
		return nil, nil, fmt.Errorf("%w: persistent reasoning requires a native Responses upstream", ErrUnsupportedFeature)
	}
	if request.Text != nil && len(request.Text.Format) > 0 && string(bytes.TrimSpace(request.Text.Format)) != "null" {
		var format struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(request.Text.Format, &format) != nil || (format.Type != "" && format.Type != "text") {
			return nil, nil, fmt.Errorf("%w: structured Responses output requires a native Responses upstream", ErrUnsupportedFeature)
		}
	}

	var systemParts []string
	if text := responsesInstructionsText(request.Instructions); text != "" {
		systemParts = append(systemParts, text)
	}
	tools, dropped, toolNames, err := responsesToolsToAnthropic(request.Tools)
	if err != nil {
		return nil, nil, err
	}
	toolChoice, err := responsesToolChoiceToAnthropic(request.ToolChoice, toolNames, dropped)
	if err != nil {
		return nil, nil, err
	}
	if request.ParallelCalls != nil && !*request.ParallelCalls && len(tools) > 0 {
		choice, _ := toolChoice.(map[string]any)
		if choice == nil {
			choice = map[string]any{"type": "auto"}
		}
		// Anthropic 不允许 disable_parallel_tool_use 与 none 组合。
		if choice["type"] != "none" {
			choice["disable_parallel_tool_use"] = true
		}
		toolChoice = choice
	}

	messages, err := responsesInputToAnthropicMessages(request.Input, &systemParts)
	if err != nil {
		return nil, nil, err
	}
	if len(messages) == 0 {
		return nil, nil, errors.New("messages: input has no translatable content")
	}

	maxTokens := DefaultAnthropicMaxTokens
	if request.MaxOutputTokens != nil && *request.MaxOutputTokens > 0 {
		maxTokens = *request.MaxOutputTokens
	}
	outbound := map[string]any{
		"model":      request.Model,
		"messages":   messages,
		"max_tokens": maxTokens,
		"stream":     request.Stream,
	}
	if len(systemParts) > 0 {
		outbound["system"] = strings.Join(systemParts, "\n\n")
	}
	if request.Temperature != nil {
		outbound["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		outbound["top_p"] = *request.TopP
	}
	if stops := responsesStopSequences(request.Stop); len(stops) > 0 {
		outbound["stop_sequences"] = stops
	}
	if len(tools) > 0 {
		outbound["tools"] = tools
	}
	if toolChoice != nil && len(tools) > 0 {
		outbound["tool_choice"] = toolChoice
	}
	encoded, err := json.Marshal(outbound)
	if err != nil {
		return nil, nil, fmt.Errorf("messages: encode request: %w", err)
	}
	return encoded, dropped, nil
}

func responsesInstructionsText(raw json.RawMessage) string {
	if len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var parts []inputPart
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var builder strings.Builder
	for _, part := range parts {
		if part.Type == "input_text" || part.Type == "text" || part.Type == "output_text" {
			builder.WriteString(part.Text)
		}
	}
	return strings.TrimSpace(builder.String())
}

// responsesToolsToAnthropic 只保留 Messages 能表达的函数工具，并返回丢弃清单。
func responsesToolsToAnthropic(tools []responsesTool) ([]map[string]any, []string, map[string]bool, error) {
	out := make([]map[string]any, 0, len(tools))
	dropped := make([]string, 0)
	names := make(map[string]bool, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if tool.Type != "function" || name == "" {
			label := strings.TrimSpace(tool.Type)
			if label == "" {
				label = "unknown"
			}
			if name != "" {
				label += ":" + name
			}
			dropped = append(dropped, label)
			continue
		}
		schema := bytes.TrimSpace(tool.Parameters)
		if len(schema) == 0 || schema[0] != '{' {
			schema = []byte(`{"type":"object","properties":{}}`)
		}
		entry := map[string]any{
			"name":         name,
			"input_schema": json.RawMessage(schema),
		}
		if description := strings.TrimSpace(tool.Description); description != "" {
			entry["description"] = description
		}
		out = append(out, entry)
		names[name] = true
	}
	return out, dropped, names, nil
}

func responsesToolChoiceToAnthropic(raw json.RawMessage, names map[string]bool, dropped []string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var mode string
	if json.Unmarshal(trimmed, &mode) == nil {
		switch mode {
		case "auto":
			return map[string]any{"type": "auto"}, nil
		case "none":
			return map[string]any{"type": "none"}, nil
		case "required", "any":
			return map[string]any{"type": "any"}, nil
		default:
			return nil, fmt.Errorf("%w: unsupported Responses tool_choice %q", ErrUnsupportedFeature, mode)
		}
	}
	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &choice); err != nil {
		return nil, fmt.Errorf("%w: invalid Responses tool_choice", ErrUnsupportedFeature)
	}
	if choice.Type == "function" && strings.TrimSpace(choice.Name) != "" {
		if !names[choice.Name] {
			for _, label := range dropped {
				if strings.HasSuffix(label, ":"+choice.Name) {
					return nil, fmt.Errorf("%w: tool_choice forces a tool that Messages cannot express", ErrUnsupportedFeature)
				}
			}
			return nil, fmt.Errorf("%w: tool_choice names an unknown function %q", ErrUnsupportedFeature, choice.Name)
		}
		return map[string]any{"type": "tool", "name": choice.Name}, nil
	}
	return nil, fmt.Errorf("%w: unsupported Responses tool_choice", ErrUnsupportedFeature)
}

// anthropicMessageTurn 保留块数组，最后再压平普通文本，兼容严格的 Messages 上游。
type anthropicMessageTurn struct {
	role   string
	blocks []map[string]any
}

func appendAnthropicTurn(turns *[]anthropicMessageTurn, role string, blocks []map[string]any) {
	if len(blocks) == 0 {
		return
	}
	if len(*turns) > 0 && (*turns)[len(*turns)-1].role == role {
		(*turns)[len(*turns)-1].blocks = append((*turns)[len(*turns)-1].blocks, blocks...)
		return
	}
	*turns = append(*turns, anthropicMessageTurn{role: role, blocks: blocks})
}

func responsesInputToAnthropicMessages(raw json.RawMessage, systemParts *[]string) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, errors.New("messages: input is required")
	}
	var turns []anthropicMessageTurn
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, errors.New("messages: invalid string input")
		}
		appendAnthropicTurn(&turns, "user", []map[string]any{{"type": "text", "text": text}})
		return flattenAnthropicTurns(turns), nil
	}
	var items []inputItem
	if err := json.Unmarshal(trimmed, &items); err != nil || items == nil {
		return nil, errors.New("messages: invalid input array")
	}
	for _, item := range items {
		switch item.Type {
		case "message", "":
			role := strings.ToLower(strings.TrimSpace(item.Role))
			blocks, err := responsesContentToAnthropic(item.Content, role == "" || role == "user")
			if err != nil {
				return nil, err
			}
			switch role {
			case "system", "developer":
				var text strings.Builder
				for _, block := range blocks {
					if block["type"] == "text" {
						text.WriteString(block["text"].(string))
					}
				}
				if text.Len() > 0 {
					*systemParts = append(*systemParts, text.String())
				}
			case "assistant":
				appendAnthropicTurn(&turns, "assistant", blocks)
			case "user", "":
				appendAnthropicTurn(&turns, "user", blocks)
			case "tool", "function":
				if strings.TrimSpace(item.CallID) == "" {
					return nil, errors.New("messages: tool result is missing call_id")
				}
				appendAnthropicTurn(&turns, "user", []map[string]any{{
					"type":        "tool_result",
					"tool_use_id": item.CallID,
					"content":     blocksText(blocks),
				}})
			default:
				return nil, fmt.Errorf("%w: message role %q", ErrUnsupportedFeature, role)
			}
		case "function_call":
			name := strings.TrimSpace(item.Name)
			if name == "" {
				return nil, errors.New("messages: function_call is missing name")
			}
			id := strings.TrimSpace(item.CallID)
			if id == "" {
				id = "call_" + name
			}
			input, err := responsesToolArguments(item.Arguments, item.Output)
			if err != nil {
				return nil, err
			}
			appendAnthropicTurn(&turns, "assistant", []map[string]any{{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": json.RawMessage(input),
			}})
		case "function_call_output":
			if strings.TrimSpace(item.CallID) == "" {
				return nil, errors.New("messages: function_call_output is missing call_id")
			}
			output, err := responsesOutputText(item.Output)
			if err != nil {
				return nil, err
			}
			appendAnthropicTurn(&turns, "user", []map[string]any{{
				"type":        "tool_result",
				"tool_use_id": item.CallID,
				"content":     output,
			}})
		case "reasoning", "compaction":
			// Anthropic Messages 没有历史推理摘要的独立载体，输出由下一轮文本重放。
		case "item_reference", "custom_tool_call", "custom_tool_call_output", "computer_call", "web_search_call":
			return nil, fmt.Errorf("%w: Responses input item %q requires a native Responses upstream", ErrUnsupportedFeature, item.Type)
		default:
			return nil, fmt.Errorf("%w: Responses input item %q", ErrUnsupportedFeature, item.Type)
		}
	}
	return flattenAnthropicTurns(turns), nil
}

func flattenAnthropicTurns(turns []anthropicMessageTurn) []map[string]any {
	out := make([]map[string]any, 0, len(turns))
	for _, turn := range turns {
		content := any(turn.blocks)
		if allAnthropicBlocksText(turn.blocks) {
			content = blocksText(turn.blocks)
		}
		out = append(out, map[string]any{"role": turn.role, "content": content})
	}
	return out
}

func allAnthropicBlocksText(blocks []map[string]any) bool {
	for _, block := range blocks {
		if block["type"] != "text" {
			return false
		}
	}
	return true
}

func blocksText(blocks []map[string]any) string {
	var text strings.Builder
	for _, block := range blocks {
		if value, ok := block["text"].(string); ok {
			text.WriteString(value)
		}
	}
	return text.String()
}

func responsesContentToAnthropic(raw json.RawMessage, allowImage bool) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return []map[string]any{{"type": "text", "text": ""}}, nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		return []map[string]any{{"type": "text", "text": text}}, nil
	}
	var parts []inputPart
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil, fmt.Errorf("%w: invalid Responses message content", ErrUnsupportedFeature)
	}
	blocks := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "input_text", "text", "output_text":
			blocks = append(blocks, map[string]any{"type": "text", "text": part.Text})
		case "refusal":
			blocks = append(blocks, map[string]any{"type": "text", "text": part.Refusal})
		case "input_image":
			if !allowImage {
				return nil, fmt.Errorf("%w: images are only supported in user messages", ErrUnsupportedFeature)
			}
			image, err := responsesImageToAnthropic(part.ImageURL)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, map[string]any{"type": "image", "source": image})
		default:
			return nil, fmt.Errorf("%w: Responses content part %q", ErrUnsupportedFeature, part.Type)
		}
	}
	if len(blocks) == 0 {
		return []map[string]any{{"type": "text", "text": ""}}, nil
	}
	return blocks, nil
}

func responsesImageToAnthropic(raw string) (map[string]any, error) {
	if strings.HasPrefix(raw, "data:") {
		header, data, ok := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
		if !ok || !strings.Contains(header, ";base64") {
			return nil, fmt.Errorf("%w: malformed Responses image data URL", ErrUnsupportedFeature)
		}
		mediaType := strings.TrimSuffix(header, ";base64")
		if !isChatImageMediaType(mediaType) {
			return nil, fmt.Errorf("%w: unsupported image media type %q", ErrUnsupportedFeature, mediaType)
		}
		return map[string]any{"type": "base64", "media_type": mediaType, "data": data}, nil
	}
	if raw == "" {
		return nil, fmt.Errorf("%w: Responses image file IDs require a native upstream", ErrUnsupportedFeature)
	}
	return map[string]any{"type": "url", "url": raw}, nil
}

func responsesToolArguments(arguments *string, legacy json.RawMessage) (json.RawMessage, error) {
	raw := "{}"
	if arguments != nil {
		raw = strings.TrimSpace(*arguments)
	} else if len(legacy) > 0 {
		var legacyString string
		if json.Unmarshal(legacy, &legacyString) == nil {
			raw = strings.TrimSpace(legacyString)
		} else {
			raw = strings.TrimSpace(string(legacy))
		}
	}
	if raw == "" || raw == "null" {
		return json.RawMessage(`{}`), nil
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return nil, fmt.Errorf("%w: function arguments are not JSON", ErrUnsupportedFeature)
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, fmt.Errorf("%w: function arguments must be a JSON object", ErrUnsupportedFeature)
	}
	return json.RawMessage(raw), nil
}

func responsesOutputText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		return text, nil
	}
	var parts []inputPart
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return "", fmt.Errorf("%w: invalid function output", ErrUnsupportedFeature)
	}
	var builder strings.Builder
	for _, part := range parts {
		switch part.Type {
		case "input_text", "text", "output_text", "refusal":
			if part.Type == "refusal" {
				builder.WriteString(part.Refusal)
			} else {
				builder.WriteString(part.Text)
			}
		case "input_image":
			return "", fmt.Errorf("%w: image function output requires a native upstream", ErrUnsupportedFeature)
		default:
			return "", fmt.Errorf("%w: function output part %q", ErrUnsupportedFeature, part.Type)
		}
	}
	return builder.String(), nil
}

func responsesStopSequences(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var one string
	if json.Unmarshal(trimmed, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	if json.Unmarshal(trimmed, &many) == nil {
		return many
	}
	return nil
}

// AppendMessagesSystemPrompt 给直转后的 Messages 请求追加渠道系统提示词。
func AppendMessagesSystemPrompt(body []byte, prompt string) []byte {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return body
	}
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return body
	}
	if existing, ok := payload["system"].(string); ok && strings.TrimSpace(existing) != "" {
		if strings.Contains(existing, prompt) {
			return body
		}
		payload["system"] = existing + "\n\n" + prompt
	} else {
		payload["system"] = prompt
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return encoded
}

type messagesOutputResponse struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// MessagesToResponsesResponse 将 Anthropic Messages 非流式回答直接还原为 Responses。
func MessagesToResponsesResponse(body []byte) ([]byte, error) {
	var message messagesOutputResponse
	if err := json.Unmarshal(body, &message); err != nil {
		return nil, fmt.Errorf("messages: decode response: %w", err)
	}
	output := messagesContentToResponses(message.Content)
	if len(output) == 0 {
		output = append(output, messagesTextItem(""))
	}
	response := messagesResponseEnvelope(message, output)
	response["object"] = "response"
	response["status"] = "completed"
	if reason := messagesIncompleteReason(message.StopReason); reason != "" {
		response["status"] = "incomplete"
		response["incomplete_details"] = map[string]any{"reason": reason}
	}
	return json.Marshal(response)
}

func messagesContentToResponses(content []struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}) []any {
	output := make([]any, 0, len(content))
	var text strings.Builder
	flushText := func() {
		if text.Len() == 0 {
			return
		}
		output = append(output, messagesTextItem(text.String()))
		text.Reset()
	}
	for _, block := range content {
		switch block.Type {
		case "text", "":
			text.WriteString(block.Text)
		case "tool_use":
			flushText()
			output = append(output, map[string]any{
				"id":        block.ID,
				"call_id":   block.ID,
				"type":      "function_call",
				"name":      block.Name,
				"arguments": messagesToolArguments(block.Input),
				"status":    "completed",
			})
		case "thinking", "redacted_thinking", "server_tool_use", "web_search_tool_result":
			// Responses 没有 Anthropic 原生思考签名和服务器工具块的等价状态。
		default:
			if block.Text != "" {
				text.WriteString(block.Text)
			}
		}
	}
	flushText()
	return output
}

func messagesToolArguments(input json.RawMessage) string {
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 || string(trimmed) == "null" || trimmed[0] != '{' {
		return "{}"
	}
	return string(trimmed)
}

func messagesTextItem(text string) map[string]any {
	return map[string]any{
		"id":     "msg_" + hexString(randomIDBytes(12)),
		"type":   "message",
		"status": "completed",
		"role":   "assistant",
		"content": []any{map[string]any{
			"type": "output_text", "text": text, "annotations": []any{},
		}},
	}
}

func messagesResponseEnvelope(message messagesOutputResponse, output []any) map[string]any {
	id := strings.TrimSpace(message.ID)
	if id == "" {
		id = "msg_" + hexString(randomIDBytes(12))
	}
	if strings.HasPrefix(id, "msg_") {
		id = "resp_" + strings.TrimPrefix(id, "msg_")
	} else if !strings.HasPrefix(id, "resp_") {
		id = "resp_" + id
	}
	usage := messagesUsageToResponses(message.Usage)
	response := map[string]any{
		"id":         id,
		"created_at": nowUnix(),
		"model":      message.Model,
		"output":     output,
		"usage":      usage,
	}
	return response
}

func messagesUsageToResponses(usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}) map[string]any {
	input := usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	result := map[string]any{
		"input_tokens":  input,
		"output_tokens": usage.OutputTokens,
		"total_tokens":  input + usage.OutputTokens,
	}
	if usage.CacheReadInputTokens > 0 {
		result["input_tokens_details"] = map[string]any{"cached_tokens": usage.CacheReadInputTokens}
	}
	return result
}

func messagesIncompleteReason(stop string) string {
	switch stop {
	case "max_tokens":
		return "max_output_tokens"
	case "refusal":
		return "content_filter"
	default:
		return ""
	}
}

// MessagesToResponsesStream 将 Anthropic Messages SSE 直接转换成 Responses SSE。
// 每个 Anthropic 内容块都会映射成独立的 Responses output item；文本与工具事件
// 保持原始先后顺序，结束事件带完整 output 快照，供 Codex 重建工具轮次。
type MessagesToResponsesStream struct {
	streamSource
	frames sseFrameReader

	pending bytes.Buffer
	done    bool
	started bool

	responseID string
	model      string
	created    int64
	seq        int
	stopReason string
	usage      struct {
		input         int
		output        int
		cacheRead     int
		cacheCreation int
	}

	nextOutput int
	items      map[int]*messagesResponsesItem
	itemOrder  []*messagesResponsesItem
	blocks     map[int]*messagesResponsesItem
	streamErr  error
}

type messagesResponsesItem struct {
	kind        string
	outputIndex int
	itemID      string
	callID      string
	name        string
	text        strings.Builder
	args        strings.Builder
	complete    bool
}

func NewMessagesToResponsesStream(source io.ReadCloser) *MessagesToResponsesStream {
	return &MessagesToResponsesStream{
		streamSource: newStreamSource(source),
		frames:       newSSEFrameReader(source, true),
		created:      nowUnix(),
		items:        make(map[int]*messagesResponsesItem),
		blocks:       make(map[int]*messagesResponsesItem),
	}
}

func (s *MessagesToResponsesStream) Read(p []byte) (int, error) {
	if s.closed {
		return 0, io.EOF
	}
	if s.pending.Len() == 0 && s.done {
		if s.streamErr != nil {
			return 0, s.streamErr
		}
		return 0, io.EOF
	}
	for s.pending.Len() == 0 && !s.done {
		event, data, err := s.frames.next()
		if err == io.EOF {
			if len(s.pending.Bytes()) > 0 {
				break
			}
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		if err := s.handle(event, data); err != nil {
			return 0, err
		}
	}
	if s.pending.Len() == 0 {
		return 0, io.EOF
	}
	return s.pending.Read(p)
}

func (s *MessagesToResponsesStream) handle(event, data string) error {
	data = strings.TrimSpace(data)
	if data == "" {
		return nil
	}
	var frame struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
		Usage struct {
			OutputTokens             int `json:"output_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(data), &frame); err != nil {
		return fmt.Errorf("messages: decode stream event: %w", err)
	}
	if frame.Type != "" {
		event = frame.Type
	}
	switch event {
	case "message_start":
		if frame.Message.ID != "" {
			s.responseID = responseIDFromMessageID(frame.Message.ID)
		}
		if frame.Message.Model != "" {
			s.model = frame.Message.Model
		}
		s.usage.input = frame.Message.Usage.InputTokens
		s.usage.cacheRead = frame.Message.Usage.CacheReadInputTokens
		s.usage.cacheCreation = frame.Message.Usage.CacheCreationInputTokens
		s.preamble()
	case "content_block_start":
		s.startBlock(frame.Index, frame.ContentBlock.Type, frame.ContentBlock.ID, frame.ContentBlock.Text, frame.ContentBlock.Name, string(frame.ContentBlock.Input))
	case "content_block_delta":
		s.deltaBlock(frame.Index, frame.Delta.Type, frame.Delta.Text, frame.Delta.PartialJSON)
	case "content_block_stop":
		s.stopBlock(frame.Index)
	case "message_delta":
		if frame.Delta.Type == "" || strings.Contains(frame.Delta.Type, "stop") {
			// message_delta 的 stop_reason 在 delta 的另一个字段中，下面由 raw 解析。
		}
		var raw struct {
			Delta struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage struct {
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &raw) == nil {
			if raw.Delta.StopReason != "" {
				s.stopReason = raw.Delta.StopReason
			}
			if raw.Usage.OutputTokens > 0 {
				s.usage.output = raw.Usage.OutputTokens
			}
			if raw.Usage.CacheReadInputTokens > 0 {
				s.usage.cacheRead = raw.Usage.CacheReadInputTokens
			}
			if raw.Usage.CacheCreationInputTokens > 0 {
				s.usage.cacheCreation = raw.Usage.CacheCreationInputTokens
			}
		}
	case "message_stop":
		s.finish()
	case "error":
		s.fail(frame.Error.Type, frame.Error.Message, frame.Error.Code)
	default:
		// Anthropic ping 和未知事件的扩展字段不影响 Responses 客户端。
	}
	return nil
}

func responseIDFromMessageID(id string) string {
	if strings.HasPrefix(id, "msg_") {
		return "resp_" + strings.TrimPrefix(id, "msg_")
	}
	if strings.HasPrefix(id, "resp_") {
		return id
	}
	return "resp_" + id
}

func (s *MessagesToResponsesStream) preamble() {
	if s.started {
		return
	}
	s.started = true
	if s.responseID == "" {
		s.responseID = "resp_" + hexString(randomIDBytes(16))
	}
	if s.model == "" {
		s.model = "claude"
	}
	s.writeEvent("response.created", map[string]any{
		"type": "response.created", "sequence_number": s.nextSeq(),
		"response": map[string]any{
			"id": s.responseID, "object": "response", "created_at": s.created,
			"status": "in_progress", "model": s.model, "output": []any{},
		},
	})
	s.writeEvent("response.in_progress", map[string]any{
		"type": "response.in_progress", "sequence_number": s.nextSeq(),
		"response": map[string]any{
			"id": s.responseID, "object": "response", "created_at": s.created,
			"status": "in_progress", "model": s.model, "output": []any{},
		},
	})
}

func (s *MessagesToResponsesStream) startBlock(index int, blockType, id, text, name, input string) {
	switch blockType {
	case "text", "":
		item := s.newItem("message", "", "")
		s.blocks[index] = item
		if id != "" {
			item.itemID = id
		}
		s.writeEvent("response.output_item.added", map[string]any{
			"type": "response.output_item.added", "sequence_number": s.nextSeq(),
			"output_index": item.outputIndex,
			"item": map[string]any{
				"id": item.itemID, "type": "message", "status": "in_progress",
				"role": "assistant", "content": []any{},
			},
		})
		s.writeEvent("response.content_part.added", map[string]any{
			"type": "response.content_part.added", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
		})
	case "tool_use":
		if id == "" {
			id = "toolu_" + hexString(randomIDBytes(12))
		}
		item := s.newItem("function_call", id, name)
		s.blocks[index] = item
		s.writeEvent("response.output_item.added", map[string]any{
			"type": "response.output_item.added", "sequence_number": s.nextSeq(),
			"output_index": item.outputIndex,
			"item": map[string]any{
				"id": item.itemID, "type": "function_call", "status": "in_progress",
				"call_id": id, "name": name, "arguments": "",
			},
		})
		if args := messagesToolStartArguments(input); args != "" && args != "{}" {
			s.deltaBlock(index, "input_json", "", args)
		}
	}
}

func messagesToolStartArguments(input string) string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" || trimmed == "null" || trimmed[0] != '{' {
		return ""
	}
	return trimmed
}

func (s *MessagesToResponsesStream) newItem(kind, callID, name string) *messagesResponsesItem {
	item := &messagesResponsesItem{
		kind: kind, outputIndex: s.nextOutput, itemID: "msg_" + hexString(randomIDBytes(12)),
		callID: callID, name: name,
	}
	if kind == "function_call" {
		item.itemID = "fc_" + hexString(randomIDBytes(12))
	}
	s.nextOutput++
	s.items[item.outputIndex] = item
	s.itemOrder = append(s.itemOrder, item)
	return item
}

func (s *MessagesToResponsesStream) deltaBlock(index int, deltaType, text, partialJSON string) {
	item := s.blocks[index]
	if item == nil && (deltaType == "text_delta" || deltaType == "") && text != "" {
		// 兼容部分中转站省略 content_block_start，直接发送文本增量。
		s.startBlock(index, "text", "", "", "", "")
		item = s.blocks[index]
	}
	if item == nil {
		return
	}
	switch {
	case deltaType == "text_delta" || deltaType == "":
		if text == "" {
			return
		}
		item.text.WriteString(text)
		s.writeEvent("response.output_text.delta", map[string]any{
			"type": "response.output_text.delta", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "content_index": 0,
			"delta": text,
		})
	case deltaType == "input_json_delta" || deltaType == "input_json":
		if partialJSON == "" {
			return
		}
		item.args.WriteString(partialJSON)
		s.writeEvent("response.function_call_arguments.delta", map[string]any{
			"type": "response.function_call_arguments.delta", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "delta": partialJSON,
		})
	}
}

func (s *MessagesToResponsesStream) stopBlock(index int) {
	item := s.blocks[index]
	if item == nil || item.complete {
		return
	}
	item.complete = true
	switch item.kind {
	case "message":
		s.writeEvent("response.output_text.done", map[string]any{
			"type": "response.output_text.done", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "content_index": 0,
			"text": item.text.String(),
		})
		s.writeEvent("response.content_part.done", map[string]any{
			"type": "response.content_part.done", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": item.text.String(), "annotations": []any{}},
		})
	case "function_call":
		s.writeEvent("response.function_call_arguments.done", map[string]any{
			"type": "response.function_call_arguments.done", "sequence_number": s.nextSeq(),
			"item_id": item.itemID, "output_index": item.outputIndex, "arguments": item.args.String(),
		})
	}
	s.writeEvent("response.output_item.done", map[string]any{
		"type": "response.output_item.done", "sequence_number": s.nextSeq(),
		"output_index": item.outputIndex, "item": s.itemPayload(item),
	})
}

func (s *MessagesToResponsesStream) itemPayload(item *messagesResponsesItem) map[string]any {
	if item.kind == "function_call" {
		return map[string]any{
			"id": item.itemID, "type": "function_call", "status": "completed",
			"call_id": item.callID, "name": item.name, "arguments": item.args.String(),
		}
	}
	return map[string]any{
		"id": item.itemID, "type": "message", "status": "completed", "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": item.text.String(), "annotations": []any{}}},
	}
}

func (s *MessagesToResponsesStream) finish() {
	if s.done {
		return
	}
	s.preamble()
	if len(s.itemOrder) == 0 {
		item := s.newItem("message", "", "")
		s.writeEvent("response.output_item.done", map[string]any{
			"type": "response.output_item.done", "sequence_number": s.nextSeq(),
			"output_index": item.outputIndex, "item": s.itemPayload(item),
		})
	}
	output := make([]any, 0, len(s.itemOrder))
	for _, item := range s.itemOrder {
		if !item.complete {
			s.stopBlock(indexOfBlock(s.blocks, item))
		}
		output = append(output, s.itemPayload(item))
	}
	status, event := "completed", "response.completed"
	reason := messagesIncompleteReason(s.stopReason)
	if reason != "" {
		status, event = "incomplete", "response.incomplete"
	}
	usage := map[string]any{
		"input_tokens":  s.usage.input + s.usage.cacheRead + s.usage.cacheCreation,
		"output_tokens": s.usage.output,
		"total_tokens":  s.usage.input + s.usage.cacheRead + s.usage.cacheCreation + s.usage.output,
	}
	if s.usage.cacheRead > 0 {
		usage["input_tokens_details"] = map[string]any{"cached_tokens": s.usage.cacheRead}
	}
	response := map[string]any{
		"id": s.responseID, "object": "response", "created_at": s.created,
		"status": status, "model": s.model, "output": output, "usage": usage,
	}
	if status == "incomplete" {
		response["incomplete_details"] = map[string]any{"reason": reason}
	}
	s.writeEvent(event, map[string]any{
		"type": event, "sequence_number": s.nextSeq(), "response": response,
	})
	s.done = true
}

func indexOfBlock(blocks map[int]*messagesResponsesItem, target *messagesResponsesItem) int {
	for index, item := range blocks {
		if item == target {
			return index
		}
	}
	return -1
}

func (s *MessagesToResponsesStream) fail(errorType, message, code string) {
	if s.done {
		return
	}
	s.preamble()
	if message == "" {
		message = "upstream Messages stream failed"
	}
	if errorType == "" {
		errorType = "upstream_error"
	}
	s.writeEvent("response.failed", map[string]any{
		"type": "response.failed", "sequence_number": s.nextSeq(),
		"response": map[string]any{
			"id": s.responseID, "object": "response", "status": "failed", "model": s.model,
			"error": map[string]any{"type": errorType, "message": message, "code": code},
		},
	})
	s.done = true
	s.streamErr = errors.New("messages: upstream stream failed")
}

func (s *MessagesToResponsesStream) nextSeq() int {
	s.seq++
	return s.seq
}

func (s *MessagesToResponsesStream) writeEvent(event string, payload map[string]any) {
	if _, ok := payload["type"]; !ok {
		payload["type"] = event
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.pending.WriteString("event: ")
	s.pending.WriteString(event)
	s.pending.WriteString("\n")
	s.pending.WriteString("data: ")
	s.pending.Write(encoded)
	s.pending.WriteString("\n\n")
}
