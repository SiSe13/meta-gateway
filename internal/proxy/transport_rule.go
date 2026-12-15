package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"

	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
)

// 只用传输阶段和错误类型分类。原始错误可能含 URL、代理信息等，不能写入日志。
func transportErrorType(result *relay.Result) string {
	if result == nil || result.Err == nil || isLocalFailure(result.Err) || errors.Is(result.Err, context.Canceled) {
		return ""
	}
	err := result.Err
	if errors.Is(err, errFirstByteTimeout) {
		return store.ErrorTypeFirstByteTimeout
	}
	if result.StatusCode != 0 && (result.StatusCode < 200 || result.StatusCode >= 300) {
		return ""
	}
	var op *net.OpError
	var dns *net.DNSError
	var timeout net.Error
	if result.StatusCode == 0 {
		switch {
		case errors.As(err, &dns), errors.As(err, &op) && op.Op == "dial", errors.Is(err, syscall.ECONNREFUSED):
			return store.ErrorTypeConnect
		case errors.As(err, &timeout) && timeout.Timeout():
			if result.WriteIncomplete {
				return ""
			}
			if result.WrittenWithoutReply {
				return store.ErrorTypeHeaderTimeout
			}
			return store.ErrorTypeConnect
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) {
		return store.ErrorTypeDisconnect
	}
	return ""
}

func (s *Service) transportRuleAction(req Request, channelID int64, result *relay.Result) string {
	// 生成类端点沿用独立的重试策略。流式响应只在向下游交付之前进入这里。
	switch normalizedRelayPath(req.OpenAIPath) {
	case "responses", "chat/completions", "messages", "completions":
	default:
		return ""
	}
	kind := transportErrorType(result)
	if kind == "" {
		return ""
	}
	rule, err := s.db.ErrorRule.MatchTransportRule(kind, req.Model, channelID)
	if err != nil || rule == nil {
		return ""
	}
	return rule.Action
}
