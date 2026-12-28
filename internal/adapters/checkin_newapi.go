package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	newAPICheckinPath = "/api/user/checkin"
	newAPIPowPath     = "/api/user/pow/challenge"
	powBudget         = 10 * time.Second
)

// NewAPICheckinAdapter implements the New-API check-in lifecycle:
// status -> optional PoW challenge -> claim -> strict status readback.
type NewAPICheckinAdapter struct {
	name       string
	client     *http.Client
	userHeader bool
	now        func() time.Time
	wait       func(context.Context, time.Duration) error
	legacy     *JSONCheckinAdapter
}

// NewNewAPICheckinAdapter creates the New-API family adapter. userHeader is
// false for the One-API protocol, which does not require New-Api-User.
func NewNewAPICheckinAdapter(name string, client *http.Client, userHeader bool) *NewAPICheckinAdapter {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 15 * time.Second}}
	}
	return &NewAPICheckinAdapter{
		name: name, client: client, userHeader: userHeader, now: time.Now,
		wait:   defaultCheckinWait,
		legacy: NewJSONCheckinAdapter(name, client, userHeader),
	}
}

// Name returns the site family label used in diagnostics.
func (a *NewAPICheckinAdapter) Name() string { return a.name }

// RequiresPlatformUserID reports whether the compatibility user-id headers are
// needed.
func (a *NewAPICheckinAdapter) RequiresPlatformUserID() bool { return a.userHeader }

// Checkin keeps the legacy interface for callers that do not inspect evidence.
func (a *NewAPICheckinAdapter) Checkin(ctx context.Context, input CheckinInput) (CheckinResult, error) {
	result, _, err := a.CheckinWithEvidence(ctx, input)
	return result, err
}

// CheckinWithEvidence runs the complete New-API lifecycle. The status endpoint
// is the same path with GET, matching the current New-API and One-API forks.
func (a *NewAPICheckinAdapter) CheckinWithEvidence(ctx context.Context, input CheckinInput) (CheckinResult, CheckinEvidence, error) {
	path := strings.TrimSpace(input.CheckinPath)
	if path == "" {
		path = newAPICheckinPath
	}
	statusEndpoint, err := checkinEndpoint(input.BaseURL, path)
	if err != nil {
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{Kind: ErrorInvalidURL}
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\?#%") || strings.Contains(path, "..") {
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{Kind: ErrorInvalidURL}
	}
	claimEndpoint, err := checkinEndpoint(input.BaseURL, path)
	if err != nil {
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{Kind: ErrorInvalidURL}
	}

	before, err := a.status(ctx, statusEndpoint, input)
	if err != nil {
		if isUnavailableStatus(err) {
			// Older One-API/New-API forks have no GET status endpoint. Keep
			// their proven POST contract rather than making every legacy site
			// fail after the strict path was added, but do not present the
			// unconfirmable legacy receipt as a verified success.
			result, legacyErr := a.legacy.Checkin(ctx, input)
			evidence := CheckinEvidence{Protocol: "new-api-legacy-json"}
			if legacyErr == nil && result.Outcome == CheckinSuccess {
				return CheckinResult{}, evidence, &CheckinError{
					Kind:     ErrorUnconfirmed,
					Category: "legacy_unconfirmed",
					Message:  "legacy New-API check-in endpoint has no status readback; update the site to the status-capable protocol",
				}
			}
			return result, evidence, legacyErr
		}
		return CheckinResult{}, CheckinEvidence{}, err
	}
	evidence := CheckinEvidence{Protocol: "new-api-status"}
	if !before.Enabled {
		return CheckinResult{
			Outcome: CheckinSkipped, Category: "checkin_disabled",
			Message: "site reports daily check-in is disabled",
		}, evidence, nil
	}
	if before.CheckedInToday {
		evidence.AlreadyBefore = true
		evidence.Verified = true
		return CheckinResult{
			Outcome: CheckinSuccess, Category: "already_checked_in",
			Message: "server status confirms today is already checked in",
			Reward:  before.Reward,
		}, evidence, nil
	}

	pow, powErr := a.powChallenge(ctx, input)
	if powErr != nil {
		return CheckinResult{}, evidence, powErr
	}
	claim, err := a.claim(ctx, claimEndpoint, input, pow)
	if err != nil {
		return CheckinResult{}, evidence, err
	}
	evidence.ClaimSent = true
	if claim.Outcome == CheckinSkipped {
		return claim, evidence, nil
	}
	if claim.Category == "already_checked_in" {
		if err := a.waitAfterClaim(ctx); err != nil {
			return CheckinResult{}, evidence, err
		}
		after, afterErr := a.status(ctx, statusEndpoint, input)
		if afterErr != nil {
			return CheckinResult{}, evidence, &CheckinError{
				Kind:    ErrorUnconfirmed,
				Message: "claim said already checked in, but status readback failed: " + checkinErrorDetail(afterErr),
			}
		}
		if !after.CheckedInToday {
			return CheckinResult{}, evidence, &CheckinError{
				Kind:    ErrorUnconfirmed,
				Message: "claim said already checked in, but status still reports not checked in today",
			}
		}
		evidence.Verified = true
		return CheckinResult{
			Outcome: CheckinSuccess, Category: "already_checked_in",
			Message: "server status confirms today is already checked in",
			Reward:  firstNonEmpty(after.Reward, before.Reward),
		}, evidence, nil
	}

	if err := a.waitAfterClaim(ctx); err != nil {
		return CheckinResult{}, evidence, err
	}
	after, afterErr := a.status(ctx, statusEndpoint, input)
	if afterErr != nil {
		return CheckinResult{}, evidence, &CheckinError{
			Kind:    ErrorUnconfirmed,
			Message: "claim response was received, but status readback failed: " + checkinErrorDetail(afterErr),
		}
	}
	if !after.CheckedInToday {
		return CheckinResult{}, evidence, &CheckinError{
			Kind:    ErrorUnconfirmed,
			Message: "claim response was received, but server status still reports not checked in today",
		}
	}
	evidence.Verified = true
	reward := firstNonEmpty(claim.Reward, after.Reward, before.Reward)
	return CheckinResult{
		Outcome: CheckinSuccess, Category: "checked_in",
		Message: "check-in succeeded and server status confirmed today is checked in",
		Reward:  reward, RewardIsQuota: claim.Reward != "" && claim.RewardIsQuota,
	}, evidence, nil
}

func (a *NewAPICheckinAdapter) waitAfterClaim(ctx context.Context) error {
	if a.wait == nil {
		return nil
	}
	return a.wait(ctx, checkinReadbackDelay)
}

// isUnavailableStatus recognizes the two "not implemented" responses from a
// legacy check-in endpoint. Other failures stay visible instead of silently
// downgrading the protocol.
func isUnavailableStatus(err error) bool {
	var checkinErr *CheckinError
	return errors.As(err, &checkinErr) && checkinErr.Kind == ErrorPayload && checkinErr.Unavailable
}

// checkinErrorDetail keeps a readback failure actionable without exposing
// request bodies or credentials.
func checkinErrorDetail(err error) string {
	var checkinErr *CheckinError
	if errors.As(err, &checkinErr) && strings.TrimSpace(checkinErr.Message) != "" {
		return redactCheckinDetail(checkinErr.Message)
	}
	if errors.Is(err, context.Canceled) {
		return "request canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "request timed out"
	}
	return "upstream response was unavailable"
}

type newAPIStatus struct {
	Enabled        bool
	CheckedInToday bool
	Reward         string
}

// status reads the authoritative status endpoint. A successful response must
// contain boolean enabled and checked_in_today fields; otherwise the site is
// not treated as a New-API check-in host.
func (a *NewAPICheckinAdapter) status(ctx context.Context, endpoint string, input CheckinInput) (newAPIStatus, error) {
	body, status, retryAfter, err := a.request(ctx, http.MethodGet, endpoint, input, nil)
	if err != nil {
		return newAPIStatus{}, err
	}
	if checkinEndpointUnavailable(status, body) {
		return newAPIStatus{}, &CheckinError{
			Kind: ErrorPayload, Status: status, Unavailable: true,
			Message: "New-API check-in status endpoint is unavailable",
		}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return newAPIStatus{}, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	if status < 200 || status >= 300 {
		return newAPIStatus{}, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	var envelope struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Success == nil {
		return newAPIStatus{}, &CheckinError{Kind: ErrorPayload, Message: "check-in status response is not valid JSON"}
	}
	if !*envelope.Success {
		if isInactiveMessage(envelope.Message) {
			return newAPIStatus{}, nil
		}
		return newAPIStatus{}, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(envelope.Message)}
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Data, &data); err != nil {
		return newAPIStatus{}, &CheckinError{Kind: ErrorPayload, Message: "check-in status response has no data object"}
	}
	var stats map[string]json.RawMessage
	if raw, ok := data["stats"]; ok {
		_ = json.Unmarshal(raw, &stats)
	}
	enabled, ok := boolField(data, "enabled")
	if !ok {
		return newAPIStatus{}, &CheckinError{Kind: ErrorPayload, Message: "check-in status response lacks enabled boolean"}
	}
	checked, ok := boolField(data, "checked_in_today")
	if !ok {
		checked, ok = boolField(stats, "checked_in_today")
	}
	if !ok {
		return newAPIStatus{}, &CheckinError{Kind: ErrorPayload, Message: "check-in status response lacks checked_in_today boolean"}
	}
	reward := firstJSONString(data, "reward_amount")
	if reward == "" {
		reward = firstJSONString(data, "quota_awarded")
	}
	if reward == "" {
		reward = firstJSONString(stats, "reward")
	}
	return newAPIStatus{Enabled: enabled, CheckedInToday: checked, Reward: reward}, nil
}

// claim posts the claim action and parses its receipt. It does not decide that
// the daily task is complete; the status readback above is authoritative.
func (a *NewAPICheckinAdapter) claim(ctx context.Context, endpoint string, input CheckinInput, pow *powChallenge) (CheckinResult, error) {
	if pow != nil {
		query := url.Values{}
		query.Set("pow_challenge", pow.ID)
		nonce, solveErr := solvePow(pow, a.now, powBudget)
		if solveErr != nil {
			return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Message: solveErr.Error()}
		}
		query.Set("pow_nonce", nonce)
		if separator := strings.IndexByte(endpoint, '?'); separator >= 0 {
			endpoint += "&" + query.Encode()
		} else {
			endpoint += "?" + query.Encode()
		}
	}
	body, status, retryAfter, err := a.request(ctx, http.MethodPost, endpoint, input, strings.NewReader(input.Body))
	if err != nil {
		return CheckinResult{}, err
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Status: status, Message: "New-API check-in endpoint is unavailable"}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return CheckinResult{}, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	if status == http.StatusConflict {
		// Some New-API forks report a duplicate daily claim as 409. The
		// final status readback below still decides whether this is success.
		var envelope struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &envelope) == nil && alreadyCheckedIn(envelope.Message) {
			return CheckinResult{
				Outcome: CheckinSuccess, Category: "already_checked_in",
				Message: "server says already checked in",
			}, nil
		}
	}
	if status < 200 || status >= 300 {
		return CheckinResult{}, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	var envelope struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
		Code    string `json:"code"`
		Data    struct {
			Reward       any `json:"reward"`
			QuotaAwarded any `json:"quota_awarded"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Success == nil {
		return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Message: "check-in response is not valid JSON"}
	}
	if !*envelope.Success {
		if alreadyCheckedIn(envelope.Message) || strings.EqualFold(envelope.Code, "ALREADY_CHECKED_IN") {
			return CheckinResult{Outcome: CheckinSuccess, Category: "already_checked_in", Message: "server says already checked in"}, nil
		}
		if isInactiveMessage(envelope.Message) || isChallengeMessage(envelope.Message) {
			return CheckinResult{Outcome: CheckinSkipped, Category: "manual_required", Message: redactCheckinDetail(envelope.Message)}, nil
		}
		return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(envelope.Message)}
	}
	reward := envelope.Data.Reward
	if reward == nil {
		reward = envelope.Data.QuotaAwarded
	}
	rewardValue := rewardString(reward)
	if !validNonNegativeNumber(rewardValue) {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "New-API claim response lacks a valid reward field",
		}
	}
	return CheckinResult{
		Outcome: CheckinSuccess, Category: "checked_in",
		Message: "claim response received; waiting for status confirmation",
		Reward:  rewardValue, RewardIsQuota: envelope.Data.Reward == nil && envelope.Data.QuotaAwarded != nil,
	}, nil
}

func validNonNegativeNumber(raw string) bool {
	value, ok := parseFiniteNumber(raw)
	return ok && value >= 0
}

type powChallenge struct {
	ID         string
	Prefix     string
	Difficulty int
	ExpiresAt  float64
}

// powChallenge returns nil when the site does not implement the challenge
// endpoint, allowing legacy forks to continue with a plain claim.
func (a *NewAPICheckinAdapter) powChallenge(ctx context.Context, input CheckinInput) (*powChallenge, error) {
	endpoint, err := checkinEndpoint(input.BaseURL, newAPIPowPath)
	if err != nil {
		return nil, &CheckinError{Kind: ErrorInvalidURL}
	}
	endpoint += "?action=checkin"
	body, status, retryAfter, err := a.request(ctx, http.MethodGet, endpoint, input, nil)
	if err != nil {
		return nil, err
	}
	// 部分反向代理会把不存在的 PoW API 回退到前端 HTML；它与 404/405
	// 一样只说明挑战端点不存在，不能阻断后续普通签到。
	if checkinEndpointUnavailable(status, body) {
		return nil, nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	if status < 200 || status >= 300 {
		return nil, &CheckinError{Kind: ErrorStatus, Status: status, RetryAfter: retryAfter, Message: explainCheckinHTTPStatus(status)}
	}
	var envelope struct {
		Success *bool           `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Success == nil {
		return nil, &CheckinError{Kind: ErrorPayload, Message: "PoW challenge response is not valid JSON"}
	}
	if !*envelope.Success {
		if isChallengeMessage(envelope.Message) {
			return nil, &CheckinError{Kind: ErrorManualRequired, Message: redactCheckinDetail(envelope.Message)}
		}
		return nil, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(envelope.Message)}
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Data, &data); err != nil {
		return nil, &CheckinError{Kind: ErrorPayload, Message: "PoW challenge response has no data object"}
	}
	id := firstJSONString(data, "challenge_id")
	prefix := firstJSONString(data, "prefix")
	difficulty, ok := intField(data, "difficulty")
	if id == "" || prefix == "" || !ok || difficulty < 0 || difficulty > 256 {
		return nil, &CheckinError{Kind: ErrorPayload, Message: "PoW challenge fields are incomplete"}
	}
	expires, _ := floatField(data, "expires_at")
	return &powChallenge{ID: id, Prefix: prefix, Difficulty: difficulty, ExpiresAt: expires}, nil
}

// solvePow mirrors the challenge protocol: SHA-256(prefix + nonce), with the
// first difficulty bits required to be zero. It is bounded by time and nonce
// count and never runs indefinitely.
func solvePow(challenge *powChallenge, now func() time.Time, budget time.Duration) (string, error) {
	start := now()
	prefix := []byte(challenge.Prefix)
	for counter := uint64(0); counter <= 0xffffffff; counter++ {
		if counter&0x3ff == 0 && now().Sub(start) >= budget {
			return "", errors.New("check-in proof of work timed out")
		}
		nonce := fmt.Sprintf("%08x", counter)
		digest := sha256.Sum256(append(prefix, []byte(nonce)...))
		if digestMatches(digest[:], challenge.Difficulty) {
			return nonce, nil
		}
	}
	return "", errors.New("check-in proof of work could not be solved")
}

func digestMatches(digest []byte, difficulty int) bool {
	full := difficulty / 8
	if full > len(digest) {
		return false
	}
	for index := 0; index < full; index++ {
		if digest[index] != 0 {
			return false
		}
	}
	remainder := difficulty % 8
	if remainder == 0 {
		return true
	}
	if full >= len(digest) {
		return false
	}
	mask := byte(0xff << (8 - remainder))
	return digest[full]&mask == 0
}

// request sends one authenticated New-API request and returns bounded body and
// status details. It intentionally supports both Bearer tokens and session
// cookies, preserving the existing credential model.
func (a *NewAPICheckinAdapter) request(ctx context.Context, method, endpoint string, input CheckinInput, body io.Reader) ([]byte, int, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, 0, 0, &CheckinError{Kind: ErrorInvalidURL}
	}
	mode := normalizeAuthMode(input.AuthMode)
	if mode == AuthCookie || (strings.TrimSpace(input.Secret) == "" && strings.TrimSpace(input.Cookie) != "") {
		req.Header.Set("Cookie", input.Cookie)
	} else if strings.TrimSpace(input.Secret) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(input.Secret))
	} else if strings.TrimSpace(input.Cookie) != "" {
		req.Header.Set("Cookie", input.Cookie)
	} else {
		return nil, 0, 0, &CheckinError{Kind: ErrorPayload, Message: "check-in requires an access token or cookie"}
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", defaultCheckinUserAgent)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.userHeader {
		ApplyCompatUserIDHeaders(req.Header, input.PlatformUserID)
	}
	for key, value := range input.Headers {
		if key != "" && checksumHeaderAllowed(key) {
			req.Header.Set(key, value)
		}
	}
	req.Header.Set("User-Agent", defaultCheckinUserAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, 0, err
		}
		return nil, 0, 0, &CheckinError{Kind: ErrorTransport}
	}
	defer resp.Body.Close()
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCheckinResponseBytes+1))
	if readErr != nil {
		return nil, 0, 0, &CheckinError{Kind: ErrorTransport}
	}
	if len(bodyBytes) > maxCheckinResponseBytes {
		return nil, 0, 0, &CheckinError{Kind: ErrorTooLarge}
	}
	return bodyBytes, resp.StatusCode, retryAfterFromHeader(resp.Header), nil
}

func boolField(data map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := data[key]
	if !ok {
		return false, false
	}
	var value bool
	if json.Unmarshal(raw, &value) != nil {
		return false, false
	}
	return value, true
}

func intField(data map[string]json.RawMessage, key string) (int, bool) {
	raw, ok := data[key]
	if !ok {
		return 0, false
	}
	var value int
	if json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, true
}

func floatField(data map[string]json.RawMessage, key string) (float64, bool) {
	raw, ok := data[key]
	if !ok {
		return 0, false
	}
	var value float64
	if json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, true
}

func firstJSONString(data map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if raw, ok := data[key]; ok {
			var value string
			if json.Unmarshal(raw, &value) == nil {
				return strings.TrimSpace(value)
			}
			var number json.Number
			if json.Unmarshal(raw, &number) == nil {
				return number.String()
			}
		}
	}
	return ""
}

func isInactiveMessage(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	for _, marker := range []string{
		"check-in disabled", "checkin disabled", "check in disabled",
		"check-in is not enabled", "checkin is not enabled", "check in is not enabled",
		"check-in feature is disabled", "checkin feature is disabled", "check in feature is disabled",
		"签到未开启", "签到未启用", "未开启签到功能", "未启用签到功能",
		"签到功能未开启", "签到功能未启用", "签到功能已关闭", "暂未开放",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isChallengeMessage(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	for _, marker := range []string{"captcha", "turnstile", "cloudflare", "验证码", "人机验证", "browser challenge"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
