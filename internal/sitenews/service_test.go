package sitenews_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/outbound"
	"github.com/lan/balbo/internal/sitenews"
	"github.com/lan/balbo/internal/store"
)

func siteNewsTestClient(t testing.TB) *http.Client {
	t.Helper()
	policy, err := outbound.NewPolicy(outbound.Options{AllowCIDRs: []string{"127.0.0.0/8", "::1/128"}})
	if err != nil {
		t.Fatal(err)
	}
	return outbound.NewClient(policy, outbound.ClientOptions{})
}

func TestRefreshBlocksPrivateDestinations(t *testing.T) {
	db := openNewsDB(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"success":true,"data":{"announcements":[]}}`))
	}))
	defer server.Close()
	newAPISite(t, db, "private-site", server.URL, "new-api")

	policy, err := outbound.NewPolicy(outbound.Options{})
	if err != nil {
		t.Fatal(err)
	}
	service := sitenews.NewService(db, nil, outbound.NewClient(policy, outbound.ClientOptions{}))
	result, err := service.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Failed != 1 || hits.Load() != 0 {
		t.Fatalf("refresh = %+v, private destination received %d requests", result, hits.Load())
	}
}

// boardServer answers /api/status the way a New-API site does, including the
// nesting the announcement list actually arrives in.
func boardServer(t *testing.T, announcements []map[string]any) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]any{"announcements": announcements},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

func newAPISite(t *testing.T, db *store.DB, name, baseURL, platform string) int64 {
	t.Helper()
	id, err := db.Site.Create(&domain.Site{
		Name: name, BaseURL: baseURL, Platform: platform, Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// One round reads the New-API sites, stores what they published, and does not
// touch a platform whose board it cannot read.
func TestRefreshReadsNewAPISites(t *testing.T) {
	db := openNewsDB(t)
	server := boardServer(t, []map[string]any{
		{"id": 4, "content": "老黄渠道模型名取消重定向", "extra": "", "publishDate": "2026-08-25T02:37:07.959Z", "type": "ongoing"},
		{"id": 3, "content": "三星分组速率改了", "extra": "/notice/3", "publishDate": "2026-08-18T03:09:25.421Z", "type": "ongoing"},
	})
	newAPISite(t, db, "x666", server.URL, "new-api")
	newAPISite(t, db, "transit", "https://free.hiyo.top", "sub2api")

	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	result, err := service.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Sites != 1 {
		t.Fatalf("sites = %d, want 1 (the sub2api site publishes no board)", result.Sites)
	}
	if result.Fetched != 1 || result.Failed != 0 || result.Added != 2 {
		t.Fatalf("round = %+v, want 1 fetched / 0 failed / 2 added", result)
	}

	feed, err := service.Feed(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 2 {
		t.Fatalf("feed = %d items, want 2", len(feed.Items))
	}
	if feed.Items[0].UpstreamID != "4" || !strings.Contains(feed.Items[0].Content, "老黄渠道") {
		t.Errorf("first item = %+v, want the newest announcement", feed.Items[0])
	}
	if feed.Items[0].SiteName != "x666" {
		t.Errorf("site name = %q, want the joined name", feed.Items[0].SiteName)
	}
	if feed.Items[0].PublishedAt != "2026-08-25T02:37:07.959Z" {
		t.Errorf("published = %q, want the site's own timestamp", feed.Items[0].PublishedAt)
	}
	if feed.Items[1].Extra != server.URL+"/notice/3" {
		t.Errorf("extra = %q, want upstream-relative URL %q", feed.Items[1].Extra, server.URL+"/notice/3")
	}
	if feed.Sites.Readable != 1 || feed.Sites.Reported != 1 {
		t.Errorf("coverage = %+v, want one readable and one reporting site", feed.Sites)
	}
	if feed.LastFetched == "" {
		t.Error("last fetched is empty, want the round's stamp")
	}

	// The same board again: nothing is new, and nothing is duplicated.
	again, err := service.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again.Added != 0 {
		t.Fatalf("second round added %d, want 0", again.Added)
	}
	feed, err = service.Feed(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 2 {
		t.Fatalf("feed after re-read = %d items, want 2", len(feed.Items))
	}
}

// 同站连接共享公告，删除最后一条连接后停止读取，重新接入后恢复。
func TestSiteNewsStopsAfterLastChannelDeletion(t *testing.T) {
	db := openNewsDB(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":{"announcements":[{"id":1,"content":"notice"}]}}`))
	}))
	defer server.Close()
	siteID := newAPISite(t, db, "luckyg", server.URL, "new-api")
	addChannel := func(name string) int64 {
		t.Helper()
		id, err := db.Channel.Create(&domain.Channel{SiteID: &siteID, Name: name, Status: domain.StatusEnabled})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, last := addChannel("first"), addChannel("last")
	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	check := func(wantSites int, wantHits int64) {
		t.Helper()
		result, err := service.Refresh(t.Context())
		if err != nil || result.Sites != wantSites || result.Fetched != wantSites || hits.Load() != wantHits {
			t.Fatalf("refresh=%+v hits=%d, want sites=%d hits=%d, err=%v", result, hits.Load(), wantSites, wantHits, err)
		}
		feed, err := service.Feed(10)
		if err != nil || len(feed.Items) != wantSites || feed.Sites.Readable != wantSites || feed.Sites.Reported != wantSites || (feed.LastFetched == "") != (wantSites == 0) {
			t.Fatalf("feed=%+v, want sites=%d, err=%v", feed, wantSites, err)
		}
	}
	check(1, 1)
	if err := db.Channel.Delete(first); err != nil {
		t.Fatal(err)
	}
	check(1, 2)
	if err := db.Channel.Delete(last); err != nil {
		t.Fatal(err)
	}
	// 模拟删除前发出的请求晚到，重新接入时不能读到旧缓存或晚到的公告。
	if added, err := db.UpsertSiteAnnouncements(siteID, []store.SiteAnnouncement{{UpstreamID: "late", Content: "late"}}, time.Now()); err != nil || added != 0 {
		t.Fatalf("late write added=%d err=%v", added, err)
	}
	check(0, 2)
	oldID := siteID
	siteID = newAPISite(t, db, "luckyg", server.URL, "new-api")
	if siteID == oldID {
		t.Fatal("reconnected site reused the deleted ID")
	}
	addChannel("reconnected")
	if feed, err := service.Feed(10); err != nil || len(feed.Items) != 0 {
		t.Fatalf("stale feed after reconnect=%+v err=%v", feed, err)
	}
	check(1, 3)
}

func TestSiteNewsRepairsMisdecodedChinese(t *testing.T) {
	db := openNewsDB(t)
	const link = "https://example.org/notice/7"
	// 模拟上游把 UTF-8 字节逐个当成 Latin-1 字符，包含 C1 控制字符。
	const broken = "\u00e9\u009b\u00aa\u00e8\u008a\u00b1\u00e7\u009a\u0084\u00e5\u00b0\u008f\u00e7\u00a4\u00be\u00e5\u008c\u00ba\u00ef\u00bc\u009a" + link
	server := boardServer(t, []map[string]any{
		{"id": 8, "content": broken, "extra": link, "publishDate": "2026-12-15T02:00:00Z"},
	})
	id := newAPISite(t, db, "测试站", server.URL, "new-api")
	// 旧公告已从上游撤下，仍需在首次读取本地记录时恢复。这里的“文”使用 Windows-1252。
	const cached = "通知 📢 \u00e4\u00b8\u00ad\u00e6\u2013\u2021 API"
	if _, err := db.UpsertSiteAnnouncements(id, []store.SiteAnnouncement{
		{UpstreamID: "7", Content: cached},
	}, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	feed, err := service.Feed(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 1 || feed.Items[0].Content != "通知 📢 中文 API" {
		t.Errorf("旧公告未恢复: %#v", feed.Items)
	}
	if _, err := service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := db.SiteAnnouncements(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Content != "雪花的小社区："+link || items[0].Extra != link || items[1].Content != cached {
		t.Errorf("新公告、链接或旧公告原文不符: %#v", items)
	}
}

// A site that fails is counted and named, and the other sites' notices still
// land: the round is exactly when an operator needs them most.
func TestRefreshToleratesAFailingSite(t *testing.T) {
	db := openNewsDB(t)
	server := boardServer(t, []map[string]any{{"id": 1, "content": "hello", "publishDate": "2026-10-01T00:00:00Z"}})
	newAPISite(t, db, "good-site", server.URL, "new-api")
	newAPISite(t, db, "dead-site", "http://127.0.0.1:1", "new-api")

	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	result, err := service.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Fetched != 1 || result.Failed != 1 {
		t.Fatalf("round = %+v, want one fetched and one failed", result)
	}
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "dead-site") {
		t.Fatalf("errors = %v, want the failing site named", result.Errors)
	}
	feed, err := service.Feed(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 1 || feed.Items[0].SiteName != "good-site" {
		t.Fatalf("feed = %+v, want the reachable site's notice", feed.Items)
	}
}

// A site whose /api/status carries no announcement list is not an error: most
// forks ship the endpoint without the feature enabled.
func TestRefreshTreatsAnEmptyBoardAsSuccess(t *testing.T) {
	db := openNewsDB(t)
	server := boardServer(t, nil)
	newAPISite(t, db, "quiet-site", server.URL, "new-api")

	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	result, err := service.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Fetched != 1 || result.Failed != 0 || result.Added != 0 {
		t.Fatalf("round = %+v, want one fetched, nothing added, nothing failed", result)
	}
}

// A reading with no readable date must not stamp "now": that would push an old
// announcement to the top of the feed on every fetch.
func TestRefreshKeepsTheStoredDateWhenTheReadingHasNone(t *testing.T) {
	db := openNewsDB(t)
	server := boardServer(t, []map[string]any{
		{"id": 1, "content": "undated notice", "publishDate": "whenever"},
	})
	newAPISite(t, db, "dated-site", server.URL, "new-api")

	service := sitenews.NewService(db, nil, siteNewsTestClient(t))
	if _, err := service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, err := service.Feed(5)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.Items[0].PublishedAt == "" {
		t.Fatalf("feed = %+v, want one dated row", first.Items)
	}

	// A second read must leave that date alone.
	if _, err := service.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	second, err := service.Feed(5)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 {
		t.Fatalf("feed = %d rows, want 1", len(second.Items))
	}
	if second.Items[0].PublishedAt != first.Items[0].PublishedAt {
		t.Errorf("published = %q, want the stored %q kept", second.Items[0].PublishedAt, first.Items[0].PublishedAt)
	}
}

func openNewsDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
