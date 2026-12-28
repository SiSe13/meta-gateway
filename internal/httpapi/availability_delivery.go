package httpapi

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/lan/balbo/internal/proxy"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
	"github.com/lan/balbo/internal/usage"
)

type observedWriter struct {
	http.ResponseWriter
	status   int
	writeErr error
}

func (w *observedWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *observedWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(data)
	if err != nil {
		w.writeErr = err
	}
	return n, err
}
func (w *observedWriter) Flush()                      { _ = http.NewResponseController(w.ResponseWriter).Flush() }
func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type observedBody struct {
	io.ReadCloser
	readFailed atomic.Bool
}

func (b *observedBody) Read(data []byte) (int, error) {
	n, err := b.ReadCloser.Read(data)
	if err != nil && !errors.Is(err, io.EOF) {
		b.readFailed.Store(true)
	}
	return n, err
}

// Record final delivery separately from attempts: a recovered failover is one
// successful request, while a stream broken after HTTP 200 is not a success.
func (h *RelayHandler) writeObservedUpstreamResult(w http.ResponseWriter, ctx context.Context,
	req proxy.Request, meta *proxy.AttemptMeta, result *relay.Result, stream bool,
	onUsage func(usage.Tokens, int, int, int64), onProgress func(int64), onStreamError func(), estimate ...bool) {
	started := time.Now()
	tracked := &observedWriter{ResponseWriter: w}
	var body *observedBody
	if result != nil && result.Body != nil {
		body = &observedBody{ReadCloser: result.Body}
		result.Body = body
	}
	defer func() {
		if h.db == nil || req.Probe || req.Diagnostic {
			return
		}
		outcome := "failed"
		if ctx != nil && errors.Is(ctx.Err(), context.Canceled) || tracked.writeErr != nil {
			outcome = "canceled"
		} else if tracked.status >= 200 && tracked.status < 300 && result != nil && result.Err == nil && (body != nil && !body.readFailed.Load()) {
			outcome = "ok"
		}
		routeID, memberID, channelID := int64(0), int64(0), int64(0)
		upstream := ""
		actualGroup := store.NormalizeMemberGroup(req.RouteGroup)
		if meta != nil {
			if meta.ResolvedModel != "" {
				req.Model = meta.ResolvedModel
			}
			routeID, memberID, channelID, upstream = meta.RouteID, meta.MemberID, meta.ChannelID, meta.UpstreamModel
			if meta.RouteGroup != "" {
				actualGroup = store.NormalizeMemberGroup(meta.RouteGroup)
			}

		}
		queueMs := 0
		if result != nil {
			queueMs = result.QueueMs
		}
		if routeID == 0 {
			if route, err := h.db.Route.GetByModel(req.Model); err == nil && route != nil {
				routeID = route.ID
			}
		}
		if err := h.db.RecordRouteRequest(store.RouteRequestOutcome{RequestID: req.RequestID,
			RouteID: routeID, MemberID: memberID, ChannelID: channelID, Model: req.Model,
			UpstreamModel: upstream, GroupName: actualGroup, Path: req.OpenAIPath, Outcome: outcome, Status: tracked.status}); err != nil {
			log.Printf("availability: final request: %v", err)
		}
		if meta != nil && meta.AttemptLogID > 0 {
			errorBrief, errorDetail := "", ""
			if outcome == "failed" && result != nil && result.Err != nil &&
				result.StatusCode >= http.StatusOK && result.StatusCode < http.StatusMultipleChoices {
				if stream {
					errorBrief = "stream_interrupted"
					errorDetail = "upstream_stream_interrupted"
				} else {
					errorBrief = "response_body_interrupted"
					errorDetail = "upstream_response_body_interrupted"
				}
			}
			upstreamMs := 0
			if result != nil {
				upstreamMs = result.LatencyMs
				if stream && result.FirstByteMs > upstreamMs {
					upstreamMs = result.FirstByteMs
				}
			}
			// Stream first-byte time is measured before this handler begins
			// copying the already-open body. Add it, not the header-only relay
			// latency, so total can never be less than TTFT. Queue time is
			// separate and included exactly once.
			latencyMs := upstreamMs + int(time.Since(started).Milliseconds()) + queueMs
			elapsedMs := int(time.Since(started).Milliseconds())
			if !req.StartedAt.IsZero() {
				elapsedMs = max(0, int(time.Since(req.StartedAt).Milliseconds()))
			}
			err := h.db.ProxyLog.CompleteStreamByID(meta.AttemptLogID, latencyMs, elapsedMs, queueMs, outcome, errorBrief, errorDetail)
			if err != nil {
				log.Printf("availability: attempt completion: %v", err)
			}
		}
	}()
	writeUpstreamResult(tracked, ctx, req.RequestID, result, stream, onUsage, onProgress, onStreamError, estimate...)
}
