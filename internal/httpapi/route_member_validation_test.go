package httpapi_test

// The manual member endpoint is the console's "add one channel to this route"
// action. A body that names no channel, or a channel that no longer exists,
// used to fall through to the foreign key and come back as an opaque 500
// ("database operation failed"); it is a client error and must say so.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/lan/balbo/internal/config"
	"github.com/lan/balbo/internal/crypto"
	"github.com/lan/balbo/internal/httpapi"
	"github.com/lan/balbo/internal/store"
)

func TestCreateRouteMemberValidatesChannel(t *testing.T) {
	dataDir := t.TempDir()
	db, _ := store.OpenTest(dataDir)
	defer db.Close()
	enc, _ := crypto.New("route-member-test-master-key-32char")
	cfg := &config.Config{
		AdminToken: "admin-test", MetricsToken: "metrics-test",
		BackupDir: filepath.Join(dataDir, "backups"), MaxAdminBodyBytes: 1 << 20,
		AuditRetentionDays: 90, AuditRetentionRows: 100000,
		ExchangeAllowSecretExport: true, OutboundAllowCIDRs: []string{"127.0.0.1/32"},
		Cooldown: time.Second,
	}
	server := httptest.NewServer(httpapi.NewTestRouter(t, cfg, db, enc))
	defer server.Close()

	var site struct{ ID int64 }
	json.Unmarshal(post(t, server.URL+"/admin/sites", map[string]any{"name": "s", "base_url": "https://api.example.com", "platform": "openai-compatible", "status": "enabled"}), &site)
	var cred struct{ ID int64 }
	json.Unmarshal(post(t, server.URL+"/admin/sites/"+itoa(site.ID)+"/credentials", map[string]any{"kind": "api_key", "secret": "sk-test", "status": "enabled"}), &cred)
	var channel struct{ ID int64 }
	json.Unmarshal(post(t, server.URL+"/admin/channels", map[string]any{"site_id": site.ID, "credential_id": cred.ID, "name": "online", "base_url": "https://api.example.com", "type_hint": "openai-compatible", "status": "enabled", "models_csv": "deepseek-v4-flash"}), &channel)

	var route struct{ ID int64 }
	json.Unmarshal(post(t, server.URL+"/admin/routes", map[string]any{"model_pattern": "deepseek-v4-flash", "enabled": true}), &route)
	membersURL := server.URL + "/admin/routes/" + itoa(route.ID) + "/members"

	if code := postExpectStatus(t, membersURL, map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("missing channel_id: status=%d, want 400", code)
	}
	if code := postExpectStatus(t, membersURL, map[string]any{"channel_id": 99999, "weight": 100}); code != http.StatusBadRequest {
		t.Fatalf("unknown channel: status=%d, want 400", code)
	}
	if code := postExpectStatus(t, server.URL+"/admin/routes/999999/members", map[string]any{"channel_id": channel.ID}); code != http.StatusNotFound {
		t.Fatalf("unknown route: status=%d, want 404", code)
	}
	if code := postExpectStatus(t, server.URL+"/admin/routes/999999/groups/rename", map[string]any{"from": "default", "to": "backup"}); code != http.StatusNotFound {
		t.Fatalf("rename group on unknown route: status=%d, want 404", code)
	}
	assertStatus(t, http.MethodGet, server.URL+"/admin/routes/999999/members", "admin-test", nil, http.StatusNotFound)
	assertStatus(t, http.MethodPut, server.URL+"/admin/routes/999999", "admin-test", []byte(`{"model_pattern":"missing","routing_mode":"auto"}`), http.StatusNotFound)
	assertStatus(t, http.MethodDelete, server.URL+"/admin/routes/999999", "admin-test", nil, http.StatusNotFound)
	if code := postExpectStatus(t, membersURL, map[string]any{"channel_id": channel.ID, "weight": 100}); code != http.StatusCreated {
		t.Fatalf("valid member: status=%d, want 201", code)
	}
	var memberID int64
	if err := db.QueryRow(`SELECT id FROM route_members WHERE route_id=? AND channel_id=?`, route.ID, channel.ID).Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	memberURL := server.URL + "/admin/route-members/" + itoa(memberID)
	for _, body := range []map[string]any{
		{"channel_id": 99999},
		{"route_id": 99999},
		{"unexpected": true},
	} {
		status, _ := adminJSONBody(t, server.URL, "admin-test", http.MethodPut, "/admin/route-members/"+itoa(memberID), body)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid member patch %v: status=%d, want 400", body, status)
		}
	}
	var weight int
	if err := db.QueryRow(`SELECT weight FROM route_members WHERE id=?`, memberID).Scan(&weight); err != nil {
		t.Fatal(err)
	}
	if weight != 100 {
		t.Fatalf("rejected member patches changed weight: %d", weight)
	}
	var priority int
	if status, _ := adminJSONBody(t, server.URL, "admin-test", http.MethodPut, "/admin/route-members/"+itoa(memberID), map[string]any{
		"id": memberID, "route_id": route.ID, "channel_id": channel.ID, "fail_count": 99, "priority": 6,
	}); status != http.StatusOK {
		t.Fatalf("matching identity and response-only fields should be ignored: status=%d, want 200", status)
	}
	var failCount int
	if err := db.QueryRow(`SELECT priority,weight,fail_count FROM route_members WHERE id=?`, memberID).Scan(&priority, &weight, &failCount); err != nil {
		t.Fatal(err)
	}
	if priority != 6 || weight != 100 || failCount != 0 {
		t.Fatalf("member update changed unexpected fields: priority=%d weight=%d fail_count=%d", priority, weight, failCount)
	}
	assertStatus(t, http.MethodPut, memberURL, "admin-test", []byte(`{"priority":7}`), http.StatusOK)
	if err := db.QueryRow(`SELECT priority,weight FROM route_members WHERE id=?`, memberID).Scan(&priority, &weight); err != nil {
		t.Fatal(err)
	}
	if priority != 7 || weight != 100 {
		t.Fatalf("valid partial patch result priority=%d weight=%d, want 7/100", priority, weight)
	}
	members := listMemberChannelIDs(t, server.URL, route.ID)
	if len(members) != 1 || members[0] != channel.ID {
		t.Fatalf("members = %v, want [%d]", members, channel.ID)
	}
	assertStatus(t, http.MethodDelete, server.URL+"/admin/route-members/999999", "admin-test", nil, http.StatusNotFound)
	assertStatus(t, http.MethodPost, server.URL+"/admin/route-members/999999/clear-health", "admin-test", []byte(`{}`), http.StatusNotFound)
	assertStatus(t, http.MethodPost, server.URL+"/admin/route-members/999999/empty-route", "admin-test", []byte(`{}`), http.StatusNotFound)
}
