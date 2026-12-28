package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	sub2APICheckinStatusPath = "/api/v1/redeem/checkin/status"
	sub2APICheckinClaimPath  = "/api/v1/redeem/checkin"
)

// Sub2APICheckinAdapter implements the current Sub2API daily check-in
// lifecycle. Older installations expose /api/checkin; that path is used only
// when the current status endpoint returns 404/405.
type Sub2APICheckinAdapter struct {
	client *http.Client
	wait   func(context.Context, time.Duration) error
}

// NewSub2APICheckinAdapter creates a Sub2API adapter.
func NewSub2APICheckinAdapter(client *http.Client) *Sub2APICheckinAdapter {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 15 * time.Second}}
	}
	return &Sub2APICheckinAdapter{client: client, wait: defaultCheckinWait}
}

// Name returns the site family label.
func (a *Sub2APICheckinAdapter) Name() string { return "sub2api" }

// RequiresPlatformUserID reports that Sub2API uses the bearer token itself.
func (a *Sub2APICheckinAdapter) RequiresPlatformUserID() bool { return false }

// Checkin preserves the basic adapter contract.
func (a *Sub2APICheckinAdapter) Checkin(ctx context.Context, input CheckinInput) (CheckinResult, error) {
	result, _, err := a.CheckinWithEvidence(ctx, input)
	return result, err
}

// CheckinWithEvidence runs status -> claim -> status. A successful claim is
// reported only when the final status says checked_in_today=true.
func (a *Sub2APICheckinAdapter) CheckinWithEvidence(ctx context.Context, input CheckinInput) (CheckinResult, CheckinEvidence, error) {
	if strings.TrimSpace(input.Secret) == "" {
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{
			Kind: ErrorPayload, Message: "Sub2API check-in requires a user access token",
		}
	}
	statusPath, claimPath, err := sub2APIPaths(input)
	if err != nil {
		return CheckinResult{}, CheckinEvidence{}, err
	}
	before, usedStatusPath, err := a.status(ctx, statusPath, input)
	if err != nil {
		if checkinErr, ok := err.(*CheckinError); ok && checkinErr.Kind == ErrorPayload {
			return CheckinResult{}, CheckinEvidence{}, &CheckinError{
				Kind:    ErrorPayload,
				Message: "Sub2API status protocol not matched: " + checkinErr.Message,
			}
		}
		return CheckinResult{}, CheckinEvidence{}, err
	}
	evidence := CheckinEvidence{Protocol: "sub2api-status"}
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

	if usedStatusPath == "/api/checkin" {
		claimPath = usedStatusPath
	}
	claim, err := a.claim(ctx, claimPath, input)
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
		after, _, afterErr := a.status(ctx, statusPath, input)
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
	after, _, afterErr := a.status(ctx, statusPath, input)
	if afterErr != nil {
		return CheckinResult{}, evidence, &CheckinError{
			Kind:    ErrorUnconfirmed,
			Message: "claim response was received, but status readback failed: " + checkinErrorDetail(afterErr),
		}
	}
	if !after.CheckedInToday {
		return CheckinResult{}, evidence, &CheckinError{
			Kind:    ErrorUnconfirmed,
			Message: "claim response was received, but status still reports not checked in today",
		}
	}
	evidence.Verified = true
	return CheckinResult{
		Outcome: CheckinSuccess, Category: "checked_in",
		Message: "check-in succeeded and server status confirmed today is checked in",
		Reward:  firstNonEmpty(claim.Reward, after.Reward, before.Reward),
	}, evidence, nil
}

func (a *Sub2APICheckinAdapter) waitAfterClaim(ctx context.Context) error {
	if a.wait == nil {
		return nil
	}
	return a.wait(ctx, checkinReadbackDelay)
}

type sub2APIStatus struct {
	Enabled        bool
	CheckedInToday bool
	Reward         string
}

// sub2APIPaths chooses the current endpoints, with compatibility for
// installations where the check-in UI still lives at /api/checkin.
func sub2APIPaths(input CheckinInput) (statusPath, claimPath string, err error) {
	if strings.TrimSpace(input.CheckinPath) != "" {
		path := strings.TrimSpace(input.CheckinPath)
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\?#%") || strings.Contains(path, "..") {
			return "", "", &CheckinError{Kind: ErrorInvalidURL, Message: "invalid Sub2API check-in path"}
		}
		if strings.HasSuffix(path, "/status") {
			return path, strings.TrimSuffix(path, "/status"), nil
		}
		return sub2APICheckinStatusPath, path, nil
	}
	return sub2APICheckinStatusPath, sub2APICheckinClaimPath, nil
}

func (a *Sub2APICheckinAdapter) status(ctx context.Context, path string, input CheckinInput) (sub2APIStatus, string, error) {
	body, status, err := a.request(ctx, http.MethodGet, path, input)
	if err != nil {
		return sub2APIStatus{}, path, err
	}
	usedPath := path
	if checkinEndpointUnavailable(status, body) {
		legacyPath := "/api/checkin"
		body, status, err = a.request(ctx, http.MethodGet, legacyPath, input)
		if err != nil {
			return sub2APIStatus{}, legacyPath, err
		}
		if checkinEndpointUnavailable(status, body) {
			return sub2APIStatus{}, legacyPath, &CheckinError{
				Kind: ErrorPayload, Status: status, Unavailable: true,
				Message: "Sub2API check-in status endpoint is unavailable",
			}
		}
		usedPath = legacyPath
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return sub2APIStatus{}, usedPath, &CheckinError{Kind: ErrorStatus, Status: status, Message: explainCheckinHTTPStatus(status)}
	}
	if status < 200 || status >= 300 {
		return sub2APIStatus{}, usedPath, &CheckinError{Kind: ErrorStatus, Status: status, Message: explainCheckinHTTPStatus(status)}
	}
	var envelope sub2APIEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return sub2APIStatus{}, usedPath, &CheckinError{Kind: ErrorPayload, Message: "Sub2API status response is not valid JSON"}
	}
	if !envelope.OK() {
		if isInactiveMessage(envelope.Message) {
			return sub2APIStatus{}, usedPath, nil
		}
		return sub2APIStatus{}, usedPath, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(envelope.Message)}
	}
	data, ok := envelope.ObjectData()
	if !ok {
		return sub2APIStatus{}, usedPath, &CheckinError{Kind: ErrorPayload, Message: "Sub2API status response has no data object"}
	}
	enabled, enabledOK := jsonBool(data, "enabled")
	checked, checkedOK := jsonBool(data, "checked_in_today")
	if enabledOK && checkedOK {
		reward, _ := jsonNumberString(data, "reward_amount")
		return sub2APIStatus{Enabled: enabled, CheckedInToday: checked, Reward: reward}, usedPath, nil
	}
	// Legacy /api/checkin responses use checked_in + reward.
	checked, checkedOK = jsonBool(data, "checked_in")
	reward, rewardOK := jsonNumberString(data, "reward")
	if checkedOK && rewardOK {
		// The legacy shape uses one response for both "the feature is enabled"
		// and "there is a reward configured"; it cannot reliably distinguish an
		// enabled zero-reward campaign from a disabled feature.
		enabled := true
		if !checked {
			reward = ""
		}
		return sub2APIStatus{Enabled: enabled, CheckedInToday: checked, Reward: reward}, usedPath, nil
	}
	return sub2APIStatus{}, usedPath, &CheckinError{
		Kind:    ErrorPayload,
		Message: "Sub2API status lacks enabled/checked_in_today or legacy checked_in/reward fields",
	}
}

func (a *Sub2APICheckinAdapter) claim(ctx context.Context, path string, input CheckinInput) (CheckinResult, error) {
	body, status, err := a.request(ctx, http.MethodPost, path, input)
	if err != nil {
		return CheckinResult{}, err
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return CheckinResult{}, &CheckinError{Kind: ErrorStatus, Status: status, Message: explainCheckinHTTPStatus(status)}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Status: status, Message: "Sub2API check-in endpoint is unavailable"}
	}
	var envelope sub2APIEnvelope
	if len(body) > 0 && json.Unmarshal(body, &envelope) == nil {
		if status == http.StatusConflict || strings.EqualFold(envelope.Code, "DAILY_CHECKIN_ALREADY_DONE") {
			return CheckinResult{
				Outcome: CheckinSuccess, Category: "already_checked_in",
				Message: "Sub2API says today is already checked in",
			}, nil
		}
		if status < 200 || status >= 300 || !envelope.OK() {
			if isChallengeMessage(envelope.Message) {
				return CheckinResult{
					Outcome: CheckinSkipped, Category: "manual_required",
					Message: redactCheckinDetail(envelope.Message),
				}, nil
			}
			return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Status: status, Message: redactCheckinDetail(envelope.Message)}
		}
	}
	if status < 200 || status >= 300 {
		return CheckinResult{}, &CheckinError{Kind: ErrorStatus, Status: status, Message: explainCheckinHTTPStatus(status)}
	}
	data, ok := envelope.ObjectData()
	if !ok {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "Sub2API claim response has no data object",
		}
	}
	reward, rewardOK := jsonNumberString(data, "reward_amount")
	if !rewardOK || !validNonNegativeNumber(reward) {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "Sub2API claim response lacks a valid reward_amount",
		}
	}
	if balance, balanceOK := jsonNumberString(data, "new_balance"); !balanceOK {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "Sub2API claim response lacks a valid new_balance",
		}
	} else if _, finite := parseFiniteNumber(balance); !finite {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "Sub2API claim response lacks a finite new_balance",
		}
	}
	checkedAt, _ := jsonStringOrNumber(data, "checked_in_at")
	if checkedAt == "" || !validCheckinTime(checkedAt) {
		return CheckinResult{}, &CheckinError{
			Kind: ErrorUnconfirmed, Status: status,
			Message: "Sub2API claim response lacks a valid checked_in_at",
		}
	}
	return CheckinResult{
		Outcome: CheckinSuccess, Category: "checked_in",
		Message: "claim response received; waiting for status confirmation",
		Reward:  reward,
	}, nil
}

type sub2APIEnvelope struct {
	Success *bool           `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e sub2APIEnvelope) OK() bool {
	if e.Success != nil {
		return *e.Success
	}
	return e.Code == "" || strings.EqualFold(e.Code, "SUCCESS") || e.Code == "0"
}

func (e sub2APIEnvelope) ObjectData() (map[string]json.RawMessage, bool) {
	var data map[string]json.RawMessage
	if len(e.Data) == 0 || json.Unmarshal(e.Data, &data) != nil {
		return nil, false
	}
	return data, true
}

func (a *Sub2APICheckinAdapter) request(ctx context.Context, method, path string, input CheckinInput) ([]byte, int, error) {
	endpoint, err := checkinEndpoint(input.BaseURL, path)
	if err != nil {
		return nil, 0, &CheckinError{Kind: ErrorInvalidURL}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, 0, &CheckinError{Kind: ErrorInvalidURL}
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(input.Secret))
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", defaultCheckinUserAgent)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if parsed, parseErr := url.Parse(input.BaseURL); parseErr == nil && parsed.IsAbs() {
		origin := parsed.Scheme + "://" + parsed.Host
		req.Header.Set("Origin", origin)
		referer := origin + "/checkin/"
		if input.PlatformUserID > 0 {
			referer += "?user_id=" + strconv.FormatInt(input.PlatformUserID, 10)
		}
		req.Header.Set("Referer", referer)
	}
	for key, value := range input.Headers {
		if key != "" && checksumHeaderAllowed(key) {
			req.Header.Set(key, value)
		}
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, err
		}
		return nil, 0, &CheckinError{Kind: ErrorTransport}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCheckinResponseBytes+1))
	if err != nil {
		return nil, 0, &CheckinError{Kind: ErrorTransport}
	}
	if len(body) > maxCheckinResponseBytes {
		return nil, 0, &CheckinError{Kind: ErrorTooLarge}
	}
	return body, resp.StatusCode, nil
}

func jsonBool(data map[string]json.RawMessage, key string) (bool, bool) {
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

func jsonNumberString(data map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := data[key]
	if !ok {
		return "", false
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return "", false
	}
	switch typed := value.(type) {
	case json.Number:
		if _, err := strconv.ParseFloat(typed.String(), 64); err != nil {
			return "", false
		}
		return typed.String(), true
	case string:
		return strings.TrimSpace(typed), strings.TrimSpace(typed) != ""
	default:
		return "", false
	}
}

func jsonStringOrNumber(data map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := data[key]
	if !ok {
		return "", false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text), text != ""
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String(), true
	}
	return "", false
}

func validCheckinTime(raw string) bool {
	_, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	return err == nil
}
