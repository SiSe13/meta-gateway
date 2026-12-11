package store_test

import (
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

// memberStateFixture builds one enabled channel serving one route, the minimum
// shape the member-state regression tests need.
func memberStateFixture(t *testing.T, db *store.DB, model string) (channelID, memberID int64) {
	t.Helper()
	channelID, err := db.Channel.Create(&domain.Channel{
		Name: "state-target", BaseURL: "https://api.example.com", Weight: 100, Status: domain.StatusEnabled,
		ModelSyncMode: domain.ModelSyncModeAuto,
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: model, Enabled: true})
	if err != nil {
		t.Fatalf("create route: %v", err)
	}
	memberID, err = db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Weight: 100, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	return channelID, memberID
}

// getMember is GetByID with fatal error handling.
func getMember(t *testing.T, db *store.DB, id int64) *domain.RouteMember {
	t.Helper()
	member, err := db.RouteMember.GetByID(id)
	if err != nil {
		t.Fatalf("get member: %v", err)
	}
	if member == nil {
		t.Fatalf("member %d not found", id)
	}
	return member
}

// A manual disable must wipe the health marks real traffic left behind. The UI
// PUTs the whole member object, so the stale fail_count would otherwise survive
// the toggle and make channel recovery confuse it with a probe-owned disable.
func TestApplyManualIntentDisableResetsHealth(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "m1")

	// Real traffic cools the member and trips the channel breaker.
	if err := db.RouteMember.RecordFailure(memberID, time.Now().UTC(), time.Minute, "upstream_500"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Channel.RecordRelayFailure(channelID); err != nil {
		t.Fatal(err)
	}
	if err := db.Channel.AutoDisable(channelID); err != nil {
		t.Fatal(err)
	}

	// The operator disables the member: the UI PUT round-trips the stale health
	// fields, then the handler records the manual intent.
	member := getMember(t, db, memberID)
	member.Enabled = false
	if err := db.RouteMember.Update(member); err != nil {
		t.Fatal(err)
	}
	if err := db.RouteMember.ApplyManualIntent(memberID, false); err != nil {
		t.Fatal(err)
	}

	got := getMember(t, db, memberID)
	if got.Enabled {
		t.Error("member should be disabled")
	}
	if got.AutoDisabled {
		t.Error("a manual disable must not carry the probe marker")
	}
	if got.FailCount != 0 {
		t.Errorf("fail_count = %d, want 0: a leftover mark lets channel recovery resurrect the member", got.FailCount)
	}
	if got.CooldownUntil != nil {
		t.Errorf("cooldown_until = %v, want nil", got.CooldownUntil)
	}
	if got.LastError != "" {
		t.Errorf("last_error = %q, want empty", got.LastError)
	}

	// Channel recovery must leave the hand-disabled member off.
	recovered, err := db.Channel.RecoverAutoDisabled(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if !recovered {
		t.Fatal("precondition: channel should have been auto-disabled")
	}
	if got = getMember(t, db, memberID); got.Enabled {
		t.Error("channel recovery resurrected a manually disabled member")
	}
	channel, err := db.Channel.GetByID(channelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.Status = domain.StatusDisabled
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}
	channel.Status = domain.StatusEnabled
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}
	if got = getMember(t, db, memberID); got.Enabled {
		t.Error("enabled-channel member recovery resurrected a manually disabled member")
	}
}

// Probe recovery uses auto_disabled, not fail_count. A channel that was parked
// with fail_count=0 must still bring its automatically disabled members back.
func TestChannelRecoveryRestoresProbeDisabledMembers(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "m1")
	if _, err := db.RouteMember.AutoDisableByPair(channelID, "m1", "probe failed 5 times in a row"); err != nil {
		t.Fatal(err)
	}
	if err := db.Channel.AutoDisable(channelID); err != nil {
		t.Fatal(err)
	}

	recovered, err := db.Channel.RecoverAutoDisabled(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if !recovered {
		t.Fatal("precondition: channel should have been auto-disabled")
	}
	got := getMember(t, db, memberID)
	if !got.Enabled {
		t.Error("channel recovery left a probe-disabled member off")
	}
	if got.AutoDisabled {
		t.Error("channel recovery should clear the probe marker")
	}
	if got.FailCount != 0 || got.CooldownUntil != nil || got.LastError != "" {
		t.Errorf("channel recovery left stale health state: %+v", got)
	}
}

// 手动重新启用渠道时，渠道状态和探测成员恢复应在 ChannelStore.Update 内完成。
func TestChannelUpdateRestoresProbeDisabledMembers(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "m1")
	if _, err := db.RouteMember.AutoDisableByPair(channelID, "m1", "probe failed"); err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(channelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.Status = domain.StatusDisabled
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}
	channel.Status = domain.StatusEnabled
	if err := db.Channel.Update(channel); err != nil {
		t.Fatal(err)
	}

	got := getMember(t, db, memberID)
	if !got.Enabled || got.AutoDisabled || got.LastError != "" {
		t.Fatalf("channel update left probe state parked: %+v", got)
	}
}

func TestRoutingCandidatesExcludeChannelsOfDisabledSites(t *testing.T) {
	db := openTestDB(t)
	siteID, err := db.Site.Create(&domain.Site{Name: "disabled-parent", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	channelID, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, Name: "site-bound", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "disabled-site-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Enabled: true, Weight: 1,
	}); err != nil {
		t.Fatal(err)
	}

	disabled := domain.StatusDisabled
	if err := db.Site.UpdateFields(siteID, nil, nil, nil, &disabled); err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(channelID)
	if err != nil {
		t.Fatal(err)
	}
	channel.Status = domain.StatusEnabled
	if err := db.Channel.UpdateFields(channel, map[string]bool{"status": true}); err == nil {
		t.Fatal("store allowed re-enabling a channel under a disabled site")
	}
	if _, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, Name: "new-on-disabled-site", Status: domain.StatusEnabled,
	}); err == nil {
		t.Fatal("store allowed creating an enabled channel under a disabled site")
	}
	// Simulate stale data from an older version or a non-API writer. The site
	// remains authoritative even if the child channel is incorrectly enabled.
	if _, err := db.Exec(`UPDATE channels SET status=? WHERE id=?`, domain.StatusEnabled, channelID); err != nil {
		t.Fatal(err)
	}

	_, candidates, err := db.RouteMember.RoutingCandidates("disabled-site-model", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("disabled site's channels remained routable: %+v", candidates)
	}
}

// Enabling a member by hand supersedes the probe's negative verdict: the
// auto_disabled marker must go, or AutoRecoverByPair would later "recover" a
// member that is already on and CountAutoDisabled would overcount.
func TestApplyManualIntentEnableClearsAutoDisabled(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "m1")

	if _, err := db.RouteMember.AutoDisableByPair(channelID, "m1", "probe failed 5 times in a row"); err != nil {
		t.Fatal(err)
	}
	if member := getMember(t, db, memberID); member.Enabled || !member.AutoDisabled {
		t.Fatalf("precondition: member should be probe-disabled, got %+v", member)
	}

	member := getMember(t, db, memberID)
	member.Enabled = true
	if err := db.RouteMember.Update(member); err != nil {
		t.Fatal(err)
	}
	if err := db.RouteMember.ApplyManualIntent(memberID, true); err != nil {
		t.Fatal(err)
	}

	got := getMember(t, db, memberID)
	if !got.Enabled {
		t.Error("member should be enabled")
	}
	if got.AutoDisabled {
		t.Error("a manual enable must clear the probe marker")
	}
}

// 批量探测只能关闭可自动管理的成员；人工添加的专属模型不归探测处置。
func TestProbeAutoDisableSkipsManualOverrideMembers(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "manual-model", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "manual-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Enabled: true, ManualOverride: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	disabled, err := db.RouteMember.AutoDisableByPair(channelID, "manual-model", "probe failed")
	if err != nil {
		t.Fatal(err)
	}
	if disabled != 0 {
		t.Fatalf("disabled=%d, want 0", disabled)
	}
	if got := getMember(t, db, memberID); !got.Enabled || got.AutoDisabled {
		t.Fatalf("manual member was changed by probe: %+v", got)
	}
}

// 旧版本可能给 manual_override 成员误写过 auto_disabled；恢复路径应清理该矛盾状态。
func TestPairRecoveryHealsLegacyManualOverrideAutoDisable(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "legacy-manual", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "legacy-manual", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Enabled: true, ManualOverride: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE route_members SET enabled=0,auto_disabled=1 WHERE id=?`, memberID); err != nil {
		t.Fatal(err)
	}

	recovered, err := db.RouteMember.AutoRecoverByPair(channelID, "legacy-manual")
	if err != nil {
		t.Fatal(err)
	}
	if recovered != 1 {
		t.Fatalf("recovered=%d, want 1", recovered)
	}
	if got := getMember(t, db, memberID); !got.Enabled || got.AutoDisabled {
		t.Fatalf("legacy manual member was not healed: %+v", got)
	}
}

// A discovery snapshot refresh only creates and removes members. Flipping
// enabled is the operator's business (or the probe's): a member disabled by
// hand or by probing must survive the reconcile untouched.
func TestReconcileDoesNotResurrectDisabledMembers(t *testing.T) {
	db := openTestDB(t)
	channelA, err := db.Channel.Create(&domain.Channel{Name: "reconcile-a", Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeAuto})
	if err != nil {
		t.Fatal(err)
	}
	channelB, err := db.Channel.Create(&domain.Channel{Name: "reconcile-b", Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeAuto})
	if err != nil {
		t.Fatal(err)
	}
	inputA := store.ReconcileInput{ChannelID: channelA, Models: []string{"m1"}, Source: "new-api", CheckedAt: time.Now()}
	inputB := store.ReconcileInput{ChannelID: channelB, Models: []string{"m1"}, Source: "new-api", CheckedAt: time.Now()}
	if _, err := db.DiscoveredModel.Reconcile(t.Context(), inputA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscoveredModel.Reconcile(t.Context(), inputB); err != nil {
		t.Fatal(err)
	}

	route, err := db.Route.GetByModel("m1")
	if err != nil {
		t.Fatal(err)
	}
	members, err := db.RouteMember.ListByRoute(route.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %d, want 2 (one per channel)", len(members))
	}
	var memberA, memberB domain.RouteMember
	for _, member := range members {
		switch member.ChannelID {
		case channelA:
			memberA = member
		case channelB:
			memberB = member
		}
	}

	// Member A: disabled by hand through the UI path (whole-object PUT, then
	// the handler records the intent).
	memberA.Enabled = false
	if err := db.RouteMember.Update(&memberA); err != nil {
		t.Fatal(err)
	}
	if err := db.RouteMember.ApplyManualIntent(memberA.ID, false); err != nil {
		t.Fatal(err)
	}
	// Member B: disabled by probing.
	if _, err := db.RouteMember.AutoDisableByPair(channelB, "m1", "probe failed 5 times in a row"); err != nil {
		t.Fatal(err)
	}

	if _, err := db.DiscoveredModel.Reconcile(t.Context(), inputA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscoveredModel.Reconcile(t.Context(), inputB); err != nil {
		t.Fatal(err)
	}

	if got := getMember(t, db, memberA.ID); got.Enabled {
		t.Error("discovery reconcile resurrected a member the operator disabled")
	}
	if got := getMember(t, db, memberB.ID); got.Enabled {
		t.Error("discovery reconcile resurrected a member the probe disabled")
	}
}
