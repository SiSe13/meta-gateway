package adapters

import (
	"net/http"
	"testing"
)

func TestAccountCapabilitiesMatchRegisteredAdapters(t *testing.T) {
	registry := NewRegistry(http.DefaultClient)
	cases := []struct {
		name        string
		account     bool
		wantAdapter bool
	}{
		{name: "new-api", account: true, wantAdapter: true},
		{name: "one-api", account: true, wantAdapter: true},
		{name: "one-hub", account: true, wantAdapter: true},
		{name: "sub2api"},
		{name: "aihubmix"},
		{name: "sharedchat"},
		{name: "axonhub"},
		{name: "openai-compatible"},
		{name: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := SiteProfileFor(tc.name, "")
			_, hasAdapter := registry.ResolveAccount(tc.name)
			if profile.Account != tc.account {
				t.Errorf("account capability = %t, want %t", profile.Account, tc.account)
			}
			if hasAdapter != tc.wantAdapter {
				t.Errorf("account adapter registered = %t, want %t", hasAdapter, tc.wantAdapter)
			}
		})
	}
}

func TestSub2APIModelsRemainDiscoverableWithoutAccountEndpoints(t *testing.T) {
	registry := NewRegistry(http.DefaultClient)
	if _, ok := registry.Resolve("sub2api", ""); !ok {
		t.Fatal("Sub2API should keep OpenAI-compatible model discovery")
	}
	if _, ok := registry.ResolveAccount("sub2api"); ok {
		t.Fatal("Sub2API must not resolve New-API token-management endpoints")
	}
}

func TestRegisteredSiteBrandsExposeOnlyDeclaredCapabilities(t *testing.T) {
	registry := NewRegistry(http.DefaultClient)
	for _, brand := range OpenAICompatibleBrands() {
		t.Run(brand, func(t *testing.T) {
			if _, ok := registry.Resolve(brand, ""); !ok {
				t.Errorf("model discovery adapter missing for %q", brand)
			}
			profile := SiteProfileFor(brand, "")
			_, hasAccount := registry.ResolveAccount(brand)
			if hasAccount != profile.Account {
				t.Errorf("account adapter registered=%t, profile capability=%t", hasAccount, profile.Account)
			}
			_, hasCheckin := registry.ResolveCheckin(brand)
			if hasCheckin != profile.Checkin {
				t.Errorf("check-in adapter registered=%t, profile capability=%t", hasCheckin, profile.Checkin)
			}
		})
	}
}

func TestUnknownAndMetapiDoNotInheritNewAPICheckin(t *testing.T) {
	registry := NewRegistry(http.DefaultClient)
	for _, brand := range []string{"unknown", "metapi", "unlisted-relay"} {
		t.Run(brand, func(t *testing.T) {
			profile := SiteProfileFor(brand, "")
			if profile.Account || profile.Checkin {
				t.Fatalf("unexpected account/check-in capability: %+v", profile)
			}
			if _, ok := registry.ResolveCheckin(brand); ok {
				t.Fatal("unsupported site must not resolve a check-in adapter")
			}
		})
	}
}
