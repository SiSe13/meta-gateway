package store_test

import (
	"strings"
	"testing"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

func seedLogs(t *testing.T, db *store.DB) {
	t.Helper()
	rows := []domain.ProxyLog{
		{RequestID: "req-alpha-001", Model: "gemini-2.5-flash", Status: 200, ErrorBrief: "", Path: "/v1/chat/completions"},
		{RequestID: "req-beta-002", Model: "grok-imagine-image-edit", Status: 400, ErrorBrief: "upstream_error: 图片编辑模型请使用 /v1/images/edits", Path: "/v1/images/edits"},
		{RequestID: "req-gamma-003", Model: "gpt-image-2", Status: 200, ErrorBrief: "", ErrorDetail: "quota exhausted for the day", Path: "/v1/images/generations"},
	}
	for i := range rows {
		if _, err := db.ProxyLog.Insert(&rows[i]); err != nil {
			t.Fatalf("insert log: %v", err)
		}
	}
}

func TestBuildLogFTSMatch(t *testing.T) {
	cases := map[string]string{
		"gemini":        `{error_brief error_detail path request_id} : "gemini"*`,
		"gemini flash":  `{error_brief error_detail path request_id} : "gemini"* AND {error_brief error_detail path request_id} : "flash"*`,
		`bad"*()input:`: `{error_brief error_detail path request_id} : "bad""*()input:"*`,
		"   ":           "",
		"":              "",
		"req-alpha-001": `{error_brief error_detail path request_id} : "req-alpha-001"*`,
	}
	for in, want := range cases {
		if got := store.BuildLogFTSMatch(in); got != want {
			t.Errorf("BuildLogFTSMatch(%q) = %q, want %q", in, got, want)
		}
	}
}

// The point of the index: find a log by a fragment of its error text, path, or
// request ID without scanning unrelated model and upstream metadata.
func TestProxyLogFullTextSearch(t *testing.T) {
	db := openTestDB(t)
	seedLogs(t, db)

	find := func(q string) []string {
		t.Helper()
		rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: q, Limit: 50})
		if err != nil {
			t.Fatalf("search %q: %v", q, err)
		}
		out := []string{}
		for _, row := range rows {
			out = append(out, row.RequestID)
		}
		return out
	}

	if got := find("gemini"); len(got) != 0 {
		t.Errorf("general search must not include model = %v", got)
	}
	if got := find("quota"); len(got) != 1 || got[0] != "req-gamma-003" {
		t.Errorf("error detail search = %v", got)
	}
	if got := find("images/edits"); len(got) != 1 || got[0] != "req-beta-002" {
		t.Errorf("path search = %v", got)
	}
	if got := find("req-alpha-001"); len(got) != 1 || got[0] != "req-alpha-001" {
		t.Errorf("request ID search = %v", got)
	}
	modelRows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Model: "gemini-2.5-flash", Limit: 50})
	if err != nil || len(modelRows) != 1 || modelRows[0].RequestID != "req-alpha-001" {
		t.Errorf("exact model filter = %v, err=%v", modelRows, err)
	}
	if got := find("nothing-matches-this"); len(got) != 0 {
		t.Errorf("expected no hits, got %v", got)
	}
	// Empty query is not a filter.
	if got := find(""); len(got) != 3 {
		t.Errorf("empty query should return everything, got %v", got)
	}
}

// General search is limited to error, path, and request ID. Dedicated model
// filters and upstream-only fields must not be folded into its result set.
func TestProxyLogSearchExcludesModelAndUpstreamMetadata(t *testing.T) {
	db := openTestDB(t)
	row := domain.ProxyLog{
		RequestID: "req-demo-1", Model: "opencode-model", Status: 200, Path: "/v1/chat/completions",
		UpstreamRequestID: "opencode-upstream-777", UpstreamURL: "https://opencode.example/v1/chat/completions",
	}
	if _, err := db.ProxyLog.Insert(&row); err != nil {
		t.Fatal(err)
	}
	if err := db.ProxyLog.UpdateMetaByRequestID("req-demo-1", 5, "opencode", "opencode/1.18.34 ai-sdk/provider-utils/4.0.23 runtime/bun/1.3.14"); err != nil {
		t.Fatal(err)
	}

	for _, query := range []string{"opencode-model", "opencode-upstream", "opencode.example", "opencode/1.18.34"} {
		rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: query, Limit: 50})
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		if len(rows) != 0 {
			t.Errorf("general search %q matched model or upstream metadata: %+v", query, rows)
		}
	}

	var indexed int
	if err := db.QueryRow(`SELECT COUNT(*) FROM proxy_logs_fts WHERE proxy_logs_fts MATCH '{error_brief error_detail path request_id} : "opencode"*'`).Scan(&indexed); err == nil && indexed != 0 {
		t.Fatalf("general-search index matched %d unrelated rows", indexed)
	}
}

// Search must compose with the existing filters rather than replace them.
func TestProxyLogSearchComposesWithFilters(t *testing.T) {
	db := openTestDB(t)
	seedLogs(t, db)

	failed := true
	rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "req", FailedOnly: failed, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].RequestID != "req-beta-002" {
		t.Errorf("search + failedOnly = %+v", rows)
	}

	rows, err = db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "req", Model: "gpt-image-2", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].RequestID != "req-gamma-003" {
		t.Errorf("search + model = %+v", rows)
	}
}

func TestProxyLogSearchComposesWithSiteFilter(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "fts"
		if fallback {
			name = "like"
		}
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			if fallback {
				if _, err := db.Exec(`CREATE TABLE proxy_logs_fts (a TEXT)`); err != nil {
					t.Fatal(err)
				}
			}
			siteID, err := db.Site.Create(&domain.Site{Name: "search-site", Status: domain.StatusEnabled})
			if err != nil {
				t.Fatal(err)
			}
			channelID, err := db.Channel.Create(&domain.Channel{Name: "search-channel", SiteID: &siteID, Status: domain.StatusEnabled})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range []domain.ProxyLog{
				{RequestID: "row-one", ChannelID: channelID, Model: "gemini-2.5-flash", Path: "/v1/site-match", Status: 200},
				{RequestID: "row-two", ChannelID: channelID, Model: "gpt-image-2", Path: "/v1/other", Status: 200},
				{RequestID: "row-three", Model: "gemini-2.5-flash", Path: "/v1/site-match", Status: 200},
			} {
				if _, err := db.ProxyLog.Insert(&row); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "site-match", SiteID: &siteID, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].RequestID != "row-one" {
				t.Fatalf("search + site returned %+v", rows)
			}
			if !fallback {
				var indexed int
				if err := db.QueryRow(`SELECT COUNT(*) FROM proxy_logs_fts WHERE proxy_logs_fts MATCH '{error_brief error_detail path request_id} : "site-match"*'`).Scan(&indexed); err != nil {
					t.Fatalf("FTS path must be exercised: %v", err)
				}
				if indexed != 2 {
					t.Fatalf("FTS matched %d path rows, want 2", indexed)
				}
			}
		})
	}
}

func TestProxyLogSearchFindsLiteralIdentifiers(t *testing.T) {
	db := openTestDB(t)
	seedLogs(t, db)
	for _, tc := range []struct{ query, requestID string }{
		{"req-alpha-001", "req-alpha-001"},
		{"gemini-2.5-flash", ""},
		{"grok-imagine-image-edit", ""},
	} {
		rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: tc.query})
		if err != nil {
			t.Fatal(err)
		}
		if tc.requestID == "" && len(rows) != 0 {
			t.Errorf("general search %q should not match a model name: %+v", tc.query, rows)
		} else if tc.requestID != "" && (len(rows) != 1 || rows[0].RequestID != tc.requestID) {
			t.Errorf("search %q returned %+v", tc.query, rows)
		}
	}
}

func TestProxyLogLikeSearchTreatsWildcardsLiterally(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.Exec(`CREATE TABLE proxy_logs_fts (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{`req\_literal%`, "req-other"} {
		if _, err := db.ProxyLog.Insert(&domain.ProxyLog{RequestID: id, Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{`\_literal%`, `\`, "%", "_"} {
		rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: query})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].RequestID != `req\_literal%` {
			t.Errorf("literal %q returned %+v", query, rows)
		}
	}
}

// Syntax-hostile input must not surface as a 500: tokens are quoted before
// reaching MATCH, so operators lose their meaning.
func TestProxyLogSearchSurvivesHostileInput(t *testing.T) {
	db := openTestDB(t)
	seedLogs(t, db)
	for _, q := range []string{
		`"`, `*`, `:*`, `AND OR NOT`, `(`,
		`gemini AND (`, `%`, `_`, `'`, "gemini\x00flash", "req\"alpha",
		strings.Repeat("a", 300),
	} {
		if _, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: q, Limit: 10}); err != nil {
			t.Errorf("query %q returned error: %v", q, err)
		}
	}
}

// Like fallback: when FTS5 is unavailable the same query still works, just via
// substring scan. We force the branch by keeping the cached availability false.
func TestProxyLogSearchLikeFallback(t *testing.T) {
	db := openTestDB(t)
	seedLogs(t, db)
	// Simulate a build without FTS5 by occupying the index name with an
	// ordinary table: the virtual-table creation then fails and the availability
	// check downgrades to the LIKE branch for this database only.
	if _, err := db.DB.Exec(`CREATE TABLE proxy_logs_fts (a TEXT)`); err != nil {
		t.Skipf("cannot force fallback path: %v", err)
	}
	rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "quota", Limit: 50})
	if err != nil {
		t.Fatalf("like fallback: %v", err)
	}
	if len(rows) != 1 || rows[0].RequestID != "req-gamma-003" {
		t.Errorf("like fallback = %+v", rows)
	}
	rows, err = db.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "gemini", Limit: 50})
	if err != nil {
		t.Fatalf("like fallback model exclusion: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("like fallback must not search models: %+v", rows)
	}
}

// Availability is cached per database handle: a second database must build its
// own index instead of inheriting the first one's answer.
func TestLogFTSAvailabilityIsPerDatabase(t *testing.T) {
	first := openTestDB(t)
	if _, err := first.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "quota"}); err != nil {
		t.Fatalf("first db: %v", err)
	}
	second := openTestDB(t)
	seedLogs(t, second)
	rows, err := second.ProxyLog.ListFilter(store.ProxyLogFilter{Query: "quota", Limit: 10})
	if err != nil {
		t.Fatalf("second db: %v", err)
	}
	if len(rows) != 1 || rows[0].RequestID != "req-gamma-003" {
		t.Errorf("second db search = %+v", rows)
	}
}
