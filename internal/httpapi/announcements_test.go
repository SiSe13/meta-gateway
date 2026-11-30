package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func TestSiteAnnouncementsAreManagedAndOnlyPublishedOnPublicFeed(t *testing.T) {
	e := newTeamTestEnv(t)
	created := e.admin("POST", "/admin/announcements", map[string]any{
		"title": "维护通知", "body": "今晚维护", "tone": "warn", "pinned": true, "enabled": true,
	}, http.StatusOK)
	var item map[string]any
	if err := json.Unmarshal(created, &item); err != nil {
		t.Fatal(err)
	}
	id := item["id"].(float64)
	status, feed, _ := e.call(http.DefaultClient, "GET", "/announcements", nil, "", "")
	if status != http.StatusOK {
		t.Fatalf("public feed status = %d: %s", status, feed)
	}
	var public []map[string]any
	if err := json.Unmarshal(feed, &public); err != nil || len(public) != 1 || public[0]["title"] != "维护通知" {
		t.Fatalf("public feed = %s, err=%v", feed, err)
	}
	e.admin("POST", "/admin/announcements", map[string]any{
		"title": "草稿", "enabled": false,
	}, http.StatusOK)
	status, feed, _ = e.call(http.DefaultClient, "GET", "/announcements", nil, "", "")
	if status != http.StatusOK {
		t.Fatalf("public feed status = %d: %s", status, feed)
	}
	if err := json.Unmarshal(feed, &public); err != nil || len(public) != 1 {
		t.Fatalf("unpublished notice leaked: %s, err=%v", feed, err)
	}
	e.admin("DELETE", "/admin/announcements/"+strconv.FormatInt(int64(id), 10), nil, http.StatusNoContent)
}
