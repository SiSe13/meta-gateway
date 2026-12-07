package store_test

import (
	"testing"
	"time"

	"github.com/lan/meta-gateway/internal/domain"
	"github.com/lan/meta-gateway/internal/store"
)

// 删除 Key 只清除该 Key 的可见模型快照；渠道聚合快照和路由成员继续保留，
// 因为同站点其他 Key 仍可能提供同一模型，换 Key 后也应能直接恢复转发。
func TestCredentialDeleteKeepsChannelModelsAndRouteMembers(t *testing.T) {
	db := openTestDB(t)
	siteID, err := db.Site.Create(&domain.Site{
		Name: "swap-key", BaseURL: "https://upstream.example",
		Platform: "new-api", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	credentialID, err := db.Credential.Create(&domain.Credential{
		SiteID: siteID, Kind: "api_key",
		SecretEnc: []byte("encrypted-secret"), Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	channelID, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, CredentialID: &credentialID, Name: "swap-key",
		BaseURL: "https://upstream.example", TypeHint: "new-api",
		Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "kept-model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID,
		Enabled: true, Weight: 100, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{
		ChannelID: channelID,
		Models:    []string{"kept-model"},
		CredentialModels: map[int64][]string{
			credentialID: {"kept-model"},
		},
		Source:    "test",
		CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.Credential.Delete(credentialID); err != nil {
		t.Fatal(err)
	}

	channel, err := db.Channel.GetByID(channelID)
	if err != nil || channel == nil || channel.CredentialID != nil {
		t.Fatalf("删除 Key 后渠道绑定应由外键置空: channel=%+v err=%v", channel, err)
	}
	var credentialModels int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM credential_models WHERE credential_id = ?`,
		credentialID,
	).Scan(&credentialModels); err != nil {
		t.Fatal(err)
	}
	if credentialModels != 0 {
		t.Fatalf("删除 Key 后仍残留 %d 条专属模型快照", credentialModels)
	}
	models, err := db.DiscoveredModel.List(&channelID)
	if err != nil || len(models) != 1 || models[0].ModelName != "kept-model" {
		t.Fatalf("渠道聚合模型不应随单个 Key 删除: models=%+v err=%v", models, err)
	}
	member, err := db.RouteMember.GetByID(memberID)
	if err != nil || member == nil || member.ChannelID != channelID {
		t.Fatalf("路由成员不应随单个 Key 删除: member=%+v err=%v", member, err)
	}
}
