package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lan/meta-gateway/internal/domain"
	"github.com/lan/meta-gateway/internal/store"
)

// 启用渠道应复用同站点可用令牌池，并在审计中区分同步前置条件失败。
func TestEnableChannelWithDeletedBoundCredential(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pool-secret" {
			t.Error("sync did not use the enabled API Key")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a"}]}`))
	}))
	defer upstream.Close()
	base, _, db := setupServer(t, upstream.URL)
	_, conn := postConnection(t, base, "admin-secret", map[string]any{
		"base_url": upstream.URL + "/pool-site", "secret": "old-secret",
	})
	path := fmt.Sprintf("/admin/channels/%d", conn.Channel.ID)
	refreshPath := fmt.Sprintf("/admin/discovery/channels/%d/refresh", conn.Channel.ID)
	status, body := adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"status": "disabled"})
	if status != http.StatusOK {
		t.Fatalf("disable status=%d body=%s", status, body)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, refreshPath, nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("disabled sync status=%d body=%s", status, body)
	}
	events, err := db.AuditEvent.List(10, 0, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Action == "admin.discovery.refresh" {
			found = true
			if event.Category != "channel_disabled" || event.ResourceKind != "channel" || event.ResourceID == nil || *event.ResourceID != conn.Channel.ID {
				t.Fatalf("sync audit=%+v", event)
			}
		}
	}
	if !found {
		t.Fatal("missing model sync audit")
	}
	var pool domain.Credential
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, fmt.Sprintf("/admin/sites/%d/credentials", *conn.Channel.SiteID), map[string]any{
		"name": "pool", "kind": "api_key", "secret": "pool-secret", "status": "enabled",
	})
	if status != http.StatusCreated {
		t.Fatalf("create pool status=%d body=%s", status, body)
	}
	if err := json.Unmarshal(body, &pool); err != nil {
		t.Fatal(err)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, "/admin/channels", map[string]any{
		"id": conn.Channel.ID, "name": "new channel", "site_id": conn.Channel.SiteID,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("new channel must still choose a credential: status=%d body=%s", status, body)
	}
	if err := db.Credential.Delete(*conn.Channel.CredentialID); err != nil {
		t.Fatal(err)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"status": "enabled"})
	if status != http.StatusOK {
		t.Fatalf("enable using pool: status=%d body=%s", status, body)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, refreshPath, nil)
	if status != http.StatusOK {
		t.Fatalf("sync using pool: status=%d body=%s", status, body)
	}
	var result struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Models) != 1 || result.Models[0] != "model-a" {
		t.Fatalf("models=%v", result.Models)
	}
	pool.Status = domain.StatusDisabled
	if err := db.Credential.Update(&pool); err != nil {
		t.Fatal(err)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, fmt.Sprintf("/admin/sites/%d/credentials", *conn.Channel.SiteID), map[string]any{
		"kind": "access_token", "secret": "user-token", "status": "enabled",
	})
	if status != http.StatusCreated {
		t.Fatalf("create user token: status=%d body=%s", status, body)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"status": "enabled"})
	if status != http.StatusBadRequest {
		t.Fatalf("enabled without a usable pool: status=%d body=%s", status, body)
	}
}
