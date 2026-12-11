package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

// TestSiteBaseURLRejectsUserinfo 验证站点 CRUD 在写库前拒绝出站适配器无法使用的 userinfo URL。
func TestSiteBaseURLRejectsUserinfo(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	status, raw := adminJSONBody(t, base, "admin-secret", http.MethodPost, "/admin/sites",
		map[string]any{
			"name":     "site",
			"base_url": "https://api.example.com",
			"platform": "openai-compatible",
			"status":   "enabled",
		})
	if status != http.StatusCreated {
		t.Fatalf("create valid site: status=%d body=%s", status, raw)
	}
	var site struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &site); err != nil {
		t.Fatal(err)
	}

	status, raw = adminJSONBody(t, base, "admin-secret", http.MethodPut,
		"/admin/sites/"+strconv.FormatInt(site.ID, 10), map[string]any{"name": "renamed"})
	if status != http.StatusOK {
		t.Fatalf("partial site rename: status=%d body=%s", status, raw)
	}
	var updated struct {
		Name    string `json:"name"`
		BaseURL string `json:"base_url"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "renamed" || updated.BaseURL != "https://api.example.com" {
		t.Fatalf("partial rename changed unrelated fields: %+v", updated)
	}
	status, raw = adminJSONBody(t, base, "admin-secret", http.MethodPut,
		"/admin/sites/"+strconv.FormatInt(site.ID, 10), map[string]any{"base_url": "https://new.example.com"})
	if status != http.StatusOK {
		t.Fatalf("partial site URL update: status=%d body=%s", status, raw)
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "renamed" || updated.BaseURL != "https://new.example.com" {
		t.Fatalf("partial URL update changed unrelated fields: %+v", updated)
	}

	var before int
	err := db.QueryRow(`SELECT COUNT(*) FROM sites`).Scan(&before)
	if err != nil {
		t.Fatal(err)
	}
	status, _ = adminJSONBody(t, base, "admin-secret", http.MethodPost, "/admin/sites",
		map[string]any{
			"name":     "userinfo",
			"base_url": "https://operator:secret@api.example.com",
			"platform": "openai-compatible",
			"status":   "enabled",
		})
	if status != http.StatusBadRequest {
		t.Fatalf("create URL with userinfo: status=%d, want 400", status)
	}
	var after int
	err = db.QueryRow(`SELECT COUNT(*) FROM sites`).Scan(&after)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("invalid create added a site: before=%d after=%d", before, after)
	}

	status, _ = adminJSONBody(t, base, "admin-secret", http.MethodPut,
		"/admin/sites/"+strconv.FormatInt(site.ID, 10),
		map[string]any{"base_url": "https://operator:secret@api.example.com"})
	if status != http.StatusBadRequest {
		t.Fatalf("update URL with userinfo: status=%d, want 400", status)
	}
	var storedURL string
	if err := db.QueryRow(`SELECT base_url FROM sites WHERE id=?`, site.ID).Scan(&storedURL); err != nil {
		t.Fatal(err)
	}
	if storedURL != "https://new.example.com" {
		t.Fatalf("invalid update changed base_url to %q", storedURL)
	}
}
