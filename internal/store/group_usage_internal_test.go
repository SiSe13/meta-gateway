package store

import (
	"testing"

	"github.com/lan/meta-gateway/internal/domain"
)

// 分组行不存在（视为不限额）时，记账回调不能触碰分组缓存：
// 旧实现误用外层 err，每次都会 generation++，使并发的缓存加载作废、热路径反复回源。
func TestRecordRelayUsageAbsentGroupLeavesCacheUntouched(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// 预热：不存在的分组会缓存一条不限额的默认对象。
	if _, err := db.Group.Get("ghost"); err != nil {
		t.Fatal(err)
	}
	db.Group.mu.RLock()
	before := db.Group.generation
	db.Group.mu.RUnlock()

	if err := db.RecordRelayUsage(&domain.UsageRecord{
		RequestID: "ghost-1", Model: "m", Path: "chat/completions",
		TotalTokens: 100, Cost: 0.1, Status: 200, GroupName: "ghost",
	}, 0); err != nil {
		t.Fatal(err)
	}

	db.Group.mu.RLock()
	after := db.Group.generation
	_, cached := db.Group.cache["ghost"]
	db.Group.mu.RUnlock()
	if after != before {
		t.Fatalf("absent group bumped cache generation: %d -> %d", before, after)
	}
	if !cached {
		t.Fatal("absent group cache entry was dropped")
	}
}
