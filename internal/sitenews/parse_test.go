package sitenews

import (
	"encoding/json"
	"testing"

	"github.com/lan/balbo/internal/domain"
)

func siteFor(platform, base string) domain.Site {
	return domain.Site{ID: 1, Name: "site", BaseURL: base, Platform: platform}
}

func TestRepairAnnouncementText(t *testing.T) {
	// 中文、标点、表情在字节被误读后都可能包含 C1 字符或不间断空格。
	const original = "公告已更新。📢 你好，API 已恢复！\nhttps://example.org/?q=1&lang=zh"
	var misread []rune
	for _, b := range []byte(original) {
		misread = append(misread, rune(b))
	}
	if got := repairAnnouncementText(string(misread)); got != original {
		t.Errorf("公告还原结果 = %q", got)
	}
	for _, text := range []string{
		original, "维护完成，Café déjà vu – €10.00 ✨", "München · São Paulo · Türkiye", "“Café…”",
		"API v2 \u00e2\u0080\u0094 offline", "残缺内容 \u00e9\u009b", "解码失败 \ufffd",
	} {
		if got := repairAnnouncementText(text); got != text {
			t.Errorf("公告 %q 被误改成 %q", text, got)
		}
	}
}

// The layouts the fleet actually emits, and the ones that must not be guessed
// at: a wrong guess moves an old announcement to the top of the feed.
func TestParsePublished(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"newapi milliseconds", "2026-10-08T14:22:58.312Z", "2026-10-08T14:22:58.312Z"},
		{"plain rfc3339", "2026-10-08T14:22:58Z", "2026-10-08T14:22:58Z"},
		{"offset folded to utc", "2026-10-08T22:22:58+08:00", "2026-10-08T14:22:58Z"},
		{"database timestamp", "2026-10-08 14:22:58", "2026-10-08T14:22:58Z"},
		{"no timezone", "2026-10-08T14:22:58", "2026-10-08T14:22:58Z"},
		{"garbage", "whenever", ""},
		{"empty", "   ", ""},
	}
	for _, tc := range cases {
		if got := parsePublished(tc.value); got != tc.want {
			t.Errorf("%s: parsePublished(%q) = %q, want %q", tc.name, tc.value, got, tc.want)
		}
	}
}

// The site's own id arrives as a number on the forks measured; a string or a
// missing field must not produce the literal "null" as an id, which would then
// be the key every row collides on.
func TestAnnouncementID(t *testing.T) {
	cases := map[string]string{
		"42":     "42",
		`"42"`:   "42",
		`" 42 "`: "42",
		"null":   "",
		`""`:     "",
		"":       "",
	}
	for raw, want := range cases {
		if got := announcementID(json.RawMessage(raw)); got != want {
			t.Errorf("announcementID(%s) = %q, want %q", raw, got, want)
		}
	}
}

// The board URL is derived from the platform, never typed by an operator.
func TestBoardURLEligibility(t *testing.T) {
	tests := []struct {
		platform string
		base     string
		want     string
	}{
		{"new-api", "https://x666.me", "https://x666.me/api/status"},
		{"new-api", "https://x666.me/", "https://x666.me/api/status"},
		{"one-api", "https://one.example", "https://one.example/api/status"},
		{"new-api", "https://sub.example/v1", "https://sub.example/v1/api/status"},
		// A board URL that was already pasted in (the probe source does this)
		// resolves back to the site root rather than doubling the path.
		{"new-api", "https://x666.me/api/status", "https://x666.me/api/status"},
		// Platforms whose public API is not New-API's are left alone.
		{"sub2api", "https://free.hiyo.top", ""},
		{"anyrouter", "https://anyrouter.top", ""},
		{"openai-compatible", "https://wb.example", ""},
		{"", "https://unknown.example", ""},
	}
	for _, tc := range tests {
		got, _, ok := boardURL(siteFor(tc.platform, tc.base))
		if tc.want == "" {
			if ok {
				t.Errorf("%s/%s: expected no board, got %s", tc.platform, tc.base, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("%s/%s: boardURL = %q (ok=%v), want %q", tc.platform, tc.base, got, ok, tc.want)
		}
	}
}

func TestResolveAnnouncementExtra(t *testing.T) {
	site := siteFor("new-api", "https://upstream.example")
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"absolute web URL", "https://news.example/post/95", "https://news.example/post/95"},
		{"site-relative path", "/notice/95", "https://upstream.example/notice/95"},
		{"dot-relative path", "./notice/95", "https://upstream.example/notice/95"},
		{"plain announcement title", "又加了两台小鸡，主域名做了随机负载均衡", ""},
		{"unsafe scheme", "javascript:alert(1)", ""},
		{"credentialed URL", "https://user:pass@news.example/post/95", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAnnouncementExtra(tc.raw, site); got != tc.want {
				t.Errorf("resolveAnnouncementExtra(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
