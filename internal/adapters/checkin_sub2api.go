package adapters

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Sub2APICheckinAdapter 按 Sub2API 站点的浏览器请求形态执行签到。
type Sub2APICheckinAdapter struct {
	json *JSONCheckinAdapter
}

// NewSub2APICheckinAdapter 创建 Sub2API 签到适配器。
func NewSub2APICheckinAdapter(client *http.Client) *Sub2APICheckinAdapter {
	return &Sub2APICheckinAdapter{json: NewJSONCheckinAdapter("sub2api", client, false)}
}

// Name 返回适配器所属站点类型。
func (a *Sub2APICheckinAdapter) Name() string { return "sub2api" }

// RequiresPlatformUserID 返回 false，因为 Sub2API 根据 Bearer Token 识别账号。
func (a *Sub2APICheckinAdapter) RequiresPlatformUserID() bool { return false }

// Checkin 使用 Bearer Token、站点来源和签到页 Referer 发送请求。
func (a *Sub2APICheckinAdapter) Checkin(ctx context.Context, input CheckinInput) (CheckinResult, error) {
	if strings.TrimSpace(input.Secret) == "" {
		return CheckinResult{}, &CheckinError{Kind: ErrorPayload, Message: "Sub2API check-in requires a user access token"}
	}
	path := strings.TrimSpace(input.CheckinPath)
	if path == "" {
		path = "/api/checkin"
	}
	method := strings.TrimSpace(input.CheckinMethod)
	if method == "" {
		method = http.MethodPost
	}
	headers := sub2APICheckinHeaders(input.BaseURL, input.PlatformUserID)
	for name, value := range input.Headers {
		if name != "" && checksumHeaderAllowed(name) {
			headers[name] = value
		}
	}
	input.CheckinPath = path
	input.CheckinMethod = method
	input.AuthMode = AuthAccessToken
	input.Cookie = ""
	input.Headers = headers
	return a.json.Checkin(ctx, input)
}

// sub2APICheckinHeaders 构造浏览器上下文请求头，避免把访问令牌放入 URL。
func sub2APICheckinHeaders(baseURL string, userID int64) map[string]string {
	headers := map[string]string{"User-Agent": defaultCheckinUserAgent}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return headers
	}
	origin := parsed.Scheme + "://" + parsed.Host
	headers["Origin"] = origin
	referer := origin + "/checkin/"
	if userID > 0 {
		query := url.Values{}
		query.Set("user_id", strconv.FormatInt(userID, 10))
		referer += "?" + query.Encode()
	}
	headers["Referer"] = referer
	return headers
}
