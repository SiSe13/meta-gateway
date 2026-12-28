// Package proxy orchestrates routing, retries, upstream relay, and attempt logs.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/outbound"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/routing"
	"github.com/lan/balbo/internal/store"
)

// replayReadCloser replays a prefix consumed for stream validation while
// preserving the upstream body's Close semantics.
type replayReadCloser struct {
	io.ReadCloser
	prefix *bytes.Reader
}

func (r *replayReadCloser) Read(p []byte) (int, error) {
	if r.prefix != nil && r.prefix.Len() > 0 {
		return r.prefix.Read(p)
	}
	return r.ReadCloser.Read(p)
}

func readResponseBody(body io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = preserveBodyReadLimit
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrResponseTooLarge, limit)
	}
	return data, nil
}

// cancelBoundBody keeps a per-attempt timeout context alive for a streaming
// response and cancels it exactly when the client closes the stream.
type cancelBoundBody struct {
	io.ReadCloser
	once     sync.Once
	cancel   context.CancelFunc
	closeErr error
}

type idleTimeoutBody struct {
	io.ReadCloser
	timeout  time.Duration
	once     sync.Once
	closeErr error
	// 以下状态由顺序调用 Read 的消费者独占。Close 不操作正在读取的缓冲区。
	buffer  []byte
	result  chan streamReadResult
	timer   *time.Timer
	readErr error
}

type streamReadResult struct {
	n   int
	err error
}

func (b *idleTimeoutBody) readChunk(buffer []byte) {
	n, err := b.ReadCloser.Read(buffer)
	b.result <- streamReadResult{n, err}
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	if cap(b.buffer) < len(p) {
		b.buffer = make([]byte, len(p))
	}
	if b.result == nil {
		b.result = make(chan streamReadResult, 1)
		b.timer = time.NewTimer(b.timeout)
	} else {
		b.timer.Reset(b.timeout)
	}
	go b.readChunk(b.buffer[:len(p)])
	select {
	case outcome := <-b.result:
		b.timer.Stop()
		if outcome.n > 0 {
			copy(p, b.buffer[:outcome.n])
		}
		return outcome.n, outcome.err
	case <-b.timer.C:
		// 超时后底层 Read 可能尚未退出，后续 Read 不再使用这个缓冲区。
		b.readErr = fmt.Errorf("proxy: upstream stream idle for %s", b.timeout)
		_ = b.Close()
		return 0, b.readErr
	}
}

func (b *idleTimeoutBody) Close() error {
	b.once.Do(func() { b.closeErr = b.ReadCloser.Close() })
	return b.closeErr
}

func (b *cancelBoundBody) Close() error {
	b.once.Do(func() {
		b.closeErr = b.ReadCloser.Close()
		if b.cancel != nil {
			b.cancel()
		}
	})
	return b.closeErr
}

func (s *Service) ChatCompletions(ctx context.Context, req Request) *relay.Result {
	result, _ := s.ForwardWithMeta(ctx, req)
	return result
}

// ChatCompletionsWithMeta is the same as ChatCompletions but also reports which upstream was used.
func (s *Service) ChatCompletionsWithMeta(ctx context.Context, req Request) (*relay.Result, *AttemptMeta) {
	return s.ForwardWithMeta(ctx, req)
}

// ForwardWithMeta selects a channel, resolves credentials, and forwards to the OpenAI-compatible path.
func (s *Service) ForwardWithMeta(ctx context.Context, req Request) (finalResult *relay.Result, finalMeta *AttemptMeta) {
	if req.StartedAt.IsZero() {
		req.StartedAt = s.now()
	}
	// Named results plus one defer carry the plugin decision trail out of every
	// return path — including the early error returns that have no attempt meta
	// of their own. Without it the trail would die here: req is a value copy, so
	// the caller's Request never sees the decisions taken on its behalf.
	defer func() {
		if finalResult != nil && finalMeta != nil {
			finalMeta.AttemptLogID = finalResult.AttemptLogID
			finalMeta.ResolvedModel = req.Model
		}
		if finalResult != nil && finalResult.ElapsedMs == 0 {
			finalResult.ElapsedMs = max(0, int(s.now().Sub(req.StartedAt).Milliseconds()))
		}
		if finalMeta != nil && finalResult != nil {
			finalResult.ElapsedMs = max(finalResult.ElapsedMs, int(s.now().Sub(req.StartedAt).Milliseconds()))
		}
		if len(req.HookDecisions) == 0 {
			return
		}
		if finalMeta == nil {
			finalMeta = &AttemptMeta{}
		}
		finalMeta.HookDecisions = req.HookDecisions
	}()
	// Codex 会在 Responses input 中附带无 call_id 的自动上下文；在第一次上游发送前规范化，
	// 这样压缩后的会话和带 previous_response_id 的请求也不会因同一无效项反复失败。
	if normalizedRelayPath(req.OpenAIPath) == "responses" {
		if normalized, ok := normalizeCodexResponsesContext(req.Body); ok {
			req.Body = normalized
		}
		// Codex 的 store:false 对话会重放完整输出项，但其中的 id 仍是原上游
		// 的存储引用；跨渠道后保留该 id 会让新上游误以为要读取不存在的历史。
		if normalized, ok := normalizeStatelessResponsesItemIDs(req.Body); ok {
			req.Body = normalized
		}
	}
	if rejected := normalizeAndAuthorize(&req); rejected != nil {
		return rejected, nil
	}
	keyInFlight := req.DownstreamKeyID > 0
	if keyInFlight {
		s.acquireKey(req.DownstreamKeyID)
		defer func() {
			if keyInFlight {
				s.releaseKey(req.DownstreamKeyID)
			}
		}()
	}
	userGateHeld := false
	var userGateGen uint64
	var teamQueueMs int
	if req.TeamAccess != nil && req.TeamAccess.UserID > 0 && s.userGate != nil {
		queueStarted := s.now()
		gen, err := s.userGate.Acquire(ctx, req.TeamAccess.UserID, req.TeamAccess.MaxConcurrent)
		teamQueueMs = int(s.now().Sub(queueStarted).Milliseconds())
		if err != nil {
			return &relay.Result{QueueMs: teamQueueMs, Err: err}, nil
		}
		userGateGen = gen
		userGateHeld = true
		defer func() {
			if userGateHeld {
				s.userGate.Release(req.TeamAccess.UserID, userGateGen)
			}
		}()
	}
	if teamQueueMs > 0 {
		// Add local queue time to the result's total, but keep the original
		// upstream-only latency available for the counter calculation.
		defer func() {
			if finalResult != nil {
				finalResult.QueueMs += teamQueueMs
			}
		}()
	}
	// Failover state for one relay request: channels retired entirely
	// (channel-wide failure), individual alias variants retired (the upstream
	// name failed while its channel siblings may be healthy), and the two-layer
	// fallback preference — stay on the last failing channel to exhaust its
	// variants before moving to another channel. constraint is passed into every
	// round's selector call and mutated as attempts fail.
	excludedChannels := make(map[int64]struct{})
	excludedMembers := make(map[int64]struct{})
	constraint := &routing.SelectionConstraint{
		ExcludedMembers: excludedMembers,
		RouteGroup:      req.RouteGroup,
		TeamAccess:      req.TeamAccess,
		// The admin 试调 and a health probe name one upstream. Telling the
		// selector about that pin keeps a single-mode route from reporting its
		// non-pinned rows as ineligible — the pin is the more specific choice,
		// and pickPreferred below needs the row to still be selectable.
		PinnedMemberID: req.PreferMemberID, RecoveryProbe: req.Probe,
		PinnedChannelID: req.PreferChannelID,
	}
	// Resolve the sticky session key: an explicit client header wins;
	// otherwise derive a content digest from the request body (stateless
	// clients get affinity through their conversation content).
	sessionKey := routing.SessionKeyFromRequest(req.Body, req.SessionKey)
	if req.TeamAccess != nil && sessionKey != "" {
		sessionKey = fmt.Sprintf("team:%d:key:%d:%s", req.TeamAccess.UserID, req.DownstreamKeyID, sessionKey)
	}
	req.SessionKey = sessionKey
	stickyStore := s.sticky.Load()
	var last *relay.Result
	var lastMeta *AttemptMeta
	// 单渠道路由没有跨渠道候选；后续审计用这个事实区分“策略拒绝”与
	// “策略允许但当前没有第二个渠道”。
	hasAlternativeCandidate := false
	// responsesRefusal records why the Responses→chat fallback could not be
	// built. It is only used at the very end: when every channel answered 404 to
	// a native /v1/responses, the client needs this reason instead of the
	// upstream's "404 page not found".
	var responsesRefusal error
	finalizeResponsesRefusal := func(result *relay.Result) *relay.Result {
		if responsesRefusal == nil || result == nil || result.Err != nil ||
			(result.StatusCode != http.StatusNotFound && result.StatusCode != http.StatusMethodNotAllowed) {
			return result
		}
		if result.Body != nil {
			_ = result.Body.Close()
		}
		return preserve(resultError(result, adapterErrorStatus(responsesRefusal, http.StatusNotImplemented), responsesRefusal))
	}
	var requestRisk replayRisk
	var retrySafe bool
	var imagesReplayOnReject bool
	var imagesReplayAmbiguous bool
	var imagesReplayUncertain bool
	// The opt-in escape hatch for image mutations: images are the one family
	// the retry matrix never re-opens (an idempotency header cannot de-duplicate
	// a generation across keys or channels), so an operator who accepts that risk
	// can turn the walk back on. It is still not a blank cheque — the per-answer
	// gate below re-checks every failure and only continues when the upstream
	// provably rejected the request before generating anything.
	// Route-level retry overrides tune the round counts (retry_times /
	// channel_retry_times) but cannot re-enable cross-channel failover when
	// the process default is off, bypass an admin channel pin, or skip the
	// non-idempotent-write safety gate.
	allowCrossChannelRetries := s.crossChannelFailoverEnabled.Load() && !pinnedUpstream(req)
	if req.TeamAccess != nil && req.TeamAccess.DisableFailover {
		allowCrossChannelRetries = false
	}
	maxCrossChannelRetries := int(s.retryTimes.Load())
	if !allowCrossChannelRetries {
		maxCrossChannelRetries = 0
	}
	cooldown := time.Duration(s.cooldownNs.Load())
	maxCrossChannelRetries = req.TeamAccess.LimitRetries(maxCrossChannelRetries)
	// Evaluate prompt guards once per request. Re-running them for every
	// channel retry caused repeated DB reads and could apply masking/exclusion
	// differently after the first attempt.
	promptGuardRules, guardExclude, guardReject := s.globalPromptGuards(&req)
	if guardReject != nil {
		return guardReject, nil
	}
	for _, id := range guardExclude {
		excludedChannels[id] = struct{}{}
	}
	// Route-level retry overrides: the first selection decision carries the
	// model's policy (nil = follow the global setting). The override can tune
	// the retry count only after the global failover gate allows it.
	var retryOverride *int
	var channelRetryOverride *int
	var lastAttemptChannelID int64
	crossChannelRetries := 0
	canTryNextCandidate := true
	for attempt := 0; canTryNextCandidate; attempt++ {
		// refreshed tracks whether a 401 triggered a credential refresh for
		// this request; a successful replay is logged as refresh_retry.
		refreshed := false
		// 区分单次非流式请求的总时限和传输层独立的响应头超时。
		attemptDeadlineFired := false
		// monitorSkipped is set when an ignore_monitor error-passthrough rule
		// fired; the breaker/cooldown bookkeeping is skipped for that attempt.
		monitorSkipped := false
		// memberScopedFailure marks an outgoing failure as variant-specific: the
		// upstream answered for this real name while its channel siblings may
		// behave differently. The failover tail then retires only the member and
		// keeps the fallback walk on this channel instead of leaving it entirely.
		memberScopedFailure := false
		// responsesPassthroughFallback state: whether the Responses→chat
		// fallback already ran for this attempt, and the category label attached
		// when the translated retry succeeds.
		responsesFallbackTried := false
		responsesFallbackCategory := ""
		responsesInputMismatch := false
		responsesRepairTried := false
		responsesToolShapeRefused := false
		var responsesDroppedTools string
		// Plugin route hook: the one place a request may change WHICH model is
		// routed. Evaluated on the first round only — re-running it on a failover
		// round could silently move the client onto a different model than the
		// one already chosen for its request.
		if attempt == 0 {
			if interceptor := s.hookEnabled(); interceptor != nil {
				if rejected := s.applyRouteHook(ctx, &req, interceptor); rejected != nil {
					return rejected, nil
				}
			}
		}
		requestRisk = replayRiskForRequest(req)
		retrySafe = retrySafeRequest(req) && requestRisk != accountRequest
		imagesReplayOnReject = !retrySafe && !pinnedUpstream(req) && s.imagesFailoverEnabled.Load() && imageMutation(req)
		imagesReplayAmbiguous = imagesReplayOnReject && s.imagesFailoverIncludeAmbiguous.Load()
		imagesReplayUncertain = imagesReplayOnReject && s.imagesFailoverIncludeUncertain.Load()
		// 工具请求先进入一次故障转移候选；本轮实际响应只有在明确拒绝时
		// 才会保留下一渠道资格。
		canTryNextCandidate = retrySafe || imagesReplayOnReject || requestRisk == toolRequest
		if !req.TeamAccess.AllowsModel(req.Model) {
			return &relay.Result{StatusCode: http.StatusForbidden, Err: errors.New("model not authorized")}, nil
		}
		decision, err := s.selector.SelectSticky(ctx, req.Model, excludedChannels, sessionKey, constraint)
		if err == nil && !req.TeamAccess.AllowsMember(req.Model, decision.Selected.Member.ID) {
			return &relay.Result{StatusCode: http.StatusForbidden, Err: errors.New("route member not authorized")}, nil
		}
		if err != nil {
			// Keep the terminal selector result for the final failed attempt.
			s.insertDecisionSnapshot(req, decision, attempt+1)
			if last != nil {
				return last, lastMeta
			}
			return &relay.Result{Err: err}, nil
		}
		if retryOverride == nil && decision.RetryTimesOverride != nil {
			retryOverride = decision.RetryTimesOverride
			if allowCrossChannelRetries {
				// Route rows are validated by the Admin API, but clamp here as a
				// last line of defence for old/corrupt rows and non-HTTP callers.
				maxCrossChannelRetries = req.TeamAccess.LimitRetries(clampInt(*retryOverride, 0, 100))
			}
		}
		if channelRetryOverride == nil && decision.ChannelRetryTimesOverride != nil {
			channelRetryOverride = decision.ChannelRetryTimesOverride
		}
		candidate := decision.Selected
		var snapshotID int64
		var replayDecisions []ReplayDecision
		finishReplayAudit := func() {
			if len(replayDecisions) > 0 {
				s.updateDecisionSnapshotReplay(req, decision, snapshotID, replayDecisions)
			}
		}
		req.RouteID = decision.RouteID
		if pinnedUpstream(req) {
			pinned, ok := pickPreferred(decision, req.PreferChannelID, req.PreferMemberID)
			if !ok {
				return &relay.Result{Err: pinFailure(decision, req)}, nil
			}
			candidate = pinned
		}
		if lastAttemptChannelID > 0 && candidate.Channel.ID != lastAttemptChannelID &&
			(!allowCrossChannelRetries || crossChannelRetries >= maxCrossChannelRetries) {
			break
		}
		hasAlternativeCandidate = auditHasEligibleCrossChannel(decision, candidate.Channel.ID)
		// A same-channel variant fallback is not a cross-channel retry and must
		// remain available even when the cross-channel gate or budget is closed.
		snapshotID = s.insertDecisionSnapshot(req, decision, attempt+1)
		modelGrayPool := decision.StableFirstOverride != nil && *decision.StableFirstOverride
		req.GrayAttempt = candidate.Channel.StableFirst && (decision.StableFirstHit || modelGrayPool)
		// Effective upstream name: members carrying {"real":"…"} rewrite the
		// client-facing alias into the channel's own name. Health bookkeeping
		// keyed on the request alias would conflate every variant sharing it —
		// blacklists below MUST use this real name instead.
		mappingJSON := strings.TrimSpace(decision.RouteMappingJSON)
		if memberMapping := strings.TrimSpace(candidate.Member.MappingJSON); memberMapping != "" {
			mappingJSON = memberMapping
		}
		effectiveModel := domain.ResolveUpstreamModel(req.Model, candidate.Member.MappingJSON, decision.RouteMappingJSON)
		// Same value the upstream sees; the log keeps it so an alias shared by
		// several real models stays attributable after the fact.
		req.UpstreamModel = effectiveModel
		// Channel-scoped rules are evaluated only once the candidate is known;
		// applying them before selection would incorrectly affect every channel.
		requestBody, guardReject, guardExcludeChannel := channelPromptGuards(promptGuardRules, candidate.Channel.ID, req.Model, req.Body)
		if guardReject != nil {
			return guardReject, nil
		}
		if guardExcludeChannel {
			excludedChannels[candidate.Channel.ID] = struct{}{}
			continue
		}
		// Model-not-found blacklist: skip a channel×real-name combination the
		// upstream permanently reported as unknown before spending an attempt.
		// Only the affected VARIANT retires — sibling names on the channel stay
		// eligible, and the fallback walk prefers their remaining ones.
		if blocked, err := s.db.IsModelBlocked(candidate.Channel.ID, effectiveModel); err == nil && blocked && !req.Probe {
			excludedMembers[candidate.Member.ID] = struct{}{}
			constraint.PreferChannel = candidate.Channel.ID
			if last != nil && last.Body != nil {
				_ = last.Body.Close()
			}
			last = preserve(&relay.Result{StatusCode: http.StatusServiceUnavailable, Err: fmt.Errorf("%w: model %s on channel %d", ErrModelBlacklisted, effectiveModel, candidate.Channel.ID)})
			lastMeta = &AttemptMeta{
				ChannelID:     candidate.Channel.ID,
				ChannelName:   candidate.Channel.Name,
				MemberID:      candidate.Member.ID,
				Priority:      candidate.Member.Priority,
				Weight:        candidate.Member.Weight,
				UpstreamModel: effectiveModel,
			}
			continue
		}
		if lastAttemptChannelID > 0 && candidate.Channel.ID != lastAttemptChannelID {
			crossChannelRetries++
		}
		lastAttemptChannelID = candidate.Channel.ID
		// Burst guard: reserve one in-flight slot for the whole attempt sequence
		// on this channel (all keys + retries), so the selector sees real
		// occupancy while the request is in flight.
		s.acquireChannel(candidate.Channel.ID)
		released := false
		releaseAttempt := func() {
			if released {
				return
			}
			s.releaseChannel(candidate.Channel.ID)
			released = true
		}
		defer releaseAttempt()
		meta := &AttemptMeta{
			RouteID: decision.RouteID, RouteGroup: candidate.Member.GroupName,
			GrayAttempt:   req.GrayAttempt,
			ChannelID:     candidate.Channel.ID,
			ChannelName:   candidate.Channel.Name,
			MemberID:      candidate.Member.ID,
			Priority:      candidate.Member.Priority,
			Weight:        candidate.Member.Weight,
			UpstreamModel: effectiveModel,
		}
		billingRequest := req
		billingRequest.MemberID = candidate.Member.ID
		billingRequest.UpstreamModel = effectiveModel
		meta.BillingSnapshot = s.freezeBilling(billingRequest)
		if observer := s.liveTraceObserver.Load(); observer != nil && req.RequestID != "" {
			(*observer).Attempt(req.RequestID, attempt+1, candidate.Channel.Name, req.DownstreamProtocol, "")
		}
		gateHeld := false
		var gateGen uint64
		releaseGate := func() {
			if !gateHeld {
				return
			}
			s.gate.Release(candidate.Channel.ID, gateGen)
			gateHeld = false
		}
		defer releaseGate()
		// Hard per-channel concurrency ceiling: the slot is acquired ONCE per
		// channel attempt — outside the key/retry loops so a retryable failure
		// can never deadlock against the goroutine's own slot — and held until
		// the channel attempt ends (or, on success, handed to the response
		// body so concurrent streams are genuinely capped).
		maxConc := candidate.Channel.MaxConcurrent
		channelQueueStarted := s.now()
		acquiredGen, gateErr := s.gate.Acquire(ctx, candidate.Channel.ID, maxConc)
		channelQueueMs := int(s.now().Sub(channelQueueStarted).Milliseconds())
		if gateErr != nil {
			return &relay.Result{Err: gateErr, QueueMs: channelQueueMs}, meta
		}
		gateGen = acquiredGen
		gateHeld = true
		channelQueueRecorded := false
		recordChannelQueue := func(attemptResult *relay.Result) {
			if attemptResult == nil || channelQueueRecorded {
				return
			}
			attemptResult.QueueMs += channelQueueMs
			channelQueueRecorded = true
		}
		var result *relay.Result
		var category string
		var retryable bool
		// Per-attempt preparation (adapter, protocol, stream policy, aliases,
		// rewrites, payload rules, endpoint, plugin request hook). A local
		// rejection comes back already recorded, so it is simply returned.
		plan, rejected := s.prepareAttempt(ctx, &req, candidate, effectiveModel, mappingJSON, requestBody, attempt+1)
		if rejected != nil {
			replayDecision := newReplayDecision(requestRisk, rejected, false)
			replayDecision.Stage = "local_rejection"
			replayDecision.ErrorClass = adapterErrorCategory(rejected.Err)
			replayDecision.ReasonCode = "local_prepare_rejection"
			replayDecisions = append(replayDecisions, replayDecision)
			finishReplayAudit()
			recordChannelQueue(rejected)
			return rejected, meta
		}
		adapter, channelMap, effectivePath := plan.adapter, plan.channelMap, plan.effectivePath
		upstreamURL, requestBody, requestSource := plan.upstreamURL, plan.requestBody, plan.requestSource
		// Channel maps and the request hook run after requestSource is built.
		// Classify the body that will actually go over the wire so those rewrites
		// cannot turn an ordinary request into a replayable tool/account request.
		attemptRisk := stricterReplayRisk(requestRisk, requestReplayRisk(req.OpenAIPath, requestBody))
		if !isWriteMethod(req.Method) {
			attemptRisk = ordinaryRequest
		}
		if attemptRisk == accountRequest {
			retrySafe = false
			canTryNextCandidate = false
		}
		hookHeaders := plan.hookHeaders
		upstreamStream, aggregateUpstreamStream, synthesizeClientStream := plan.upstreamStream, plan.aggregateUpstreamStream, plan.synthesizeClientStream
		registryTranslation, responsesPassthroughFallback := plan.protocol.translation, plan.protocol.nativeFallback
		directMessages := plan.protocol.translateResponses && adapter.Name() == "anthropic" && effectivePath == "responses"
		if plan.protocol.translateResponses {
			responsesFallbackCategory = "responses_translated"
			responsesDroppedTools = plan.responsesDroppedTools
		}
		upstream := s.upstreamFor(req.OpenAIPath)
		var reasoningWait time.Duration
		if s.reasoningRelay != nil && (longReasoningRequest(req.OpenAIPath, requestBody) || longReasoningRequest(req.OpenAIPath, req.Body)) {
			upstream = s.reasoningRelay
			reasoningWait = time.Duration(s.reasoningTimeout.Load())
		}
		// Aggregate all enabled site API keys; failover keys before leaving the channel.
		// Key-pool selection keys on the EFFECTIVE upstream name: a key's
		// recorded model set contains real names, so an alias/unified/renamed
		// request must resolve credentials against what the member maps to —
		// filtering on the public name starves the pool into a bogus
		// "credential unavailable".
		apiKeys, err := s.resolveAPIKeyPool(candidate.Channel, effectiveModel)
		if err != nil || len(apiKeys) == 0 {
			result = &relay.Result{Err: ErrCredential}
			category = "no_credential"
			retryable = true
			replayDecision := newReplayDecision(attemptRisk, result, false)
			replayDecision.Stage = "local_rejection"
			replayDecision.ErrorClass = category
			replayDecision.ReasonCode = "no_credential"
			replayDecisions = append(replayDecisions, replayDecision)
			finishReplayAudit()
			recordChannelQueue(result)
			s.recordAttempt(req, candidate, attempt+1, result, category, "", 0)
			// Health bookkeeping keys on the name the upstream actually saw
			// (req.UpstreamModel), not the client-facing alias: an alias route
			// reaching "cn:x" and "global:x" must keep two records, or a fast
			// variant's failures would cool the slow one and vice versa.
			s.recordMemberFailure(req, candidate.Member.ID, candidate.Channel.ID, req.UpstreamModel, cooldown, category)

			excludedChannels[candidate.Channel.ID] = struct{}{}
			constraint.PreferChannel = 0
			last = preserve(result)
			lastMeta = meta
			releaseAttempt()
			releaseGate()
			continue
		}

		// stopWalk marks an attempt whose result must not be replayed, including
		// ambiguous image outcomes and tool execution whose result was lost.
		stopWalk := false
		preWriteTimeoutFailover := false
		responsesTimeoutFailover := false
		directChannelFailover := false
		errorRulePassthrough := false
		errorRuleName := ""

	restartKeyPool:
		// No key has been re-sent yet in this channel attempt: the same-key counter
		// restarts with the pool (and with a credential refresh, which jumps back
		// to this label).
		req.KeyRetries = 0
		// A non-idempotent write must never be replayed with another site key:
		// the first upstream may have accepted/charged it before the transport
		// error reached us. Re-apply this cap at the label because a successful
		// credential refresh replaces the pool before jumping back here. The
		// image opt-in lifts the cap here; the per-answer gate below keeps the
		// ambiguous failures single-shot.
		if !retrySafe && !imagesReplayOnReject && attemptRisk != toolRequest && len(apiKeys) > 1 {
			apiKeys = apiKeys[:1]
		}
		for keyIndex, apiKey := range apiKeys {
			toolKeyFailover := false
			keyRetries := int(s.channelRetryTimes.Load())
			if channelRetryOverride != nil {
				keyRetries = clampInt(*channelRetryOverride, 0, 5)
			}
			// Images never re-send on the same key by default: the statuses that
			// reach this point are refusals (rate limit, overload, endpoint
			// mismatch), and none of them heal by hammering the same key again — a
			// re-send belongs on a different key or channel.
			//
			// The wider tiers are the exception. A 500/502 — or, in the blunt
			// tier, a timeout or a dead stream — is exactly the kind of failure a
			// plain re-send clears, and a single-channel deployment has no other
			// key or channel to walk to. Without this the tier would be a no-op
			// there. The budget is the same same-key budget ordinary requests get
			// (CHANNEL_RETRY_TIMES, or the route's override).
			if attemptRisk == toolRequest || (!retrySafe && !imagesReplayAmbiguous && !imagesReplayUncertain) {
				keyRetries = 0
			}
			for keyAttempt := 0; ; keyAttempt++ {
				// Monitor rules describe the final response for this channel
				// attempt. A retry may produce a different response and rule match.
				monitorSkipped = false
				// What the log will say about this attempt: the first send on this key
				// is 0, the CHANNEL_RETRY_TIMES re-sends are 1, 2, … A 200 with a
				// non-zero value is a request the re-send budget rescued; a log full of
				// zeros means the budget only costs latency.
				req.KeyRetries = keyAttempt
				headers := adapter.AuthHeaders(apiKey.Secret)
				applyClientIdentityHeaders(headers, req.Headers)
				if headers.Get("Content-Type") == "" && strings.TrimSpace(req.ContentType) != "" {
					headers.Set("Content-Type", req.ContentType)
				}
				if overrideErr := mergeHeaderOverrides(headers, candidate.Channel.HeaderOverride); overrideErr != nil {
					result = &relay.Result{Err: fmt.Errorf("proxy: header override: %w", overrideErr)}
					category, retryable = classifyForChannel(result, domain.ParseRetryConfig(candidate.Channel.RetryConfig))
					break
				}
				if len(hookHeaders) > 0 {
					// Plugin headers ride next to the channel's own overrides; the
					// credential and transport framing stay the gateway's.
					mergePluginHeaders(headers, hookHeaders)
				}
				if idempotencyKey := requestHeader(req.Headers, "Idempotency-Key"); idempotencyKey != "" {
					headers.Set("Idempotency-Key", idempotencyKey)
				}
				// Time the upstream round trip for first-byte latency on streams.
				forwardStarted := s.now()
				// Non-streaming requests get an overall cap: an upstream that answers
				// headers and then stalls mid-body would otherwise pin this goroutine
				// until the client disconnects. Streaming requests are exempt — long
				// SSE sessions legitimately exceed any fixed budget, and their idle
				// detection is the stream path's responsibility. A channel-level
				// override serves slow upstreams (deep-reasoning models routinely
				// exceed the global five-minute budget).
				fwdCtx := ctx
				var attemptCancel context.CancelFunc
				// Only a true stream-to-stream passthrough is exempt. Whenever
				// EITHER side is non-streaming the exchange must complete before
				// the client can be answered, so it needs the overall budget:
				// force_stream aggregates a streaming upstream for a
				// non-streaming client, and that read is buffered whole with no
				// peek/idle guard of its own (those only wrap client streams).
				if !upstreamStream || !req.Stream {
					timeout := s.nonStreamTimeout
					if timeout <= 0 {
						timeout = nonStreamRequestTimeout
					}
					if seconds := candidate.Channel.NonStreamTimeoutSeconds; seconds > 0 {
						timeout = time.Duration(seconds) * time.Second
					}
					fwdCtx, attemptCancel = context.WithTimeout(ctx, max(timeout, reasoningWait))
				}
				// Per-channel outbound proxy: an override on the channel routes this
				// request through it (the transport's proxy hook reads the context).
				if proxyURL := strings.TrimSpace(candidate.Channel.ProxyURL); proxyURL != "" {
					fwdCtx = outbound.WithChannelProxy(fwdCtx, proxyURL)
				}
				sendUpstream := func(path, targetURL string, body []byte) *relay.Result {
					sendRisk := stricterReplayRisk(attemptRisk, requestReplayRisk(path, body))
					if !isWriteMethod(req.Method) {
						sendRisk = ordinaryRequest
					}
					sendCtx := fwdCtx
					if isWriteMethod(req.Method) && (!retrySafe || sendRisk != ordinaryRequest) {
						sendCtx = relay.WithSingleSend(sendCtx)
					}
					sendHeaders := headers
					if (path == "responses" || path == "responses/compact") && registryTranslation == nil {
						sendHeaders = headers.Clone()
						applyCodexResponsesHeaders(sendHeaders, req.Headers)
					}
					sent := upstream.ForwardWithHeaders(sendCtx, req.Method, targetURL, sendHeaders, body)
					responsesTimeoutFailover = responsesTimeoutMayFailover(req.OpenAIPath, req.Body, sent) &&
						responsesTimeoutMayFailover(path, body, sent)
					replayDecisions = append(replayDecisions, newReplayDecision(sendRisk, sent, false))
					return sent
				}
				// Responses passthrough fallback: an OpenAI-compatible channel that
				// lacks a native /v1/responses surface answers 404/405 (endpoint
				// missing). Replay ONCE with the request pivoted to chat/completions;
				// the pair's Response/Stream modes below convert the upstream
				// answer back to the Responses contract.
				//
				// A channel/model pair with no native surface skips the
				// probe entirely: sending the body to an endpoint we know is missing
				// costs a full upload and a round-trip on every request, and the
				// answer is the same 404 the fallback exists to absorb.
				// (gate slot is held at the channel-attempt level, above the retry
				// loops — see the Acquire/releaseGate pair near the meta setup)
				nativeAttempted := true
				if responsesPassthroughFallback && !responsesFallbackTried && s.nativeResponsesUnsupported(candidate.Channel.ID, effectiveModel) {
					nativeAttempted = false
					result = &relay.Result{StatusCode: http.StatusNotFound}
					knownMiss := newReplayDecision(attemptRisk, result, false)
					knownMiss.Stage = "known_endpoint_miss"
					knownMiss.ErrorClass = "responses_endpoint_unavailable"
					knownMiss.AllowSameKeyRetry = true
					knownMiss.ReasonCode = "cached_native_responses_miss"
					replayDecisions = append(replayDecisions, knownMiss)
				} else {
					result = sendUpstream(plan.upstreamPath, upstreamURL, requestBody)
				}
				if req.Method == http.MethodPost && !responsesRepairTried && fwdCtx.Err() == nil &&
					registryTranslation == nil && (effectivePath == "responses" || effectivePath == "responses/compact") {
					var repaired []byte
					var repairReason string
					switch {
					case effectivePath == "responses" && isMissingResponsesCallIDRejection(result):
						repaired, _ = normalizeCodexResponsesContext(requestBody)
						repairReason = "codex_page_context_repair"
					case isResponsesImageDetailRejection(result):
						repaired = downgradeResponsesImageDetail(requestBody)
						repairReason = "responses_image_detail_downgrade"
					}
					if repaired != nil {
						errorText := modelNotFoundText(result)
						rule, matchErr := s.db.ErrorRule.MatchErrorRule(result.StatusCode, errorText, req.Model, candidate.Channel.ID)
						terminalErrorRule := matchErr == nil && rule != nil &&
							(rule.Action == store.ErrorRulePassthrough || rule.Action == store.ErrorRuleRewrite)
						if !terminalErrorRule {
							responsesRepairTried = true
							if len(replayDecisions) > 0 {
								refusal := &replayDecisions[len(replayDecisions)-1]
								refusal.AllowSameKeyRetry = true
								refusal.ReasonCode = repairReason
							}
							if result.Body != nil {
								_ = result.Body.Close()
							}
							requestBody = repaired
							result = sendUpstream(req.OpenAIPath, upstreamURL, requestBody)
						}
					}
				}
				if responsesPassthroughFallback && !responsesFallbackTried {
					responsesInputMismatch = s.responsesInputFallback(req, candidate.Channel.ID, result) ||
						s.responsesToolVariantFallback(req, requestBody, candidate.Channel.ID, result) ||
						responsesUnsupportedFieldRefusal(result)
					// 语法约束 custom 工具被明确拒绝是发送前的形状拒绝：不转 Chat 丢工具，
					// 保留原始请求，让下一渠道按原生 Responses 形状接手。
					responsesToolShapeRefused = !responsesInputMismatch &&
						s.responsesGrammarToolReplayable(req, candidate.Channel.ID, result)
				}
				if responsesPassthroughFallback && !responsesFallbackTried && result != nil && result.Err == nil &&
					(result.StatusCode == http.StatusNotFound || result.StatusCode == http.StatusMethodNotAllowed || responsesInputMismatch) {
					// 400 只说明本次输入不兼容，不缓存为该渠道和模型的协议限制。
					if nativeAttempted && !responsesInputMismatch {
						s.markNativeResponsesUnsupported(candidate.Channel.ID, effectiveModel)
					}
					source := requestSource
					if responsesInputMismatch {
						source = requestBody // 保留本次原生请求上已经生效的字段映射和插件改写。
					}
					translated, droppedTools, translateErr := adapters.ResponsesToChatReport(source)
					if translateErr != nil {
						// Stored conversation, background execution or a forced tool that
						// only a native upstream can run: this request needs a native
						// Responses upstream and the one we just tried does not have it.
						// Keep the upstream's 404 driving the failover walk, but remember
						// why so the client is not told "404 page not found" when nothing
						// else can serve it either.
						if !responsesInputMismatch {
							responsesRefusal = translateErr
						}
						log.Printf("proxy: responses fallback refused (request_id=%s): %v", req.RequestID, translateErr)
					}
					if len(droppedTools) > 0 {
						// Server-side tools (web_search, mcp, ...) have no chat/completions
						// equivalent. The turn still runs; what was lost is named in the
						// response header and in the log, because "the model did not search
						// the web" has to be explainable afterwards.
						log.Printf("proxy: responses fallback dropped server-side tools (request_id=%s): %s", req.RequestID, strings.Join(droppedTools, ", "))
					}
					if prompt := strings.TrimSpace(candidate.Channel.SystemPrompt); prompt != "" && translateErr == nil {
						translated = injectSystemPrompt(translated, prompt)
					}
					chatURL, urlErr := s.resolveUpstreamURL(candidate.Channel, "chat/completions", adapter, effectiveModel)
					if translateErr == nil && urlErr == nil && attemptRisk != accountRequest {
						fallbackTranslation, fallbackOK := s.registry.Translations.Lookup("responses", "openai")
						if fallbackOK && fallbackTranslation.Response != nil {
							if len(replayDecisions) > 0 {
								lastDecision := &replayDecisions[len(replayDecisions)-1]
								lastDecision.AllowSameKeyRetry = true
								lastDecision.ReasonCode = "responses_protocol_fallback"
							}
							if result.Body != nil {
								_ = result.Body.Close()
							}
							responsesFallbackTried = true
							registryTranslation = &fallbackTranslation
							responsesFallbackCategory = "responses_translated"
							// The pivoted replay is the endpoint that answers the client from
							// here on: log and echo THAT url, not the /responses one that 404'd.
							upstreamURL, requestBody = chatURL, translated
							req.UpstreamURLActual = adapters.SafeURL(upstreamURL)
							req.UpstreamProtocolActual = "chat"
							responsesDroppedTools = strings.Join(droppedTools, ",")
							result = sendUpstream("chat/completions", upstreamURL, requestBody)
							// 后续跨渠道判断必须依据这次 Chat 请求的结果，不能沿用
							// 最初的 Responses 输入拒绝。
							responsesInputMismatch = s.responsesInputFallback(req, candidate.Channel.ID, result) ||
								responsesFallbackRejection(result)
						} else {
							log.Printf("proxy: responses fallback translation missing (request_id=%s)", req.RequestID)
						}
					}
				}
				if result != nil && responsesDroppedTools != "" {
					if result.Header == nil {
						result.Header = http.Header{}
					}
					result.Header.Set(DroppedToolsEchoHeader, responsesDroppedTools)
				}
				// Convert upstream 2xx bodies back to the client's contract: stream
				// policy, the translation pair's modes, adapter wrap, response map.
				result = convertSuccessBody(result, convertInput{
					adapter:                 adapter,
					channelMap:              channelMap,
					translation:             registryTranslation,
					effectivePath:           effectivePath,
					aggregateUpstreamStream: aggregateUpstreamStream,
					synthesizeClientStream:  synthesizeClientStream,
					clientStream:            req.Stream,
				})
				// Plugin response hook: a complete, non-streaming answer may be
				// rewritten before the client sees it. Streaming answers keep their
				// body as an open reader and are not offered (see HookResponse).
				if interceptor := s.hookEnabled(); interceptor != nil {
					result = s.applyResponseHook(ctx, &req, &candidate, effectiveModel, attempt+1, result, interceptor)
				}
				streamInterrupted := false
				responsesRequest := normalizedRelayPath(req.OpenAIPath) == "responses"
				isJSONResponse := isJSONContentType(result.Header.Get("Content-Type"))
				if req.Stream && result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 &&
					!(responsesRequest && isJSONResponse) {
					var first []byte
					var silent bool
					var peekErr error
					firstWait := max(streamFirstByteTimeout, reasoningWait)
					if responsesRequest {
						first, silent, peekErr = peekResponsesStreamStartWithTimeout(result.Body, firstWait)
					} else {
						first, silent, peekErr = peekStreamStartWithTimeout(result.Body, firstWait)
					}
					switch {
					case peekErr != nil:
						// Upstream answered 200 and then died before emitting any
						// data. The client has not received a byte yet, so this is a
						// normal retryable failure — fail over to the next key/channel.
						_ = result.Body.Close()
						result = resultError(result, result.StatusCode, fmt.Errorf("proxy: stream closed before first byte: %w", peekErr))
						streamInterrupted = true
					case silent:
						// A 200 stream that ended without delivering any content
						// frame ([DONE]/EOF after only role/usage frames) is a
						// silent failure — the client would receive an empty
						// response. Treat it like a first-byte death and fail over.
						_ = result.Body.Close()
						result = resultError(result, result.StatusCode, fmt.Errorf("proxy: stream ended silently before any content: %w", ErrEmptyCompletion))
						streamInterrupted = true
					default:
						// Replay the buffered prefix, then continue streaming the rest.
						if responsesRequest && looksLikeJSONPrefix(first) {
							if result.Header == nil {
								result.Header = make(http.Header)
							}
							result.Header.Set("Content-Type", "application/json")
						}
						result.Body = &replayReadCloser{
							ReadCloser: result.Body,
							prefix:     bytes.NewReader(first),
						}
						result.Body = &idleTimeoutBody{ReadCloser: result.Body, timeout: max(streamIdleTimeout, reasoningWait)}
						if responsesRequest && responsesBodyIsSSE(result.Header, first) {
							result.Body = &responsesStreamGuard{
								ReadCloser: result.Body,
								timeout:    max(responsesStreamNoProgressTimeout, reasoningWait),
							}
						}
						// First-byte latency measured from relay start to the first
						// upstream byte (the peek above consumed it).
						result.FirstByteMs = int(s.now().Sub(forwardStarted).Milliseconds())
					}
				}
				// Plugin stream hook: the streaming half of the response point.
				// Every SSE event of the client-facing stream is offered on its
				// own; a non-streaming answer took the complete-body path above.
				if interceptor := s.hookEnabled(); interceptor != nil {
					result = s.applyEventHook(ctx, &req, &candidate, effectiveModel, attempt+1, result, interceptor)
				}
				if attemptCancel != nil {
					if result != nil && result.Err == nil && result.Body != nil {
						result.Body = &cancelBoundBody{ReadCloser: result.Body, cancel: attemptCancel}
					} else {
						// Capture the cap state before the cancel wipes fwdCtx.Err().
						if errors.Is(fwdCtx.Err(), context.DeadlineExceeded) {
							attemptDeadlineFired = true
						}
						attemptCancel()
					}
					attemptCancel = nil
				}
				category, retryable = classifyForChannel(result, domain.ParseRetryConfig(candidate.Channel.RetryConfig))
				concurrencyRefusal := isUpstreamConcurrencyLimit(result) &&
					result != nil && result.Err == nil && result.StatusCode == http.StatusBadRequest
				if concurrencyRefusal {
					// A 400 mentioning a provider concurrency ceiling is a
					// pre-generation capacity refusal, not a malformed client
					// request. Treat it like an overloaded channel so another
					// candidate can answer instead of returning a bogus 400.
					category = "upstream_concurrency_limit"
					retryable = true
					canTryNextCandidate = attemptRisk != accountRequest && !result.WrittenWithoutReply
				}
				if directMessages && result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 &&
					isJSONContentType(result.Header.Get("Content-Type")) {
					// 非流式直转在转换完成后才走到这里；日志用单独分类区分原样透传。
					category = "responses_messages_translated"
				}
				// 超时发生在请求尚未写出时可以安全换渠道；写出后仍由重放安全门拦截。
				if attemptDeadlineFired && ctx.Err() == nil && attemptRisk != accountRequest &&
					allowCrossChannelRetries && crossChannelRetries < maxCrossChannelRetries &&
					canTryNextCandidate && requestDefinitelyNotSent(result) {
					category = "transport"
					retryable = true
					canTryNextCandidate = true
					preWriteTimeoutFailover = true
				}
				// Responses 的 503 默认不跨渠道重放；只有明确匹配的服务不可用规则
				// 才能开启例外，避免把含义不明的所有 503 都当成可重放拒绝。
				responsesServiceUnavailable := normalizedRelayPath(req.OpenAIPath) == "responses" &&
					result != nil && result.Err == nil && result.StatusCode == http.StatusServiceUnavailable
				// 普通 503 仍按含义不明的服务端失败处理；只有正文给出明确的
				// 过载/无可用账号/关闭等前置拒绝时，才保留后续候选资格。
				if responsesServiceUnavailable && attemptRisk == accountRequest {
					canTryNextCandidate = false
				} else if responsesServiceUnavailable && !explicitRefusalBody(result) {
					canTryNextCandidate = false
				} else if responsesServiceUnavailable && explicitRefusalBody(result) && attemptRisk != accountRequest {
					// 明确的容量/账号前置拒绝允许无状态 Responses 进入下一候选。
					canTryNextCandidate = true
				}
				configuredToolServiceUnavailable := false
				configuredFailoverRule := false
				// Match rules before credential refresh, same-key retry, key rotation,
				// or channel failover can replay this request. Ignore-monitor keeps
				// the retry policy and only suppresses health bookkeeping.
				if result.Err == nil && result.StatusCode >= 400 && result.StatusCode <= 599 {
					errorText := modelNotFoundText(result)
					rule, matchErr := s.db.ErrorRule.MatchErrorRule(result.StatusCode, errorText, req.Model, candidate.Channel.ID)
					if matchErr == nil && rule != nil {
						switch rule.Action {
						case store.ErrorRulePassthrough, store.ErrorRuleRewrite:
							if rule.Action == store.ErrorRuleRewrite && rule.RewriteTo >= 100 && rule.RewriteTo <= 599 {
								result.StatusCode = rule.RewriteTo
							}
							category = "error_rule_" + rule.Action
							errorRulePassthrough = true
							errorRuleName = rule.Name
						case store.ErrorRuleFailover:
							configuredFailoverRule = true
							configuredToolServiceUnavailable = result.StatusCode == http.StatusServiceUnavailable &&
								attemptRisk == toolRequest
							if attemptRisk != accountRequest &&
								(retrySafe || normalizedRelayPath(req.OpenAIPath) == "responses" || imagesReplayOnReject) {
								canTryNextCandidate = true
							}
						case store.ErrorRuleIgnoreMonitor:
							monitorSkipped = true
							if responsesServiceUnavailable && attemptRisk != accountRequest {
								canTryNextCandidate = true
								configuredToolServiceUnavailable = attemptRisk == toolRequest
							}
							log.Printf("proxy: error rule %q ignore-monitor status=%d model=%s channel=%d (request_id=%s)", rule.Name, result.StatusCode, req.Model, candidate.Channel.ID, req.RequestID)
						}
					}
				}
				// A successful Responses→chat fallback retry carries its own
				// category so logs show the protocol pivot instead of a plain 200.
				if responsesFallbackCategory != "" && result != nil && result.Err == nil &&
					result.StatusCode >= 200 && result.StatusCode < 300 {
					category = responsesFallbackCategory
				}
				// Outbound timeouts and child-context cancellations are transport
				// failures while the caller is still waiting. Keep caller cancellation
				// and this attempt's own timeout terminal.
				if result.StatusCode == 0 && errors.Is(result.Err, context.DeadlineExceeded) &&
					ctx.Err() == nil && !attemptDeadlineFired {
					category = "transport"
					retryable = true
				}
				if result.StatusCode == 0 && errors.Is(result.Err, context.Canceled) &&
					ctx.Err() == nil && !attemptDeadlineFired {
					category = "transport"
					retryable = true
				}
				if result.StatusCode == 0 &&
					(errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded)) &&
					ctx.Err() == nil && !attemptDeadlineFired &&
					normalizedRelayPath(req.OpenAIPath) == "responses" && !retrySafe {
					canTryNextCandidate = attemptRisk != accountRequest && !result.WrittenWithoutReply
				}
				// 自包含的推理在响应头超时后直接换渠道，避免在同站点反复等待。
				responsesTimeoutFailover = responsesTimeoutFailover && ctx.Err() == nil &&
					!attemptDeadlineFired && attemptRisk != accountRequest
				directChannelFailover = responsesTimeoutFailover
				transportAction := ""
				// 非流式总时限可能先于响应头计时器到期。尚未收到响应时，
				// 仍允许显式规则决定是否换渠道，不放宽已开始读取正文的超时。
				if result.Err != nil && ctx.Err() == nil && (!attemptDeadlineFired || result.StatusCode == 0) {
					transportAction = s.transportRuleAction(req, candidate.Channel.ID, result)
					switch transportAction {
					case store.ErrorRulePassthrough:
						directChannelFailover = false
					case store.ErrorRuleFailover:
						directChannelFailover = attemptRisk != accountRequest
					}
				}
				if directChannelFailover {
					category = "transport"
					retryable = true
					canTryNextCandidate = true
				}
				localAdapterFailure := isLocalFailure(result.Err)
				// 401 refresh-retry: an expired session/access-token credential is
				// re-established through the check-in machinery exactly once per
				// request, then the request is replayed from the first key in the
				// refreshed pool. A successful replay is logged as refresh_retry.
				if retrySafe && !errorRulePassthrough && !refreshed && !localAdapterFailure &&
					result.Err == nil && result.StatusCode == http.StatusUnauthorized && s.credentialRefresher != nil {
					if s.refreshCredentialAndReplay(ctx, &candidate, &apiKeys, effectiveModel) {
						if result.Body != nil {
							_ = result.Body.Close()
							result.Body = nil
						}
						refreshed = true
						category = "refresh_retry"
						// Restart the range from the fresh, model-filtered pool without
						// consuming a channel retry budget.
						goto restartKeyPool
					}
				}
				if streamInterrupted && !localAdapterFailure {
					// The silent-empty variant keeps the finer empty_response
					// category; plain first-byte deaths read as interrupted.
					if !errors.Is(result.Err, ErrEmptyCompletion) {
						category = "stream_interrupted"
					}
					retryable = true
				}
				// Image replay gate (opt-in only). Every failure is re-judged once
				// the answer is in, because the path-level gate above cannot know
				// whether the upstream had already generated (and billed) the image:
				//   rejected before working  → replay on the next key/channel
				//   504 / timeout / dead stream / empty 2xx → may already be generated
				// Under the blunt tier those become replayable too; otherwise they
				// stop the walk here.
				// The second case also clears retryable, which makes the tail below
				// return the answer instead of cooling the member down and walking
				// to the next candidate.
				if imagesReplayOnReject && !imageFailureMayReplay(result, imagesReplayAmbiguous, imagesReplayUncertain) {
					stopWalk = true
					retryable = false
				}
				imageReplayStopReason := ""
				if imageMutation(req) && !retrySafe &&
					!(result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300) {
					if !imagesReplayOnReject {
						imageReplayStopReason = "image_failover_disabled"
					} else if !imageFailureMayReplay(result, imagesReplayAmbiguous, imagesReplayUncertain) {
						imageReplayStopReason = "image_failure_not_replayable"
					}
				}
				responsesEndpointRejected := responsesPassthroughFallback && !responsesFallbackTried &&
					result != nil && result.Err == nil &&
					(result.StatusCode == http.StatusNotFound || result.StatusCode == http.StatusMethodNotAllowed)
				replayStopReason := attemptRisk.stopReason(result, responsesInputMismatch || responsesToolShapeRefused || responsesEndpointRejected)
				// 已收到 2xx 响应头再失败，说明上游已经开始执行；即使
				// 当前渠道的重试预算或开关允许重放，也不能二次发送。
				if result != nil && result.StatusCode >= 200 && result.StatusCode < 300 &&
					result.Err != nil && !isLocalFailure(result.Err) && !imagesReplayUncertain {
					replayStopReason = "upstream_accepted_stream_failed"
				}
				if streamInterrupted && result != nil && result.StatusCode >= 200 && result.StatusCode < 300 &&
					!isLocalFailure(result.Err) {
					replayStopReason = "upstream_accepted_stream_failed"
				}
				if imageMutation(req) && imagesReplayUncertain {
					replayStopReason = ""
				}
				if directChannelFailover {
					replayStopReason = ""
				} else if transportAction == store.ErrorRulePassthrough {
					// 只停止当前请求的重试，仍需记录故障并解除粘性绑定。
					replayStopReason = "transport_rule_stop"
				}
				// 控制台里显式配置的 failover 规则由运营者授权：4xx/5xx 命中后
				// 覆盖工具请求的保守拦截，但账号绑定请求仍不能跨渠道。
				if configuredFailoverRule && attemptRisk != accountRequest && !errorRulePassthrough {
					replayStopReason = ""
				}
				if attemptRisk == toolRequest && result != nil && result.Err == nil &&
					result.StatusCode == http.StatusServiceUnavailable && configuredToolServiceUnavailable {
					replayStopReason = ""
				}
				if replayStopReason != "" {
					acceptedStreamFailure := result != nil && result.StatusCode >= 200 && result.StatusCode < 300 &&
						result.Err != nil && !isLocalFailure(result.Err)
					if acceptedStreamFailure || !(result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300) {
						stopWalk = true
						retryable = false
						canTryNextCandidate = false
						previousCategory := category
						category = "replay_stopped_" + replayStopReason
						// 对 2xx 之后的失败，上面只守住当前请求不重放；日志仍
						// 保留原始上游状态和明确的流中止原因。
						if acceptedStreamFailure {
							category = "stream_interrupted"
						}
						if len(replayDecisions) > 0 {
							replayDecisions[len(replayDecisions)-1].ErrorClass = previousCategory
							if acceptedStreamFailure {
								replayDecisions[len(replayDecisions)-1].ReasonCode = "upstream_accepted_stream_failed"
							}
						}
					}
				}
				toolKeyFailover = attemptRisk == toolRequest && replayStopReason == "" &&
					result.Err == nil && (result.StatusCode == http.StatusUnauthorized || result.StatusCode == http.StatusForbidden)
				if attemptRisk == toolRequest && replayStopReason == "" && result.Err == nil &&
					(result.StatusCode == http.StatusUnauthorized || result.StatusCode == http.StatusForbidden ||
						result.StatusCode == http.StatusPaymentRequired || result.StatusCode == http.StatusTooManyRequests ||
						result.StatusCode == http.StatusServiceUnavailable ||
						responsesInputMismatch || responsesToolShapeRefused || responsesEndpointRejected) {
					canTryNextCandidate = true
				}
				if len(replayDecisions) > 0 {
					audit := &replayDecisions[len(replayDecisions)-1]
					audit.Stage = replayStage(result)
					audit.ErrorClass = category
					imageSameKeyAllowed := !imageMutation(req) || !imagesReplayOnReject || imagesReplayUncertain ||
						(imagesReplayAmbiguous && result.Err == nil && result.StatusCode >= 500)
					audit.AllowSameKeyRetry = !directChannelFailover && replayStopReason == "" && imageSameKeyAllowed && retryable && keyAttempt < keyRetries &&
						ctx.Err() == nil && !attemptDeadlineFired
					audit.AllowKeyRotation = !directChannelFailover && replayStopReason == "" && keyIndex+1 < len(apiKeys) &&
						(retryable || toolKeyFailover)
					// AllowCrossChannelFailover 表示当前策略允许重放；实际是否
					// 存在下一候选由 no_alternative_candidate 另行标注。
					audit.AllowCrossChannelFailover = replayStopReason == "" && canTryNextCandidate &&
						ctx.Err() == nil && allowCrossChannelRetries && crossChannelRetries < maxCrossChannelRetries &&
						!pinnedUpstream(req) &&
						(retryable || result.Err == nil && result.StatusCode >= 400 && result.StatusCode < 500) &&
						!(result != nil && result.StatusCode >= 200 && result.StatusCode < 300 && result.Err != nil)
					switch {
					case replayStopReason != "":
						audit.ReasonCode = replayStopReason
					case imageReplayStopReason != "":
						audit.ReasonCode = imageReplayStopReason
					case attemptRisk == toolRequest && (toolKeyFailover || result.Err == nil &&
						explicitToolRefusal(result, responsesInputMismatch || responsesToolShapeRefused || responsesEndpointRejected)):
						audit.ReasonCode = "explicit_refusal"
					case result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300:
						audit.ReasonCode = "upstream_succeeded"
					case audit.AllowSameKeyRetry:
						audit.ReasonCode = "existing_retry_policy"
					case audit.AllowKeyRotation:
						audit.ReasonCode = "key_rotation_after_refusal"
					case audit.AllowCrossChannelFailover && transportAction == store.ErrorRuleFailover:
						audit.ReasonCode = "transport_rule_failover"
					case audit.AllowCrossChannelFailover:
						audit.ReasonCode = "cross_channel_retry_allowed"
					case retryable && keyAttempt >= keyRetries:
						audit.ReasonCode = "same_key_retry_budget_exhausted"
					default:
						audit.ReasonCode = "retry_policy_terminal"
					}
					if audit.AllowCrossChannelFailover && !hasAlternativeCandidate {
						audit.ReasonCode = "no_alternative_candidate"
					}
					if errorRulePassthrough {
						audit.AllowSameKeyRetry = false
						audit.AllowKeyRotation = false
						audit.AllowCrossChannelFailover = false
						audit.ReasonCode = "error_rule_passthrough"
					}
				}
				if errorRulePassthrough || directChannelFailover {
					break
				}
				// The channel consecutive-failure counter is incremented exactly once
				// per failed attempt (inside recordMemberFailure below); counting here
				// too would over-count a multi-key pool (3 keys + member = 4) and
				// trip auto-disable prematurely.
				if result.Err == nil && !retryable && !toolKeyFailover {
					break
				}
				if !retryable && !toolKeyFailover {
					// Local adapter/configuration errors do not heal by re-sending;
					// move to the next key (the channel-level branch decides failover).
					break
				}
				// A dead caller context ends the walk in every mode: re-sending a
				// picture nobody is waiting for only spends money.
				if ctx.Err() != nil {
					break
				}
				// A transport timeout under the blunt image tier is a "the upstream
				// took too long" answer, which is precisely what that tier is for.
				if !imagesReplayUncertain &&
					(errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded)) {
					break
				}
				// Retryable transport/business failures are re-sent on the same key
				// up to channelRetryTimes. Once exhausted, the key pool and then the
				// configured cross-channel retry rounds continue normally.
				//
				// The wider image tiers are the one request family that gets a
				// same-key budget while being a non-idempotent write. It is scoped
				// to 5xx in the warned tier on purpose — a refusal (429/503) still
				// walks on to another key instead of being hammered, because it
				// cannot heal in milliseconds. The blunt tier lifts the scoping,
				// since a timeout is exactly the failure a second try may clear.
				if !retrySafe && !imagesReplayUncertain && !(result.Err == nil && result.StatusCode >= 500) {
					break
				}
				if keyAttempt >= keyRetries {
					break
				}
				if result.Body != nil {
					_ = result.Body.Close()
				}
			}
			// Only the last key attempt for this channel is logged at the attempt counter
			// used for cross-channel retry; intermediate key fails stay on the same attempt.
			// A successful post-refresh replay keeps the refresh_retry attribution.
			if refreshed && result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 {
				category = "refresh_retry"
			}
			if result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 {
				s.clearUpstreamKeyFailure(candidate.Channel.ID, apiKey.CredentialID)
			} else if shouldDemoteUpstreamKey(ctx, result) || (result.Err == nil && (retryable || toolKeyFailover)) {
				s.markUpstreamKeyFailure(candidate.Channel.ID, apiKey.CredentialID)
			}
			if keyIndex == len(apiKeys)-1 || stopWalk || errorRulePassthrough || directChannelFailover || (result.Err == nil && !retryable) ||
				(attemptRisk == toolRequest && (retryable || toolKeyFailover) && keyIndex+1 < len(apiKeys)) {
				recordChannelQueue(result)
				s.recordAttempt(req, candidate, attempt+1, result, category, keyFingerprint(apiKey.Secret), apiKey.CredentialID)
			}
			if stopWalk || errorRulePassthrough || directChannelFailover || (!retryable && !toolKeyFailover) {
				break
			}
			if errors.Is(result.Err, context.Canceled) || errors.Is(result.Err, context.DeadlineExceeded) || ctx.Err() != nil {
				break
			}
			if result.Body != nil {
				_ = result.Body.Close()
			}
		}
		// Keep the soft in-flight count for every key and retry on this channel;
		// release only after the complete channel attempt has been exhausted.
		releaseAttempt()
		if result == nil {
			finishReplayAudit()
			return &relay.Result{Err: ErrCredential}, meta
		}
		if errorRulePassthrough {
			log.Printf("proxy: error rule %q passthrough status=%d model=%s channel=%d (request_id=%s)", errorRuleName, result.StatusCode, req.Model, candidate.Channel.ID, req.RequestID)
			finishReplayAudit()
			return result, meta
		}

		// Success is a 2xx upstream result. A 4xx client error is NOT success:
		// it falls through to the failover branch below so the next channel
		// gets a chance (channel capabilities are heterogeneous).
		if result.Err == nil && result.StatusCode >= 200 && result.StatusCode < 300 {
			if last != nil && last.Body != nil {
				_ = last.Body.Close()
			}
			// A probe success is the answer the operator asked for, not a health
			// signal: member cooldown reset, channel counter, error decay, and
			// latency sampling stay untouched so probe traffic never looks like
			// real traffic to the bookkeeping. The console's 试调 is the same
			// kind of call and is exempted the same way.
			if !req.Probe && !req.Diagnostic {
				if err := s.db.RouteMember.RecordSuccess(candidate.Member.ID, s.now()); err != nil {
					log.Printf("proxy: record success member_id=%d: %v", candidate.Member.ID, err)
				}
				s.decayError(candidate.Channel.ID, req.UpstreamModel)
				s.recordMemberSuccess(candidate.Channel.ID)
				s.resetTransportFails(candidate.Member.ID)
				if s.latencyAware.Load() && result.LatencyMs > 0 {
					s.observeLatency(candidate.Channel.ID, req.UpstreamModel, result.LatencyMs)
				}
			}
			// Bind the successful relay to its session key so the next request
			// of the same conversation prefers this channel (prompt-cache and
			// multi-turn continuity). Admin-pinned probes never bind, and a
			// route that opted out of affinity (routes.sticky_session=false,
			// or the global default off with no override) must not leave a
			// binding behind for when it opts back in.
			if stickyStore != nil && decision.StickyActive && sessionKey != "" && !pinnedUpstream(req) {
				stickyStore.Bind(sessionKey, candidate.Channel.ID, s.now())
			}
			// Hand the gate slot to the response body: the hard ceiling now
			// covers the full stream lifetime (released when the handler closes
			// the body), not just the header phase. The relay handler always
			// closes the body it copies, so non-stream bodies release too.
			if gateHeld && result.Body != nil {
				body := result.Body
				// Direct release (not the guarded releaseGate): the guard is
				// for the defer/early-exit paths; ownership has moved to the
				// body wrapper, which fires exactly once via sync.Once.
				result.Body = &gateBoundBody{ReadCloser: body, release: func() { s.gate.Release(candidate.Channel.ID, gateGen) }}
				gateHeld = false
			}
			if userGateHeld && result.Body != nil {
				body := result.Body
				result.Body = &gateBoundBody{ReadCloser: body, release: func() {
					s.userGate.Release(req.TeamAccess.UserID, userGateGen)
				}}
				userGateHeld = false
			}
			if keyInFlight && result.Body != nil {
				body := result.Body
				result.Body = &gateBoundBody{ReadCloser: body, release: func() {
					s.releaseKey(req.DownstreamKeyID)
				}}
				keyInFlight = false
			}
			if req.UpstreamURLActual != "" {
				// Echo the endpoint that served the request. Without it a client
				// calling a custom path cannot tell which upstream answered once a
				// channel mapping or a per-request override relocated the call.
				if result.Header == nil {
					result.Header = make(http.Header)
				}
				result.Header.Set(UpstreamURLEchoHeader, req.UpstreamURLActual)
			}
			finishReplayAudit()
			return result, meta
		}
		healthCategory := upstreamHealthFailureCategory(result)
		channelFailure := healthCategory != ""
		healthFailureRecorded := false
		// 超过网关自己的单次等待上限，或因副作用风险禁止重放时，仍需
		// 暂时避开失效上游；这只影响后续请求，不会重发当前请求。
		if !monitorSkipped && !req.Probe && !req.Diagnostic && ctx.Err() == nil &&
			channelFailure && (attemptDeadlineFired || stopWalk) {
			s.recordMemberFailure(req, candidate.Member.ID, candidate.Channel.ID, req.UpstreamModel, cooldown, healthCategory)
			if healthCategory == "transport" {
				s.observeTransportFailure(candidate.Member.ID)
			}
			healthFailureRecorded = true
		}
		// 即使当前请求因重放安全而终止，也清除失败渠道的会话绑定，
		// 否则下一次同会话请求仍会优先落到它。
		if !monitorSkipped && !req.Probe && !req.Diagnostic && ctx.Err() == nil &&
			channelFailure && stickyStore != nil && decision.StickyActive &&
			stickyStore.UnbindIf(sessionKey, candidate.Channel.ID, s.now()) {
			stickyStore.RecordEscape()
		}
		// 调用方取消始终终止。单次超时仅在未写出或显式允许换渠道时继续。
		if ctx.Err() != nil || attemptDeadlineFired && !preWriteTimeoutFailover && !directChannelFailover ||
			(errors.Is(result.Err, context.Canceled) && !retryable) {
			finishReplayAudit()
			return result, meta
		}
		if result.Err == nil && result.StatusCode >= 400 && result.StatusCode < 500 {
			if isUpstreamConcurrencyLimit(result) && result.StatusCode == http.StatusBadRequest &&
				attemptRisk != accountRequest && !pinnedUpstream(req) {
				// The capacity refusal was already classified as retryable above.
				// Continue the normal candidate walk instead of returning 400 to
				// the caller while healthy candidates remain.
				goto nextCandidate
			}
			if responsesInputMismatch && !retrySafe {
				// 如果又发出了 Chat 请求，只能根据这次的结果决定是否可以换渠道。
				switch result.StatusCode {
				case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
					canTryNextCandidate = true
					retryable = false // 协议拒绝与密钥无关，排除整个渠道。
				case http.StatusTooManyRequests:
					canTryNextCandidate = true
				}
			}
			if responsesFallbackTried && result.StatusCode == http.StatusTooManyRequests && attemptRisk != accountRequest {
				canTryNextCandidate = true
			}
		}
		if category == "replay_stopped_upstream_accepted_stream_failed" {
			if !healthFailureRecorded {
				s.recordMemberFailure(req, candidate.Member.ID, candidate.Channel.ID, req.UpstreamModel, cooldown, category)
				healthFailureRecorded = true
			}
			memberScopedFailure = true
		}
		if retryable {
			// 429/5xx take the fixed cooldown (extended by Retry-After).
			// Transport failures (refused/TLS/timeout) get the jitter
			// exemption: the first failure of a consecutive streak earns no
			// cooldown, a repeat does — the channel never silently keeps
			// eating full timeouts on every request. ignore_monitor rules
			// skip bookkeeping entirely.
			if !healthFailureRecorded && !monitorSkipped && !req.Probe && !req.Diagnostic {
				penalty := retryAfterCooldown(result.Header, s.now(), cooldown)
				if category == "transport" {
					penalty = s.transportPenalty(candidate.Member.ID, cooldown)
					s.observeTransportFailure(candidate.Member.ID)
				}
				s.recordMemberFailure(req, candidate.Member.ID, candidate.Channel.ID, req.UpstreamModel, penalty, category)
			}
			// Two-layer fallback scope: an upstream that ANSWERED (any status,
			// or a stream that died mid-flight — surfaced as the
			// stream_interrupted category) speaks for this name's account;
			// retire the variant and keep walking the channel's other names.
			// No HTTP response at all (connection refused, TLS, DNS) or an auth
			// failure applies to everything on the channel.
			switch {
			case category == "stream_interrupted" && !directChannelFailover:
				memberScopedFailure = true
			case errors.Is(result.Err, ErrEmptyCompletion):
				// An empty 2xx (body or stream) still speaks for this name's
				// account — retire the variant, keep walking this channel.
				memberScopedFailure = true
			case result.Err == nil && result.StatusCode >= 400 &&
				result.StatusCode != http.StatusUnauthorized && result.StatusCode != http.StatusForbidden &&
				result.StatusCode != http.StatusServiceUnavailable:
				memberScopedFailure = true
			}
			if pinnedUpstream(req) {
				finishReplayAudit()
				return finalizeResponsesRefusal(result), meta
			}
		} else if stopWalk && channelFailure && !healthFailureRecorded &&
			!monitorSkipped && !req.Probe && !req.Diagnostic {
			s.recordMemberFailure(req, candidate.Member.ID, candidate.Channel.ID, req.UpstreamModel, cooldown, healthCategory)
			if healthCategory == "transport" {
				s.observeTransportFailure(candidate.Member.ID)
			}
		} else if !stopWalk && result.Err == nil && result.StatusCode >= 400 && result.StatusCode < 500 {
			// A model_not_found / unknown-model response is permanent for this
			// channel × real-name combination. Detected once here: the blacklist
			// write below keys on the EFFECTIVE (mapped) name so sibling
			// variants sharing the alias stay untouched, and the failover tail
			// retires only this member even when monitor bookkeeping is skipped.
			notFound := !responsesInputMismatch && isModelNotFoundError(result.StatusCode, modelNotFoundText(result))
			if notFound {
				memberScopedFailure = true
			}
			// 4xx client error: fail over to the next channel — a different
			// upstream may accept the same request (channel capabilities are
			// heterogeneous: one gateway may reject reasoning_effort=max while
			// another accepts it). Cool the member down so this channel is
			// skipped for a while, but do NOT count toward the channel's
			// consecutive-failure tally or auto-disable: the request itself may
			// be at fault, and counting would let a bad client request take
			// down every channel via repeated 4xx failover.
			if !monitorSkipped {
				if notFound {
					// The blacklist write stays probe-visible: a probe discovering
					// a dead model name on a channel is exactly what the blacklist
					// exists to record.
					if err := s.db.BlockModel(candidate.Channel.ID, effectiveModel, category); err != nil {
						log.Printf("proxy: block model channel=%d model=%s: %v", candidate.Channel.ID, effectiveModel, err)
					}
					log.Printf("proxy: model %s not found on channel %d — blacklisted (request_id=%s)", effectiveModel, candidate.Channel.ID, req.RequestID)
				}
				// Probes (and the console's 试调) are pinned synthetic traffic: a
				// 4xx here is information, not a fault, so member cooldown and
				// error bookkeeping stay untouched (recordMemberFailure guards the
				// same way on the retryable path).
				if !req.Probe && !req.Diagnostic {
					if s.faultProtectionEnabled.Load() {
						if err := s.db.RouteMember.RecordFailure(candidate.Member.ID, s.now(), cooldown, category); err != nil {
							log.Printf("proxy: record 4xx member failure member_id=%d: %v", candidate.Member.ID, err)
						}
					}
					s.observeError(candidate.Channel.ID, req.UpstreamModel)
				}
			}
			if pinnedUpstream(req) {
				finishReplayAudit()
				return result, meta
			}
			goto nextCandidate
		} else {
			// Local adapter/configuration errors and non-4xx client errors are
			// returned directly: the same adapter logic would fail identically
			// on every channel, so failover cannot help.
			finishReplayAudit()
			return finalizeResponsesRefusal(result), meta
		}

	nextCandidate:
		finishReplayAudit()
		if memberScopedFailure {
			excludedMembers[candidate.Member.ID] = struct{}{}
			constraint.PreferChannel = candidate.Channel.ID
		} else {
			excludedChannels[candidate.Channel.ID] = struct{}{}
			constraint.PreferChannel = 0
		}
		if last != nil && last.Body != nil {
			_ = last.Body.Close()
		}
		last = preserve(result)
		lastMeta = meta
		releaseGate()
		if result.Body != nil {
			_ = result.Body.Close()
		}
	}
	if last != nil {
		// A Responses client whose request cannot be expressed as a chat
		// completion (stored conversation, non-function tools) has no fallback
		// path: the upstream has no native /v1/responses surface, so all we hold
		// is its 404. Passing that through tells the client nothing — "404 page
		// not found" reads as "this gateway has no Responses endpoint" — while
		// the real reason is a capability the request needs. The routing decision
		// above is untouched (the 404 still drove the walk); only the final
		// message changes, and only when every channel said the same thing.
		if finalized := finalizeResponsesRefusal(last); finalized != last {
			return finalized, lastMeta
		}
		return last, lastMeta
	}
	return &relay.Result{Err: routing.ErrNoEligible}, lastMeta
}

// refreshCredentialAndReplay re-establishes the channel's session-style
// credential (kind session/access_token) after an upstream 401, then
// re-resolves the key pool so the replay uses the refreshed secret. Reports
// whether the refresh succeeded AND the pool was replaced.
func (s *Service) refreshCredentialAndReplay(ctx context.Context, candidate *domain.RoutingCandidate, apiKeys *[]upstreamKey, model string) bool {
	if candidate == nil || candidate.Channel.CredentialID == nil || *candidate.Channel.CredentialID <= 0 {
		return false
	}
	cred, err := s.db.Credential.GetByID(*candidate.Channel.CredentialID)
	if err != nil || cred == nil {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(cred.Kind))
	if kind != "session" && kind != "access_token" {
		return false
	}
	ok, refreshErr := s.credentialRefresher.RefreshForRelay(ctx, cred.ID)
	if refreshErr != nil {
		log.Printf("proxy: 401 refresh credential=%d channel=%d: %v", cred.ID, candidate.Channel.ID, refreshErr)
		return false
	}
	if !ok {
		return false
	}
	freshKeys, err := s.resolveAPIKeyPool(candidate.Channel, model)
	if err != nil || len(freshKeys) == 0 {
		return false
	}
	*apiKeys = freshKeys
	log.Printf("proxy: 401 refreshed credential=%d channel=%d, replaying (request_id=%s)", cred.ID, candidate.Channel.ID, "")
	return true
}

// pinnedUpstream reports whether the caller pinned an exact upstream — the
// admin console's 试调, or a probe. Pinned traffic is a diagnostic: it never
// fails over to another channel, and it never binds a sticky session (a route
// that did not choose the channel must not inherit the affinity).
func pinnedUpstream(req Request) bool {
	return req.PreferChannelID > 0 || req.PreferMemberID > 0
}

// 判断当次路由快照中是否还存在可切换的其他渠道；同渠道的其他成员只算
// 变体回退，不算第二个跨渠道候选。
func auditHasEligibleCrossChannel(decision routing.Decision, currentChannelID int64) bool {
	for _, evaluation := range decision.Candidates {
		if evaluation.Eligible && evaluation.Candidate.Channel.ID != currentChannelID {
			return true
		}
	}
	return false
}

func pickPreferred(decision routing.Decision, channelID, memberID int64) (domain.RoutingCandidate, bool) {
	if memberID > 0 {
		for _, evaluation := range decision.Candidates {
			if evaluation.Eligible && evaluation.Candidate.Member.ID == memberID {
				return evaluation.Candidate, true
			}
		}
		return domain.RoutingCandidate{}, false
	}
	for _, evaluation := range decision.Candidates {
		if evaluation.Eligible && evaluation.Candidate.Channel.ID == channelID {
			return evaluation.Candidate, true
		}
	}
	return domain.RoutingCandidate{}, false
}

// PinFailure carries the reason an explicitly chosen upstream could not be
// used. It wraps ErrPreferredChannel so every existing errors.Is check keeps
// working while the console gets a code it can translate.
type PinFailure struct{ Code string }

func (e *PinFailure) Error() string { return "proxy: preferred upstream unusable (" + e.Code + ")" }

func (e *PinFailure) Unwrap() error { return ErrPreferredChannel }

// pinFailure explains WHY the upstream the caller named cannot be used. The
// console's 试调 and the health probes both pin a row, and a single generic
// "preferred channel unavailable" made a disabled member, an empty key pool and
// a cooling channel look like one and the same fault.
func pinFailure(decision routing.Decision, req Request) error {
	reasons := map[routing.Reason]bool{}
	found := false
	for _, evaluation := range decision.Candidates {
		if req.PreferMemberID > 0 {
			if evaluation.Candidate.Member.ID != req.PreferMemberID {
				continue
			}
		} else if evaluation.Candidate.Channel.ID != req.PreferChannelID {
			continue
		}
		found = true
		for _, reason := range evaluation.Reasons {
			reasons[reason] = true
		}
	}
	code := "preferred_channel_unavailable"
	switch {
	case !found:
		// The route does not hold that upstream at all: the row was deleted, or
		// the pin belongs to a different model.
		code = "pinned_upstream_not_member"
	case reasons[routing.ReasonMemberDisabled]:
		code = "pinned_upstream_member_disabled"
	case reasons[routing.ReasonChannelDisabled]:
		code = "pinned_upstream_channel_disabled"
	case reasons[routing.ReasonCredentialAbsent]:
		code = "pinned_upstream_no_credential"
	case reasons[routing.ReasonCoolingDown]:
		code = "pinned_upstream_cooling_down"
	case reasons[routing.ReasonInvalidWeight]:
		code = "pinned_upstream_invalid_weight"
	}
	return &PinFailure{Code: code}
}

func isBinaryResponsePath(path string) bool {
	return strings.EqualFold(strings.Trim(path, "/"), "audio/speech")
}

func transformedContentType(path, adapterName, upstream string) string {
	if isBinaryResponsePath(path) {
		if strings.TrimSpace(upstream) != "" {
			return upstream
		}
		return "application/octet-stream"
	}
	// OpenAI-compatible passthrough may expose a non-JSON media type for
	// future binary endpoints; do not overwrite it during the no-op transform.
	if adapterName == "openai-compatible" && strings.TrimSpace(upstream) != "" {
		media := strings.ToLower(strings.TrimSpace(strings.SplitN(upstream, ";", 2)[0]))
		if media != "application/json" && media != "text/json" {
			return upstream
		}
	}
	return "application/json"
}

func clampInt(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

func requestHeader(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// clientIdentityHeaderNames 是 Codex 等官方客户端用于标识协议与客户端身份的头。
// 它们必须随转发进入上游，但不能扩大到 Authorization、Cookie 等凭据或跳转头。
var clientIdentityHeaderNames = []string{
	"User-Agent",
	"Originator",
	"OpenAI-Beta",
	"Session_id",
	"Conversation_id",
}

// applyClientIdentityHeaders 将下游客户端身份头带到上游请求。
// 渠道的 header_override 在这之后应用，因此仍可显式覆盖上游要求的 UA 或 Originator。
func applyClientIdentityHeaders(headers http.Header, client map[string]string) {
	for _, name := range clientIdentityHeaderNames {
		if value := requestHeader(client, name); value != "" {
			headers.Set(name, value)
		}
	}
}

// applyCodexResponsesHeaders 补齐原生 Responses 请求的会话信息，保留显式配置的上游请求头。
func applyCodexResponsesHeaders(headers http.Header, client map[string]string) {
	for _, name := range [...]string{
		"Session-Id",
		"Thread-Id",
		"X-Client-Request-Id",
		"X-Codex-Parent-Thread-Id",
		"X-Codex-Window-Id",
		"X-Codex-Turn-Metadata",
		"X-Codex-Turn-State",
		"X-Openai-Subagent",
	} {
		if _, configured := headers[name]; configured {
			continue
		}
		if value := requestHeader(client, name); value != "" {
			headers.Set(name, value)
		}
	}
}

// retrySafeRequest reports whether a failed attempt may be replayed on another
// channel or upstream key.
//
// The matrix it encodes is a safety contract, not a tuning knob:
//
//	path                default   with Idempotency-Key
//	images/*            no        no   (a header cannot dedupe across channels)
//	audio/*             no        yes
//	videos/*, video/*   no        yes
//	music/*             no        yes
//	responses           no        yes
//	everything else     yes       yes
//
// Anything that generates and bills an artifact defaults to no: the upstream
// may have accepted and charged it before the failure reached us. Read-like
// calls (chat, completions, embeddings, moderations, and custom paths such as
// TypeSafe's /v1/systemone) keep their retries.
func retrySafeRequest(req Request) bool {
	if !isWriteMethod(req.Method) {
		return true
	}
	path := normalizedRelayPath(req.OpenAIPath)
	// Image operations may already have been accepted and charged. An
	// idempotency header cannot guarantee deduplication across channels/keys.
	if strings.HasPrefix(path, "images/") {
		return false
	}
	// 压缩可能改写上游会话状态，结果绑定原账号，因此不能跨渠道重放。
	if path == "responses/compact" {
		return false
	}
	if requestHeader(req.Headers, "Idempotency-Key") != "" {
		return true
	}
	if strings.HasPrefix(path, "audio/") {
		return false
	}
	// Video and music generation produce a billable artifact and are charged on
	// acceptance, so a replay is a second charge. They are not registered
	// endpoints: they arrive through the /v1/* passthrough, which means nothing
	// else in the relay knows about them and they would otherwise inherit
	// retries by falling through to the line below.
	//
	// Named explicitly rather than "anything unregistered", because an unknown
	// custom path is usually a read-like call (TypeSafe's /v1/systemone is the
	// reference case) and those should keep their retries.
	if hasPathPrefix(path, "videos/", "video/", "music/") {
		return false
	}
	if path == "responses" || strings.HasPrefix(path, "responses/") {
		return false
	}
	return true
}

// hasPathPrefix reports whether path starts with any of prefixes. It exists so
// the non-idempotent families read as one list instead of a chain of HasPrefix
// calls, which is how a new family gets forgotten.
func hasPathPrefix(path string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// isWriteMethod reports whether the method mutates upstream state. Reads are
// always replayable, so the retry matrix only ever reasons about these.
func isWriteMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// normalizedRelayPath lowercases the OpenAI path, drops the surrounding slashes
// and the /v1 prefix, so "v1/images/edits", "/v1/images/edits" and
// "images/edits" all match the retry matrix the same way.
func normalizedRelayPath(path string) string {
	return strings.TrimPrefix(strings.Trim(strings.ToLower(path), "/"), "v1/")
}

// imageMutation reports whether this request is an image write — the only
// family the IMAGES_FAILOVER_ENABLED escape hatch applies to. Reads never reach
// this decision: they are retry-safe already.
func imageMutation(req Request) bool {
	if !isWriteMethod(req.Method) {
		return false
	}
	return strings.HasPrefix(normalizedRelayPath(req.OpenAIPath), "images/")
}

// imageFailureMayReplay decides, for an opted-in image request, whether the
// failed attempt may be replayed on another key or channel.
//
// The exception exists because image writes are expensive one-shot artifacts,
// so the default answer to every failure is "no". But "no" costs the operator a
// dead request whenever the upstream merely refused to start — and those cases
// are unambiguous. So the whitelist is built the other way round: replay only
// what cannot possibly have generated anything.
//
//	transport error, no status      no   — may have been accepted
//	2xx with no usable body         no   — it ran, the answer was just empty
//	504                             no   — gave up waiting; work is likely running
//	5xx while includeAmbiguous      yes  — it answered, so the operator chose to
//	                                       trade a possible second bill for a retry
//	429, 503, 529, 530              yes  — refused before generating (overload/rate limit)
//	400, 401, 403, 404, 405, …      yes  — the request itself was refused
//
// includeUncertain is the blunt tier: every "no" above flips to "yes". It does
// not argue that the failure was safe — it accepts that the upstream may be
// holding a finished image and a charge, and replays anyway, because the
// operator decided a usable picture beats a dead request. Local adapter
// failures stay fatal even here: they are our own bug, not an upstream answer,
// and re-sending them only burns the retry budget.
func imageFailureMayReplay(result *relay.Result, includeAmbiguous, includeUncertain bool) bool {
	if result == nil {
		return false
	}
	if includeUncertain {
		if result.Err != nil {
			return !isLocalFailure(result.Err)
		}
		return true
	}
	// No HTTP answer at all, or a stream that died after the upstream had
	// already accepted the generation.
	if result.Err != nil {
		return false
	}
	if result.StatusCode >= 200 && result.StatusCode < 300 {
		// A success: the caller returns it, nothing to stop.
		return true
	}
	switch result.StatusCode {
	case http.StatusTooManyRequests,
		http.StatusServiceUnavailable,
		// Cloudflare / Anthropic overload codes: the edge refused the request
		// before it reached a worker.
		529, 530:
		return true
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity:
		return true
	}
	if includeAmbiguous && result.StatusCode >= 500 && result.StatusCode != http.StatusGatewayTimeout {
		// The warned tier: the upstream answered, so it is not a lost
		// connection — but a 500/502 can also arrive after the picture was
		// generated and charged. The operator opted into that trade.
		//
		// 504 is carved out on purpose: it means "I gave up waiting", which is
		// the strongest signal that the generation is still running.
		return true
	}
	return false
}

// UpstreamURLEchoHeader names the response header carrying the URL the gateway
// actually called (scheme + host + path). The proxy sets it on the relay result
// so the relay handler can forward it to the client and the operator can see,
// without reading a log, which endpoint a custom-path call reached.
const UpstreamURLEchoHeader = "X-Meta-Upstream-URL"

// DroppedToolsEchoHeader names the server-side tools a Responses→chat fallback
// had to drop (web_search, mcp, ...). A chat upstream cannot run them, so the
// turn proceeds without them — and without this header nobody could tell
// afterwards why the model never searched. It is set on the relay result and
// forwarded to the client by the relay handler.
const DroppedToolsEchoHeader = "X-Meta-Dropped-Tools"

// upstreamFieldValue reads a per-request endpoint field, preferring the request
// body over the caller's headers (a body value is the more explicit statement of
// intent; the header is what a payload rule or a pin sets). Both spellings of a
// field are accepted — upstream_path and upstream-path, upstream_url and
// upstream-url — because a JSON body key and an HTTP header naturally differ.
func upstreamFieldValue(body []byte, headers map[string]string, field string) string {
	alternative := strings.ReplaceAll(field, "_", "-")
	if len(body) > 0 {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(body, &doc); err == nil {
			for _, key := range []string{field, alternative} {
				if raw, ok := doc[key]; ok {
					var value string
					if err := json.Unmarshal(raw, &value); err == nil {
						return strings.TrimSpace(value)
					}
				}
			}
		}
	}
	for key, value := range headers {
		normalized := strings.ReplaceAll(key, "_", "-")
		if strings.EqualFold(normalized, alternative) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// upstreamFields decodes the two endpoint override fields from a request body
// and the caller headers. Both are validated so a malformed value is rejected up
// front instead of being forwarded to an unintended endpoint.
//
// It reads the caller's post-rewrite body, so a payload rule that writes
// `upstream_path` (or `upstream_url`) for one model retargets THAT model's
// request and no other.
func upstreamFields(body []byte, headers map[string]string) (path string, urlOverride string, err error) {
	path = upstreamFieldValue(body, headers, "upstream_path")
	urlOverride = upstreamFieldValue(body, headers, "upstream_url")
	if urlOverride == "" && path != "" && (strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://")) {
		// `upstream_path` carrying a whole URL is the natural mistake; accept it
		// as the url override rather than rejecting a field name.
		urlOverride, path = path, ""
	}
	if path != "" && !adapters.IsSafeURLPathSuffix(path) {
		return "", "", errors.New("upstream_path must be a simple path (letters, digits, '-', '.', '/'; at most 8 segments)")
	}
	if urlOverride != "" {
		parsed, parseErr := url.Parse(urlOverride)
		if parseErr != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil {
			return "", "", errors.New("upstream_url must be an absolute http(s) URL")
		}
	}
	return path, urlOverride, nil
}

func (s *Service) resolveUpstreamURL(channel domain.Channel, apiPath string, adapter adapters.ForwardAdapter, model string) (string, error) {
	baseURL := strings.TrimSpace(channel.BaseURL)
	if baseURL == "" {
		if channel.SiteID == nil {
			return "", fmt.Errorf("proxy: channel base url unavailable")
		}
		site, err := s.db.Site.GetByID(*channel.SiteID)
		if err != nil || site == nil || strings.TrimSpace(site.BaseURL) == "" {
			return "", fmt.Errorf("proxy: channel base url unavailable")
		}
		baseURL = site.BaseURL
	}
	// Channel-level path override/map runs BEFORE the adapter's join, but the
	// join itself must also change: the passthrough adapter's <base>/v1/<path>
	// rule is exactly the assumption a mapped channel is escaping (a provider
	// whose API root is /api/paas/v4 must not gain a /v1 segment).
	if channelMap := ParseUpstreamMap(channel.UpstreamPathOverride, channel.UpstreamPathMap, "", ""); !channelMap.Empty() {
		apiPath = channelMap.ResolvePath(apiPath, model)
		if _, isOpenAI := adapter.(adapters.OpenAIPassthroughAdapter); isOpenAI || adapter.Name() == "openai-compatible" {
			joined, joinErr := adapters.JoinRawPath(baseURL, apiPath)
			if joinErr != nil {
				return "", fmt.Errorf("%w: %v", adapters.ErrInvalidURL, joinErr)
			}
			return joined, nil
		}
	}
	upstreamURL, err := adapter.BuildUpstreamURL(baseURL, apiPath)
	if err != nil {
		// Preserve the adapter's concrete reason for logs/tests while marking
		// this as a local configuration failure so retry and health accounting
		// never treat it as an upstream outage.
		return "", fmt.Errorf("%w: %v", adapters.ErrInvalidURL, err)
	}
	return upstreamURL, nil
}
