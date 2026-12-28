package freequota

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceCachesAndRefreshesInventory(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = fmt.Fprintf(w, `{"source":"https://example.test/list","count":1,"coverage_counts":{"manual":1},"items":[{"index":1,"title":"示例额度","provider":"示例","coverage":"manual"}]}`)
	}))
	defer server.Close()

	service := NewService(server.Client())
	service.sourceURL = server.URL
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }

	first, _, err := service.Get(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Count != 1 || hits.Load() != 1 {
		t.Fatalf("first=%+v hits=%d", first, hits.Load())
	}
	now = now.Add(10 * time.Minute)
	if _, _, err := service.Get(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("cache miss: hits=%d", hits.Load())
	}
	if _, _, err := service.Get(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("refresh did not fetch: hits=%d", hits.Load())
	}
}

func TestServiceKeepsCachedSnapshotWhenRefreshFails(t *testing.T) {
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprint(w, `{"source":"https://example.test/list","count":1,"items":[{"index":1,"title":"示例额度","provider":"示例","coverage":"manual"}]}`)
	}))
	defer server.Close()

	service := NewService(server.Client())
	service.sourceURL = server.URL
	if _, _, err := service.Get(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	if _, _, err := service.Get(context.Background(), true); err == nil {
		t.Fatal("expected refresh error")
	}
	cached, _, err := service.Get(context.Background(), false)
	if err != nil || cached == nil || cached.Count != 1 {
		t.Fatalf("cached snapshot lost: inv=%+v err=%v", cached, err)
	}
}

func TestServiceRejectsDuplicateItemIndexes(t *testing.T) {
	inv := &Inventory{
		Source: "https://example.test/list",
		Count:  2,
		Items: []Item{
			{Index: 1, Title: "第一项", Provider: "A", Coverage: "manual"},
			{Index: 1, Title: "重复项", Provider: "B", Coverage: "manual"},
		},
	}
	if err := validateInventory(inv); err == nil {
		t.Fatal("duplicate item index was accepted")
	}
}
