package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/relay"
)

// 只识别上游明确拒绝缺少 call_id 的 Responses 请求。
func isMissingResponsesCallIDRejection(result *relay.Result) bool {
	if result == nil || result.Err != nil || result.StatusCode != http.StatusBadRequest {
		return false
	}
	message := strings.ToLower(upstreamErrorText(result))
	return strings.Contains(message, "function_call_output requires call_id on http requests")
}

// 只有上游明确在校验 input 时拒绝 original，才能用相同凭据重新提交。
func isResponsesImageDetailRejection(result *relay.Result) bool {
	if result == nil || result.Err != nil ||
		(result.StatusCode != http.StatusBadRequest && result.StatusCode != http.StatusUnprocessableEntity) {
		return false
	}
	const invalidDetail = "value error, 'original' is not a valid imagedetail"
	if strings.Contains(strings.ToLower(upstreamErrorText(result)), "input: "+invalidDetail) {
		return true
	}
	// FastAPI 也可能把字段路径和校验消息放在不同的字段中。
	var validation struct {
		Detail []struct {
			Location []json.RawMessage `json:"loc"`
			Message  string            `json:"msg"`
		} `json:"detail"`
	}
	if json.Unmarshal(bufferedErrorBody(result), &validation) != nil {
		return false
	}
	for _, issue := range validation.Detail {
		loc := issue.Location
		if len(loc) > 0 && string(loc[0]) == `"body"` {
			loc = loc[1:]
		}
		if len(loc) > 0 && string(loc[0]) == `"input"` && strings.EqualFold(issue.Message, invalidDetail) {
			return true
		}
	}
	return false
}

// 只替换 Responses 消息和工具输出的图片精度，保留原图和其他输入。
func downgradeResponsesImageDetail(body []byte) []byte {
	if jsonHasDuplicateKeys(body) {
		return nil
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil {
		return nil
	}
	input, changed := rewriteResponsesImageArray(document["input"], func(item map[string]json.RawMessage) bool {
		switch string(item["type"]) {
		case `"input_image"`:
			return downgradeInputImage(item)
		case `"message"`, "":
			if len(item["role"]) == 0 {
				return false
			}
			return downgradeImageParts(item, "content")
		case `"function_call_output"`, `"custom_tool_call_output"`:
			return downgradeImageParts(item, "output")
		default:
			return false
		}
	})
	if !changed {
		return nil
	}
	document["input"] = input
	repaired, _ := json.Marshal(document)
	return repaired
}

func downgradeImageParts(item map[string]json.RawMessage, field string) bool {
	parts, changed := rewriteResponsesImageArray(item[field], downgradeInputImage)
	if changed {
		item[field] = parts
	}
	return changed
}

func downgradeInputImage(item map[string]json.RawMessage) bool {
	if string(item["type"]) != `"input_image"` || string(item["detail"]) != `"original"` {
		return false
	}
	item["detail"] = json.RawMessage(`"high"`)
	return true
}

// 用 RawMessage 保留未修改的字段及其数字精度。
func rewriteResponsesImageArray(raw json.RawMessage, rewrite func(map[string]json.RawMessage) bool) (json.RawMessage, bool) {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	changed := false
	for i, entry := range items {
		var item map[string]json.RawMessage
		if json.Unmarshal(entry, &item) != nil || !rewrite(item) {
			continue
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, false
		}
		items[i] = encoded
		changed = true
	}
	if !changed {
		return nil, false
	}
	encoded, err := json.Marshal(items)
	return encoded, err == nil
}

// 在 HTTP Responses 请求中，把 Codex 自动附带的孤立上下文改成普通用户消息。
func normalizeCodexResponsesContext(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte(`"function_call_output"`)) || jsonHasDuplicateKeys(body) {
		return nil, false
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil {
		return nil, false
	}
	var request struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &request) != nil {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(request.Input, &items) != nil || len(items) == 0 {
		return nil, false
	}
	kept := make([]json.RawMessage, 0, len(items))
	repairedOutput := false
	for _, raw := range items {
		var item struct {
			Type      string          `json:"type"`
			Namespace string          `json:"namespace"`
			Name      string          `json:"name"`
			CallID    json.RawMessage `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "function_call_output" && missingCallID(item.CallID) {
			var output string
			if len(item.Output) == 0 || string(item.Output) == "null" || json.Unmarshal(item.Output, &output) != nil ||
				!isCodexStandaloneContext(item.Namespace, item.Name, output) {
				// 不能猜测其他工具结果属于哪个调用，也不能只修一部分孤儿结果。
				return nil, false
			}
			replacement, err := codexStandaloneContextMessage(item.Namespace, item.Name, output)
			if err != nil {
				return nil, false
			}
			kept = append(kept, replacement)
			repairedOutput = true
			continue
		}
		kept = append(kept, raw)
	}
	if !repairedOutput {
		return nil, false
	}
	input, err := json.Marshal(kept)
	if err != nil {
		return nil, false
	}
	document["input"] = input
	repaired, err := json.Marshal(document)
	if err != nil {
		return nil, false
	}
	return repaired, true
}

// 移除 store:false 请求中输出项的历史存储 id，保留实际重放内容。
// Responses 输出项 id 属于生成它的上游；跨渠道后另一个上游无法解析，
// 会把它当成缺失的存储项。item_reference 的全部语义都在 id 上，必须跳过。
func normalizeStatelessResponsesItemIDs(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte(`"store"`)) || !bytes.Contains(body, []byte(`"id"`)) ||
		jsonHasDuplicateKeys(body) {
		return nil, false
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil {
		return nil, false
	}
	store, hasStore := document["store"]
	if !hasStore {
		return nil, false
	}
	var stateless bool
	if json.Unmarshal(store, &stateless) != nil || stateless {
		return nil, false
	}
	var state struct {
		PreviousResponseID string                      `json:"previous_response_id"`
		Conversation       json.RawMessage             `json:"conversation"`
		Background         bool                        `json:"background"`
		Reasoning          adapters.ResponsesReasoning `json:"reasoning"`
	}
	if json.Unmarshal(body, &state) != nil ||
		state.PreviousResponseID != "" || nonNull(state.Conversation) || state.Background || state.Reasoning.Experimental.PersistentEnabled() {
		return nil, false
	}
	input, hasInput := document["input"]
	if !hasInput || len(input) == 0 || input[0] != '[' {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(input, &items) != nil || len(items) == 0 {
		return nil, false
	}

	normalized := make([]json.RawMessage, 0, len(items))
	changed := false
	for _, raw := range items {
		var item map[string]json.RawMessage
		if json.Unmarshal(raw, &item) != nil || item == nil {
			return nil, false
		}
		idRaw, hasID := item["id"]
		if !hasID {
			normalized = append(normalized, raw)
			continue
		}
		var id string
		if json.Unmarshal(idRaw, &id) != nil || strings.TrimSpace(id) == "" {
			normalized = append(normalized, raw)
			continue
		}
		var itemType string
		_ = json.Unmarshal(item["type"], &itemType)
		if itemType == "item_reference" || !hasResponsesReplayPayload(item) {
			return nil, false
		}
		delete(item, "id")
		repaired, err := json.Marshal(item)
		if err != nil {
			return nil, false
		}
		normalized = append(normalized, repaired)
		changed = true
	}
	if !changed {
		return nil, false
	}
	encodedInput, err := json.Marshal(normalized)
	if err != nil {
		return nil, false
	}
	document["input"] = encodedInput
	repaired, err := json.Marshal(document)
	if err != nil {
		return nil, false
	}
	return repaired, true
}

// hasResponsesReplayPayload 确认输出项自带重放内容，避免把纯 id 引用误删成空对象。
func hasResponsesReplayPayload(item map[string]json.RawMessage) bool {
	for _, name := range [...]string{
		"content", "output", "arguments", "input", "result", "summary",
		"encrypted_content", "tools", "action",
	} {
		raw, ok := item[name]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		// 空参数调用和空输出结果仍是完整重放内容，不能因为字段值为空而
		// 放弃整个无状态历史的清洗。
		if name == "arguments" || name == "output" || name == "input" || name == "result" ||
			(string(raw) != `""` && string(raw) != "[]" && string(raw) != "{}") {
			return true
		}
	}
	return false
}

// 保留上下文内容和来源名称，避免把无关联的工具输出直接丢弃。
func codexStandaloneContextMessage(namespace, name, output string) (json.RawMessage, error) {
	tag := "external_" + name
	switch {
	case namespace == "agent" && (name == "goal_objective" || name == "proposed_plan"):
		tag = "codex_" + name
	case namespace == "codex_app":
		tag = namespace + "_" + name
	}
	padding := ""
	if strings.HasPrefix(name, "codex_apps_") {
		padding = "\n"
	}
	message := struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}{Type: "message", Role: "user"}
	message.Content = append(message.Content, struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{
		Type: "input_text",
		Text: "<" + tag + ">" + padding + output + padding + "</" + tag + ">",
	})
	return json.Marshal(message)
}

// 判断工具结果是否缺少可用的调用编号。
func missingCallID(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var callID string
	return json.Unmarshal(raw, &callID) != nil || strings.TrimSpace(callID) == ""
}

// 只接受已知的 Codex 独立上下文名称，不改写普通工具结果。
func isCodexStandaloneContext(namespace, name, output string) bool {
	switch namespace {
	case "agent":
		switch name {
		case "browser_info", "browser_tabs", "terminal_info", "goal_objective", "untrusted_context", "ide_context":
			return strings.TrimSpace(output) != ""
		case "untrusted_content":
			return true
		case "proposed_plan", "codex_apps_open_page":
			return output != ""
		default:
			return isCodexSelectedPageToolName(name) && output != ""
		}
	case "codex_app":
		return (name == "create_thread" || name == "send_message_to_thread") && output != ""
	default:
		return false
	}
}

// 校验 Codex 页面快照的规范分段名称。
func isCodexSelectedPageToolName(name string) bool {
	const prefix = "codex_apps_selected_page_part_"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(name, prefix), "_of_")
	if len(parts) != 2 {
		return false
	}
	part, partErr := strconv.Atoi(parts[0])
	total, totalErr := strconv.Atoi(parts[1])
	return partErr == nil && totalErr == nil && part > 0 && total >= part
}

// 只要输入含重复对象键或格式错误，就跳过规范化以免改错调用方数据。
func jsonHasDuplicateKeys(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := inspectJSONValue(decoder); err != nil {
		return true
	}
	_, err := decoder.Token()
	return err != io.EOF
}

// tool_choice 没有任何可选工具时是无效的空选：严格上游会整单拒绝。payload
// 规则剥掉 tools、或客户端只留选择器都会造成这种悬空，发送前丢弃它。
func dropDanglingResponsesToolChoice(body []byte) []byte {
	if !bytes.Contains(body, []byte(`"tool_choice"`)) {
		return nil
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil {
		return nil
	}
	choice, has := document["tool_choice"]
	if !has || len(choice) == 0 || string(choice) == "null" {
		return nil
	}
	if tools, hasTools := document["tools"]; hasTools && len(tools) > 0 && string(tools) != "null" {
		var items []json.RawMessage
		if json.Unmarshal(tools, &items) == nil && len(items) > 0 {
			return nil
		}
	}
	delete(document, "tool_choice")
	repaired, err := json.Marshal(document)
	if err != nil {
		return nil
	}
	return repaired
}

// 递归检查 JSON 对象键，避免 map 解码掩盖重复的 input 或 call_id。
func inspectJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		keys := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("invalid JSON object key")
			}
			if _, exists := keys[key]; exists {
				return fmt.Errorf("duplicate JSON object key")
			}
			keys[key] = struct{}{}
			if err := inspectJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("invalid JSON object")
		}
	case '[':
		for decoder.More() {
			if err := inspectJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("invalid JSON array")
		}
	default:
		return fmt.Errorf("invalid JSON delimiter")
	}
	return nil
}
