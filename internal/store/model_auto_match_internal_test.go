package store

import (
	"testing"

	"github.com/lan/balbo/internal/domain"
)

// newMatchBoundaryFixture 创建自动挂载事务测试所需的站点、渠道和空路由。
func newMatchBoundaryFixture(t *testing.T, model string) (*DB, int64, int64, int64) {
	t.Helper()
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	siteID, err := db.Site.Create(&domain.Site{
		Name: "site", BaseURL: "https://api.example.com",
		Platform: "openai-compatible", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	credentialID, err := db.Credential.Create(&domain.Credential{
		SiteID: siteID, Kind: "api_key", SecretEnc: []byte("enc"),
		Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	channelID, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, CredentialID: &credentialID, Name: "channel",
		BaseURL: "https://api.example.com", TypeHint: "openai-compatible",
		Status: domain.StatusEnabled, ModelsCSV: model,
	})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: model, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return db, siteID, channelID, routeID
}

// TestAttachMatchesTxRechecksDisabledSite 校验事务内匹配不会采纳停用站点的旧候选。
func TestAttachMatchesTxRechecksDisabledSite(t *testing.T) {
	db, siteID, channelID, routeID := newMatchBoundaryFixture(t, "gpt-race")
	defer db.Close()

	previewMatches, err := db.ChannelsMatchingModel("gpt-race", ModelMatchExact)
	if err != nil {
		t.Fatal(err)
	}
	if len(previewMatches) != 1 || previewMatches[0].ChannelID != channelID {
		t.Fatalf("initial matches = %+v, want channel %d", previewMatches, channelID)
	}

	disabled := domain.StatusDisabled
	if err := db.Site.UpdateFields(siteID, nil, nil, nil, &disabled); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	matches, err := db.channelsMatchingModel(tx, "gpt-race", ModelMatchExact)
	if err != nil {
		t.Fatal(err)
	}
	attached, skipped, err := db.attachMatchesTx(tx, routeID, []int64{channelID}, matches, domain.DefaultRouteGroup, "gpt-race")
	if err != nil {
		t.Fatal(err)
	}
	if attached != 0 || skipped != 1 {
		t.Fatalf("attach = (%d, %d), want (0 attached, 1 skipped)", attached, skipped)
	}
	members, err := (&RouteMemberStore{db: db.DB}).ListByRouteTx(tx, routeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 0 {
		t.Fatalf("members after stale attach = %+v, want none", members)
	}
}

// TestAttachMatchesTxRechecksChangedModelList 校验事务内匹配不会采纳已下架模型的旧预览。
func TestAttachMatchesTxRechecksChangedModelList(t *testing.T) {
	db, _, channelID, routeID := newMatchBoundaryFixture(t, "gpt-old")
	defer db.Close()

	previewMatches, err := db.ChannelsMatchingModel("gpt-old", ModelMatchExact)
	if err != nil {
		t.Fatal(err)
	}
	if len(previewMatches) != 1 || previewMatches[0].ChannelID != channelID {
		t.Fatalf("initial matches = %+v, want channel %d", previewMatches, channelID)
	}
	if _, err := db.Exec(`UPDATE channels SET models_csv = 'gpt-new' WHERE id = ?`, channelID); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	matches, err := db.channelsMatchingModel(tx, "gpt-old", ModelMatchExact)
	if err != nil {
		t.Fatal(err)
	}
	attached, skipped, err := db.attachMatchesTx(tx, routeID, []int64{channelID}, matches, domain.DefaultRouteGroup, "gpt-old")
	if err != nil {
		t.Fatal(err)
	}
	if attached != 0 || skipped != 1 {
		t.Fatalf("attach = (%d, %d), want (0 attached, 1 skipped)", attached, skipped)
	}
	members, err := (&RouteMemberStore{db: db.DB}).ListByRouteTx(tx, routeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 0 {
		t.Fatalf("members after stale model attach = %+v, want none", members)
	}
}
