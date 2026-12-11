package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/lan/balbo/internal/domain"
)

// 删除渠道分组应保留渠道本身，并拒绝删除默认分组。
func TestDeleteChannelGroupMovesChannelsToDefault(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	create := func(name, group string) {
		t.Helper()
		_, err := db.Channel.Create(&domain.Channel{
			Name: name, GroupName: group, Status: domain.StatusEnabled,
		})
		if err != nil {
			t.Fatalf("create channel %q: %v", name, err)
		}
	}
	create("paid-one", "paid")
	create("paid-two", "paid")
	create("internal", "internal")

	path := "/admin/channel-groups?name=" + url.QueryEscape("paid")
	status, body := adminJSONBody(t, base, "admin-secret", http.MethodDelete, path, nil)
	if status != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", status, body)
	}
	var result struct {
		Status        string `json:"status"`
		GroupName     string `json:"group_name"`
		ChannelsMoved int    `json:"channels_moved"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	if result.Status != "deleted" || result.GroupName != "paid" || result.ChannelsMoved != 2 {
		t.Fatalf("delete response = %+v", result)
	}

	channels, err := db.Channel.List()
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	groups := make(map[string]bool, len(channels))
	channelNames := make(map[string]bool, len(channels))
	for _, channel := range channels {
		groups[channel.GroupName] = true
		channelNames[channel.Name] = true
	}
	if groups["paid"] || !groups["default"] || !groups["internal"] {
		t.Fatalf("remaining groups = %v; want default and internal only", groups)
	}
	for _, name := range []string{"paid-one", "paid-two", "internal"} {
		if !channelNames[name] {
			t.Fatalf("channel %q was deleted with its group", name)
		}
	}

	status, body = adminJSONBody(t, base, "admin-secret", http.MethodDelete, "/admin/channel-groups?name=default", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("delete default status = %d, body = %s; want 400", status, body)
	}
}

// TestDeletingMissingChannelOrCredentialReturnsNotFound 验证删除不存在的渠道或凭据返回 404。
func TestDeletingMissingChannelOrCredentialReturnsNotFound(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")
	for _, path := range []string{"/admin/channels/99999", "/admin/credentials/99999"} {
		status, body := adminJSONBody(t, base, "admin-secret", http.MethodDelete, path, nil)
		if status != http.StatusNotFound {
			t.Errorf("DELETE %s status = %d, body = %s; want 404", path, status, body)
		}
	}
}
