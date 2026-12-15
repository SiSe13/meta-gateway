package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

func TestChannelSyncUsesGlobalRules(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-fast"},{"id":"gpt-preview"},{"id":"rare"}]}`))
	}))
	defer upstream.Close()
	base, _, db := setupServer(t, upstream.URL)
	_, conn := postConnection(t, base, "admin-secret", map[string]any{
		"base_url": upstream.URL + "/models-site", "secret": "test-only", "model_sync_mode": "manual",
	})
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{HasOverride: true, ModelAutoAdoptPatterns: "gpt-*\n!*-preview"}); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/admin/channels/%d", conn.Channel.ID)
	refresh := fmt.Sprintf("/admin/discovery/channels/%d/refresh", conn.Channel.ID)
	for _, mode := range []string{"manual", "auto"} {
		if mode == "auto" {
			status, body := adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"model_sync_mode": mode})
			if status != http.StatusOK {
				t.Fatalf("切换同步模式失败 %d %s", status, body)
			}
		}
		status, body := adminJSONBody(t, base, "admin-secret", http.MethodPost, refresh, nil)
		if status != http.StatusOK {
			t.Fatalf("同步失败 %d %s", status, body)
		}
		for model, want := range map[string]bool{"gpt-fast": true, "gpt-preview": false, "rare": mode == "auto"} {
			route, err := db.Route.GetByModelAny(model)
			if err != nil || (route != nil) != want {
				t.Fatalf("%s 模式下 %s 路由异常: %+v %v", mode, model, route, err)
			}
			if route != nil {
				members, err := db.RouteMember.ListByRoute(route.ID)
				if err != nil || len(members) != 1 || members[0].ChannelID != conn.Channel.ID || !members[0].Enabled {
					t.Fatalf("%s 绑定异常: %+v %v", model, members, err)
				}
			}
		}
	}
	if status, _ := adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"model_sync_mode": "rules"}); status != http.StatusBadRequest {
		t.Fatalf("已移除的同步模式应被拒绝，收到 %d", status)
	}
}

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

func TestDisabledSiteCannotReenableChannel(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	_, conn := postConnection(t, base, "admin-secret", map[string]any{
		"name":       "site-bound",
		"base_url":   "https://api.example.com",
		"secret":     "sk-live",
		"type_hint":  "openai-compatible",
		"models_csv": "model-a",
	})
	if conn.Channel.ID == 0 || conn.Site.ID == 0 {
		t.Fatalf("connection setup failed: %+v", conn)
	}

	status, body := adminJSONBody(t, base, "admin-secret", http.MethodPut,
		fmt.Sprintf("/admin/sites/%d", conn.Site.ID), map[string]any{"status": domain.StatusDisabled})
	if status != http.StatusOK {
		t.Fatalf("disable site: status=%d body=%s", status, body)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPut,
		fmt.Sprintf("/admin/channels/%d", conn.Channel.ID), map[string]any{"status": domain.StatusEnabled})
	if status != http.StatusBadRequest {
		t.Fatalf("re-enable channel under disabled site: status=%d body=%s", status, body)
	}
	status, body = adminJSONBody(t, base, "admin-secret", http.MethodPost, "/admin/channels", map[string]any{
		"site_id":       conn.Site.ID,
		"credential_id": conn.CredentialID,
		"name":          "new-channel-on-disabled-site",
		"base_url":      "https://api.example.com",
		"type_hint":     "openai-compatible",
		"status":        domain.StatusEnabled,
		"models_csv":    "model-a",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("create enabled channel under disabled site: status=%d body=%s", status, body)
	}

	channel, err := db.Channel.GetByID(conn.Channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if channel == nil || channel.Status != domain.StatusDisabled {
		t.Fatalf("channel status after rejected enable = %+v, want disabled", channel)
	}
}
