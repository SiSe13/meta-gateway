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
		finance     bool
		wantAdapter bool
	}{
		{name: "new-api", account: true, finance: true, wantAdapter: true},
		{name: "one-api", account: true, finance: true, wantAdapter: true},
		{name: "newapi", account: true, finance: true, wantAdapter: true},
		{name: "oneapi", account: true, finance: true, wantAdapter: true},
		{name: "one-hub", account: true, finance: true, wantAdapter: true},
		{name: "sub2api"},
		{name: "modelscope", finance: true, wantAdapter: true},
		{name: "aihubmix"},
		{name: "sharedchat"},
		{name: "axonhub"},
		{name: "openai-compatible"},
		{name: "modelbest"},
		{name: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := SiteProfileFor(tc.name, "")
			_, hasAdapter := registry.ResolveAccount(tc.name)
			if profile.Account != tc.account {
				t.Errorf("account capability = %t, want %t", profile.Account, tc.account)
			}
			if profile.Finance != tc.finance {
				t.Errorf("finance capability = %t, want %t", profile.Finance, tc.finance)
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
			if hasAccount != (profile.Account || profile.Finance) {
				t.Errorf("account adapter registered=%t, profile account/finance capability=%t/%t", hasAccount, profile.Account, profile.Finance)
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
			if profile.Account || profile.Finance || profile.Checkin {
				t.Fatalf("unexpected account/check-in capability: %+v", profile)
			}
			if _, ok := registry.ResolveCheckin(brand); ok {
				t.Fatal("unsupported site must not resolve a check-in adapter")
			}
		})
	}
}
