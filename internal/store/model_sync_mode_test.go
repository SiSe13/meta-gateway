package store_test

import (
	"context"
	"strings"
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
}

var recommendedAdoptionModels = struct {
	adopted, excluded []string
	rules             string
}{
	adopted: []string{
		"gpt-6", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra", "gpt-6.1-luna", "gpt-6.3-20261201",
		"claude-opus-5.6", "claude-sonnet-5-6", "claude-haiku-5-5",
		"gemini-3.6-flash", "gemini-3.8-flash", "gemini-4-carbon",
		"qwen3.8-flash", "qwen4-max",
		"glm-5.4", "glm-5.3-flashx-legal",
		"kimi-k3", "kimi-k3.1-pro", "kimi-k3.2-flash",
		"grok-4.7",
		"mistral-large-latest", "mistral-large-2603", "mistral-medium-latest",
		"mistral-small-latest", "magistral-small-2509", "ministral-3-14b-2512",
		"llama-4-maverick-17b-128e-instruct-fp8",
		"MiniMax-M4-Highspeed", "DeepSeek-Flash",
	},
	excluded: []string{
		"glm-image", "glm-ocr",
		"gpt-5.4", "gpt-6.0", "claude-opus-4-1-20250805", "claude-sonnet-4.5",
		"gemini-3.1-pro-preview", "gemini-3.8-flash-live", "gemini-4-carbon-tts",
		"gemini-3.8-flash-20261201",
		"qwen3.8-flash-20261201",
		"qwen-image-3.0-pro", "qwen3.8-omni-flash", "qwen3.8-beam", "qwen4-vl",
		"deepseek-v4-pro", "deepseek-v4-flash", "deepseek-v3.2",
		"kimi-k2.5", "grok-4.6", "MiniMax-M3.0",
		"Llama-3.3-70B", "Meta-Llama-Blaze", "text-embedding-3-large",
		"gte-rerank-v2", "deepseek-ocr", "openai-tts-hd", "whisper-transcribe",
		"text-moderation-latest",
	},
	rules: strings.Join([]string{
		"# OpenAI GPT-6.1 以上",
		"@version>=:gpt-6.1",
		"gpt-6",
		"-@version<:gpt-6",
		"!*-image-*", "!*-realtime-*", "!*-transcribe-*",
		"",
		"# Claude Opus、Sonnet、Haiku 5.0 及以上",
		"@version>=:claude-opus-5",
		"@version>=:claude-sonnet-5",
		"@version>=:claude-haiku-5",
		"-@version<:claude-opus-5",
		"-@version<:claude-sonnet-5",
		"-@version<:claude-haiku-5",
		"",
		"# Gemini 3.6 及以上对话型号",
		"@version>=:gemini-3.6",
		"!*-live", "!*-live-*",
		"-@version<:gemini-3.6",
		"",
		"# DeepSeek V4.1",
		"@version>=:deepseek-v4.1",
		"@icase:deepseek-flash",
		"-@version<:deepseek-v4.1",
		"",
		"# Qwen 3.8 及以上文本型号",
		"@version>=:qwen3.8",
		"-@version<:qwen3.8",
		"!qwen*-image*",
		"!qwen*-omni*",
		"",
		"# GLM 5.3 及以上通用型号",
		"@version>=:glm-5.3",
		"!glm-image*", "!glm-ocr*",
		"-@version<:glm-5.3",
		"",
		"# Kimi K3 及以上",
		"@version>=:kimi-k3",
		"!*-flash-*",
		"-@version<:kimi-k3",
		"",
		"# Grok 4.7 及以上",
		"@version>=:grok-4.7",
		"!grok-*-latest",
		"-@version<:grok-4.7",
		"",
		"# Mistral 主流对话模型",
		"*mistral-large-*",
		"*mistral-medium-*",
		"*mistral-small-*",
		"*magistral-*",
		"*ministral-*",
		"",
		"# Llama 4 通用 Instruct 型号，忽略英文字母大小写",
		"@icase:*llama-4*-instruct-*",
		"",
		"# MiniMax M3.1 及以上（大小写不敏感）",
		"@icase@version>=:MiniMax-M3.1",
		"!minimax-internal-*",
		"",
		"# 预览版、实验版和非对话模型留待确认",
		"!*preview", "!*preview-*", "!*preview.*",
		"!*experimental", "!*experimental-*", "!*experimental.*",
		"!*embed", "!*embed-*", "!*embed.*",
		"!*embedding", "!*embedding-*", "!*embedding.*",
		"!*rerank", "!*rerank-*", "!*rerank.*",
		"!*reranker", "!*reranker-*", "!*reranker.*",
		"!*ocr", "!*ocr-*", "!*ocr.*",
		"!*tts", "!*tts-*", "!*tts.*",
		"!*transcribe", "!*transcribe-*", "!*transcribe.*",
		"!*transcription", "!*transcription-*", "!*transcription.*",
		"!*moderation", "!*moderation-*", "!*moderation.*",
		"!*image", "!*image-*", "!*image.*",
		"!*audio", "!*audio-*", "!*audio.*",
	}, "\n"),
}

func TestRecommendedModelAdoptionRules(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "recommended-rules", "manual")
	adopted := recommendedAdoptionModels.adopted
	excluded := recommendedAdoptionModels.excluded
	models := append(append([]string{}, adopted...), excluded...)

	settings := recommendedAdoptionModels.rules
	if len(settings) > 8192 || store.ValidateModelAdoptionRules(0, settings) != nil {
		t.Fatalf("推荐规则应能通过运行时校验，长度 %d", len(settings))
	}
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0, ModelAutoAdoptPatterns: settings,
	}); err != nil {
		t.Fatal(err)
	}

	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	items, err := db.DiscoveredModel.ListWithRules(channelID)
	if err != nil {
		t.Fatal(err)
	}
	previewMatches := make(map[string]bool, len(items))
	for _, item := range items {
		previewMatches[item.ModelName] = item.MatchesRules
	}
	expected := len(adopted)
	if result.CreatedMembers != expected || len(routes) != expected {
		misses := make([]string, 0)
		for _, model := range adopted {
			if !routes[model] {
				misses = append(misses, model)
			}
		}
		wrong := make([]string, 0)
		for _, model := range excluded {
			if routes[model] {
				wrong = append(wrong, model)
			}
		}
		t.Fatalf("推荐规则的接入数量不符: %+v; 应接入 %d; 未接入 %v; 误接入 %v", result, expected, misses, wrong)
	}
	for _, model := range models {
		if routes[model] != previewMatches[model] {
			t.Errorf("推荐规则预览与接入结果不一致: model=%q route=%v matches=%v", model, routes[model], previewMatches[model])
		}
	}
	for _, model := range adopted {
		if !routes[model] {
			t.Errorf("当前主流对话模型未被接入: %q rules=%v", model, previewMatches[model])
		}
	}
	for _, model := range excluded {
		if routes[model] || previewMatches[model] {
			t.Errorf("低版本或非对话模型不应自动接入: model=%q route=%v matches=%v", model, routes[model], previewMatches[model])
		}
	}

	var moderateRules []string
	for _, line := range strings.Split(settings, "\n") {
		if line != "" && !strings.HasPrefix(line, "-@version<:") {
			moderateRules = append(moderateRules, line)
		}
	}
	settings = strings.Join(moderateRules, "\n")
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0, ModelAutoAdoptPatterns: settings,
	}); err != nil {
		t.Fatal(err)
	}
	moderatePreview := make(map[string]bool, len(models))
	items, err = db.DiscoveredModel.ListWithRules(channelID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		moderatePreview[item.ModelName] = item.MatchesRules
	}
	for _, model := range adopted {
		if !moderatePreview[model] {
			t.Errorf("去掉拒绝行后主流模型应自动接入: %q", model)
		}
	}
	for _, model := range excluded {
		if moderatePreview[model] {
			t.Errorf("去掉拒绝行后，预览仍应过滤非版本和非对话型号: %q", model)
		}
	}
	for _, model := range []string{"gpt-5.6-sol", "claude-sonnet-4.9", "gemini-3.5-pro", "kimi-k2.9"} {
		if moderatePreview[model] {
			t.Errorf("去掉拒绝行后，预览应显示版本规则只放行推荐版本: %q", model)
		}
	}
}

func TestRecommendedModelAdoptionRulesRejectOldMajorVersions(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "recommended-rejections", "manual")
	models := []string{
		"gpt-3.5-turbo", "gpt-4o", "gpt-5.6-sol", "gpt-6.0-sol",
		"claude-3-opus", "claude-opus-4.9", "claude-sonnet-4.9", "claude-haiku-4.9",
		"gemini-2.5-pro", "gemini-3.5-pro", "deepseek-v3.2", "deepseek-v4.0",
		"qwen2.5-max", "qwen3.7-max", "glm-4.5", "glm-5.2",
		"kimi-k2.9", "grok-4.6", "some-vendor-new-model",
	}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: recommendedAdoptionModels.rules,
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	for _, model := range models[:len(models)-1] {
		if routes[model] {
			t.Errorf("低于推荐门槛的模型被自动接入: %q", model)
		}
	}
	if result.CreatedMembers != 0 {
		t.Fatalf("拒绝接入应覆盖名称和自动同步兜底: %+v %v", result, routes)
	}

	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 1,
		ModelAutoAdoptPatterns: recommendedAdoptionModels.rules,
	}); err != nil {
		t.Fatal(err)
	}
	unknown, err := db.DiscoveredModel.ListWithRules(channelID)
	if err != nil {
		t.Fatal(err)
	}
	preview := make(map[string]bool, len(unknown))
	for _, item := range unknown {
		preview[item.ModelName] = item.MatchesRules
	}
	if !preview["some-vendor-new-model"] {
		t.Error("拒绝规则不应拦截未落入受控家族的未知模型")
	}
}

func TestRejectedModelAdoptionRuleHasHighestPriority(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "rejected-rules", domain.ModelSyncModeAuto)
	models := []string{"gpt-5.4", "gpt-6.1", "gpt-6.1-preview"}
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "gpt-*\n!*-preview*",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 2 || !routes["gpt-5.4"] || !routes["gpt-6.1"] || routes["gpt-6.1-preview"] {
		t.Fatalf("手动确认规则应阻止自动同步兜底: %+v %v", result, routes)
	}

	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "gpt-*\n-@version<:gpt-6\n!text-embedding-*",
	}); err != nil {
		t.Fatal(err)
	}
	items, err := db.DiscoveredModel.ListWithRules(channelID)
	if err != nil {
		t.Fatal(err)
	}
	matches := make(map[string]bool, len(items))
	for _, item := range items {
		matches[item.ModelName] = item.MatchesRules
	}
	if matches["gpt-5.4"] || !matches["gpt-6.1"] || !matches["gpt-6.1-preview"] {
		t.Fatalf("拒绝接入应优先于名称规则: %v", matches)
	}
	result = reconcile(t, db, channelID, append(models, "text-embedding-3-large")...)
	routes = routePatterns(t, db)
	if !routes["gpt-5.4"] || routes["text-embedding-3-large"] {
		t.Fatalf("拒绝规则不能删除已有绑定，但应阻止新专用模型接入: %+v %v", result, routes)
	}
}

func TestVersionRuleMatchesDashedPunctuatedFamilyNames(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "punctuated-version-rules", "manual")
	models := []string{
		"claude-opus-4.1", "claude-sonnet-4.5", "claude-sonnet-4-5",
		"claude-opus-4.1-preview", "claude-opus-4.0",
	}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "@version>=:claude-opus-4.1\n@version>=:claude-sonnet-4.5\n!*preview*",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 2 || !routes["claude-opus-4.1"] || !routes["claude-sonnet-4.5"] ||
		routes["claude-sonnet-4-5"] || routes["claude-opus-4.1-preview"] || routes["claude-opus-4.0"] {
		t.Fatalf("含连字符的模型系列应参与版本比较: %+v %v", result, routes)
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
		"@version>=:gpt-6.3,6.4",
		"@version>=:gpt-6.3|6.4",
		"!@version>=:gpt-6.3,6.4",
		"-@version>=:gpt-6.3,6.4",
		"@icase:",
		"@icase: ",
		"!@icase:*llama-4*",
		"!@icase@version>=:gpt-6",
		"-@icase:*llama-4*",
		"-@icase@version>=:gpt-6",
		"@icase:@version>=:gpt-6.3",
		"@icase@version>=:gpt",
		"@icase@version=:gpt-6",
	} {
		if err := store.ValidateModelAdoptionRules(0, patterns); err == nil {
			t.Errorf("无效版本规则被接受: %q", patterns)
		}
	}
}

func TestModelAdoptionCaseInsensitiveRules(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "case-insensitive", "manual")
	models := []string{"Llama-4-Scout", "LLAMA-4", "llama-4-preview"}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "@icase:*llama-4*\n!*-preview*",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 2 || !routes["Llama-4-Scout"] || !routes["LLAMA-4"] ||
		routes["llama-4-preview"] {
		t.Fatalf("大小写不敏感规则应统一处理系列名，同时保留手动确认优先级: %+v %v", result, routes)
	}
}

func TestManyModelAdoptionRulesKeepTail(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "many-adoption-rules", "manual")
	models := []string{"gpt-7", "tail-marker-model"}
	reconcile(t, db, channelID, models...)
	rules := []string{
		"@version>=:gpt-6",
		"claude-opus-4.[1-9]*",
		"claude-sonnet-4.[1-9]*",
		"@version>=:gemini-3.1",
		"deepseek-v4",
		"deepseek-v4-*",
		"@version>=:qwen3.7",
		"@version>=:glm-5.3",
		"@version>=:kimi-k3",
		"@version>=:grok-4.7",
		"*mistral-large",
		"*mistral-large-*",
		"*mistral-medium",
		"*mistral-medium-*",
		"*mistral-small",
		"*mistral-small-*",
		"*magistral-*",
		"*ministral-*",
		"@icase:*llama-4*",
		"@icase:*MiniMax-M3.*",
	}
	for _, stem := range []string{"preview", "experimental", "embed", "embedding", "rerank", "reranker", "ocr", "tts", "transcribe", "transcription", "moderation"} {
		rules = append(rules, "!*"+stem, "!*"+stem+"-*", "!*"+stem+".*")
	}
	rules = append(rules, "tail-marker-model")
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: strings.Join(rules, "\n"),
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 2 || !routes["gpt-7"] || !routes["tail-marker-model"] {
		t.Fatalf("大量规则不应丢弃末尾的名称规则: %+v %v", result, routes)
	}
}

func TestModelAdoptionCaseInsensitiveRejectsLookalikes(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "case-insensitive-lookalikes", "manual")
	models := []string{"Llama-4", "Llama-４"}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "@icase:*llama-4*",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 1 || !routes["Llama-4"] || routes["Llama-４"] {
		t.Fatalf("忽略英文字母大小写时不能把 Unicode 同形数字当成 ASCII 名称: %+v %v", result, routes)
	}
}

func TestModelAdoptionCaseInsensitiveVersionRules(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "case-insensitive-version-rules", "manual")
	models := []string{
		"MiniMax-M3.0", "minimax-m3.1", "MINIMAX-M3.2",
		"MiniMax-M3x1", "vendor/minimax-m3.10", "MiniMax-M4",
	}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "@icase@version>=:MiniMax-M3.1",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	if result.CreatedMembers != 4 || routes["MiniMax-M3.0"] || !routes["minimax-m3.1"] ||
		!routes["MINIMAX-M3.2"] || routes["MiniMax-M3x1"] || !routes["vendor/minimax-m3.10"] ||
		!routes["MiniMax-M4"] {
		t.Fatalf("版本规则应能忽略英文字母大小写，同时保留版本比较: %+v %v", result, routes)
	}
}

func TestModelAdoptionVersionRuleSkipsSpecializedVariants(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "version-specialized-variants", "manual")
	models := []string{
		"qwen3.8-flash", "qwen3.8-beam", "qwen4-max", "qwen4-vl",
		"gemini-3.6-pro", "gemini-3.6-flash-image", "gemini-3.6-live",
	}
	reconcile(t, db, channelID, models...)
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{
		HasOverride: true, ModelAutoAdoptMinSites: 0,
		ModelAutoAdoptPatterns: "@version>=:qwen3.8\n@version>=:gemini-3.6",
	}); err != nil {
		t.Fatal(err)
	}
	result := reconcile(t, db, channelID, models...)
	routes := routePatterns(t, db)
	for _, model := range []string{"qwen3.8-flash", "qwen4-max", "gemini-3.6-pro"} {
		if !routes[model] {
			t.Errorf("通用文本型号应自动接入: %q", model)
		}
	}
	for _, model := range []string{"qwen3.8-beam", "qwen4-vl", "gemini-3.6-flash-image", "gemini-3.6-live"} {
		if routes[model] {
			t.Errorf("专用任务变体不应被普通版本规则自动接入: %q", model)
		}
	}
	if result.CreatedMembers != 3 {
		t.Fatalf("专用任务变体过滤后的接入数量不符: %+v %v", result, routes)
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
