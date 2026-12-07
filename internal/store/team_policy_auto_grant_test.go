package store_test

import (
	"encoding/json"
	"testing"

	"github.com/lan/meta-gateway/internal/domain"
	"github.com/lan/meta-gateway/internal/store"
)

func policyMemberIDs(t *testing.T, db *store.DB, policyID int64) []int64 {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT members_json FROM team_policies WHERE id=?`, policyID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		t.Fatalf("decode members_json %q: %v", raw, err)
	}
	return ids
}

func containsID(ids []int64, id int64) bool {
	for _, item := range ids {
		if item == id {
			return true
		}
	}
	return false
}

func TestRouteMemberCreateAutoGrantsAllowedModels(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "auto-grant", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeA, err := db.Route.Create(&domain.Route{ModelPattern: "model-a", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	routeB, err := db.Route.Create(&domain.Route{ModelPattern: "model-b", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE team_policies SET models_json='["model-a"]',members_json='[]' WHERE id=1;
		INSERT INTO team_policies(name,models_json,members_json) VALUES('Model B','["model-b"]','[]');
		INSERT INTO team_policies(name,models_json,members_json,all_models) VALUES('All','[]','[]',1);
		INSERT INTO team_policies(name,models_json,members_json) VALUES('Other','["other-model"]','[]')`); err != nil {
		t.Fatal(err)
	}

	memberA, err := db.RouteMember.Create(&domain.RouteMember{RouteID: routeA, ChannelID: channelID, Enabled: true, Auto: true})
	if err != nil {
		t.Fatal(err)
	}
	memberB, err := db.RouteMember.Create(&domain.RouteMember{RouteID: routeB, ChannelID: channelID, Enabled: true, Auto: true, MappingJSON: `{"real":"model-b"}`})
	if err != nil {
		t.Fatal(err)
	}

	if got := policyMemberIDs(t, db, 1); len(got) != 1 || got[0] != memberA {
		t.Fatalf("model-a policy = %v, want [%d]", got, memberA)
	}
	if got := policyMemberIDs(t, db, 2); len(got) != 1 || got[0] != memberB {
		t.Fatalf("model-b policy = %v, want [%d]", got, memberB)
	}
	if got := policyMemberIDs(t, db, 3); len(got) != 2 || !containsID(got, memberA) || !containsID(got, memberB) {
		t.Fatalf("all-model policy = %v, want both members", got)
	}
	if got := policyMemberIDs(t, db, 4); len(got) != 0 {
		t.Fatalf("unrelated model policy was expanded: %v", got)
	}
}

// 通配路由下创建成员时，应按路由匹配规则识别分组允许的具体模型。
func TestRouteMemberCreateAutoGrantsWildcardRoute(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "wildcard-grant", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "gpt-5*", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE team_policies SET models_json='["gpt-5.1"]',members_json='[]' WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Enabled: true, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := policyMemberIDs(t, db, 1); len(got) != 1 || got[0] != memberID {
		t.Fatalf("wildcard member grant = %v, want [%d]", got, memberID)
	}
}

// 操作员保存过收窄范围后，之后新建的成员仍应随允许模型自动授权。
func TestRouteMemberCreateAfterExplicitPolicySaveAutoGrants(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "later-grant", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "later-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE team_policies
		SET models_json='["later-model"]',members_json='[]',member_grants_updated_at='2999-01-01 00:00:00'
		WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Enabled: true, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := policyMemberIDs(t, db, 1); len(got) != 1 || got[0] != memberID {
		t.Fatalf("later member grant = %v, want [%d]", got, memberID)
	}
}

func TestTeamPolicyMemberReconcileRepairsLegacyRowsIdempotently(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "legacy-policy", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}

	// Create through raw SQL, as an older release could: the policy has the
	// model but predates automatic member grants.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	routeResult, err := tx.Exec(`INSERT INTO routes(model_pattern,enabled) VALUES('legacy-model',1)`)
	if err != nil {
		t.Fatal(err)
	}
	routeID, _ := routeResult.LastInsertId()
	memberResult, err := tx.Exec(`INSERT INTO route_members(route_id,channel_id,enabled,auto) VALUES(?,?,1,1)`, routeID, channelID)
	if err != nil {
		t.Fatal(err)
	}
	memberID, _ := memberResult.LastInsertId()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE team_policies SET models_json='["legacy-model"]',members_json='[]',member_grants_updated_at='' WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if _, err := db.ReconcileTeamPolicyModelMembers(); err != nil {
			t.Fatal(err)
		}
	}
	got := policyMemberIDs(t, db, 1)
	if len(got) != 1 || got[0] != memberID {
		t.Fatalf("reconciled members = %v, want [%d] without duplicates", got, memberID)
	}
}

func TestTeamPolicyExplicitSaveKeepsOlderMembersExcluded(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{Name: "explicit-policy", Status: domain.StatusEnabled})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "explicit-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{RouteID: routeID, ChannelID: channelID, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE team_policies
		SET models_json='["explicit-model"]',members_json='[]',member_grants_updated_at='2999-01-01 00:00:00'
		WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ReconcileTeamPolicyModelMembers(); err != nil {
		t.Fatal(err)
	}
	if got := policyMemberIDs(t, db, 1); containsID(got, memberID) {
		t.Fatalf("explicit later policy save was overwritten: %v", got)
	}
}

func TestPairRecoveryAutoGrantsAllowedModel(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "model-a")
	if _, err := db.Exec(`UPDATE team_policies
		SET models_json='["model-a"]',members_json='[]',member_grants_updated_at='2999-01-01 00:00:00'
		WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RouteMember.AutoDisableByPair(channelID, "model-a", "probe failed"); err != nil {
		t.Fatal(err)
	}

	recovered, err := db.RouteMember.AutoRecoverByPair(channelID, "model-a")
	if err != nil {
		t.Fatal(err)
	}
	if recovered != 1 {
		t.Fatalf("recovered=%d, want 1", recovered)
	}
	if got := policyMemberIDs(t, db, 1); len(got) != 1 || got[0] != memberID {
		t.Fatalf("recovered member grant = %v, want [%d]", got, memberID)
	}
}

func TestChannelRecoveryAutoGrantsAllowedModel(t *testing.T) {
	db := openTestDB(t)
	channelID, memberID := memberStateFixture(t, db, "model-a")
	if _, err := db.Exec(`UPDATE team_policies
		SET models_json='["model-a"]',members_json='[]',member_grants_updated_at='2999-01-01 00:00:00'
		WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RouteMember.AutoDisableByPair(channelID, "model-a", "probe failed"); err != nil {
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
		t.Fatal("channel should have recovered")
	}
	if got := policyMemberIDs(t, db, 1); len(got) != 1 || got[0] != memberID {
		t.Fatalf("recovered channel member grant = %v, want [%d]", got, memberID)
	}
}
