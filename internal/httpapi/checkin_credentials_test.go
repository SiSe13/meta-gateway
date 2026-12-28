package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/freequota"
	"github.com/lan/balbo/internal/store"
)

func TestSafeFreeQuotaResponseDropsUnsafeLinks(t *testing.T) {
	inv := &freequota.Inventory{
		Source: "https://example.test/inventory",
		Count:  2,
		Items: []freequota.Item{
			{Index: 1, Title: "public", Provider: "A", Coverage: "manual", URL: "https://example.test/offer"},
			{Index: 2, Title: "unsafe", Provider: "B", Coverage: "manual", URL: "javascript:alert(1)"},
		},
	}
	response := safeFreeQuotaResponse(inv, time.Unix(0, 0).UTC())
	safe := response["inventory"].(*freequota.Inventory)
	if safe.Items[0].URL != "https://example.test/offer" {
		t.Fatalf("public URL was dropped: %+v", safe.Items[0])
	}
	if safe.Items[1].URL != "" {
		t.Fatalf("unsafe URL was retained: %+v", safe.Items[1])
	}
	if inv.Items[1].URL == "" {
		t.Fatal("safe response mutated the cached inventory")
	}
}

func TestListCheckinCredentialsMatchesAdapterCapabilities(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	makeCredential := func(site *domain.Site, kind, authMode, secret, cookie, meta string) {
		t.Helper()
		siteID, err := db.Site.Create(site)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Credential.Create(&domain.Credential{
			SiteID: siteID, Kind: kind, AuthMode: authMode,
			SecretEnc: []byte(secret), CookieEnc: []byte(cookie),
			MetaJSON: meta, Status: domain.StatusEnabled,
		}); err != nil {
			t.Fatal(err)
		}
	}

	makeCredential(&domain.Site{Name: "one", BaseURL: "https://one.example", Platform: "one-api", Status: domain.StatusEnabled},
		"access_token", "access_token", "token", "", `{}`)
	makeCredential(&domain.Site{Name: "sub", BaseURL: "https://sub.example", Platform: "Sub2API", Status: domain.StatusEnabled},
		"access_token", "access_token", "token", "", `{"platform_user_id":"42"}`)
	makeCredential(&domain.Site{Name: "sub-cookie", BaseURL: "https://sub2.example", Platform: "Sub2API", Status: domain.StatusEnabled},
		"session", "cookie", "", "cookie", `{}`)

	handler := &CheckinHandler{db: db}
	request := httptest.NewRequest("GET", "/admin/checkin/credentials", nil)
	response := httptest.NewRecorder()
	handler.listCheckinCredentials(response, request)
	if response.Code != 200 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var rows []checkinCredentialView
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows=%+v", rows)
	}
	for _, row := range rows {
		switch row.SiteName {
		case "one":
			if row.NeedsPlatformID {
				t.Fatalf("one-api needs_platform_user_id = true: %+v", row)
			}
		case "sub":
			if !row.CredentialReady || !row.HasPlatformID {
				t.Fatalf("sub2api token row not ready or lost string user id: %+v", row)
			}
		case "sub-cookie":
			if row.CredentialReady || row.RequiredField != "access_token" {
				t.Fatalf("sub2api mixed-case cookie row was treated as ready: %+v", row)
			}
		}
	}
}

func TestChannelOverviewsOneAPIDoesNotNeedPlatformUserID(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	siteID, err := db.Site.Create(&domain.Site{
		Name: "one", BaseURL: "https://one.example", Platform: "one-api", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	channelID, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, Name: "one-channel", BaseURL: "https://one.example",
		TypeHint: "one-api", Status: domain.StatusEnabled, Weight: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &AdminHandler{db: db}
	response := httptest.NewRecorder()
	handler.listChannelOverviews(response, httptest.NewRequest(http.MethodGet, "/admin/channels/overview", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var rows []domain.ChannelOverview
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Channel.ID != channelID {
		t.Fatalf("channel overviews=%+v", rows)
	}
	if !rows[0].CheckinSupported || rows[0].CheckinNeedsUserID {
		t.Fatalf("one-api capabilities = supported:%t needs_user_id:%t", rows[0].CheckinSupported, rows[0].CheckinNeedsUserID)
	}
}

func TestChannelOverviewsOneAPITypeHintWithoutPlatform(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	siteID, err := db.Site.Create(&domain.Site{
		Name: "one", BaseURL: "https://one.example", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, Name: "one-channel", BaseURL: "https://one.example",
		TypeHint: "one-api", Status: domain.StatusEnabled, Weight: 100,
	}); err != nil {
		t.Fatal(err)
	}
	handler := &AdminHandler{db: db}
	response := httptest.NewRecorder()
	handler.listChannelOverviews(response, httptest.NewRequest(http.MethodGet, "/admin/channels/overview", nil))
	var rows []domain.ChannelOverview
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].CheckinSupported || rows[0].CheckinNeedsUserID {
		t.Fatalf("one-api type hint overview = %+v", rows)
	}
}

func TestChannelOverviewsUseSitePlatformBeforeTypeHint(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	siteID, err := db.Site.Create(&domain.Site{
		Name: "one", BaseURL: "https://one.example", Platform: "one-api", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Channel.Create(&domain.Channel{
		SiteID: &siteID, Name: "one-channel", BaseURL: "https://one.example",
		TypeHint: "new-api", Status: domain.StatusEnabled, Weight: 100,
	}); err != nil {
		t.Fatal(err)
	}
	handler := &AdminHandler{db: db}
	response := httptest.NewRecorder()
	handler.listChannelOverviews(response, httptest.NewRequest(http.MethodGet, "/admin/channels/overview", nil))
	var rows []domain.ChannelOverview
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].CheckinSupported || rows[0].CheckinNeedsUserID {
		t.Fatalf("one-api site + new-api type hint overview = %+v", rows)
	}
}
