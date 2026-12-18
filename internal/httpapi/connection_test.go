package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
)

// connectionResponse mirrors the POST /admin/connections payload.
type connectionResponse struct {
	Channel          domain.Channel `json:"channel"`
	Site             domain.Site    `json:"site"`
	CredentialID     int64          `json:"credential_id"`
	ReusedSite       bool           `json:"reused_site"`
	HasSecret        bool           `json:"has_secret"`
	Platform         string         `json:"platform"`
	DetectionMatched bool           `json:"detection_matched"`
}

func adminJSONBody(t *testing.T, base, token, method, path string, body any) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal admin body: %v", err)
	}
	req, err := http.NewRequest(method, base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("create admin request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("admin request: %v", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read admin response: %v", err)
	}
	return resp.StatusCode, payload
}

func postConnection(t *testing.T, base, token string, body map[string]any) (int, connectionResponse) {
	t.Helper()
	status, payload := adminJSONBody(t, base, token, http.MethodPost, "/admin/connections", body)
	var out connectionResponse
	if status < 400 {
		if err := json.Unmarshal(payload, &out); err != nil {
			t.Fatalf("decode connection response: %v", err)
		}
	}
	return status, out
}

func TestRouteMemberUpstreamProtocol(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	create := func(name string) int64 {
		t.Helper()
		status, conn := postConnection(t, base, "admin-secret", map[string]any{
			"name": name, "secret": "example", "base_url": "https://" + name + ".example",
			"type_hint": "new-api", "responses_to_chat_models": "up-a",
		})
		if status != http.StatusCreated {
			t.Fatalf("create %s: %d", name, status)
		}
		return conn.Channel.ID
	}
	a, b := create("first"), create("second")
	rid, err := db.Route.Create(&domain.Route{ModelPattern: "public-alias", MappingJSON: `{"real":"legacy"}`, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	add := func(channel int64, mapping, group string) int64 {
		t.Helper()
		id, err := db.RouteMember.Create(&domain.RouteMember{RouteID: rid, ChannelID: channel, MappingJSON: mapping, GroupName: group, Enabled: true, Weight: 100})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	m1 := add(a, `{"real":"up-a"}`, "default")
	m2 := add(a, `{"real":"up-b"}`, "default")
	m3 := add(b, "", "default")
	m4 := add(b, `{"real":"other"}`, "other")
	m5 := add(a, `{"real":"up-b"}`, "other")
	legacy, err := db.Channel.GetByID(a)
	if err != nil || legacy == nil || legacy.UpstreamProtocolFor("up-a") != "chat" || legacy.UpstreamProtocolFor("up-b") != "auto" {
		t.Fatalf("expected legacy Chat setting only for up-a: %v", err)
	}
	path := "/admin/routes/" + strconv.FormatInt(rid, 10) + "/members/upstream-protocol"
	set := func(protocol string, want int, ids ...int64) {
		t.Helper()
		status, payload := adminJSONBody(t, base, "admin-secret", http.MethodPost, path, map[string]any{
			"member_ids": ids, "group_name": "default", "protocol": protocol,
		})
		if status != want {
			t.Fatalf("%s %v: %d %s", protocol, ids, status, payload)
		}
	}
	check := func(id int64, want map[string]string) {
		t.Helper()
		ch, err := db.Channel.GetByID(id)
		var got map[string]string
		if err != nil || ch == nil {
			t.Fatalf("channel %d: channel read failed: %v", id, err)
		}
		if json.Unmarshal([]byte(ch.UpstreamProtocolModels), &got) != nil {
			t.Fatalf("channel %d: invalid protocol map %q", id, ch.UpstreamProtocolModels)
		}
		if len(got) != len(want) {
			t.Fatalf("channel %d: got protocols %v, want %v", id, got, want)
		}
		for model, protocol := range want {
			if got[model] != protocol {
				t.Fatalf("channel %d model %s: got %q want %q", id, model, got[model], protocol)
			}
		}
	}
	set("invalid", 400, m1)
	set("messages", 400, m1, m4)
	set("chat", 400, m1, m1)
	set("chat", 400, m1, -1)
	check(a, map[string]string{})
	check(b, map[string]string{})
	set("messages", 200, m1, m2, m3)
	check(a, map[string]string{"up-a": "messages", "up-b": "messages"})
	check(b, map[string]string{"legacy": "messages"})
	set("auto", 200, m1)
	check(a, map[string]string{"up-a": "auto", "up-b": "messages"})
	status, payload := adminJSONBody(t, base, "admin-secret", http.MethodGet, "/admin/routes/overview", nil)
	var rows []domain.RouteOverview
	if status != 200 || json.Unmarshal(payload, &rows) != nil {
		t.Fatalf("route overview: %d", status)
	}
	modes := map[int64]string{}
	for _, row := range rows {
		for _, member := range row.Members {
			modes[member.Member.ID] = member.UpstreamProtocol
		}
	}
	if modes[m1] != "auto" || modes[m2] != "messages" || modes[m3] != "messages" || modes[m4] != "auto" || modes[m5] != "messages" {
		t.Fatalf("unexpected modes %v", modes)
	}
}

func TestConnectionCreateHappyPath(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")

	status, conn := postConnection(t, base, "admin-secret", map[string]any{
		"name":       "demo",
		"base_url":   "https://api.example.com",
		"secret":     "sk-live",
		"type_hint":  "openai-compatible",
		"models_csv": "gpt-4o,gpt-4o-mini",
	})
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want 201", status)
	}
	if conn.Channel.ID == 0 || conn.CredentialID == 0 || conn.Site.ID == 0 {
		t.Fatalf("expected channel, credential and site ids, got %+v", conn)
	}
	if !conn.HasSecret {
		t.Fatal("expected has_secret true")
	}
	if conn.ReusedSite {
		t.Fatal("expected reused_site false on first create")
	}
	if conn.Channel.SiteID == nil || *conn.Channel.SiteID != conn.Site.ID {
		t.Fatalf("channel not linked to site: %+v", conn.Channel)
	}
	if conn.Channel.CredentialID == nil || *conn.Channel.CredentialID != conn.CredentialID {
		t.Fatalf("channel not linked to credential: %+v", conn.Channel)
	}
	if conn.Platform == "" {
		t.Fatal("expected platform to be populated")
	}
	if conn.Channel.ModelsCSV != "gpt-4o,gpt-4o-mini" {
		t.Fatalf("models_csv = %q", conn.Channel.ModelsCSV)
	}
}

func TestConnectionAdvancedFieldsSaveTogether(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	body := map[string]any{"name": "advanced", "secret": "example", "base_url": "https://settings.example", "max_concurrent": -1}
	count := func() [3]int {
		var n [3]int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM sites),(SELECT count(*) FROM credentials),(SELECT count(*) FROM channels)`).Scan(&n[0], &n[1], &n[2]); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	if status, _ := postConnection(t, base, "admin-secret", body); status != 400 || count() != before {
		t.Fatal("invalid settings left a partial connection")
	}
	body["max_concurrent"] = 7
	body["responses_to_chat_models"] = "alpha, beta"
	body["call_policy"] = "real_calls_only"
	body["weight"] = 0
	status, conn := postConnection(t, base, "admin-secret", body)
	if status != 201 || conn.Channel.MaxConcurrent != 7 || conn.Channel.CallPolicy != "real_calls_only" || conn.Channel.Weight != 0 || conn.Channel.ResponsesToChatModels != "alpha,beta" {
		t.Fatal("advanced settings not saved on creation")
	}
	path := "/admin/channels/" + strconv.FormatInt(conn.Channel.ID, 10)
	for _, models := range []string{"", "beta"} {
		status, _ := adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"responses_to_chat_models": models})
		var stored string
		err := db.QueryRow(`SELECT responses_to_chat_models FROM channels WHERE id=?`, conn.Channel.ID).Scan(&stored)
		if status != http.StatusOK || err != nil || stored != models {
			t.Fatalf("responses_to_chat_models=%q: status=%d stored=%q err=%v", models, status, stored, err)
		}
	}
	if status, _ := adminJSONBody(t, base, "admin-secret", http.MethodPut, path, map[string]any{"responses_to_chat_models": "*"}); status != http.StatusBadRequest {
		t.Fatalf("wildcard status=%d", status)
	}
}

func TestConnectionCreateReusesSiteByNormalizedURL(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")

	_, first := postConnection(t, base, "admin-secret", map[string]any{
		"base_url": "https://api.example.com",
		"secret":   "sk-one",
	})
	status, second := postConnection(t, base, "admin-secret", map[string]any{
		"base_url": "https://api.example.com/", // trailing slash should normalize
		"secret":   "sk-two",
	})
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want 201", status)
	}
	if !second.ReusedSite {
		t.Fatal("expected site reuse for normalized URL")
	}
	if second.Site.ID != first.Site.ID {
		t.Fatalf("expected same site id, got %d vs %d", second.Site.ID, first.Site.ID)
	}
}

func TestConnectionCreateValidation(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")

	cases := []map[string]any{
		{"base_url": "", "secret": "sk"},
		{"base_url": "https://api.example.com", "secret": ""},
		{"base_url": "ftp://example.com", "secret": "sk"},
	}
	for i, body := range cases {
		if status, _ := postConnection(t, base, "admin-secret", body); status != http.StatusBadRequest {
			t.Fatalf("case %d: status = %d, want 400", i, status)
		}
	}
}

func TestChannelUpdateRejectsInvalidBaseURLWithoutSaving(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")
	status, connection := postConnection(t, base, "admin-secret", map[string]any{
		"name": "channel-base-validation", "base_url": "https://api.example.com", "secret": "sk-live",
	})
	if status != http.StatusCreated {
		t.Fatalf("create connection: status=%d", status)
	}

	channelID := connection.Channel.ID
	for _, raw := range []string{
		"ftp://api.example.com",
		"https://operator:secret@api.example.com",
		"://broken",
		"https://api.example.com/v1#fragment",
	} {
		status, body := adminJSONBody(t, base, "admin-secret", http.MethodPut,
			"/admin/channels/"+strconv.FormatInt(channelID, 10), map[string]any{"base_url": raw})
		if status != http.StatusBadRequest {
			t.Fatalf("update base_url %q: status=%d body=%s, want 400", raw, status, body)
		}
	}

	var stored string
	if err := db.QueryRow(`SELECT base_url FROM channels WHERE id=?`, channelID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != connection.Channel.BaseURL {
		t.Fatalf("invalid updates changed channel base_url: stored=%q initial=%q", stored, connection.Channel.BaseURL)
	}
}

// A pasted complete endpoint is the new-api Custom habit: the operator supplies
// one URL and expects it to work. Splitting it at create time is what keeps the
// relay from building `/v1/systemone/v1/chat/completions`, and the site must
// store the ROOT so a second connection to the same upstream still reuses it.
func TestConnectionCreateSplitsEndpointBaseURL(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")

	status, conn := postConnection(t, base, "admin-secret", map[string]any{
		"name":      "typesafe",
		"base_url":  "https://api.typesafe.ai/v1/systemone",
		"secret":    "sk-live",
		"type_hint": "openai-compatible",
	})
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want 201", status)
	}
	// A connection-created channel inherits its base URL from the site, so the
	// split has to happen before the site is created/reused — that is exactly
	// what makes the pasted endpoint land as an override on the channel.
	if conn.Site.BaseURL != "https://api.typesafe.ai" {
		t.Fatalf("site base_url = %q, want the root", conn.Site.BaseURL)
	}
	if conn.Channel.UpstreamPathOverride != "/v1/systemone" {
		t.Fatalf("upstream_path_override = %q, want /v1/systemone", conn.Channel.UpstreamPathOverride)
	}

	// The same upstream pasted again must reuse the site rather than creating a
	// second one for the same host.
	_, second := postConnection(t, base, "admin-secret", map[string]any{
		"name":      "typesafe-2",
		"base_url":  "https://api.typesafe.ai/v1/systemone",
		"secret":    "sk-live-2",
		"type_hint": "openai-compatible",
	})
	if !second.ReusedSite || second.Site.ID != conn.Site.ID {
		t.Fatalf("expected site reuse, got %+v", second)
	}

	// A version-root base URL is not an endpoint: nothing may be split off.
	_, ark := postConnection(t, base, "admin-secret", map[string]any{
		"name":      "ark",
		"base_url":  "https://ark.cn-beijing.volces.com/api/v3",
		"secret":    "sk-ark",
		"type_hint": "openai-compatible",
	})
	if ark.Site.BaseURL != "https://ark.cn-beijing.volces.com/api/v3" || ark.Channel.UpstreamPathOverride != "" {
		t.Fatalf("version-root base URL was split: site=%q override=%q", ark.Site.BaseURL, ark.Channel.UpstreamPathOverride)
	}
}

// Picking "TypeSafe" as the provider must be enough: the connection comes out
// already carrying the endpoint and field mapping that provider's wire contract
// needs, so the operator never writes a mapping by hand and never has to know
// that `questions` is a map. The documented URL the console pre-fills is the
// pasted-endpoint form, so both entry shapes are asserted here.
func TestConnectionCreateAppliesTheProviderProfile(t *testing.T) {
	base, _, _ := setupServer(t, "http://127.0.0.1:1")

	for _, baseURL := range []string{
		"https://api.typesafe.ai",
		"https://api.typesafe.ai/v1/systemone",
	} {
		status, conn := postConnection(t, base, "admin-secret", map[string]any{
			"name":      "typesafe",
			"base_url":  baseURL,
			"secret":    "sk-live",
			"type_hint": "typesafe",
		})
		if status != http.StatusCreated {
			t.Fatalf("%s: status = %d, want 201", baseURL, status)
		}
		if conn.Channel.UpstreamPathOverride != "v1/systemone" {
			t.Fatalf("%s: override = %q, want v1/systemone", baseURL, conn.Channel.UpstreamPathOverride)
		}
		if conn.Channel.UpstreamRequestMap == "" || conn.Channel.UpstreamResponseMap == "" {
			t.Fatalf("%s: provider profile did not fill the field maps", baseURL)
		}
	}

	// A plain OpenAI-compatible channel must stay mapping-free: the profile is
	// keyed on the provider, not on the shape of the URL.
	_, plain := postConnection(t, base, "admin-secret", map[string]any{
		"name":      "plain",
		"base_url":  "https://api.example.com/v1",
		"secret":    "sk-plain",
		"type_hint": "openai-compatible",
	})
	if plain.Channel.UpstreamRequestMap != "" || plain.Channel.UpstreamPathOverride != "" {
		t.Fatalf("openai-compatible channel got a mapping: %+v", plain.Channel)
	}
}

// The add dialog promises "checking a model adopts it", so the names ticked
// there must arrive as routing: an exact route per name plus one enabled
// member for the new channel. Without this the connection reads "已选 0" and
// the models never reach the catalog, leaving the operator to tick the same
// boxes a second time in the channel's model drawer.
func TestConnectionCreateAdoptsCheckedModels(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")

	body := map[string]any{
		"name":            "adopt",
		"base_url":        "https://api.example.com",
		"secret":          "sk-live",
		"type_hint":       "openai-compatible",
		"models_csv":      "a,b,c",
		"model_sync_mode": "manual",
	}
	status, conn := postConnection(t, base, "admin-secret", body)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want 201", status)
	}

	checkAdopted := func(t *testing.T, channelID int64, models []string) {
		t.Helper()
		for _, model := range models {
			route, err := db.Route.GetByModelAny(model)
			if err != nil {
				t.Fatalf("route %q: %v", model, err)
			}
			if route == nil {
				t.Fatalf("route %q was not created", model)
			}
			if !route.Enabled {
				t.Fatalf("route %q is disabled", model)
			}
			members, err := db.RouteMember.ListByRoute(route.ID)
			if err != nil {
				t.Fatalf("members of %q: %v", model, err)
			}
			bound := false
			for _, member := range members {
				if member.ChannelID == channelID && member.Enabled {
					bound = true
				}
			}
			if !bound {
				t.Fatalf("model %q is not bound to channel %d", model, channelID)
			}
		}
		overviews, err := db.Channel.ListOverviews(time.Now())
		if err != nil {
			t.Fatalf("channel overviews: %v", err)
		}
		for _, overview := range overviews {
			if overview.Channel.ID != channelID {
				continue
			}
			if overview.ModelCount != len(models) {
				t.Fatalf("model_count = %d, want %d", overview.ModelCount, len(models))
			}
			return
		}
		t.Fatalf("channel %d missing from the overview list", channelID)
	}
	checkAdopted(t, conn.Channel.ID, []string{"a", "b", "c"})

	// Adding the same upstream again reuses the routes instead of stacking a
	// second row per name, and the second channel gets its own bindings. This
	// is the "save twice" case: no error, no duplicate route, and the new
	// channel is still fully adopted.
	status, second := postConnection(t, base, "admin-secret", body)
	if status != http.StatusCreated {
		t.Fatalf("second create status = %d, want 201", status)
	}
	routes, err := db.Route.List()
	if err != nil {
		t.Fatalf("route list: %v", err)
	}
	counts := map[string]int{}
	for _, route := range routes {
		counts[route.ModelPattern]++
	}
	for _, model := range []string{"a", "b", "c"} {
		if counts[model] != 1 {
			t.Fatalf("route %q exists %d times, want 1", model, counts[model])
		}
	}
	checkAdopted(t, second.Channel.ID, []string{"a", "b", "c"})
}

// Auto-sync channels adopt whatever discovery probes, so the same create
// request must leave routing alone: the picked names stay a candidate list.
func TestConnectionCreateDoesNotAdoptInAutoSyncMode(t *testing.T) {
	base, _, db := setupServer(t, "http://127.0.0.1:1")

	status, conn := postConnection(t, base, "admin-secret", map[string]any{
		"name":            "auto",
		"base_url":        "https://auto.example.com",
		"secret":          "sk-live",
		"models_csv":      "a,b",
		"model_sync_mode": "auto",
	})
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want 201", status)
	}
	for _, model := range []string{"a", "b"} {
		route, err := db.Route.GetByModelAny(model)
		if err != nil {
			t.Fatalf("route %q: %v", model, err)
		}
		if route != nil {
			t.Fatalf("auto-sync create adopted %q", model)
		}
	}
	overviews, err := db.Channel.ListOverviews(time.Now())
	if err != nil {
		t.Fatalf("channel overviews: %v", err)
	}
	for _, overview := range overviews {
		if overview.Channel.ID == conn.Channel.ID && overview.ModelCount != 0 {
			t.Fatalf("model_count = %d, want 0", overview.ModelCount)
		}
	}
}
