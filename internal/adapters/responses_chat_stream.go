package adapters

import (
	"encoding/json"
	"errors"
	"io"
)

// Responses 的 output_index 包含消息和推理项，Chat 则只给工具调用连续编号。
type responsesChatStream struct {
	streamSource
	chatStreamWriter
	frames                  sseFrameReader
	tools                   map[int]int
	argsSent                map[int]bool
	textSent, started, done bool
}

func newResponsesChatStream(source io.ReadCloser) *responsesChatStream {
	return &responsesChatStream{streamSource: newStreamSource(source), frames: newSSEFrameReader(source, true), tools: make(map[int]int), argsSent: make(map[int]bool)}
}

func (s *responsesChatStream) Read(p []byte) (int, error) {
	for s.pending.Len() == 0 && !s.done {
		event, data, err := s.frames.next()
		if err == io.EOF || data == "[DONE]" {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		if data == "" {
			continue
		}
		if err := s.handle(event, data); err != nil {
			return 0, err
		}
	}
	return s.pending.Read(p)
}

func (s *responsesChatStream) handle(event, data string) error {
	var f struct {
		Type      string              `json:"type"`
		Response  responsesOutput     `json:"response"`
		Index     int                 `json:"output_index"`
		Item      responsesOutputItem `json:"item"`
		Delta     string              `json:"delta"`
		Arguments string              `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(data), &f); err != nil {
		return err
	}
	if f.Type != "" {
		event = f.Type
	}
	if event == "error" || event == "response.failed" || event == "response.cancelled" || f.Response.Status == "failed" {
		return errors.New("responses: upstream stream failed")
	}
	if event == "ping" {
		return nil
	}
	if !s.started {
		s.started = true
		s.messageID, s.model, s.created = f.Response.ID, f.Response.Model, f.Response.Created
		s.writeChunk(map[string]any{"role": "assistant"}, nil, nil)
	}
	switch event {
	case "response.output_text.delta", "response.refusal.delta":
		s.textSent = true
		s.writeChunk(map[string]any{"content": f.Delta}, nil, nil)
	case "response.output_item.added", "response.output_item.done":
		if f.Item.Type == "function_call" {
			s.tool(f.Index, f.Item)
		}
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		if _, ok := s.tools[f.Index]; !ok {
			return errors.New("responses: tool arguments without a call")
		}
		if event == "response.function_call_arguments.delta" {
			s.arguments(f.Index, f.Delta)
		} else if !s.argsSent[f.Index] {
			s.arguments(f.Index, f.Arguments)
		}
	case "response.completed", "response.incomplete":
		// 部分兼容站点只发送最终快照，已发出的增量不能重复输出。
		for i, item := range f.Response.Output {
			if item.Type == "function_call" {
				s.tool(i, item)
			}
			if item.Type == "message" && !s.textSent {
				for _, part := range item.Content {
					if text := part.Text + part.Refusal; text != "" {
						s.writeChunk(map[string]any{"content": text}, nil, nil)
					}
				}
			}
		}
		if event == "response.incomplete" {
			f.Response.Status = "incomplete"
		}
		s.writeChunk(map[string]any{}, f.Response.finishReason(len(s.tools) > 0), f.Response.chatUsage())
		s.emitDone()
		s.done = true
	}
	return nil
}

func (s *responsesChatStream) tool(index int, item responsesOutputItem) {
	if _, ok := s.tools[index]; !ok {
		s.tools[index] = len(s.tools)
		s.writeChunk(map[string]any{"tool_calls": []any{map[string]any{"index": s.tools[index], "id": item.CallID, "type": "function", "function": map[string]string{"name": item.Name, "arguments": ""}}}}, nil, nil)
	}
	if !s.argsSent[index] {
		s.arguments(index, item.Args)
	}
}

func (s *responsesChatStream) arguments(index int, args string) {
	if args == "" {
		return
	}
	s.argsSent[index] = true
	s.writeChunk(map[string]any{"tool_calls": []any{map[string]any{"index": s.tools[index], "function": map[string]string{"arguments": args}}}}, nil, nil)
}
