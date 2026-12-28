package adapters

import (
	"context"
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
	modelScopeAccountBalancePath   = "/openapi/v1/magicubes/balance"
	modelScopeAccountRateLimitPath = "/api/v1/inference/rate-limit"
	modelScopeAccountLoginInfoPath = "/api/v1/users/login/info"
)

// ModelScopeAccountAdapter supports only the read-only account facts that are
// verified by ModelScope's own web endpoints. Key listing/creation and pricing
// are deliberately unsupported: no verified official contract exists here.
type ModelScopeAccountAdapter struct {
	client *http.Client
}

func NewModelScopeAccountAdapter(client *http.Client) *ModelScopeAccountAdapter {
	if client == nil {
		client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 15 * time.Second}}
	}
	return &ModelScopeAccountAdapter{client: client}
}

func (a *ModelScopeAccountAdapter) Name() string { return "modelscope" }

func (a *ModelScopeAccountAdapter) ProbeSelf(ctx context.Context, input AccountInput) (AccountSelf, error) {
	base, err := modelScopeAccountBase(input.BaseURL)
	if err != nil {
		return AccountSelf{}, &Error{Kind: ErrorInvalidURL}
	}
	info, status, err := a.get(ctx, base+modelScopeAccountLoginInfoPath, input)
	if err != nil {
		return AccountSelf{}, err
	}
	if status < 200 || status >= 300 {
		return AccountSelf{}, &Error{Kind: ErrorStatus, Status: status}
	}
	ok, message, _ := modelScopeEnvelope(info)
	if !ok {
		return AccountSelf{}, &Error{Kind: ErrorPayload, Payload: firstNonEmpty(message, "ModelScope login-info response failed")}
	}
	data, err := modelScopeData(info)
	if err != nil {
		return AccountSelf{}, &Error{Kind: ErrorPayload}
	}
	self := AccountSelf{}
	self.Username = firstJSONText(data, "user_name", "Name", "name", "NickName", "nickname", "HavanaId")
	self.DisplayName = firstJSONText(data, "Name", "name", "NickName", "nickname", "user_name")
	if v, ok := CoercePlatformUserID(jsonText(data["id"])); ok {
		self.PlatformUserID = v
	}
	if summary, summaryErr := a.balanceSummary(ctx, base, input); summaryErr == nil {
		self.ProviderSummary = summary
	}
	return self, nil
}

func (a *ModelScopeAccountAdapter) ListTokenGroups(context.Context, AccountInput) ([]string, error) {
	return nil, &Error{Kind: ErrorPayload, Payload: "ModelScope token groups are not exposed by the verified web API"}
}

func (a *ModelScopeAccountAdapter) ListAPIKeys(context.Context, AccountInput, int, int) ([]UpstreamAPIKey, error) {
	return nil, &Error{Kind: ErrorPayload, Payload: "ModelScope API key listing is not supported by the verified web API"}
}

func (a *ModelScopeAccountAdapter) RevealAPIKey(context.Context, AccountInput, int64) (string, error) {
	return "", &Error{Kind: ErrorPayload, Payload: "ModelScope API key reveal is not supported by the verified web API"}
}

func (a *ModelScopeAccountAdapter) CreateAPIKey(context.Context, AccountInput, NewAPIKeyRequest) (UpstreamAPIKey, error) {
	return UpstreamAPIKey{}, &Error{Kind: ErrorPayload, Payload: "ModelScope API key creation is not supported by the verified web API"}
}

func (a *ModelScopeAccountAdapter) Pricing(context.Context, AccountInput) ([]ModelPrice, error) {
	return nil, &Error{Kind: ErrorPayload}
}

func (a *ModelScopeAccountAdapter) CreditBasis(context.Context, AccountInput) (CreditBasis, error) {
	return CreditBasis{}, &Error{Kind: ErrorPayload}
}

func (a *ModelScopeAccountAdapter) AccountMeta(ctx context.Context, input AccountInput) (string, error) {
	base, err := modelScopeAccountBase(input.BaseURL)
	if err != nil {
		return "", &Error{Kind: ErrorInvalidURL}
	}
	return a.balanceSummary(ctx, base, input)
}

func (a *ModelScopeAccountAdapter) balanceSummary(ctx context.Context, base string, input AccountInput) (string, error) {
	body, status, err := a.get(ctx, base+modelScopeAccountBalancePath, input)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", &Error{Kind: ErrorStatus, Status: status}
	}
	ok, message, _ := modelScopeEnvelope(body)
	if !ok {
		return "", &Error{Kind: ErrorPayload, Payload: firstNonEmpty(message, "ModelScope balance response failed")}
	}
	data, err := modelScopeData(body)
	if err != nil {
		return "", &Error{Kind: ErrorPayload}
	}
	available := firstFloatText(data, "available_balance")
	total := firstFloatText(data, "total_balance")
	frozen := firstFloatText(data, "frozen_amount")
	if available == "" {
		return "", &Error{Kind: ErrorPayload}
	}
	parts := []string{"可用魔粒 " + available}
	if total != "" {
		parts = append(parts, "总额 "+total)
	}
	if frozen != "" && frozen != "0" {
		parts = append(parts, "冻结 "+frozen)
	}
	if usage, ok := a.dailyUsage(ctx, base, input); ok {
		parts = append(parts, "今日调用 "+usage)
	}
	return strings.Join(parts, " · "), nil
}

func (a *ModelScopeAccountAdapter) dailyUsage(ctx context.Context, base string, input AccountInput) (string, bool) {
	body, status, err := a.get(ctx, base+modelScopeAccountRateLimitPath, input)
	if err != nil || status < 200 || status >= 300 {
		return "", false
	}
	ok, _, _ := modelScopeEnvelope(body)
	if !ok {
		return "", false
	}
	data, err := modelScopeData(body)
	if err != nil {
		return "", false
	}
	value := firstFloatText(data, "currentUsagePerDay")
	return value, value != ""
}

func (a *ModelScopeAccountAdapter) get(ctx context.Context, endpoint string, input AccountInput) ([]byte, int, error) {
	token := modelScopeAccountToken(input)
	if token == "" {
		return nil, 0, &Error{Kind: ErrorPayload, Payload: "ModelScope account credentials are empty"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, &Error{Kind: ErrorInvalidURL}
	}
	if strings.Contains(strings.ToLower(token), "m_session_id=") {
		req.Header.Set("Cookie", token)
	} else if strings.HasPrefix(strings.TrimSpace(token), "ms-") {
		req.Header.Set("Cookie", "m_session_id="+strings.TrimSpace(token))
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	} else {
		req.Header.Set("Cookie", "m_session_id="+strings.TrimSpace(token))
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, err
		}
		return nil, 0, &Error{Kind: ErrorTransport}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAccountResponseBytes+1))
	if err != nil {
		return nil, 0, &Error{Kind: ErrorTransport}
	}
	if len(body) > maxAccountResponseBytes {
		return nil, 0, &Error{Kind: ErrorTooLarge}
	}
	return body, resp.StatusCode, nil
}

func modelScopeAccountBase(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("invalid ModelScope base URL")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "api-inference.modelscope.cn":
		parsed.Host = "modelscope.cn"
		parsed.Path = ""
	case "modelscope.cn", "www.modelscope.cn":
		parsed.Path = ""
	case "modelscope.ai", "www.modelscope.ai":
		return "", errors.New("ModelScope international account facts are not verified")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func modelScopeAccountToken(input AccountInput) string {
	if normalizeAuthMode(input.AuthMode) == AuthCookie {
		return strings.TrimSpace(input.Cookie)
	}
	if strings.TrimSpace(input.Secret) != "" {
		return strings.TrimSpace(input.Secret)
	}
	return strings.TrimSpace(input.Cookie)
}

func firstJSONText(data map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if text := jsonText(data[key]); text != "" {
			return text
		}
	}
	return ""
}

func firstFloatText(data map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if raw := data[key]; len(raw) > 0 {
			var value float64
			if json.Unmarshal(raw, &value) == nil {
				return fmt.Sprintf("%g", value)
			}
			if text := jsonText(raw); text != "" {
				return text
			}
		}
	}
	return ""
}
