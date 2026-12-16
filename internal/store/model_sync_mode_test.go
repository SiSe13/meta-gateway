package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

// syncModeFixture creates one channel in the given sync mode.
func syncModeFixture(t *testing.T, db *store.DB, name string, mode string) int64 {
	t.Helper()
	id, err := db.Channel.Create(&domain.Channel{
		Name: name, BaseURL: "https://api.example.com", Weight: 100,
		Status: domain.StatusEnabled, ModelSyncMode: mode,
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	return id
}

func reconcile(t *testing.T, db *store.DB, channelID int64, models ...string) store.ReconcileResult {
	t.Helper()
	result, err := db.DiscoveredModel.Reconcile(context.Background(), store.ReconcileInput{
		ChannelID: channelID, Models: models, Source: "test",
		CheckedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return result
}

func routePatterns(t *testing.T, db *store.DB) map[string]bool {
	t.Helper()
	routes, err := db.Route.List()
	if err != nil {
		t.Fatalf("route list: %v", err)
	}
	out := map[string]bool{}
	for _, route := range routes {
		out[route.ModelPattern] = true
	}
	return out
}

func TestRuleSyncCoverageAndReview(t *testing.T) {
	db := openTestDB(t)
	newSite := func(name string) int64 {
		t.Helper()
		id, err := db.Site.Create(&domain.Site{Name: name, BaseURL: "https://" + name + ".example", Platform: "openai", Status: domain.StatusEnabled})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	newChannel := func(name string, siteID int64, mode string) int64 {
		t.Helper()
		id, err := db.Channel.Create(&domain.Channel{Name: name, SiteID: &siteID, Weight: 30, Priority: 7, Status: domain.StatusEnabled, ModelSyncMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := newSite("first")
	for _, name := range []string{"a", "b"} {
		reconcile(t, db, newChannel(name, first, "manual"), "common", "family-preview")
	}
	second := newChannel("second", newSite("second"), "manual")
	third := newChannel("third", newSite("third"), "manual")
	reconcile(t, db, third, "common", "family-preview")
	if _, err := db.Exec(`UPDATE channels SET status='disabled' WHERE id=?`, third); err != nil {
		t.Fatal(err)
	}
	reconcile(t, db, second, "baseline")
	if changes, err := db.ModelChanges(); err != nil || changes.Summary.Added != 0 {
		t.Fatalf("首次同步不应产生新增提醒: %+v %v", changes, err)
	}
	models := []string{"baseline", "common", "rare", "family-preview", "family-stable", "family-*"}
	if got := reconcile(t, db, second, models...); got.CreatedMembers != 0 {
		t.Fatalf("同站重复或停用渠道被计入: %+v", got)
	}
	changes, err := db.ModelChanges()
	if err != nil || changes.Summary.Added != len(models)-1 {
		t.Fatalf("新增未命中应保留待审: %+v %v", changes, err)
	}
	if missing, err := db.MissingModels(); err != nil || len(missing) != 0 {
		t.Fatalf("候选不应触发缺失告警: %+v %v", missing, err)
	}
	if _, err := db.Exec(`UPDATE channels SET status='enabled' WHERE id=?`, third); err != nil {
		t.Fatal(err)
	}
	settings := &store.RuntimeSettingsRow{HasOverride: true, ModelAutoAdoptMinSites: 3, ModelAutoAdoptPatterns: "# 常用\r\n !*-preview* \r\nfamily-*"}
	if err := db.RuntimeSettings.Save(settings); err != nil {
		t.Fatal(err)
	}
	changes, err = db.ModelChanges()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range changes.Items {
		if item.MatchesRules != (item.ModelName == "common" || item.ModelName == "family-stable") || (item.ModelName == "common" && item.SiteCount != 3) {
			t.Fatalf("待审预览与规则不符: %+v", item)
		}
	}
	input := store.ReconcileInput{ChannelID: second, Models: models, CheckedAt: time.Now(), PruneMissingModels: true}
	got, err := db.DiscoveredModel.Reconcile(t.Context(), input)
	if err != nil || got.CreatedRoutes != 2 || got.CreatedMembers != 2 {
		t.Fatalf("按规则接入: %+v %v", got, err)
	}
	if routes := routePatterns(t, db); !routes["common"] || !routes["family-stable"] || len(routes) != 2 {
		t.Fatalf("规则优先级错误: %v", routes)
	}
	changes, err = db.ModelChanges()
	if err != nil || changes.Summary.Added != 3 {
		t.Fatalf("已接入项仍在待审: %+v %v", changes, err)
	}
	if _, err := db.Exec(`UPDATE route_members SET enabled=0 WHERE channel_id=?`, second); err != nil {
		t.Fatal(err)
	}
	if got := reconcile(t, db, second, models...); got.CreatedMembers != 0 {
		t.Fatalf("重复同步不应重复挂载: %+v", got)
	}
	var disabled int
	if err := db.QueryRow(`SELECT COUNT(*) FROM route_members WHERE enabled=0 AND channel_id=? AND priority=7 AND weight=30`, second).Scan(&disabled); err != nil || disabled != 2 {
		t.Fatalf("手动停用或渠道权重丢失: %d %v", disabled, err)
	}
	settings.ModelAutoAdoptMinSites = 0
	settings.ModelAutoAdoptPatterns = "ra?e"
	if err := db.RuntimeSettings.Save(settings); err != nil {
		t.Fatal(err)
	}
	inherited := syncModeFixture(t, db, "inherited", "")
	if got := reconcile(t, db, inherited, "common", "rare"); got.CreatedRoutes != 1 || got.CreatedMembers != 1 || !routePatterns(t, db)["rare"] {
		t.Fatalf("站点数为 0 时只接入指定名称: %+v", got)
	}
}

func TestGlobalModelAdoptionAcrossModes(t *testing.T) {
	db := openTestDB(t)
	manual := syncModeFixture(t, db, "manual", "manual")
	auto := syncModeFixture(t, db, "auto", "auto")
	models := []string{"gpt-fast", "gpt-preview", "rare", "family-*"}
	if got := reconcile(t, db, manual, models...); got.CreatedMembers != 0 {
		t.Fatalf("未命中门槛的候选不应接入: %+v", got)
	}
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{HasOverride: true, ModelAutoAdoptPatterns: "gpt-*\nrare\n!*-preview"}); err != nil {
		t.Fatal(err)
	}
	if got := reconcile(t, db, manual, models...); got.CreatedMembers != 2 || got.CreatedRoutes != 2 {
		t.Fatalf("名称规则应让单站点模型也自动接入: %+v", got)
	}
	if got := reconcile(t, db, auto, models...); got.CreatedMembers != 2 || got.CreatedRoutes != 0 {
		t.Fatalf("自动同步应同时接入匹配项与普通模型: %+v", got)
	}
	if routes := routePatterns(t, db); len(routes) != 2 || !routes["gpt-fast"] || !routes["rare"] {
		t.Fatalf("手动确认和通配符不得自动接入: %v", routes)
	}
	for _, id := range []int64{manual, auto} {
		if got := reconcile(t, db, id, models...); got.CreatedMembers != 0 {
			t.Fatalf("重复同步不应新增绑定: %+v", got)
		}
		items, err := db.DiscoveredModel.ListWithRules(id)
		if err != nil || len(items) != len(models) {
			t.Fatalf("读取规则预览: %v %v", items, err)
		}
		for _, item := range items {
			if item.MatchesRules != (item.ModelName == "gpt-fast" || item.ModelName == "rare") {
				t.Fatalf("规则预览必须和同步判定相符: %+v", item)
			}
		}
	}
	if names, err := db.Channel.AutoSyncModelNames(); err != nil || len(names) != 2 || names[0] != "gpt-fast" || names[1] != "rare" {
		t.Fatalf("兜底目录包含待审项: %v %v", names, err)
	}
	if missing, err := db.MissingModels(); err != nil || len(missing) != 0 {
		t.Fatalf("排除项不应触发缺失提醒: %v %v", missing, err)
	}
}

func TestModelAdoptionVersionRules(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "version-rules", "manual")
	models := []string{
		"gpt-6.2", "gpt-6.3", "gpt-6.3.0", "gpt-6.3-preview", "gpt-6.4", "gpt-7",
		"claude-4.0", "claude-4.1",
		"gemini-2.9", "gemini-3.0", "gemini-3.1",
		"deepseek-4.9", "deepseek-5.0", "deepseek-5.1",
		"vendor/gpt-6.3", "vendor/gpt-6.4", "gpt-6.4beta",
	}
	reconcile(t, db, channelID, models...)
	rules := "@version>=:gpt-6.3\n!@version>=:gpt-6.4\n" +
		"@version>:claude-4.0\n" +
		"@version<=:gemini-3.0\n" +
		"@version<:deepseek-5.0"
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0, ModelAutoAdoptPatterns: rules,
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	if result.CreatedMembers != 8 || result.CreatedRoutes != 8 {
		t.Fatalf("版本比较规则接入数量不符: %+v", result)
	}

	want := map[string]bool{
		"gpt-6.3": true, "gpt-6.3.0": true, "gpt-6.3-preview": true,
		"vendor/gpt-6.3": true,
		"claude-4.1":     true,
		"gemini-2.9":     true, "gemini-3.0": true,
		"deepseek-4.9": true,
	}
	routes := routePatterns(t, db)
	if len(routes) != len(want) {
		t.Fatalf("版本规则匹配范围不符: %v", routes)
	}
	for model := range routes {
		if !want[model] {
			t.Errorf("不应自动接入 %q", model)
		}
	}
	items, err := db.DiscoveredModel.ListWithRules(channelID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.MatchesRules != want[item.ModelName] {
			t.Errorf("规则预览与自动接入结果不一致: model=%q matches=%v", item.ModelName, item.MatchesRules)
		}
	}
}

func TestLegacyModelRulesMigration(t *testing.T) {
	db := openTestDB(t)
	legacy := syncModeFixture(t, db, "legacy", "manual")
	auto := syncModeFixture(t, db, "auto", "auto")
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{HasOverride: true, ModelAutoAdoptPatterns: "gpt-*"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE runtime_settings SET default_model_sync_mode='rules' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE channels SET model_sync_mode='rules' WHERE id=?`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE name='163_global_model_adoption.sql'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db.DB); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{legacy: "manual", auto: "auto", syncModeFixture(t, db, "inherited", ""): "manual"} {
		var mode string
		if err := db.QueryRow(`SELECT model_sync_mode FROM channels WHERE id=?`, id).Scan(&mode); err != nil || mode != want {
			t.Fatalf("迁移后渠道 %d 模式为 %q, 预期 %q: %v", id, mode, want, err)
		}
	}
	if got := reconcile(t, db, legacy, "gpt-test", "other"); got.CreatedMembers != 1 || !routePatterns(t, db)["gpt-test"] {
		t.Fatalf("旧模式应沿用原规则: %+v", got)
	}
}

func TestValidateModelAdoptionVersionRules(t *testing.T) {
	for _, patterns := range []string{
		"@version",
		"@version=:gpt-6.3",
		"@version>=:gpt",
		"@version>=:gpt-*6.3",
		"@version>=:gpt-6..3",
	} {
		if err := store.ValidateModelAdoptionRules(0, patterns); err == nil {
			t.Errorf("无效版本规则被接受: %q", patterns)
		}
	}
}

func TestChannelSyncModeNormalize(t *testing.T) {
	db := openTestDB(t)

	// Create with an empty mode falls back to manual (safe default).
	emptyID := syncModeFixture(t, db, "empty-mode", "")
	got, err := db.Channel.GetByID(emptyID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelSyncMode != domain.ModelSyncModeManual {
		t.Errorf("empty create mode = %q, want manual", got.ModelSyncMode)
	}

	autoID := syncModeFixture(t, db, "auto-mode", domain.ModelSyncModeAuto)
	got, err = db.Channel.GetByID(autoID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelSyncMode != domain.ModelSyncModeAuto {
		t.Errorf("explicit create mode = %q, want auto", got.ModelSyncMode)
	}

	// Update round-trips the mode (full-row UPDATE must not lose it).
	got.ModelSyncMode = domain.ModelSyncModeAuto
	if err := db.Channel.Update(got); err != nil {
		t.Fatal(err)
	}
	got, err = db.Channel.GetByID(autoID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelSyncMode != domain.ModelSyncModeAuto {
		t.Errorf("mode after update = %q, want auto", got.ModelSyncMode)
	}

	got, err = db.Channel.GetByID(emptyID)
	if err != nil {
		t.Fatal(err)
	}
	got.ModelSyncMode = domain.ModelSyncModeAuto
	if err := db.Channel.Update(got); err != nil {
		t.Fatal(err)
	}
	got, err = db.Channel.GetByID(emptyID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelSyncMode != domain.ModelSyncModeAuto {
		t.Errorf("mode after switch = %q, want auto", got.ModelSyncMode)
	}
}

// The edit drawer initializes its whole form from GET /admin/channels/overview,
// so ListOverviews must carry every per-channel override the drawer writes back.
// A column missing from that projection silently round-trips as its zero value
// and saving the form would then wipe the stored configuration (regression:
// model_sync_mode always read back as "manual").
func TestListOverviewsCarriesChannelOverrides(t *testing.T) {
	db := openTestDB(t)
	id := syncModeFixture(t, db, "override-ch", domain.ModelSyncModeAuto)

	channel, err := db.Channel.GetByID(id)
	if err != nil {
		t.Fatal(err)
	}
	channel.ModelSyncMode = domain.ModelSyncModeAuto
	channel.MaxReasoningEffort = "high"
	channel.PayloadRules = `[{"name":"cap","match":{},"actions":[]}]`
	channel.MaxConcurrent = 7
	channel.ProxyURL = "http://127.0.0.1:7897"
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Channel.ListOverviews(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var found *domain.ChannelOverview
	for index := range rows {
		if rows[index].Channel.ID == id {
			found = &rows[index]
			break
		}
	}
	if found == nil {
		t.Fatalf("channel %d missing from ListOverviews", id)
	}
	if found.Channel.ModelSyncMode != domain.ModelSyncModeAuto {
		t.Errorf("model_sync_mode = %q, want auto", found.Channel.ModelSyncMode)
	}
	if found.Channel.MaxReasoningEffort != "high" {
		t.Errorf("max_reasoning_effort = %q, want high", found.Channel.MaxReasoningEffort)
	}
	if found.Channel.PayloadRules != `[{"name":"cap","match":{},"actions":[]}]` {
		t.Errorf("payload_rules = %q, want the stored rule array", found.Channel.PayloadRules)
	}
	if found.Channel.MaxConcurrent != 7 {
		t.Errorf("max_concurrent = %d, want 7", found.Channel.MaxConcurrent)
	}
	if found.Channel.ProxyURL != "http://127.0.0.1:7897" {
		t.Errorf("proxy_url = %q, want http://127.0.0.1:7897", found.Channel.ProxyURL)
	}
}

// Adopted-model counting is per model, not per route. A channel can serve
// several models through one route (shared aliases: one member row per real
// model, each carrying {"real":"…"}), and collapsing them into "distinct
// route_id" made four adopted models read as one in the connections table.
func TestListOverviewsCountsAdoptedModelsNotRoutes(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "shared-alias-ch", domain.ModelSyncModeManual)
	otherChannelID := syncModeFixture(t, db, "other-ch", domain.ModelSyncModeManual)
	reconcile(t, db, channelID, "candidate-a", "candidate-b")

	// One route named after the alias, four members from this channel (one per
	// real model), plus one member from another channel which must not count.
	aliasID, err := db.Route.Create(&domain.Route{ModelPattern: "sensenova-u1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, real := range []string{"kimi-k3", "sensenova-u1-fast", "sensenova-u1.5-lite", "sensenova-6.8-flash-lite"} {
		if _, err := db.RouteMember.Create(&domain.RouteMember{
			RouteID: aliasID, ChannelID: channelID, Enabled: true,
			MappingJSON: `{"real":"` + real + `"}`, Priority: 10, Weight: 100,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RouteMember.Create(&domain.RouteMember{RouteID: aliasID, ChannelID: otherChannelID, Enabled: true, Priority: 10, Weight: 100}); err != nil {
		t.Fatal(err)
	}

	// A second route without an alias mapping: its pattern is the real name.
	plainID, err := db.Route.Create(&domain.Route{ModelPattern: "gpt-5-nano", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RouteMember.Create(&domain.RouteMember{RouteID: plainID, ChannelID: channelID, Enabled: false, Priority: 10, Weight: 100}); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Channel.ListOverviews(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	counts := map[int64]int{}
	enabledCounts := map[int64]int{}
	for _, overview := range rows {
		counts[overview.Channel.ID] = overview.ModelCount
		enabledCounts[overview.Channel.ID] = overview.EnabledModelCount
	}

	if got := counts[channelID]; got != 5 {
		t.Errorf("model_count = %d, want 5 (four alias-mapped reals + one plain pattern)", got)
	}
	var total int
	for _, overview := range rows {
		if overview.Channel.ID == channelID {
			total = overview.TotalModelCount
		}
	}
	if total != 7 {
		t.Errorf("total_model_count = %d, want 7 (two discovered models + four alias reals + one custom route)", total)
	}
	if got := counts[otherChannelID]; got != 1 {
		t.Errorf("other channel model_count = %d, want 1", got)
	}
	if got := enabledCounts[channelID]; got != 4 {
		t.Errorf("enabled_model_count = %d, want 4", got)
	}
	if got := enabledCounts[otherChannelID]; got != 1 {
		t.Errorf("other channel enabled_model_count = %d, want 1", got)
	}
}

// 未命中全局规则时，按需勾选只更新清单，自动同步仍会接入。
func TestReconcileManualModeSkipsRoutes(t *testing.T) {
	db := openTestDB(t)
	manualID := syncModeFixture(t, db, "manual-ch", domain.ModelSyncModeManual)
	autoID := syncModeFixture(t, db, "auto-ch", domain.ModelSyncModeAuto)

	reconcile(t, db, manualID, "m-a", "m-b")
	reconcile(t, db, autoID, "a-1")

	patterns := routePatterns(t, db)
	if patterns["m-a"] || patterns["m-b"] {
		t.Errorf("manual channel created routes: %v", patterns)
	}
	if !patterns["a-1"] {
		t.Errorf("auto channel did not adopt its model: %v", patterns)
	}

	snapshot, err := db.DiscoveredModel.List(&manualID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot) != 2 {
		t.Fatalf("manual snapshot size = %d, want 2 (snapshot must still refresh)", len(snapshot))
	}

	channel, err := db.Channel.GetByID(manualID)
	if err != nil {
		t.Fatal(err)
	}
	if channel.ModelsCSV != "m-a,m-b" {
		t.Errorf("models_csv = %q, want m-a,m-b", channel.ModelsCSV)
	}
}

// Reconcile never touches an existing member's enabled flag, even for a
// manual-sync channel whose adopted member is disabled by the operator.
func TestReconcileManualModeKeepsAdoptedMemberState(t *testing.T) {
	db := openTestDB(t)
	manualID := syncModeFixture(t, db, "manual-ch", domain.ModelSyncModeManual)

	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "m-a", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: manualID, Weight: 100, Enabled: true, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	member := getMember(t, db, memberID)
	member.Enabled = false
	if err := db.RouteMember.Update(member); err != nil {
		t.Fatal(err)
	}
	if err := db.RouteMember.ApplyManualIntent(memberID, false); err != nil {
		t.Fatal(err)
	}

	reconcile(t, db, manualID, "m-a")

	got := getMember(t, db, memberID)
	if got.Enabled {
		t.Error("reconcile resurrected a manually disabled member")
	}
}

// Adopted manual-sync members survive disappearance for operator remapping.
func TestReconcileManualModeStaleCleanup(t *testing.T) {
	db := openTestDB(t)
	manualID := syncModeFixture(t, db, "manual-ch", domain.ModelSyncModeManual)

	// First discovery puts the model into the snapshot (no route/member in
	// manual mode); the operator then adopts it from the panel.
	reconcile(t, db, manualID, "adopted-model")
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "adopted-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: manualID, Weight: 100, Enabled: true, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Next discovery drops the model upstream: retain the adopted binding.
	reconcile(t, db, manualID, "other-model")

	if got, getErr := db.RouteMember.GetByID(memberID); getErr != nil || got == nil {
		t.Errorf("stale adopted member should be retained (got %v, err %v)", got, getErr)
	}
	patterns := routePatterns(t, db)
	if !patterns["adopted-model"] {
		t.Error("route for a vanished adopted model should be retained")
	}
	snapshot, err := db.DiscoveredModel.List(&manualID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot) != 1 || snapshot[0].ModelName != "other-model" {
		t.Fatalf("snapshot = %+v, want only other-model", snapshot)
	}
}

// Manual-sync channels never show up in the missing-models report: unadopted
// models are intent, not gaps.
func TestMissingModelsSkipsManualChannels(t *testing.T) {
	db := openTestDB(t)
	manualID := syncModeFixture(t, db, "manual-ch", domain.ModelSyncModeManual)
	autoID := syncModeFixture(t, db, "auto-ch", domain.ModelSyncModeAuto)

	if err := db.Channel.Update(&domain.Channel{
		ID: manualID, Name: "manual-ch", BaseURL: "https://api.example.com",
		Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeManual, ModelsCSV: "gone-model",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Channel.Update(&domain.Channel{
		ID: autoID, Name: "auto-ch", BaseURL: "https://api.example.com",
		Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeAuto, ModelsCSV: "auto-model",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO discovered_models (channel_id, model_name, available, source, latency_ms, checked_at) VALUES (?, 'snapshot-model', 1, 'test', 0, datetime('now'))`, manualID); err != nil {
		t.Fatal(err)
	}

	missing, err := db.MissingModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0].Model != "auto-model" {
		t.Fatalf("missing = %+v, want only auto-model (manual channel skipped)", missing)
	}
}

// A channel without an explicit mode defaults to manual regardless of the
// legacy runtime setting; an explicitly selected per-channel mode still wins.
func TestChannelCreateDefaultsToManualSyncMode(t *testing.T) {
	db := openTestDB(t)

	// No runtime row → manual.
	noRowID := syncModeFixture(t, db, "no-runtime-row", "")
	if got, _ := db.Channel.GetByID(noRowID); got.ModelSyncMode != domain.ModelSyncModeManual {
		t.Errorf("no runtime row: mode = %q, want manual", got.ModelSyncMode)
	}

	// A value left behind by an older release must not affect new channels.
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{HasOverride: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE runtime_settings SET default_model_sync_mode='auto' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	legacyDefaultID := syncModeFixture(t, db, "legacy-auto-default", "")
	if got, _ := db.Channel.GetByID(legacyDefaultID); got.ModelSyncMode != domain.ModelSyncModeManual {
		t.Errorf("legacy runtime setting: mode = %q, want manual", got.ModelSyncMode)
	}

	explicitAutoID := syncModeFixture(t, db, "explicit-auto", domain.ModelSyncModeAuto)
	if got, _ := db.Channel.GetByID(explicitAutoID); got.ModelSyncMode != domain.ModelSyncModeAuto {
		t.Errorf("explicit mode = %q, want auto", got.ModelSyncMode)
	}
	explicitManualID := syncModeFixture(t, db, "explicit-manual", domain.ModelSyncModeManual)
	if got, _ := db.Channel.GetByID(explicitManualID); got.ModelSyncMode != domain.ModelSyncModeManual {
		t.Errorf("explicit mode = %q, want manual", got.ModelSyncMode)
	}
}
