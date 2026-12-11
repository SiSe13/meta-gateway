package store_test

import (
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

func TestDiscoveryPrunesOnlyMissingChannelMembers(t *testing.T) {
	db := openTestDB(t)
	channelID := syncModeFixture(t, db, "first", domain.ModelSyncModeAuto)
	otherID := syncModeFixture(t, db, "other", domain.ModelSyncModeAuto)
	reconcile(t, db, channelID, "shared", "gone", "kept")
	reconcile(t, db, otherID, "shared")

	var sharedID int64
	routes, err := db.Route.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		if route.ModelPattern == "shared" {
			sharedID = route.ID
		}
	}
	createRoute := func(name string) int64 {
		t.Helper()
		id, err := db.Route.Create(&domain.Route{ModelPattern: name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	createMember := func(routeID int64, mapping, group string, auto, manual bool) int64 {
		t.Helper()
		id, err := db.RouteMember.Create(&domain.RouteMember{
			RouteID: routeID, ChannelID: channelID, MappingJSON: mapping,
			GroupName: group, Enabled: true, Weight: 100, Auto: auto, ManualOverride: manual,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// 同模型的不同分组、别名和手工调参成员都应清理，其他渠道不受影响。
	createMember(sharedID, "", "premium", false, true)
	aliasID := createRoute("public-alias")
	createMember(aliasID, `{"real":"gone"}`, "default", false, true)
	customID := createRoute("custom-model")
	createMember(customID, "", "default", false, true)
	wildcardID := createRoute("*")
	createMember(wildcardID, "", "default", true, false)
	shared, err := db.Route.GetByID(sharedID)
	if err != nil {
		t.Fatal(err)
	}
	members, err := db.RouteMember.ListByRoute(sharedID)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		if member.ChannelID == channelID {
			shared.RoutingMode = "single"
			shared.SingleMemberID = &member.ID
			break
		}
	}
	if err := db.Route.Update(shared); err != nil {
		t.Fatal(err)
	}
	for range store.ModelChangeConfirmSynces {
		reconcile(t, db, channelID, "kept")
	}
	result, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
		ChannelID: channelID, Models: []string{"kept"}, CheckedAt: time.Now(), PruneMissingModels: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.DeletedMembers != 4 || result.DeletedRoutes != 2 {
		t.Fatalf("unexpected cleanup: %+v", result)
	}
	members, err = db.RouteMember.ListByRoute(sharedID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].ChannelID != otherID {
		t.Fatalf("other channel changed: %+v", members)
	}
	shared, err = db.Route.GetByID(sharedID)
	if err != nil {
		t.Fatal(err)
	}
	if shared.SingleMemberID != nil || shared.RoutingMode != "auto" {
		t.Fatalf("stale pinned member: %+v", shared)
	}
	patterns := routePatterns(t, db)
	if patterns["gone"] || patterns["public-alias"] || !patterns["custom-model"] || !patterns["*"] || !patterns["kept"] {
		t.Fatalf("routes=%v", patterns)
	}
	changes := mustChanges(t, db)
	if changes.Summary.Removed != 0 || findRemoved(t, changes.Items, "gone").RuntimeBlocked {
		t.Fatalf("已处理的缺失不应继续提醒或被误报为运行时错误: %+v", changes)
	}
	for _, name := range []string{"shared", "gone", "kept"} {
		blocked, err := db.IsModelBlocked(channelID, name)
		if err != nil || blocked != (name != "kept") {
			t.Fatalf("通配路由屏蔽范围 %s: %t %v", name, blocked, err)
		}
	}
	if err := db.BlockModel(channelID, "kept", "model_not_found"); err != nil {
		t.Fatal(err)
	}
	_, err = db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
		ChannelID: channelID, Models: []string{"kept", "gone"}, CheckedAt: time.Now(), PruneMissingModels: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shared", "gone", "kept"} {
		blocked, err := db.IsModelBlocked(channelID, name)
		if err != nil || blocked != (name != "gone") {
			t.Fatalf("恢复时只解除本次同步产生的屏蔽 %s: %t %v", name, blocked, err)
		}
	}
	if !routePatterns(t, db)["gone"] {
		t.Fatal("自动接入渠道没有恢复模型路由")
	}
}

func TestDiscoveryPruneRequiresCompleteSnapshotAndCleansLegacyBindings(t *testing.T) {
	db := openTestDB(t)
	id := syncModeFixture(t, db, "legacy", domain.ModelSyncModeAuto)
	reconcile(t, db, id, "old-model")
	// 旧版本已更新快照，但留下的绑定也能由下一次完整同步清理。
	reconcile(t, db, id)
	for range store.ModelChangeConfirmSynces {
		reconcile(t, db, id)
	}
	input := store.ReconcileInput{ChannelID: id, CheckedAt: time.Now(), PruneMissingModels: true, PartialDiscovery: true}
	result, err := db.DiscoveredModel.Reconcile(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.DeletedMembers != 0 || !routePatterns(t, db)["old-model"] {
		t.Fatal("partial discovery removed a binding")
	}
	input.PartialDiscovery = false
	result, err = db.DiscoveredModel.Reconcile(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.DeletedMembers != 1 || result.DeletedRoutes != 1 || routePatterns(t, db)["old-model"] {
		t.Fatalf("legacy binding remains: %+v", result)
	}
}

func TestDiscoveryPrunesConfirmedMissingManualBinding(t *testing.T) {
	db := openTestDB(t)
	id := syncModeFixture(t, db, "manual-prune", domain.ModelSyncModeManual)
	reconcile(t, db, id, "old-model", "kept-model")

	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "old-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: id, Enabled: true, Weight: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	refresh := func(partial bool) store.ReconcileResult {
		t.Helper()
		result, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
			ChannelID: id, Models: []string{"kept-model"}, CheckedAt: time.Now(),
			PruneMissingModels: true, PartialDiscovery: partial,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	if result := refresh(false); result.DeletedMembers != 0 {
		t.Fatalf("first missing snapshot deleted binding: %+v", result)
	}
	for range store.ModelChangeConfirmSynces + 1 {
		if result := refresh(true); result.DeletedMembers != 0 {
			t.Fatalf("partial snapshot deleted binding: %+v", result)
		}
	}
	if member, err := db.RouteMember.GetByID(memberID); err != nil || member == nil {
		t.Fatalf("partial snapshots removed binding: %+v, %v", member, err)
	}
	for i := 0; i < store.ModelChangeConfirmSynces; i++ {
		result := refresh(false)
		wantDeleted := 0
		if i == store.ModelChangeConfirmSynces-1 {
			wantDeleted = 1
		}
		if result.DeletedMembers != wantDeleted {
			t.Fatalf("confirmed sync %d: %+v, want deleted_members=%d", i+1, result, wantDeleted)
		}
	}
	if member, err := db.RouteMember.GetByID(memberID); err != nil || member != nil {
		t.Fatalf("confirmed missing binding remains: %+v, %v", member, err)
	}
	if route, err := db.Route.GetByID(routeID); err != nil || route != nil {
		t.Fatalf("empty stale route remains: %+v, %v", route, err)
	}
}

func TestDiscoveryPruneRollsBackSnapshotOnDeleteFailure(t *testing.T) {
	db := openTestDB(t)
	id := syncModeFixture(t, db, "rollback", domain.ModelSyncModeAuto)
	reconcile(t, db, id, "old-model")
	for range store.ModelChangeConfirmSynces {
		reconcile(t, db, id, "keep")
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_member_delete BEFORE DELETE ON route_members BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
		ChannelID: id, CheckedAt: time.Now(), PruneMissingModels: true,
	})
	if err == nil {
		t.Fatal("expected cleanup failure")
	}
	models, err := db.DiscoveredModel.List(&id)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ModelName != "keep" || !routePatterns(t, db)["old-model"] || findRemoved(t, mustChanges(t, db).Items, "old-model").Confirmed {
		t.Fatalf("failed transaction changed state: %+v", models)
	}
}

func TestDiscoverySettlesOnlyActionableChanges(t *testing.T) {
	db := openTestDB(t)
	id := syncModeFixture(t, db, "manual", domain.ModelSyncModeManual)
	reconcile(t, db, id, "briefly-gone", "unbound")
	route, err := db.Route.Create(&domain.Route{ModelPattern: "alias", MappingJSON: `{"real":"briefly-gone"}`, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	member, err := db.RouteMember.Create(&domain.RouteMember{RouteID: route, ChannelID: id, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	refresh := func(models ...string) {
		t.Helper()
		result, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
			ChannelID: id, Models: models, CheckedAt: time.Now(), PruneMissingModels: true,
		})
		if err != nil || result.DeletedMembers != 0 || result.DeletedRoutes != 0 {
			t.Fatalf("unexpected cleanup: %+v %v", result, err)
		}
	}
	refresh("candidate")
	for range store.ModelChangeConfirmSynces {
		refresh("candidate", "briefly-gone")
	}
	changes := mustChanges(t, db)
	if changes.Summary.Added != 1 || changes.Summary.Removed != 0 {
		t.Fatalf("应仅剩未接入的新模型: %+v", changes)
	}
	for _, c := range changes.Items {
		want := "resolved"
		if c.ModelName == "candidate" {
			want = "pending"
		}
		if c.Status != want {
			t.Fatalf("unexpected change: %+v", c)
		}
	}
	if m, err := db.RouteMember.GetByID(member); err != nil || m == nil || routePatterns(t, db)["candidate"] {
		t.Fatalf("手动渠道应保留原绑定且不自动接入候选: %+v %v", m, err)
	}
}
