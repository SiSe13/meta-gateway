package httpapi_test

import (
	"net/http"
	"strconv"
	"testing"
)

// TestKeepaliveSiteDailyCapMatchesConsole 验证接口与站点保活编辑器使用相同的每日上限范围。
func TestKeepaliveSiteDailyCapMatchesConsole(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	result, err := db.Exec(`INSERT INTO sites (name, base_url, platform, status)
		VALUES ('keepalive', 'https://keepalive.example', 'new-api', 'enabled')`)
	if err != nil {
		t.Fatal(err)
	}
	siteID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	request := func(dailyCap int, callPolicy string) int {
		t.Helper()
		status, _ := adminJSONBody(t, base, "admin-secret", http.MethodPut,
			"/admin/keepalive/sites/"+strconv.FormatInt(siteID, 10),
			map[string]any{
				"call_policy":                  callPolicy,
				"keepalive_enabled":            false,
				"keepalive_idle_days":          0,
				"keepalive_safety_margin_days": 2,
				"keepalive_model":              "",
				"keepalive_max_tokens":         0,
				"keepalive_daily_cap":          dailyCap,
				"keepalive_quiet_hours":        "",
			})
		return status
	}

	for _, dailyCap := range []int{0, 24} {
		if status := request(dailyCap, "allow_probe"); status != http.StatusOK {
			t.Fatalf("daily cap %d: status=%d, want 200", dailyCap, status)
		}
		var stored int
		if err := db.QueryRow(`SELECT keepalive_daily_cap FROM sites WHERE id=?`, siteID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != dailyCap {
			t.Fatalf("daily cap stored=%d, want %d", stored, dailyCap)
		}
	}

	for _, dailyCap := range []int{-1, 25} {
		if status := request(dailyCap, "allow_probe"); status != http.StatusBadRequest {
			t.Fatalf("daily cap %d: status=%d, want 400", dailyCap, status)
		}
		var stored int
		if err := db.QueryRow(`SELECT keepalive_daily_cap FROM sites WHERE id=?`, siteID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		want := 24
		if stored != want {
			t.Fatalf("invalid daily cap changed stored value to %d, want %d", stored, want)
		}
	}

	if status := request(24, " real_calls_only "); status != http.StatusOK {
		t.Fatalf("trimmed call policy: status=%d, want 200", status)
	}
	if status := request(24, "real_calls_onyl"); status != http.StatusBadRequest {
		t.Fatalf("invalid call policy: status=%d, want 400", status)
	}
	var storedPolicy string
	if err := db.QueryRow(`SELECT call_policy FROM sites WHERE id=?`, siteID).Scan(&storedPolicy); err != nil {
		t.Fatal(err)
	}
	if storedPolicy != "real_calls_only" {
		t.Fatalf("invalid call policy changed stored value to %q", storedPolicy)
	}
}
