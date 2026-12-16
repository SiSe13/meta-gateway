package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Responses 可以在 response.created 之后继续发送 SSE 注释保活。只看字节间隔
// 会让这种流无限续命，客户端最终可能等一小时只收到一个空的结束事件。
// 十分钟内没有任何实际响应事件时终止，给慢模型留出推理时间，同时避免把
// 只有心跳的连接当成正常生成。
const responsesStreamNoProgressTimeout = 10 * time.Minute

// 单帧异常大时不阻断透传；停止语义守护并交回普通字节级超时处理。
const maxResponsesGuardFrameBytes = 256 * 1024

var (
	errResponsesStreamNoProgress = errors.New("upstream Responses stream made no semantic progress")
	errResponsesStreamEmpty      = errors.New("upstream Responses stream completed without usable output")
	errResponsesStreamFailed     = errors.New("upstream Responses stream reported failure")
	errResponsesStreamNoTerminal = errors.New("upstream Responses stream ended without a terminal event")
)

// responsesBodyIsSSE 根据 Content-Type 或首段内容识别 Responses SSE。
func responsesBodyIsSSE(header map[string][]string, prefix []byte) bool {
	if contentType := strings.ToLower(strings.Join(header["Content-Type"], "")); strings.Contains(contentType, "text/event-stream") {
		return true
	}
	trimmed := bytes.TrimSpace(prefix)
	return bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte(":"))
}

// responsesStreamGuard 只守护 Responses 的原生事件语义，不改变正常帧。
// 它保留事件顺序，并在异常终止时先发送 response.failed，再向 relay 返回读错误。
type responsesStreamGuard struct {
	io.ReadCloser
	timeout time.Duration

	once     sync.Once
	closeErr error

	input  []byte
	output bytes.Buffer
	readCh chan streamReadResult
	buffer []byte

	progressTimer *time.Timer
	readErr       error

	terminalSeen bool
	outputSeen   bool
	disabled     bool
	responseID   string
	lastSeq      int
}

// Read 逐帧透传 SSE，并在语义超时或异常结束时追加失败终态。
func (g *responsesStreamGuard) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if g.output.Len() > 0 {
			return g.drain(p), nil
		}
		if g.readErr != nil {
			return 0, g.readErr
		}
		if !g.disabled && !g.terminalSeen && g.timeout > 0 && g.progressTimer == nil {
			g.progressTimer = time.NewTimer(g.timeout)
		}
		g.startRead()

		var timerC <-chan time.Time
		if g.progressTimer != nil && !g.terminalSeen {
			timerC = g.progressTimer.C
		}
		select {
		case outcome := <-g.readCh:
			if outcome.n > 0 {
				g.consumeInput(g.buffer[:outcome.n])
			}
			if outcome.err != nil {
				g.finishInput(outcome.err)
			}
		case <-timerC:
			g.failStream("upstream_stream_stalled", "upstream stream stopped after response metadata; no model progress arrived before the timeout", errResponsesStreamNoProgress)
			_ = g.Close()
		}

		if g.output.Len() > 0 {
			return g.drain(p), nil
		}
		if g.readErr != nil {
			return 0, g.readErr
		}
	}
}

// startRead 在后台读取一次上游数据，使 Read 能同时等待语义进展计时器。
func (g *responsesStreamGuard) startRead() {
	if g.readCh == nil {
		g.readCh = make(chan streamReadResult, 1)
	}
	g.buffer = make([]byte, 32*1024)
	go func(buffer []byte) {
		n, err := g.ReadCloser.Read(buffer)
		g.readCh <- streamReadResult{n: n, err: err}
	}(g.buffer)
}

// drain 将已经处理好的完整 SSE 帧交给调用方。
func (g *responsesStreamGuard) drain(p []byte) int {
	n, _ := g.output.Read(p)
	return n
}

// finishInput 把 EOF 或读错误转换成带客户诊断的终止状态。
func (g *responsesStreamGuard) finishInput(err error) {
	if g.readErr != nil {
		return
	}
	if g.terminalSeen || g.disabled {
		// 合法终态已经交付，后续连接关闭不再改变本次响应结果。
		g.readErr = io.EOF
		return
	}
	if errors.Is(err, io.EOF) {
		g.failStream("upstream_stream_incomplete", "upstream closed the response stream before response.completed", fmt.Errorf("%w: %w", errResponsesStreamNoTerminal, io.ErrUnexpectedEOF))
		return
	}
	g.failStream("upstream_stream_interrupted", err.Error(), fmt.Errorf("proxy: upstream Responses stream interrupted: %w", err))
}

// consumeInput 从任意网络分块中拼出完整 SSE 帧，仅对完整帧做语义判断。
func (g *responsesStreamGuard) consumeInput(data []byte) {
	g.input = append(g.input, data...)
	for {
		frame, delimiter, ok := nextSSEFrame(g.input)
		if !ok {
			break
		}
		if replacement := g.consumeFrame(frame); replacement != nil {
			g.output.Write(replacement)
		} else {
			g.output.Write(frame)
		}
		g.output.Write(delimiter)
		g.input = g.input[len(frame)+len(delimiter):]
		if g.readErr != nil {
			break
		}
	}
	if len(g.input) > maxResponsesGuardFrameBytes {
		// 不认识的超长帧可能是自定义协议；原样放行并由字节级超时兜底。
		g.disableGuard()
		g.output.Write(g.input)
		g.input = nil
	}
}

// nextSSEFrame 返回缓冲区中最早的完整 SSE 帧及其原始分隔符。
func nextSSEFrame(data []byte) (frame, delimiter []byte, ok bool) {
	lf := bytes.Index(data, []byte("\n\n"))
	crlf := bytes.Index(data, []byte("\r\n\r\n"))
	switch {
	case lf < 0 && crlf < 0:
		return nil, nil, false
	case crlf >= 0 && (lf < 0 || crlf < lf):
		return data[:crlf], data[crlf : crlf+4], true
	default:
		return data[:lf], data[lf : lf+2], true
	}
}

// consumeFrame 判断一帧是否代表真实进展，并决定是否替换为空响应失败事件。
func (g *responsesStreamGuard) consumeFrame(frame []byte) []byte {
	var eventName string
	var dataLines [][]byte
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch {
		case bytes.HasPrefix(line, []byte("event:")):
			eventName = strings.TrimSpace(string(line[len("event:"):]))
		case bytes.HasPrefix(line, []byte("data:")):
			dataLines = append(dataLines, bytes.TrimSpace(line[len("data:"):]))
		}
	}
	payload := bytes.Join(dataLines, []byte("\n"))
	if len(payload) == 0 {
		return nil
	}
	if bytes.Equal(payload, []byte("[DONE]")) {
		g.terminalSeen = true
		if !g.outputSeen {
			g.readErr = errResponsesStreamEmpty
			return g.failureFrame("upstream_empty_response", "upstream completed without a usable output item")
		}
		g.stopProgressTimer()
		return nil
	}

	var event map[string]any
	if err := json.Unmarshal(payload, &event); err != nil {
		// 不认识的流格式按有进展处理，避免破坏自定义兼容端点。
		g.disableGuard()
		return nil
	}
	eventType, _ := event["type"].(string)
	if eventType == "" {
		eventType = eventName
	}
	g.recordEventMeta(event)
	switch eventType {
	case "response.created", "response.in_progress", "response.queued", "response.usage", "response.usage.delta":
		return nil
	case "response.completed":
		g.terminalSeen = true
		if !g.completedResponseHasOutput(event) {
			g.readErr = errResponsesStreamEmpty
			return g.failureFrameFromEvent(event, "upstream_empty_response", "upstream completed without a usable output item")
		}
		g.stopProgressTimer()
	case "response.failed":
		g.terminalSeen = true
		g.readErr = errResponsesStreamFailed
		g.stopProgressTimer()
	case "response.incomplete", "error":
		g.terminalSeen = true
		g.stopProgressTimer()
	default:
		if eventType != "" {
			g.noteProgress()
		}
		if responsesEventCarriesOutput(eventType, event) {
			g.outputSeen = true
		}
	}
	return nil
}

// recordEventMeta 记录失败事件需要回填的响应 ID 和序号。
func (g *responsesStreamGuard) recordEventMeta(event map[string]any) {
	if seq, ok := integerValue(event["sequence_number"]); ok && seq > g.lastSeq {
		g.lastSeq = seq
	}
	response, _ := event["response"].(map[string]any)
	if id, _ := response["id"].(string); id != "" {
		g.responseID = id
	}
}

// failStream 写入可解析的失败事件，并让上层把当前流记为故障。
func (g *responsesStreamGuard) failStream(code, message string, terminalErr error) {
	if g.readErr != nil {
		return
	}
	g.output.Write(g.failureFrame(code, message))
	g.readErr = terminalErr
	g.stopProgressTimer()
}

// failureFrame 生成独立的 response.failed SSE 帧。
func (g *responsesStreamGuard) failureFrame(code, message string) []byte {
	sequence := g.lastSeq + 1
	response := map[string]any{
		"object": "response",
		"status": "failed",
		"error": map[string]any{
			"code":    code,
			"message": message,
			"type":    "upstream_error",
		},
	}
	if g.responseID != "" {
		response["id"] = g.responseID
	}
	return encodeResponsesFailure(map[string]any{
		"type":            "response.failed",
		"sequence_number": sequence,
		"response":        response,
	})
}

// failureFrameFromEvent 把上游空完成的终态帧改写成失败终态。
func (g *responsesStreamGuard) failureFrameFromEvent(event map[string]any, code, message string) []byte {
	event["type"] = "response.failed"
	response, _ := event["response"].(map[string]any)
	if response == nil {
		response = map[string]any{
			"object": "response",
			"status": "failed",
		}
		if g.responseID != "" {
			response["id"] = g.responseID
		}
		event["response"] = response
	}
	response["status"] = "failed"
	response["error"] = map[string]any{
		"code":    code,
		"message": message,
		"type":    "upstream_error",
	}
	return encodeResponsesFailure(event)
}

// encodeResponsesFailure 按 SSE 格式编码失败事件。
func encodeResponsesFailure(event map[string]any) []byte {
	encoded, _ := json.Marshal(event)
	return []byte("event: response.failed\ndata: " + string(encoded) + "\n\n")
}

// noteProgress 在真实模型事件到达后重置语义停滞计时。
func (g *responsesStreamGuard) noteProgress() {
	if g.disabled || g.terminalSeen || g.timeout <= 0 {
		return
	}
	if g.progressTimer == nil {
		g.progressTimer = time.NewTimer(g.timeout)
		return
	}
	if !g.progressTimer.Stop() {
		select {
		case <-g.progressTimer.C:
		default:
		}
	}
	g.progressTimer.Reset(g.timeout)
}

// stopProgressTimer 停止并释放语义停滞计时器。
func (g *responsesStreamGuard) stopProgressTimer() {
	if g.progressTimer == nil {
		return
	}
	g.progressTimer.Stop()
	g.progressTimer = nil
}

// disableGuard 遇到未知协议时停止语义判断，交回普通字节级超时处理。
func (g *responsesStreamGuard) disableGuard() {
	g.disabled = true
	g.stopProgressTimer()
}

// Close 关闭守护器及其上游响应体，且保证只执行一次。
func (g *responsesStreamGuard) Close() error {
	g.once.Do(func() {
		g.stopProgressTimer()
		g.closeErr = g.ReadCloser.Close()
	})
	return g.closeErr
}

// completedResponseHasOutput 判断完成事件是否包含可交付的模型输出。
func (g *responsesStreamGuard) completedResponseHasOutput(event map[string]any) bool {
	response, _ := event["response"].(map[string]any)
	if output, present := response["output"]; present {
		return substantiveResponseOutput(output)
	}
	return g.outputSeen
}

// substantiveResponseOutput 忽略纯推理项，只检查可供客户端使用的输出。
func substantiveResponseOutput(output any) bool {
	items, ok := output.([]any)
	if !ok {
		return false
	}
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := item["type"].(string)
		switch itemType {
		case "", "reasoning":
			continue
		case "message":
			if messageContentHasOutput(item["content"]) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// messageContentHasOutput 判断消息内容是否含文本或拒绝内容。
func messageContentHasOutput(content any) bool {
	switch parts := content.(type) {
	case string:
		return strings.TrimSpace(parts) != ""
	case []any:
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"text", "refusal"} {
				if text, _ := part[key].(string); strings.TrimSpace(text) != "" {
					return true
				}
			}
		}
	}
	return false
}

// responsesEventCarriesOutput 标记正文和工具调用等真实输出事件。
func responsesEventCarriesOutput(eventType string, event map[string]any) bool {
	switch eventType {
	case "response.output_text.delta", "response.output_text.done":
		text, _ := event["delta"].(string)
		if eventType == "response.output_text.done" {
			text, _ = event["text"].(string)
		}
		return strings.TrimSpace(text) != ""
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		arguments, _ := event["delta"].(string)
		if eventType == "response.function_call_arguments.done" {
			arguments, _ = event["arguments"].(string)
		}
		return arguments != ""
	case "response.output_item.added", "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		itemType, _ := item["type"].(string)
		return itemType == "function_call" || itemType == "custom_tool_call"
	case "response.content_part.added", "response.content_part.done":
		part, _ := event["part"].(map[string]any)
		return messageContentHasOutput([]any{part})
	}
	return false
}

// integerValue 将 JSON 解码得到的数安全转换为非负整数。
func integerValue(value any) (int, bool) {
	switch number := value.(type) {
	case float64:
		return int(number), number >= 0
	case int:
		return number, number >= 0
	case json.Number:
		parsed, err := number.Int64()
		return int(parsed), err == nil && parsed >= 0
	default:
		return 0, false
	}
}
