package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// TestCredentialKindIsCanonicalAndValidated 验证凭据类型规范化并拒绝不支持的值。
func TestCredentialKindIsCanonicalAndValidated(t *testing.T) {
	server := credentialMetaTestServer(t)
	base := server.URL
	status, site, raw := adminCall(t, base, http.MethodPost, "/admin/sites", map[string]any{
		"name": "credential-kind-site", "base_url": "https://api.example.com",
		"platform": "openai-compatible", "status": "enabled",
	})
	if status != http.StatusCreated {
		t.Fatalf("create site: status=%d body=%s", status, raw)
	}
	siteID := int64(site["id"].(float64))
	path := fmt.Sprintf("/admin/sites/%d/credentials", siteID)

	status, credential, raw := adminCall(t, base, http.MethodPost, path, map[string]any{
		"kind": " API_KEY ", "secret": "sk-test", "status": "enabled",
	})
	if status != http.StatusCreated || credential["kind"] != "api_key" {
		t.Fatalf("create canonical credential: status=%d kind=%v body=%s", status, credential["kind"], raw)
	}
	credentialID := int64(credential["id"].(float64))

	for _, kind := range []string{"unknown", "Bearer", ""} {
		status, _, raw = adminCall(t, base, http.MethodPost, path, map[string]any{
			"kind": kind, "secret": "sk-invalid", "status": "enabled",
		})
		if status != http.StatusBadRequest {
			t.Fatalf("create kind %q: status=%d body=%s, want 400", kind, status, raw)
		}
	}
	status, _, raw = adminCall(t, base, http.MethodPost, path, map[string]any{
		"kind": "api_key", "auth_mode": "bearer", "secret": "sk-invalid", "status": "enabled",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("create invalid auth mode: status=%d body=%s, want 400", status, raw)
	}

	status, _, raw = adminCall(t, base, http.MethodPut,
		fmt.Sprintf("/admin/credentials/%d", credentialID), map[string]any{"auth_mode": "cookie"})
	if status != http.StatusOK {
		t.Fatalf("set valid auth mode: status=%d body=%s", status, raw)
	}
	status, _, raw = adminCall(t, base, http.MethodPut,
		fmt.Sprintf("/admin/credentials/%d", credentialID), map[string]any{"kind": "unknown"})
	if status != http.StatusBadRequest {
		t.Fatalf("update invalid kind: status=%d body=%s, want 400", status, raw)
	}
	status, _, raw = adminCall(t, base, http.MethodPut,
		fmt.Sprintf("/admin/credentials/%d", credentialID), map[string]any{"auth_mode": "bearer"})
	if status != http.StatusBadRequest {
		t.Fatalf("update invalid auth mode: status=%d body=%s, want 400", status, raw)
	}
	listStatus, listRaw := adminGetRaw(t, base, path)
	if listStatus != http.StatusOK {
		t.Fatalf("list credentials: status=%d body=%s", listStatus, listRaw)
	}
	var credentials []map[string]any
	if err := json.Unmarshal(listRaw, &credentials); err != nil {
		t.Fatal(err)
	}
	if len(credentials) != 1 || credentials[0]["kind"] != "api_key" || credentials[0]["auth_mode"] != "cookie" {
		t.Fatalf("credentials after invalid writes = %+v, want canonical api_key and retained cookie auth", credentials)
	}
}
