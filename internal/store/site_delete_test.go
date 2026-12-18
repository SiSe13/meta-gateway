package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

// TestSiteDeleteRemovesUnlinkedSiteAndChannelData 验证无外键数据清理且不会影响其他站点。
func TestSiteDeleteRemovesUnlinkedSiteAndChannelData(t *testing.T) {
	t.Run("site", func(t *testing.T) { testSiteDeleteRecords(t, false) })
	t.Run("last channel", func(t *testing.T) { testSiteDeleteRecords(t, true) })
}

func testSiteDeleteRecords(t *testing.T, byChannel bool) {
	t.Helper()
	db := openTestDB(t)
	deletedSiteID := createSiteWithChannel(t, db, "deleted")
	otherSiteID := createSiteWithChannel(t, db, "other")

	seedSiteDeleteRecords(t, db, deletedSiteID)
	seedSiteDeleteRecords(t, db, otherSiteID)
	if _, err := db.Exec(`INSERT INTO site_probe_external(source, site_id, raw_model)
		VALUES ('watchbot', 0, 'global-model')`); err != nil {
		t.Fatalf("insert global external snapshot: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO site_probe_external_history(site_id, raw_model)
		VALUES (0, 'global-model')`); err != nil {
		t.Fatalf("insert global external history: %v", err)
	}

	if byChannel {
		var channelID int64
		if err := db.QueryRow(`SELECT id FROM channels WHERE site_id = ?`, deletedSiteID).Scan(&channelID); err != nil {
			t.Fatal(err)
		}
		if err := db.Channel.Delete(channelID); err != nil {
			t.Fatal(err)
		}
	} else if err := db.Site.Delete(deletedSiteID); err != nil {
		t.Fatalf("delete site: %v", err)
	}

	for _, table := range []string{
		"balance_history", "channel_health_history",
		"channel_model_blocks", "probe_results", "model_health", "finance_snapshots",
		"error_passthrough_rules", "route_request_outcomes",
		"keepalive_events", "site_probe_samples", "site_probe_runs",
		"site_probe_heartbeats", "site_announcements", "price_quotes", "checkin_logs",
	} {
		var count int
		if err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 1 {
			t.Errorf("%s rows = %d, want only the other site's row", table, count)
		}
	}
	for _, table := range []string{"site_probe_external", "site_probe_external_history"} {
		var count int
		if err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 2 {
			t.Errorf("%s rows = %d, want the other site's row and the global row", table, count)
		}
	}
	var snapshots int
	if err := db.QueryRow(`SELECT COUNT(*) FROM decision_snapshots`).Scan(&snapshots); err != nil {
		t.Fatalf("count decision_snapshots: %v", err)
	}
	if snapshots != 2 {
		t.Errorf("decision_snapshots rows = %d, want 2 (audit history must survive site deletion)", snapshots)
	}
	// 请求日志与计费记录是对账数据：删除站点后两个站点的记录都应保留，仅由保留天数清理。
	for _, table := range []string{"proxy_logs", "usage_records"} {
		var count int
		if err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 2 {
			t.Errorf("%s rows = %d, want 2 (history must survive site delete)", table, count)
		}
	}
}

// TestSiteDeleteRetainsQuotedEvidenceForBillingRule 保留仍被计费规则引用的报价凭据。
func TestSiteDeleteRetainsQuotedEvidenceForBillingRule(t *testing.T) {
	db := openTestDB(t)
	siteID := createSiteWithChannel(t, db, "quoted")
	result, err := db.Exec(`INSERT INTO price_quotes
		(scope_key, source, purpose, model, site_id, observed_at, payload)
		VALUES ('model:m', 'site', 'billing', 'm', ?, '2026-01-01', '{}')`, siteID)
	if err != nil {
		t.Fatalf("insert quote: %v", err)
	}
	quoteID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("get quote id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO billing_rules (scope, scope_key, revision, payload, updated_at)
		VALUES ('model', 'm', 1, ?, '2026-01-01')`, fmt.Sprintf(`{"quote_id":%d}`, quoteID)); err != nil {
		t.Fatalf("insert billing rule: %v", err)
	}

	if err := db.Site.Delete(siteID); err != nil {
		t.Fatalf("delete site: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM price_quotes WHERE id = ?`, quoteID).Scan(&count); err != nil {
		t.Fatalf("count referenced quote: %v", err)
	}
	if count != 1 {
		t.Fatalf("referenced quote rows = %d, want 1", count)
	}
}

// TestDeleteUnusedSiteRemovesSiteOwnedHistory verifies catalog pruning does not leave non-FK probe data behind.
func TestDeleteUnusedSiteRemovesSiteOwnedHistory(t *testing.T) {
	db := openTestDB(t)
	siteID, err := db.Site.Create(&domain.Site{
		Name: "unused", BaseURL: "https://unused.example", Platform: "new-api", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	runResult, err := db.Exec(`INSERT INTO site_probe_runs(site_id, source_kind, started_at, status)
		VALUES (?, 'uptime_kuma', '2026-01-01T00:00:00Z', 'ok')`, siteID)
	if err != nil {
		t.Fatalf("insert probe run: %v", err)
	}
	runID, err := runResult.LastInsertId()
	if err != nil {
		t.Fatalf("probe run id: %v", err)
	}
	quoteResult, err := db.Exec(`INSERT INTO price_quotes
		(scope_key, source, purpose, model, site_id, observed_at, payload)
		VALUES ('model:unused', 'site', 'billing', 'unused-model', ?, '2026-01-01', '{}')`, siteID)
	if err != nil {
		t.Fatalf("insert price quote: %v", err)
	}
	quoteID, err := quoteResult.LastInsertId()
	if err != nil {
		t.Fatalf("price quote id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO billing_rules(scope, scope_key, revision, payload, updated_at)
		VALUES ('model', 'kept-model', 1, ?, '2026-01-01')`, fmt.Sprintf(`{"quote_id":%d}`, quoteID)); err != nil {
		t.Fatalf("insert billing rule: %v", err)
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO site_probe_samples(run_id, site_id, monitor_name, raw_model, observed_at)
			VALUES (?, ?, 'monitor', 'unused-model', '2026-01-01T00:00:00Z')`, []any{runID, siteID}},
		{`INSERT INTO site_probe_heartbeats(site_id, source_key, monitor_id, raw_model, probed_at, status)
			VALUES (?, 'kuma', 'monitor', 'unused-model', '2026-01-01T00:00:00Z', 1)`, []any{siteID}},
		{`INSERT INTO site_probe_external(source, site_id, raw_model) VALUES ('watchbot', ?, 'unused-model')`, []any{siteID}},
		{`INSERT INTO site_probe_external_history(site_id, raw_model) VALUES (?, 'unused-model')`, []any{siteID}},
		{`INSERT INTO site_announcements(site_id, upstream_id, content, published_at, first_seen_at, fetched_at)
			VALUES (?, 'notice', 'content', '2026-01-01', '2026-01-01', '2026-01-01')`, []any{siteID}},
		{`INSERT INTO price_quotes(scope_key, source, purpose, model, site_id, observed_at, payload)
			VALUES ('model:unused', 'site', 'catalog', 'unused-model', ?, '2026-01-01', '{}')`, []any{siteID}},
		{`INSERT INTO keepalive_events(site_id, channel_id, error) VALUES (?, 0, 'orphaned channel event')`, []any{siteID}},
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("insert site history: %v", err)
		}
	}

	deleted, err := db.DeleteUnusedSite(siteID)
	if err != nil {
		t.Fatalf("delete unused site: %v", err)
	}
	if !deleted {
		t.Fatal("unused site was not deleted")
	}
	for _, table := range []string{
		"sites", "site_probe_runs", "site_probe_samples", "site_probe_heartbeats",
		"site_probe_external", "site_probe_external_history", "site_announcements",
		"keepalive_events",
	} {
		var count int
		if err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("%s rows = %d, want 0", table, count)
		}
	}
	var remainingQuotes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM price_quotes`).Scan(&remainingQuotes); err != nil {
		t.Fatalf("count quotes: %v", err)
	}
	if remainingQuotes != 1 {
		t.Fatalf("price quote rows = %d, want the one still referenced by billing", remainingQuotes)
	}
}

// TestDeletedSiteRejectsLateSiteOwnedWrites 验证目录清理后在途采集不能重新写入已删除站点的数据。
func TestDeletedSiteRejectsLateSiteOwnedWrites(t *testing.T) {
	db := openTestDB(t)
	siteID, err := db.Site.Create(&domain.Site{
		Name: "pruned", BaseURL: "https://pruned.example", Platform: "new-api", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	runID, err := db.CreateSiteProbeRun(siteID, "uptime_kuma", time.Now().UTC())
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	deleted, err := db.DeleteUnusedSite(siteID)
	if err != nil || !deleted {
		t.Fatalf("delete unused site = %v, err=%v", deleted, err)
	}
	if _, err := db.CreateSiteProbeRun(siteID, "uptime_kuma", time.Now().UTC()); err == nil {
		t.Fatal("created a probe run for a deleted site")
	}
	if err := db.InsertSiteProbeSamples([]store.SiteProbeSample{{
		RunID: runID, SiteID: siteID, MonitorName: "model", RawModel: "model", ObservedAt: time.Now().UTC(),
	}}); err == nil {
		t.Fatal("inserted samples for a run removed by site pruning")
	}

	writes := []struct {
		name  string
		query string
		args  []any
	}{
		{"heartbeat", `INSERT INTO site_probe_heartbeats(site_id,source_key,monitor_id,raw_model,probed_at,status) VALUES (?, 'kuma', '1', 'model', datetime('now'), 1)`, []any{siteID}},
		{"external snapshot", `INSERT INTO site_probe_external(source,site_id,raw_model) VALUES ('watchbot', ?, 'model')`, []any{siteID}},
		{"external history", `INSERT INTO site_probe_external_history(site_id,raw_model) VALUES (?, 'model')`, []any{siteID}},
		{"announcement", `INSERT INTO site_announcements(site_id,upstream_id,content,published_at,first_seen_at,fetched_at) VALUES (?, '1', 'notice', 'now', 'now', 'now')`, []any{siteID}},
		{"price quote", `INSERT INTO price_quotes(scope_key,source,purpose,model,site_id,observed_at,payload) VALUES ('s','site','billing','model',?,'now','{}')`, []any{siteID}},
		{"keepalive event", `INSERT INTO keepalive_events(site_id,channel_id) VALUES (?, 0)`, []any{siteID}},
	}
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			if _, err := db.Exec(write.query, write.args...); err == nil {
				t.Fatalf("late write unexpectedly succeeded")
			}
		})
	}
}

// TestSiteMutationsRejectMissingRows 验证站点和探测结果写入不会对不存在的资源假报成功。
func TestSiteMutationsRejectMissingRows(t *testing.T) {
	db := openTestDB(t)
	if err := db.Site.Delete(99999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing site error = %v, want sql.ErrNoRows", err)
	}
	if err := db.Channel.Delete(99999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing channel error = %v, want sql.ErrNoRows", err)
	}
	if err := db.Credential.Delete(99999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing credential error = %v, want sql.ErrNoRows", err)
	}
	if err := db.UpdateSiteProbeSource(99999, "newapi", "https://missing.example", "{}", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update missing probe source error = %v, want sql.ErrNoRows", err)
	}
	if err := db.Site.UpdateCallPolicy(&domain.Site{ID: 99999}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update missing call policy error = %v, want sql.ErrNoRows", err)
	}
	if err := db.FinishSiteProbeRun(99999, store.SiteProbeRunOK, 0, ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("finish missing probe run error = %v, want sql.ErrNoRows", err)
	}
	if err := db.MarkSiteProbeOutcome(99999, time.Now(), ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("mark missing site outcome error = %v, want sql.ErrNoRows", err)
	}
}

// createSiteWithChannel 创建包含一个自有渠道的站点测试数据。
func createSiteWithChannel(t *testing.T, db *store.DB, name string) int64 {
	t.Helper()
	siteID, err := db.Site.Create(&domain.Site{
		Name: name, BaseURL: "https://" + name + ".example", Platform: "openai-compatible", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatalf("create site %s: %v", name, err)
	}
	credentialID, err := db.Credential.Create(&domain.Credential{
		SiteID: siteID, Kind: "api_key", SecretEnc: []byte("v1:cipher"), Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatalf("create credential %s: %v", name, err)
	}
	if _, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, CredentialID: &credentialID, Name: name + "-channel", Status: domain.StatusEnabled,
	}); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return siteID
}

// seedSiteDeleteRecords 为无级联外键的关联表写入测试记录。
func seedSiteDeleteRecords(t *testing.T, db *store.DB, siteID int64) {
	t.Helper()
	var channelID int64
	if err := db.QueryRow(`SELECT id FROM channels WHERE site_id = ?`, siteID).Scan(&channelID); err != nil {
		t.Fatalf("get channel for site %d: %v", siteID, err)
	}
	var credentialID int64
	if err := db.QueryRow(`SELECT id FROM credentials WHERE site_id = ?`, siteID).Scan(&credentialID); err != nil {
		t.Fatalf("get credential for site %d: %v", siteID, err)
	}
	result, err := db.Exec(`INSERT INTO site_probe_runs (site_id, source_kind, started_at, status)
		VALUES (?, 'uptime_kuma', '2026-01-01T00:00:00Z', 'ok')`, siteID)
	if err != nil {
		t.Fatalf("insert site probe run: %v", err)
	}
	runID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("get site probe run id: %v", err)
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO proxy_logs (channel_id) VALUES (?)`, []any{channelID}},
		{`INSERT INTO usage_records (channel_id) VALUES (?)`, []any{channelID}},
		{`INSERT INTO balance_history (channel_id, probed_at) VALUES (?, '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO channel_health_history (channel_id, ok, probed_at) VALUES (?, 1, '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO channel_model_blocks (channel_id, model, created_at) VALUES (?, 'model', '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO probe_results (task_id, channel_id, model, ok, probed_at) VALUES (1, ?, 'model', 1, '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO model_health (channel_id, model, ok, probed_at) VALUES (?, 'model', 1, '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO finance_snapshots (channel_id, observed_at, payload) VALUES (?, '2026-01-01T00:00:00Z', '{}')`, []any{channelID}},
		{`INSERT INTO error_passthrough_rules (name, channel_id, created_at, updated_at) VALUES ('rule', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO decision_snapshots (request_id, selected_channel_id, payload, created_at) VALUES ('request', ?, '{}', '2026-01-01T00:00:00Z')`, []any{channelID}},
		{`INSERT INTO route_request_outcomes (request_id, route_id, channel_id, model, upstream_model, outcome, status) VALUES ('request', 1, ?, 'model', 'model', 'success', 200)`, []any{channelID}},
		{`INSERT INTO keepalive_events (site_id, channel_id) VALUES (?, ?)`, []any{siteID, channelID}},
		{`INSERT INTO checkin_logs (site_id, credential_id, source, status, category, message, ran_at) VALUES (?, ?, 'test', 'ok', 'test', 'test', '2026-01-01T00:00:00Z')`, []any{siteID, credentialID}},
		{`INSERT INTO site_probe_samples (run_id, site_id, monitor_name, raw_model, observed_at) VALUES (?, ?, 'monitor', 'model', '2026-01-01T00:00:00Z')`, []any{runID, siteID}},
		{`INSERT INTO site_probe_heartbeats (site_id, source_key, monitor_id, raw_model, probed_at, status) VALUES (?, 'kuma', 'monitor', 'model', '2026-01-01T00:00:00Z', 1)`, []any{siteID}},
		{`INSERT INTO site_probe_external (source, site_id, raw_model) VALUES ('watchbot', ?, 'model')`, []any{siteID}},
		{`INSERT INTO site_probe_external_history (site_id, raw_model) VALUES (?, 'model')`, []any{siteID}},
		{`INSERT INTO site_announcements (site_id, upstream_id, content, published_at, first_seen_at, fetched_at) VALUES (?, 'notice', 'content', '2026-01-01', '2026-01-01', '2026-01-01')`, []any{siteID}},
		{`INSERT INTO price_quotes (scope_key, source, purpose, model, site_id, observed_at, payload) VALUES ('scope', 'source', 'purpose', 'model', ?, '2026-01-01', '{}')`, []any{siteID}},
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("seed site %d data: %v", siteID, err)
		}
	}
}
