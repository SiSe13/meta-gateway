package siteprobe

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// ValidateSourceURL 验证人工配置的公开探针地址。
func ValidateSourceURL(raw string) error {
	parsed, err := parseHTTPSourceURL(raw)
	if err != nil || parsed.RawQuery != "" || parsed.ForceQuery {
		return errors.New("probe source url must be an absolute HTTP(S) URL without credentials or query parameters")
	}
	return nil
}

// parseHTTPSourceURL 验证探针网络请求使用的 HTTP(S) 地址。
func parseHTTPSourceURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !parsed.IsAbs() || parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.Fragment != "" || parsed.RawFragment != "" {
		return nil, errors.New("invalid probe source url")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New("invalid probe source url")
		}
	}
	return parsed, nil
}
