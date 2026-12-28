package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/config"
	"github.com/lan/balbo/internal/crypto"
	"github.com/lan/balbo/internal/httpapi"
	"github.com/lan/balbo/internal/store"
)

func TestCheckinAdminWorkflow(t *testing.T) {
	var gotAuth, gotUser string
	claimed := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUser = r.Header.Get("New-Api-User")
		if r.URL.Path == "/api/user/pow/challenge" {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet && claimed:
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"reward_amount":3.5,"stats":{"checked_in_today":true}}}`)
		case r.Method == http.MethodGet && !claimed:
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":false}}}`)
		case r.Method == http.MethodPost:
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"message":"private upstream body","data":{"reward":3.5}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	db, err := store.OpenTest(filepath.Join(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enc, err := crypto.New("checkin-http-test-key")
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestRouter(t, &config.Config{
		AdminToken:                "admin-secret",
		AdminTokens:               []string{"admin-secret"},
		ExchangeAllowSecretExport: true,
		OutboundAllowCIDRs:        []string{"127.0.0.0/8", "::1/128"},
	}, db, enc)
	server := httptest.NewServer(handler)
	defer server.Close()

	requestJSON := func(method, path string, body any, authorized bool) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			encoded, marshalErr := json.Marshal(body)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			reader = bytes.NewReader(encoded)
		}
		request, requestErr := http.NewRequest(method, server.URL+path, reader)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		if authorized {
			request.Header.Set("Authorization", "Bearer admin-secret")
		}
		response, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		return response.StatusCode, raw
	}

	status, raw := requestJSON(http.MethodPost, "/admin/sites", map[string]any{
		"name": "checkin", "base_url": upstream.URL, "platform": "new-api", "status": "enabled",
	}, true)
	if status != http.StatusCreated {
		t.Fatalf("create site status=%d body=%s", status, raw)
	}
	var site map[string]any
	_ = json.Unmarshal(raw, &site)
	siteID := asInt64(t, site["id"])

	status, raw = requestJSON(http.MethodPost, fmt.Sprintf("/admin/sites/%d/credentials", siteID), map[string]any{
		"kind": "session", "secret": "session-secret", "meta_json": `{"platform_user_id":42}`,
	}, true)
	if status != http.StatusCreated {
		t.Fatalf("create credential status=%d body=%s", status, raw)
	}
	var credential map[string]any
	_ = json.Unmarshal(raw, &credential)
	credentialID := asInt64(t, credential["id"])
	if enabled, _ := credential["checkin_enabled"].(bool); enabled {
		t.Fatal("credential check-in must default disabled")
	}

	for _, endpoint := range []string{
		fmt.Sprintf("/admin/checkin/credentials/%d/run", credentialID),
		"/admin/checkin/run",
		"/admin/checkin/logs",
		"/admin/checkin/credentials",
		fmt.Sprintf("/admin/credentials/%d/checkin", credentialID),
	} {
		method := http.MethodPost
		if strings.HasSuffix(endpoint, "/logs") || strings.HasSuffix(endpoint, "/credentials") {
			method = http.MethodGet
		} else if strings.Contains(endpoint, "/credentials/") && strings.HasSuffix(endpoint, "/checkin") {
			method = http.MethodPut
		}
		status, _ = requestJSON(method, endpoint, map[string]bool{"enabled": true}, false)
		if status != http.StatusUnauthorized {
			t.Fatalf("unauthorized %s %s status=%d", method, endpoint, status)
		}
	}

	status, raw = requestJSON(http.MethodPost, fmt.Sprintf("/admin/checkin/credentials/%d/run", credentialID), nil, true)
	if status != http.StatusOK {
		t.Fatalf("single run status=%d body=%s", status, raw)
	}
	var result map[string]any
	_ = json.Unmarshal(raw, &result)
	if result["status"] != "success" || result["reward"] != "3.5" || gotAuth != "Bearer session-secret" || gotUser != "42" {
		t.Fatalf("result=%v auth=%q user=%q", result, gotAuth, gotUser)
	}

	status, raw = requestJSON(http.MethodPut, fmt.Sprintf("/admin/credentials/%d/checkin", credentialID), map[string]bool{"enabled": true}, true)
	if status != http.StatusOK || !bytes.Contains(raw, []byte(`"checkin_enabled":true`)) {
		t.Fatalf("enable status=%d body=%s", status, raw)
	}
	status, raw = requestJSON(http.MethodPost, "/admin/checkin/run", nil, true)
	if status != http.StatusOK || !bytes.Contains(raw, []byte(`"success_count":1`)) {
		t.Fatalf("batch status=%d body=%s", status, raw)
	}

	status, raw = requestJSON(http.MethodGet, fmt.Sprintf("/admin/checkin/logs?credential_id=%d&status=success&source=manual&limit=10", credentialID), nil, true)
	if status != http.StatusOK {
		t.Fatalf("logs status=%d body=%s", status, raw)
	}
	var logs []map[string]any
	if err := json.Unmarshal(raw, &logs); err != nil || len(logs) != 2 {
		t.Fatalf("logs=%s err=%v", raw, err)
	}
	if strings.Contains(string(raw), "session-secret") || strings.Contains(string(raw), "private upstream body") {
		t.Fatalf("check-in response leaked upstream material: %s", raw)
	}
	if logs[0]["id"].(float64) <= logs[1]["id"].(float64) {
		t.Fatalf("logs not newest first: %v", logs)
	}
	if logs[0]["reward_kind"] != "reward" || logs[0]["reward"] != "3.5" {
		t.Fatalf("explicit reward lost in history: %v", logs[0])
	}
	latestLogID := logs[0]["id"]
	latestLogTime := logs[0]["ran_at"].(string)
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/logs?since="+latestLogTime, nil, true)
	if status != http.StatusOK || json.Unmarshal(raw, &logs) != nil {
		t.Fatalf("inclusive since-filtered logs status=%d logs=%s", status, raw)
	}
	if len(logs) == 0 || logs[0]["id"] != latestLogID {
		t.Fatalf("since boundary excluded its matching log: %s", raw)
	}
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/logs?since=2000-01-01T00:00:00Z&until="+latestLogTime, nil, true)
	if status != http.StatusOK || json.Unmarshal(raw, &logs) != nil {
		t.Fatalf("exclusive until-filtered logs status=%d logs=%s", status, raw)
	}
	for _, log := range logs {
		if log["id"] == latestLogID {
			t.Fatalf("until boundary included its matching log: %s", raw)
		}
	}
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/logs?since=2000-01-01T00:00:00Z&until=2999-01-01T00:00:00Z", nil, true)
	if status != http.StatusOK || json.Unmarshal(raw, &logs) != nil || len(logs) != 2 {
		t.Fatalf("date-filtered logs status=%d logs=%s", status, raw)
	}
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/logs?since=2999-01-01T00:00:00Z", nil, true)
	if status != http.StatusOK || json.Unmarshal(raw, &logs) != nil || len(logs) != 0 {
		t.Fatalf("future-filtered logs status=%d logs=%s", status, raw)
	}

	for _, query := range []string{
		"?limit=501",
		"?status=unknown",
		"?source=unknown",
		"?site_id=0",
		"?since=not-a-time",
		"?until=not-a-time",
		"?since=2999-01-01T00:00:00Z&until=2000-01-01T00:00:00Z",
	} {
		status, _ = requestJSON(http.MethodGet, "/admin/checkin/logs"+query, nil, true)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid query %s status=%d", query, status)
		}
	}
	status, _ = requestJSON(http.MethodPost, "/admin/checkin/credentials/999999/run", nil, true)
	if status != http.StatusNotFound {
		t.Fatalf("missing credential status=%d", status)
	}

	// Regression: deleting the last connection used to leave the site-scoped
	// schedule enabled, and each batch kept calling the removed upstream.
	status, raw = requestJSON(http.MethodPost, "/admin/channels", map[string]any{
		"name": "checkin connection", "site_id": siteID, "credential_id": credentialID,
		"status": "enabled",
	}, true)
	if status != http.StatusCreated {
		t.Fatalf("create channel status=%d body=%s", status, raw)
	}
	var channel struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &channel); err != nil {
		t.Fatal(err)
	}
	status, raw = requestJSON(http.MethodDelete, fmt.Sprintf("/admin/channels/%d", channel.ID), nil, true)
	if status != http.StatusOK {
		t.Fatalf("delete channel status=%d body=%s", status, raw)
	}
	gotAuth, gotUser = "", ""
	status, raw = requestJSON(http.MethodPost, "/admin/checkin/run", nil, true)
	if status != http.StatusOK {
		t.Fatalf("batch after delete status=%d body=%s", status, raw)
	}
	var batch struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &batch); err != nil || len(batch.Items) != 0 {
		t.Fatalf("deleted connection still included in batch: %s err=%v", raw, err)
	}
	if gotAuth != "" || gotUser != "" {
		t.Fatal("batch called the removed connection's upstream")
	}
	status, raw = requestJSON(http.MethodGet, fmt.Sprintf("/admin/checkin/logs?credential_id=%d", credentialID), nil, true)
	if status != http.StatusOK {
		t.Fatalf("logs after delete status=%d body=%s", status, raw)
	}
	if err := json.Unmarshal(raw, &logs); err != nil || len(logs) != 0 {
		t.Fatalf("history survived last connection deletion: %s err=%v", raw, err)
	}
	status, _ = requestJSON(http.MethodPost, fmt.Sprintf("/admin/checkin/credentials/%d/run", credentialID), nil, true)
	if status != http.StatusNotFound {
		t.Fatalf("deleted credential check-in status=%d", status)
	}
}

func TestCheckinCredentialsSeparateAccountAndRelayKeys(t *testing.T) {
	db, err := store.OpenTest(filepath.Join(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enc, err := crypto.New("checkin-credential-list-test-key")
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestRouter(t, &config.Config{
		AdminToken:  "admin-secret",
		AdminTokens: []string{"admin-secret"},
	}, db, enc)
	server := httptest.NewServer(handler)
	defer server.Close()

	request := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			encoded, marshalErr := json.Marshal(body)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			reader = bytes.NewReader(encoded)
		}
		req, err := http.NewRequest(method, server.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer admin-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	status, raw := request(http.MethodPost, "/admin/sites", map[string]any{
		"name": "account-site", "base_url": "https://account.example", "platform": "new-api", "status": "enabled",
	})
	if status != http.StatusCreated {
		t.Fatalf("create site status=%d body=%s", status, raw)
	}
	var site struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &site); err != nil || site.ID <= 0 {
		t.Fatalf("site=%s err=%v", raw, err)
	}
	status, raw = request(http.MethodPost, fmt.Sprintf("/admin/sites/%d/credentials", site.ID), map[string]any{
		"kind": "access_token", "secret": "account-secret", "meta_json": `{"platform_user_id":42}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("create account credential status=%d body=%s", status, raw)
	}
	status, raw = request(http.MethodPost, fmt.Sprintf("/admin/sites/%d/credentials", site.ID), map[string]any{
		"kind": "api_key", "secret": "relay-secret",
	})
	if status != http.StatusCreated {
		t.Fatalf("create relay credential status=%d body=%s", status, raw)
	}
	status, raw = request(http.MethodGet, "/admin/checkin/credentials", nil)
	if status != http.StatusOK {
		t.Fatalf("list credentials status=%d body=%s", status, raw)
	}
	var rows []struct {
		CredentialID int64  `json:"credential_id"`
		Kind         string `json:"kind"`
		SiteName     string `json:"site_name"`
		Checkin      bool   `json:"checkin_supported"`
		HasUserID    bool   `json:"has_platform_user_id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Kind != "access_token" || rows[0].SiteName != "account-site" ||
		!rows[0].Checkin || !rows[0].HasUserID {
		t.Fatalf("credential rows=%+v", rows)
	}
}

func TestExternalCheckinAdminWorkflow(t *testing.T) {
	var gotCookie, gotOrigin, gotReferer, gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/checkin/spin" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotCookie = r.Header.Get("Cookie")
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = io.WriteString(w, `{"success":true,"message":"ok","data":{"reward":"100 积分"}}`)
	}))
	defer upstream.Close()

	db, err := store.OpenTest(filepath.Join(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enc, err := crypto.New("external-checkin-test-key")
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestRouter(t, &config.Config{
		AdminToken:                "admin-secret",
		AdminTokens:               []string{"admin-secret"},
		ExchangeAllowSecretExport: true,
		OutboundAllowCIDRs:        []string{"127.0.0.0/8", "::1/128"},
	}, db, enc)
	server := httptest.NewServer(handler)
	defer server.Close()

	requestJSON := func(method, path string, body any, authorized bool) (int, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			encoded, marshalErr := json.Marshal(body)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			reader = bytes.NewReader(encoded)
		}
		request, requestErr := http.NewRequest(method, server.URL+path, reader)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		if authorized {
			request.Header.Set("Authorization", "Bearer admin-secret")
		}
		response, requestErr := http.DefaultClient.Do(request)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		return response.StatusCode, raw
	}

	const cookie = "auth_token=t0ken-secret"
	status, raw := requestJSON(http.MethodPost, "/admin/checkin/external", map[string]any{
		"name": "薄荷公益站", "base_url": upstream.URL,
		"checkin_path": "/api/checkin/spin", "checkin_method": "POST",
		// The campaign sites take the day as an argument; {{today}} is what makes
		// one configuration work every day.
		"checkin_body": `{"date":"{{today}}"}`,
		"cookie":       cookie, "enabled": true,
	}, true)
	if status != http.StatusCreated {
		t.Fatalf("create external status=%d body=%s", status, raw)
	}
	var created struct {
		SiteID         int64  `json:"site_id"`
		CredentialID   int64  `json:"credential_id"`
		CheckinEnabled bool   `json:"checkin_enabled"`
		CheckinBody    string `json:"checkin_body"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("create response: %v body=%s", err, raw)
	}
	if !created.CheckinEnabled {
		t.Fatal("external check-in must honor enabled=true")
	}
	if created.CheckinBody != `{"date":"{{today}}"}` {
		t.Fatalf("checkin_body did not round-trip: %q", created.CheckinBody)
	}

	// A body that is not JSON is rejected at save time, not at 3am.
	status, raw = requestJSON(http.MethodPut, fmt.Sprintf("/admin/checkin/external/%d", created.SiteID), map[string]any{
		"checkin_body": "{oops",
	}, true)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid checkin_body status=%d body=%s", status, raw)
	}

	// List must never expose the cookie.
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/external", nil, true)
	if status != http.StatusOK || strings.Contains(string(raw), "t0ken-secret") {
		t.Fatalf("external list status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), "薄荷公益站") {
		t.Fatalf("external list missing entry: %s", raw)
	}

	// Run once: adapter must receive the raw cookie + browser headers.
	status, raw = requestJSON(http.MethodPost, fmt.Sprintf("/admin/checkin/credentials/%d/run", created.CredentialID), nil, true)
	if status != http.StatusOK {
		t.Fatalf("external run status=%d body=%s", status, raw)
	}
	if gotCookie != cookie || gotOrigin != upstream.URL || gotReferer != upstream.URL+"/" {
		t.Fatalf("upstream saw cookie=%q origin=%q referer=%q", gotCookie, gotOrigin, gotReferer)
	}
	// The stored template reached the site as a body with today's date resolved.
	if !regexp.MustCompile(`^\{"date":"\d{4}-\d{2}-\d{2}"\}$`).MatchString(gotBody) {
		t.Fatalf("upstream body = %q, want the date expanded", gotBody)
	}
	if !bytes.Contains(raw, []byte(`"reward":"100 积分"`)) {
		t.Fatalf("external run missing reward: %s", raw)
	}

	// Update name + keep cookie untouched (empty cookie field = keep).
	status, raw = requestJSON(http.MethodPut, fmt.Sprintf("/admin/checkin/external/%d", created.SiteID), map[string]any{
		"name": "薄荷 2", "checkin_path": "/api/checkin/spin",
	}, true)
	if status != http.StatusOK || !strings.Contains(string(raw), "薄荷 2") {
		t.Fatalf("external update status=%d body=%s", status, raw)
	}

	// Unauthorized access fails.
	status, _ = requestJSON(http.MethodGet, "/admin/checkin/external", nil, false)
	if status != http.StatusUnauthorized {
		t.Fatalf("external list without auth status=%d", status)
	}

	// Delete removes site + cascaded credential.
	status, _ = requestJSON(http.MethodDelete, fmt.Sprintf("/admin/checkin/external/%d", created.SiteID), nil, true)
	if status != http.StatusNoContent {
		t.Fatalf("external delete status=%d", status)
	}
	status, raw = requestJSON(http.MethodGet, "/admin/checkin/external", nil, true)
	if status != http.StatusOK || strings.Contains(string(raw), "薄荷") {
		t.Fatalf("external list after delete status=%d body=%s", status, raw)
	}
}
