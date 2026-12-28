// Site capability profiles, derived from the All API Hub account-site
// definition table: which site families support check-in / account APIs,
// whether they force access-token auth, and whether created keys follow a
// one-time-secret flow. Model discovery and relay stay OpenAI-compatible for
// every family; these flags only gate the account/check-in surfaces.
package adapters

// SiteBackendFamily mirrors AAH's ACCOUNT_SITE_ADAPTER_FAMILIES.
type SiteBackendFamily string

const (
	FamilyNewAPI      SiteBackendFamily = "new-api"
	FamilySub2API     SiteBackendFamily = "sub2api"
	FamilyAIHubMix    SiteBackendFamily = "aihubmix"
	FamilySharedChat  SiteBackendFamily = "sharedchat"
	FamilyExternal    SiteBackendFamily = "external-checkin"
	FamilyUnsupported SiteBackendFamily = "unsupported"
)

// SiteProfile describes the account/check-in capabilities of a site family.
type SiteProfile struct {
	Family SiteBackendFamily
	// Account reports whether the site exposes the New-API account endpoints
	// used to list, reveal, and create API keys.
	Account bool
	// Finance reports whether the site exposes a read-only account identity
	// and balance probe. This is intentionally narrower than Account:
	// providers such as ModelScope expose verified balance facts without
	// exposing upstream API-key management endpoints.
	Finance bool
	// CheckinAdapter identifies the request/response shape used by the
	// check-in endpoint. Empty means the default New-API JSON adapter.
	CheckinAdapter string
	// Checkin: whether the site exposes a New-API-style /api/user/checkin.
	Checkin bool
	// ForceToken: access-token auth is required (cookie auth unsupported).
	ForceToken bool
	// OneTimeKey: created keys are shown once (AIHubMix-style) and the secret
	// may be masked afterwards — operators should copy it immediately.
	OneTimeKey bool
	// UsagePath / CheckinPath / RedeemPath: web UI paths (informational).
	UsagePath   string
	CheckinPath string
	RedeemPath  string
}

// siteProfiles mirrors AAH's ACCOUNT_SITE_DEFINITIONS (subset that matters to
// a server-side gateway: check-in support, forced token auth, one-time keys).
var siteProfiles = map[string]SiteProfile{
	"new-api": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/console/log", CheckinPath: "/console/personal",
	},
	"one-api": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/console/log",
	},
	"anyrouter": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		CheckinPath: "/console/topup",
	},
	"veloera": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/app/logs/api-usage", CheckinPath: "/app/me", RedeemPath: "/app/wallet",
	},
	"done-hub": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/panel/log", RedeemPath: "/panel/topup",
	},
	"one-hub": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/panel/log", RedeemPath: "/panel/topup",
	},
	"v-api": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/panel/log", CheckinPath: "/panel/profile", RedeemPath: "/panel/topup",
	},
	"voapi": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/console/log", RedeemPath: "/wallet",
	},
	"super-api": {Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true},
	"rix-api": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		UsagePath: "/log", CheckinPath: "/panel", RedeemPath: "/topup",
	},
	"neo-api": {Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true},
	"wong-gongyi": {
		Family: FamilyNewAPI, Account: true, Finance: true, Checkin: true,
		CheckinPath: "/console/topup",
	},
	"sub2api": {
		Family: FamilySub2API, Checkin: true, ForceToken: true, CheckinAdapter: "sub2api",
		UsagePath: "/usage", RedeemPath: "/redeem",
	},
	"modelscope": {
		Family: FamilyUnsupported, Finance: true, Checkin: true, ForceToken: true, CheckinAdapter: "modelscope",
	},
	"aihubmix": {
		Family: FamilyAIHubMix, Checkin: false, ForceToken: true, OneTimeKey: true,
		UsagePath: "/statistics", CheckinPath: "/", RedeemPath: "/topup",
	},
	"sharedchat": {
		Family: FamilySharedChat, Checkin: false,
	},
	// Families with no server-side account adapter yet.
	"octopus":         {Family: FamilyUnsupported},
	"axonhub":         {Family: FamilyUnsupported},
	"claude-code-hub": {Family: FamilyUnsupported},
	"metapi":          {Family: FamilyUnsupported},
	"unknown":         {Family: FamilyUnsupported},
	// Generic external check-in sites (non-New-API): cookie-authenticated
	// daily check-in with a configurable path, scheduled by the same runner.
	"external-checkin": {Family: FamilyExternal, Checkin: true},
}

// SiteProfileFor returns the capability profile for a site/channel family.
// 未明确登记的站点默认不开放账户或签到接口，避免把第三方站点误当成 New-API。
func SiteProfileFor(typeHint, platform string) SiteProfile {
	key := CanonicalPlatform(firstNonEmpty(typeHint, platform))
	if profile, ok := siteProfiles[key]; ok {
		return profile
	}
	// OpenAI protocol labels support model discovery, not site account APIs.
	if key == "openai-compatible" || key == "openai" || key == "openaicompat" {
		return SiteProfile{Family: FamilyUnsupported}
	}
	return siteProfiles["unknown"]
}
