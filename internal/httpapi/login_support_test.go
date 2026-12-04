package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestLoginSupportSettingsArePublicAndAdminProtected(t *testing.T) {
	e := newTeamTestEnv(t)
	code, body, headers := e.call(http.DefaultClient, http.MethodGet, "/auth/login-support", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("public login support: %d: %s", code, body)
	}
	if got := headers.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("public response cache policy = %q, want no-store", got)
	}
	var settings struct {
		WeChatID string `json:"wechat_id"`
		QRImage  string `json:"qr_image"`
	}
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.WeChatID != "sun_960203" || settings.QRImage != "/console/contact-wechat.jpg" {
		t.Fatalf("unexpected defaults: %+v", settings)
	}

	code, body, _ = e.call(http.DefaultClient, http.MethodGet, "/admin/login-support", nil, "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin read = %d, want 401: %s", code, body)
	}
	code, body, _ = e.call(http.DefaultClient, http.MethodPut, "/admin/login-support", map[string]string{
		"wechat_id": "support-id",
		"qr_image":  "",
	}, "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin write = %d, want 401: %s", code, body)
	}

	e.admin(http.MethodPut, "/admin/login-support", map[string]string{
		"wechat_id": " support-id ",
		"qr_image":  "data:image/png;base64,iVBORw0KGgo=",
	}, http.StatusOK)
	code, body, _ = e.call(http.DefaultClient, http.MethodGet, "/auth/login-support", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("public settings after save: %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.WeChatID != "support-id" || settings.QRImage != "data:image/png;base64,iVBORw0KGgo=" {
		t.Fatalf("saved settings not reflected publicly: %+v", settings)
	}

	code, body, _ = e.call(http.DefaultClient, http.MethodPut, "/admin/login-support", map[string]string{
		"wechat_id": "support-id",
		"qr_image":  "https://example.invalid/qr.png",
	}, "team-admin-secret", "")
	if code != http.StatusBadRequest {
		t.Fatalf("unsupported QR image = %d, want 400: %s", code, body)
	}
}
