package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/lan/balbo/internal/config"
	"github.com/lan/balbo/internal/crypto"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/httpapi"
	"github.com/lan/balbo/internal/store"
)

// 站点探测与公告读取应使用可热更新的出站超时，而非只更新转发客户端。
func TestSiteReadClientsFollowRuntimeOutboundHeaderTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/status":
			_, _ = fmt.Fprint(w, `{"success":true,"data":{"announcements":[]}}`)
		case "/api/status-page/ai":
			_, _ = fmt.Fprint(w, `{"config":{"slug":"ai","title":"AI"},"publicGroupList":[]}`)
		case "/api/status-page/heartbeat/ai":
			_, _ = fmt.Fprint(w, `{"heartbeatList":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	dataDir := t.TempDir()
	db, err := store.OpenTest(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enc, err := crypto.New("site-runtime-outbound-master-key")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DataDir:                       dataDir,
		BackupDir:                     filepath.Join(dataDir, "backups"),
		AdminToken:                    "admin-test",
		MetricsToken:                  "metrics-test",
		OutboundResponseHeaderTimeout: 20 * time.Millisecond,
		OutboundTLSHandshakeTimeout:   time.Second,
		OutboundMaxIdleConns:          16,
		OutboundMaxIdleConnsPerHost:   4,
	}
	server := httptest.NewServer(httpapi.NewTestRouter(t, cfg, db, enc))
	defer server.Close()

	siteID, err := db.Site.Create(&domain.Site{
		Name:     "runtime limits",
		BaseURL:  upstream.URL,
		Platform: "new-api",
		Status:   domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateSiteProbeSource(siteID, "uptime_kuma", upstream.URL+"/status/ai", "{}", true); err != nil {
		t.Fatal(err)
	}

	assertSiteReads := func(wantFailed int) {
		t.Helper()
		var news struct {
			Sites   int `json:"sites"`
			Fetched int `json:"fetched"`
			Failed  int `json:"failed"`
		}
		if err := json.Unmarshal(post(t, server.URL+"/admin/site-news/refresh", map[string]any{}), &news); err != nil {
			t.Fatal(err)
		}
		if news.Sites != 1 || news.Fetched != 1-wantFailed || news.Failed != wantFailed {
			t.Fatalf("site news = sites:%d fetched:%d failed:%d, want 1/%d/%d",
				news.Sites, news.Fetched, news.Failed, 1-wantFailed, wantFailed)
		}

		var probe struct {
			Runs []struct {
				Status string `json:"status"`
			} `json:"runs"`
			Failed int `json:"failed"`
		}
		if err := json.Unmarshal(post(t, server.URL+"/admin/site-probe/collect", map[string]any{
			"site_ids": []int64{siteID},
		}), &probe); err != nil {
			t.Fatal(err)
		}
		wantStatus := "ok"
		if wantFailed > 0 {
			wantStatus = "failed"
		}
		if len(probe.Runs) != 1 || probe.Runs[0].Status != wantStatus || probe.Failed != wantFailed {
			t.Fatalf("site probe = runs:%+v failed:%d, want one %q run and %d failures",
				probe.Runs, probe.Failed, wantStatus, wantFailed)
		}
	}

	assertSiteReads(1)

	snapshot := adminGET(t, server.URL, "/admin/runtime-settings").(map[string]any)
	editable := snapshot["editable"].(map[string]any)
	editable["outbound_header_timeout_seconds"] = 2
	editable["stable_first_denominator"] = 5
	editable["stable_first_promote_requests"] = 10
	editable["routing_concurrency_limit"] = 10
	editable["webhook_throttle_seconds"] = 60
	adminPut(t, server.URL, "/admin/runtime-settings", editable)

	assertSiteReads(0)
}
