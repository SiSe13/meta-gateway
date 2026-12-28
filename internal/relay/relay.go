// Package relay proxies HTTP requests to upstream channels.
package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lan/balbo/internal/usage"
)

const maxModelsBodyBytes = 2 << 20
const errorBodyTimeout = 10 * time.Second

// 超时与调用方都可能关闭错误正文；只关闭一次底层连接。
type timedErrorBody struct {
	io.Reader
	timer *time.Timer
	close func() error
}

func boundErrorBody(body io.ReadCloser, timeout time.Duration) *timedErrorBody {
	closeBody := sync.OnceValue(body.Close)
	return &timedErrorBody{Reader: body, close: closeBody, timer: time.AfterFunc(timeout, func() { _ = closeBody() })}
}

func (b *timedErrorBody) Close() error {
	b.timer.Stop()
	return b.close()
}

// Relay holds the configuration for forwarding requests.
type Relay struct {
	client *http.Client
}

// New creates a Relay with sensible timeouts.
func New() *Relay {
	return NewWithClient(&http.Client{Transport: &http.Transport{
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}})
}

// NewWithClient creates a Relay using an injected outbound client.
func NewWithClient(client *http.Client) *Relay {
	if client == nil {
		return New()
	}
	return &Relay{client: client}
}

// Result captures the outcome of a relayed request.
type Result struct {
	// RequestStarted 标记请求已进入上游 HTTP 发送流程；本地构造/转换拒绝为 false。
	RequestStarted bool
	// WrittenWithoutReply 表示传输已进入请求写出阶段但未收到响应；用于保守判断重放风险。
	WrittenWithoutReply bool
	// WriteIncomplete 表示已开始上传，但未确认完整写出，不能当作等待响应头超时。
	WriteIncomplete bool
	AttemptLogID    int64
	StatusCode      int
	Body            io.ReadCloser
	Header          http.Header
	LatencyMs       int
	// ElapsedMs is the complete gateway-side request duration. Proxy fills it
	// after forwarding; adapters must not infer it from LatencyMs.
	ElapsedMs int
	// QueueMs is time spent waiting for a local concurrency slot before this
	// upstream attempt began. It is informational and is included in the
	// overall request latency by the caller.
	QueueMs int
	// FirstByteMs is the time from relay start to the first streamed byte
	// (stream responses only; 0 when unknown). Populated by the proxy after
	// its first-chunk peek.
	FirstByteMs int
	Err         error
	// MeteredUsage reads the original upstream usage before protocol/field
	// conversion. It is transient and never changes the response sent onward.
	MeteredUsage func() usage.Tokens
}

type singleSendKey struct{}

// WithSingleSend 要求有副作用的请求只能由代理显式重发，保留发给上游的幂等键。
func WithSingleSend(ctx context.Context) context.Context {
	return context.WithValue(ctx, singleSendKey{}, true)
}

// ChatCompletions forwards a /v1/chat/completions request to the given upstream.
func (r *Relay) ChatCompletions(upstreamURL string, apiKey string, reqBody []byte, stream bool) *Result {
	return r.ChatCompletionsContext(context.Background(), upstreamURL, apiKey, reqBody, stream)
}

// ChatCompletionsContext forwards a request and propagates cancellation.
func (r *Relay) ChatCompletionsContext(ctx context.Context, upstreamURL string, apiKey string, reqBody []byte, stream bool) *Result {
	return r.ForwardContext(ctx, http.MethodPost, upstreamURL, apiKey, reqBody)
}

// ForwardContext sends an OpenAI-style Bearer-authenticated upstream request.
func (r *Relay) ForwardContext(ctx context.Context, method, upstreamURL, apiKey string, reqBody []byte) *Result {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+apiKey)
	return r.ForwardWithHeaders(ctx, method, upstreamURL, headers, reqBody)
}

// ForwardWithHeaders sends an upstream request with caller-provided headers.
// Content-Type is set to application/json when a body is present and not already set.
func (r *Relay) ForwardWithHeaders(ctx context.Context, method, upstreamURL string, headers http.Header, reqBody []byte) *Result {
	start := time.Now()
	if method == "" {
		method = http.MethodPost
	}
	var bodyReader io.Reader
	if len(reqBody) > 0 || method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
		bodyReader = bytes.NewReader(reqBody)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, upstreamURL, bodyReader)
	if err != nil {
		return &Result{Err: fmt.Errorf("relay: create request: %w", err)}
	}
	if bodyReader != nil {
		if headers == nil || headers.Get("Content-Type") == "" {
			httpReq.Header.Set("Content-Type", "application/json")
		}
	}
	for key, values := range headers {
		for _, value := range values {
			httpReq.Header.Add(key, value)
		}
	}

	singleSend, _ := ctx.Value(singleSendKey{}).(bool)
	client := r.client
	if singleSend {
		if httpReq.Body == nil || httpReq.Body == http.NoBody {
			// 空 POST 也必须带一个不可回放的 Body，避免 Idempotency-Key
			// 让 net/http 在复用连接失败时自动重发。
			httpReq.Body = io.NopCloser(bytes.NewReader(nil))
			httpReq.ContentLength = 0
		}
		httpReq.GetBody = nil // 禁止 Transport 或 307/308 重定向自行重放正文。
		// 有副作用的请求不跟随重定向，否则 301/302 可能把请求改成 GET，
		// 307/308 则会尝试把同一正文发送到另一个端点。
		copy := *r.client
		copy.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &copy
	}
	var writeAttempted, writeComplete atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteHeaders: func() { writeAttempted.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			writeAttempted.Store(true)
			writeComplete.Store(info.Err == nil)
		},
	}
	resp, err := client.Do(httpReq.WithContext(httptrace.WithClientTrace(ctx, trace)))
	latency := int(time.Since(start).Milliseconds())
	if err != nil {
		attempted := writeAttempted.Load()
		return &Result{
			RequestStarted: true, LatencyMs: latency, WrittenWithoutReply: attempted, WriteIncomplete: attempted && !writeComplete.Load(),
			Err: fmt.Errorf("relay: do: %w", err),
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body = boundErrorBody(resp.Body, errorBodyTimeout)
	}
	return &Result{
		RequestStarted: true,
		StatusCode:     resp.StatusCode,
		Body:           resp.Body,
		Header:         resp.Header.Clone(),
		LatencyMs:      latency,
	}
}

// Models fetches the list of models from the upstream.
func (r *Relay) Models(upstreamURL string, apiKey string) ([]byte, error) {
	baseURL := upstreamURL
	// If the URL already has a path, use as-is; otherwise append /v1/models
	modelsURL := baseURL + "/v1/models"

	req, err := http.NewRequest(http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("relay: models request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relay: models do: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("relay: read models: %w", err)
	}
	if len(body) > maxModelsBodyBytes {
		return nil, errors.New("relay: models response too large")
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("relay: models status %d", resp.StatusCode)
	}

	return body, nil
}
