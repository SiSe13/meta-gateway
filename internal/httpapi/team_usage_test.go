package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/domain"
)

func TestMemberSlowOnlyFiltersBeforeLimit(t *testing.T) {
	e := newTeamTestEnv(t)
	e.enable()
	member := e.member("slow-requests", "member")
	keyID, _ := member.key("slow-filter-key")

	insert := func(requestID string, latency int) {
		t.Helper()
		if _, err := e.db.Exec(`INSERT INTO team_requests(request_id,user_id,key_id,path,status,latency_ms)
			VALUES(?,?,?,'/v1/chat/completions',200,?)`, requestID, member.userID, keyID, latency); err != nil {
			t.Fatalf("insert member request: %v", err)
		}
	}
	insert("older-slow", 5000)
	for i := range 200 {
		insert(fmt.Sprintf("newer-fast-%03d", i), 4999)
	}

	if rows := member.request("GET", "/me/requests", nil, http.StatusOK); bytes.Contains(rows, []byte("older-slow")) {
		t.Fatalf("unfiltered latest page unexpectedly contains older request: %s", rows)
	}

	raw := member.request("GET", "/me/requests?slow_only=true", nil, http.StatusOK)
	var rows []struct {
		RequestID string `json:"request_id"`
		LatencyMs int    `json:"latency_ms"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode slow-only rows: %v (%s)", err, raw)
	}
	if len(rows) != 1 || rows[0].RequestID != "older-slow" || rows[0].LatencyMs != 5000 {
		t.Fatalf("slow-only rows = %+v, want the older request at the threshold", rows)
	}
	member.request("GET", "/me/requests?slow_only=maybe", nil, http.StatusBadRequest)
	member.request("GET", "/me/requests?q="+url.QueryEscape(strings.Repeat("中", 43)), nil, http.StatusOK)
	member.request("GET", "/me/requests?q="+url.QueryEscape(strings.Repeat("中", 129)), nil, http.StatusBadRequest)
}

func TestMemberRequestLogTypeAndClientIPFilters(t *testing.T) {
	e := newTeamTestEnv(t)
	e.enable()
	member := e.member("request-filters", "member")
	keyID, _ := member.key("filter-key")
	seed := []struct {
		requestID string
		path      string
		status    int
		stream    bool
	}{
		{"member-stream", "/v1/responses", http.StatusOK, true},
		{"member-compact", "/v1/responses/compact", http.StatusOK, false},
		{"member-other", "/v1/chat/completions", http.StatusBadGateway, false},
	}
	for _, row := range seed {
		if _, err := e.db.Exec(`INSERT INTO team_requests(request_id,user_id,key_id,path,status,latency_ms)
			VALUES(?,?,?,?,?,100)`, row.requestID, member.userID, keyID, row.path, row.status); err != nil {
			t.Fatalf("insert member request: %v", err)
		}
		if _, err := e.db.ProxyLog.Insert(&domain.ProxyLog{
			RequestID: row.requestID, DownstreamKeyID: keyID, Model: "filter-model",
			Status: row.status, LatencyMs: 100, Attempt: 1, Stream: row.stream,
			Path: row.path, ClientIP: "203.0.113.7",
		}); err != nil {
			t.Fatalf("insert proxy log: %v", err)
		}
	}

	requestIDs := func(path string) []string {
		t.Helper()
		raw := member.request("GET", path, nil, http.StatusOK)
		var rows []struct {
			RequestID string `json:"request_id"`
		}
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatalf("decode member requests: %v (%s)", err, raw)
		}
		ids := make([]string, len(rows))
		for i := range rows {
			ids[i] = rows[i].RequestID
		}
		return ids
	}
	if got := requestIDs("/me/requests?request_type=stream&client_ip=203.0.113.7"); len(got) != 1 ||
		got[0] != "member-stream" {
		t.Fatalf("stream filter matched %v", got)
	}
	if got := requestIDs("/me/requests?request_type=compaction"); len(got) != 1 ||
		got[0] != "member-compact" {
		t.Fatalf("compaction filter matched %v", got)
	}
	if got := requestIDs("/me/requests?request_type=other&status=error"); len(got) != 1 ||
		got[0] != "member-other" {
		t.Fatalf("ordinary failed filter matched %v", got)
	}
	if got := requestIDs("/me/requests?status=success&client_ip=203.0.113.7"); len(got) != 2 {
		t.Fatalf("successful IP filter matched %v", got)
	}
	member.request("GET", "/me/requests?request_type=unknown", nil, http.StatusBadRequest)
}

// A member's overview counts that member's own traffic and nothing else.
//
// This boundary is the entire risk of giving members an overview: the
// /me/usage/* handlers and the console's /admin/usage/* share one set of
// aggregates (store.UsageScope), so a scope passed wrongly would show one
// account another's traffic. The test therefore asserts both halves — that a
// member sees their own usage, and that the other member's rows are absent —
// for every one of the three endpoints.
func TestMemberUsageOverviewIsScopedToTheAccount(t *testing.T) {
	e := newTeamTestEnv(t)
	e.enable()
	alice := e.member("alice", "member")
	bob := e.member("bob", "member")
	aliceKey, _ := alice.key("alice-key")
	bobKey, _ := bob.key("bob-key")

	seed := func(keyID, userID int64, model string, prompt, completion int, cost float64) {
		t.Helper()
		if _, err := e.db.Usage.Insert(&domain.UsageRecord{
			RequestID:        fmt.Sprintf("req-%d-%s", keyID, model),
			DownstreamKeyID:  keyID,
			UserID:           userID,
			Model:            model,
			Path:             "chat/completions",
			PromptTokens:     prompt,
			CompletionTokens: completion,
			TotalTokens:      prompt + completion,
			Status:           http.StatusOK,
			Cost:             cost,
		}); err != nil {
			t.Fatalf("seed usage: %v", err)
		}
	}
	seed(aliceKey, alice.userID, "alice-model", 100, 50, 1.5)
	seed(bobKey, bob.userID, "bob-model", 900, 100, 9)

	var aliceSummary domain.UsageSummary
	json.Unmarshal(alice.request("GET", "/me/usage/summary", nil, http.StatusOK), &aliceSummary)
	if aliceSummary.RequestCount != 1 || aliceSummary.PromptTokens != 100 ||
		aliceSummary.CompletionTokens != 50 || aliceSummary.TotalTokens != 150 {
		t.Fatalf("alice summary = %+v, want exactly her own request", aliceSummary)
	}
	if aliceSummary.Cost != 1.5 {
		t.Fatalf("alice cost = %v, want 1.5 (bob's 9 must not leak in)", aliceSummary.Cost)
	}

	var bobSummary domain.UsageSummary
	json.Unmarshal(bob.request("GET", "/me/usage/summary", nil, http.StatusOK), &bobSummary)
	if bobSummary.RequestCount != 1 || bobSummary.PromptTokens != 900 {
		t.Fatalf("bob summary = %+v, want exactly his own request", bobSummary)
	}

	// The ranking is scoped too: a member's top model list must not name a model
	// only somebody else called.
	var aliceModels []struct {
		Model    string `json:"model"`
		Requests int    `json:"requests"`
	}
	json.Unmarshal(alice.request("GET", "/me/usage/top-models", nil, http.StatusOK), &aliceModels)
	if len(aliceModels) != 1 || aliceModels[0].Model != "alice-model" {
		t.Fatalf("alice top models = %+v, want only alice-model", aliceModels)
	}

	// The chart is scoped as well. The window is widened so the freshly seeded
	// rows are inside it regardless of bucket alignment.
	var aliceSeries struct {
		Requests []int   `json:"requests"`
		Tokens   []int64 `json:"tokens"`
	}
	json.Unmarshal(alice.request("GET", "/me/usage/series?window_minutes=1440", nil, http.StatusOK), &aliceSeries)
	requests, tokens := 0, int64(0)
	for _, n := range aliceSeries.Requests {
		requests += n
	}
	for _, n := range aliceSeries.Tokens {
		tokens += n
	}
	if requests != 1 || tokens != 150 {
		t.Fatalf("alice series = %d requests / %d tokens, want 1 / 150", requests, tokens)
	}

	// A member has no business reading the gateway's own totals: the admin
	// endpoints stay behind the admin gate.
	alice.request("GET", "/admin/usage/summary", nil, http.StatusForbidden)
}

func TestMemberUsageEndpointsRespectVisibilitySetting(t *testing.T) {
	e := newTeamTestEnv(t)
	e.enable()
	member := e.member("usage-hidden", "member")

	if _, err := e.db.Exec(`UPDATE team_settings SET branding_json=json_set(branding_json,'$.show_usage',json('false')) WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/me/usage/summary",
		"/me/usage/series",
		"/me/usage/top-models",
		"/me/requests",
		"/me/requests/latency-histogram",
		"/me/model-stats",
	} {
		member.request("GET", path, nil, http.StatusForbidden)
	}
}
