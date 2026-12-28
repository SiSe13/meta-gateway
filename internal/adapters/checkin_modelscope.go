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
	modelScopeLoginInfoPath    = "/api/v1/users/login/info"
	modelScopeTransactionsPath = "/openapi/v1/magicubes/transactions"
)

// ModelScopeCheckinAdapter implements the conservative ModelScope daily
// login reward flow. It only triggers login info and verifies a same-day EARN
// record; it never performs the separate like/comment/profile task-center
// actions or rewrites credentials.
type ModelScopeCheckinAdapter struct {
	client *http.Client
	now    func() time.Time
}

func NewModelScopeCheckinAdapter(client *http.Client) *ModelScopeCheckinAdapter {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 15 * time.Second}}
	}
	return &ModelScopeCheckinAdapter{client: client, now: time.Now}
}

func (a *ModelScopeCheckinAdapter) Name() string                 { return "modelscope" }
func (a *ModelScopeCheckinAdapter) RequiresPlatformUserID() bool { return false }

func (a *ModelScopeCheckinAdapter) Checkin(ctx context.Context, input CheckinInput) (CheckinResult, error) {
	result, _, err := a.CheckinWithEvidence(ctx, input)
	return result, err
}

// CheckinWithEvidence follows the documented ModelScope flow: login/info is
// itself the daily trigger, then the transactions endpoint proves that a
// daily_active/aliyun_bindlogin EARN was recorded for the current China date.
func (a *ModelScopeCheckinAdapter) CheckinWithEvidence(ctx context.Context, input CheckinInput) (CheckinResult, CheckinEvidence, error) {
	token := modelScopeSessionSecret(input)
	if token == "" {
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{
			Kind: ErrorPayload, Message: "ModelScope check-in requires an access token",
		}
	}
	requestBase, regionProblem := modelScopeCheckinBase(input.BaseURL)
	if requestBase == "" {
		message := "ModelScope check-in requires an http(s) base URL"
		if regionProblem != "" {
			message = regionProblem
		}
		return CheckinResult{}, CheckinEvidence{}, &CheckinError{
			Kind: ErrorInvalidURL, Message: message,
		}
	}
	evidence := CheckinEvidence{Protocol: "modelscope-login-earn"}
	loginBody, loginStatus, err := a.request(ctx, http.MethodGet, requestBase+modelScopeLoginInfoPath, token)
	if err != nil {
		return CheckinResult{}, evidence, err
	}
	if loginStatus == http.StatusUnauthorized {
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorStatus, Status: loginStatus, Message: explainCheckinHTTPStatus(loginStatus)}
	}
	if loginStatus == http.StatusForbidden {
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorStatus, Status: loginStatus, Message: "ModelScope rejected the request as risk control (HTTP 403); retry later or verify the account in the browser"}
	}
	if loginStatus < 200 || loginStatus >= 300 {
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorStatus, Status: loginStatus, Message: explainCheckinHTTPStatus(loginStatus)}
	}
	loginOK, loginMessage, err := modelScopeEnvelope(loginBody)
	if err != nil || !loginOK {
		message := firstNonEmpty(loginMessage, "ModelScope login-info response was not successful")
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(message)}
	}
	// A first read immediately after login can race the asynchronous ledger
	// write. One short retry is enough for the documented reward flow.
	records, err := a.dailyRecords(ctx, requestBase, token)
	if err != nil || len(records) == 0 {
		if sleepErr := defaultCheckinWait(ctx, 500*time.Millisecond); sleepErr != nil {
			return CheckinResult{}, evidence, sleepErr
		}
		records, err = a.dailyRecords(ctx, requestBase, token)
	}
	if err != nil {
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorUnconfirmed, Message: "ModelScope login was reached, but the daily reward ledger could not be read: " + checkinErrorDetail(err)}
	}
	if len(records) == 0 {
		return CheckinResult{}, evidence, &CheckinError{Kind: ErrorUnconfirmed, Message: "ModelScope login was reached, but no daily reward EARN record was found for today"}
	}
	total := 0.0
	for _, record := range records {
		if amount, ok := floatFieldNumber(record, "total_amount"); ok {
			total += amount
		}
	}
	evidence.Verified = true
	reward := ""
	if total > 0 {
		reward = strconv.FormatFloat(total, 'f', -1, 64)
	}
	return CheckinResult{
		Outcome: CheckinSuccess, Category: "checked_in",
		Message: "ModelScope login was reached and today's reward EARN was confirmed",
		Reward:  reward,
	}, evidence, nil
}

func modelScopeSessionSecret(input CheckinInput) string {
	if mode := normalizeAuthMode(input.AuthMode); mode == AuthCookie || (strings.TrimSpace(input.Secret) == "" && strings.TrimSpace(input.Cookie) != "") {
		if cookie := strings.TrimSpace(input.Cookie); cookie != "" {
			return cookie
		}
	}
	if secret := strings.TrimSpace(input.Secret); secret != "" {
		return secret
	}
	return strings.TrimSpace(input.Cookie)
}

func modelScopeCheckinBase(baseURL string) (requestBase, problem string) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "modelscope.cn", "www.modelscope.cn":
		parsed.Path = ""
		parsed.RawPath = ""
		return strings.TrimRight(parsed.String(), "/"), ""
	case "modelscope.ai", "www.modelscope.ai":
		return "", "ModelScope international site has no verified domestic reward ledger"
	case "api-inference.modelscope.cn":
		// The public OpenAI-compatible inference host is not the web session
		// surface; map the official preset to the domestic site that owns the
		// daily login reward endpoints.
		return "https://modelscope.cn", ""
	default:
		// A self-hosted or explicitly configured web/API base is useful for
		// enterprise deployments and for test fixtures. Keep its full root.
		parsed.RawQuery = ""
		parsed.Fragment = ""
		parsed.Path = strings.TrimRight(parsed.Path, "/")
		return parsed.String(), ""
	}
}

func (a *ModelScopeCheckinAdapter) dailyRecords(ctx context.Context, base, token string) ([]map[string]json.RawMessage, error) {
	body, status, err := a.request(ctx, http.MethodGet, base+modelScopeTransactionsPath+"?page=1&page_size=50", token)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &CheckinError{Kind: ErrorStatus, Status: status, Message: explainCheckinHTTPStatus(status)}
	}
	ok, message, err := modelScopeEnvelope(body)
	if err != nil || !ok {
		return nil, &CheckinError{Kind: ErrorPayload, Message: redactCheckinDetail(firstNonEmpty(message, "ModelScope transactions response was not successful"))}
	}
	data, err := modelScopeData(body)
	if err != nil {
		return nil, &CheckinError{Kind: ErrorPayload, Message: "ModelScope transactions response has no data object"}
	}
	var records []map[string]json.RawMessage
	raw, ok := data["records"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, &CheckinError{Kind: ErrorPayload, Message: "ModelScope transactions records are not an array"}
	}
	today := a.now().In(time.FixedZone("CST", 8*60*60)).Format("2006-01-02")
	matches := make([]map[string]json.RawMessage, 0)
	for _, record := range records {
		if !strings.EqualFold(jsonText(record["type"]), "EARN") || !strings.HasPrefix(jsonText(record["gmt_created"]), today) {
			continue
		}
		switch strings.ToLower(jsonText(record["rule_key"])) {
		case "daily_active", "aliyun_bindlogin":
			matches = append(matches, record)
		}
	}
	return matches, nil
}

func modelScopeEnvelope(body []byte) (bool, string, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return false, "", err
	}
	message := jsonText(payload["message"])
	if message == "" {
		message = jsonText(payload["Message"])
	}
	if raw, ok := payload["success"]; ok {
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			return value, message, nil
		}
	}
	if raw, ok := payload["Success"]; ok {
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			return value, message, nil
		}
	}
	raw := payload["code"]
	if len(raw) == 0 {
		raw = payload["Code"]
	}
	var code int
	if len(raw) > 0 && json.Unmarshal(raw, &code) == nil {
		return code == 200, message, nil
	}
	return false, message, nil
}

func modelScopeData(body []byte) (map[string]json.RawMessage, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	raw := payload["data"]
	if len(raw) == 0 {
		raw = payload["Data"]
	}
	var data map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &data) != nil {
		return nil, errors.New("missing data")
	}
	return data, nil
}

func jsonText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

func floatFieldNumber(data map[string]json.RawMessage, key string) (float64, bool) {
	var value float64
	if raw, ok := data[key]; !ok || json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, true
}

func (a *ModelScopeCheckinAdapter) request(ctx context.Context, method, endpoint, token string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
	if err != nil {
		return nil, 0, &CheckinError{Kind: ErrorInvalidURL}
	}
	switch {
	case strings.Contains(strings.ToLower(token), "m_session_id="):
		req.Header.Set("Cookie", token)
	case strings.HasPrefix(strings.TrimSpace(token), "ms-"):
		req.Header.Set("Cookie", "m_session_id="+strings.TrimSpace(token))
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	default:
		// An opaque web-session token is sent as the ModelScope session cookie;
		// only ms- tokens are also valid as inference Bearer credentials.
		req.Header.Set("Cookie", "m_session_id="+strings.TrimSpace(token))
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", defaultCheckinUserAgent)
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
