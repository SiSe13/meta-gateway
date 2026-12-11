package store

import (
	"database/sql"
	"testing"

	"github.com/lan/balbo/internal/domain"
)

// TestUsageBumpsCacheInPlace verifies the hot-path accounting writes update
// the cached DownstreamKey in place instead of invalidating it, so the next
// auth read still hits the in-process cache rather than reloading from
// SQLite (this was the "cache always misses" regression).
func TestUsageBumpsCacheInPlace(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	key := &domain.DownstreamKey{
		TokenHash:        "hash-cache-bump",
		Name:             "metered",
		Enabled:          true,
		Scopes:           "relay",
		QuotaTotalTokens: 1000,
	}
	id, err := db.DownstreamKey.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	// Create warms the cache; confirm the entry exists.
	if _, ok := db.DownstreamKey.byHash["hash-cache-bump"]; !ok {
		t.Fatal("cache should be warm after Create")
	}

	// Usage writes apply the absolute committed value while keeping the entry
	// warm for the next authentication request.
	if err := db.DownstreamKey.AddUsage(id, 40); err != nil {
		t.Fatal(err)
	}
	cached, ok := db.DownstreamKey.byHash["hash-cache-bump"]
	if !ok {
		t.Fatal("cache entry must survive usage synchronization")
	}
	if cached.QuotaUsedTokens != 40 {
		t.Fatalf("cached used=%d want 40", cached.QuotaUsedTokens)
	}
	// byID and byHash share the same object.
	if byID := db.DownstreamKey.byID[id]; byID == nil || byID.QuotaUsedTokens != 40 {
		t.Fatalf("byID mirror not updated: %+v", byID)
	}

	// AddUsage path: entry survives, value accumulates.
	if err := db.DownstreamKey.AddUsage(id, 10); err != nil {
		t.Fatal(err)
	}
	cached, ok = db.DownstreamKey.byHash["hash-cache-bump"]
	if !ok {
		t.Fatal("cache entry must survive AddUsage")
	}
	if cached.QuotaUsedTokens != 50 {
		t.Fatalf("cached used=%d want 50", cached.QuotaUsedTokens)
	}

	// Readers observe the fresh quota without any SQL round-trip.
	got, err := db.DownstreamKey.GetByHash("hash-cache-bump")
	if err != nil || got == nil {
		t.Fatalf("get by hash: %v", err)
	}
	if got.QuotaUsedTokens != 50 {
		t.Fatalf("read used=%d want 50", got.QuotaUsedTokens)
	}
	if QuotaExceeded(got) {
		t.Fatal("should not exceed yet")
	}

	// Administrative writes still invalidate (fresh read from DB).
	if err := db.DownstreamKey.ResetUsage(id); err != nil {
		t.Fatal(err)
	}
	if _, ok := db.DownstreamKey.byHash["hash-cache-bump"]; ok {
		t.Fatal("ResetUsage must invalidate the cache entry")
	}
}

func TestUsageCacheSyncIsAbsoluteOrderedAndResetSafe(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key := &domain.DownstreamKey{TokenHash: "hash-absolute-sync", Name: "metered", Enabled: true, Scopes: "relay"}
	id, err := db.DownstreamKey.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	epoch := db.DownstreamKey.mutationEpochSnapshot()

	// A concurrent cache miss may already have loaded the committed value. The
	// callback must assign/max it, never add it a second time.
	db.DownstreamKey.mu.Lock()
	db.DownstreamKey.byID[id].QuotaUsedTokens = 10
	db.DownstreamKey.mu.Unlock()
	db.DownstreamKey.setCachedUsageIfEpoch(id, 10, 0, epoch)
	if got := db.DownstreamKey.byID[id].QuotaUsedTokens; got != 10 {
		t.Fatalf("duplicate callback double-counted usage: %d", got)
	}

	// The spend budget is published the same way, and a lower absolute cost
	// from an out-of-order callback must not regress it either.
	db.DownstreamKey.setCachedUsageIfEpoch(id, 10, 0.5, epoch)
	db.DownstreamKey.setCachedUsageIfEpoch(id, 10, 0.2, epoch)
	if got := db.DownstreamKey.byID[id].QuotaUsedCost; got != 0.5 {
		t.Fatalf("out-of-order callback regressed the spend counter: %v", got)
	}

	// Commit callbacks can be scheduled out of order; a lower absolute value
	// must not overwrite a newer one.
	db.DownstreamKey.setCachedUsageIfEpoch(id, 30, 0, epoch)
	db.DownstreamKey.setCachedUsageIfEpoch(id, 20, 0, epoch)
	if got := db.DownstreamKey.byID[id].QuotaUsedTokens; got != 30 {
		t.Fatalf("out-of-order callback regressed usage: %d", got)
	}

	if err := db.DownstreamKey.ResetUsage(id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DownstreamKey.GetByHash(key.TokenHash); err != nil {
		t.Fatal(err)
	}
	db.DownstreamKey.setCachedUsageIfEpoch(id, 40, 0, epoch)
	if got := db.DownstreamKey.byID[id].QuotaUsedTokens; got != 0 {
		t.Fatalf("callback from before reset restored old usage: %d", got)
	}
}

func TestDownstreamKeyUpdateFieldsPreservesConcurrentChanges(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key := &domain.DownstreamKey{
		TokenHash: "hash-partial-update", Name: "before", Enabled: true, Scopes: "relay",
		ModelAllowlist: "old-model", QuotaTotalTokens: 1000,
	}
	id, err := db.DownstreamKey.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := db.DownstreamKey.GetByID(id)
	if err != nil || stale == nil {
		t.Fatalf("get key: %+v err=%v", stale, err)
	}

	// 模拟另一个管理操作先修改了本次请求未提交的字段。
	if _, err := db.Exec(`UPDATE downstream_keys SET model_allowlist=?, quota_used_tokens=?, quota_used_cost=? WHERE id=?`,
		"new-model", 80, 1.25, id); err != nil {
		t.Fatal(err)
	}
	stale.Name = "after"
	if err := db.DownstreamKey.UpdateFields(stale, map[string]bool{"name": true}, false); err != nil {
		t.Fatal(err)
	}
	got, err := db.DownstreamKey.GetByID(id)
	if err != nil || got == nil {
		t.Fatalf("read updated key: %+v err=%v", got, err)
	}
	if got.Name != "after" || got.ModelAllowlist != "new-model" || got.QuotaUsedTokens != 80 || got.QuotaUsedCost != 1.25 {
		t.Fatalf("partial update lost concurrent fields: %+v", got)
	}
}

func TestDownstreamKeyUpdateFieldsResetsUsageAtomically(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key := &domain.DownstreamKey{
		TokenHash: "hash-atomic-reset", Name: "before", Enabled: true, Scopes: "relay",
		QuotaUsedTokens: 90, QuotaUsedCost: 3.5,
	}
	id, err := db.DownstreamKey.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE downstream_keys SET quota_used_tokens=?, quota_used_cost=? WHERE id=?`, 90, 3.5, id); err != nil {
		t.Fatal(err)
	}
	key.ID = id
	key.Name = "after"
	if err := db.DownstreamKey.UpdateFields(key, map[string]bool{"name": true}, true); err != nil {
		t.Fatal(err)
	}
	got, err := db.DownstreamKey.GetByID(id)
	if err != nil || got == nil {
		t.Fatalf("read reset key: %+v err=%v", got, err)
	}
	if got.Name != "after" || got.QuotaUsedTokens != 0 || got.QuotaUsedCost != 0 {
		t.Fatalf("configuration and quota reset did not commit together: %+v", got)
	}
}

func TestDownstreamKeyMissingMutationsReturnNoRows(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const missingID = 987654321
	key := &domain.DownstreamKey{ID: missingID, Name: "missing"}
	if err := db.DownstreamKey.UpdateFields(key, map[string]bool{"name": true}, false); err != sql.ErrNoRows {
		t.Fatalf("UpdateFields missing key error=%v want sql.ErrNoRows", err)
	}
	if err := db.DownstreamKey.Delete(missingID); err != sql.ErrNoRows {
		t.Fatalf("Delete missing key error=%v want sql.ErrNoRows", err)
	}
	if err := db.DownstreamKey.ResetUsage(missingID); err != sql.ErrNoRows {
		t.Fatalf("ResetUsage missing key error=%v want sql.ErrNoRows", err)
	}
	if err := db.DownstreamKey.RotateToken(missingID, "hash", "enc"); err != sql.ErrNoRows {
		t.Fatalf("RotateToken missing key error=%v want sql.ErrNoRows", err)
	}
}

// TestDownstreamKeyFieldsPersistAcrossReadPaths pins the store round-trip for
// the mutable key fields across every read path (by id, by hash, list).
func TestDownstreamKeyFieldsPersistAcrossReadPaths(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	key := &domain.DownstreamKey{
		TokenHash:        "hash-roundtrip",
		Name:             "roundtrip",
		Enabled:          true,
		Scopes:           "relay",
		QuotaTotalTokens: 5000,
		ModelAllowlist:   "gpt-4o,claude-3",
		RouteGroupName:   "vip",
	}
	id, err := db.DownstreamKey.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []string{"by-id", "by-hash", "list"} {
		var got *domain.DownstreamKey
		switch read {
		case "by-id":
			got, err = db.DownstreamKey.GetByID(id)
		case "by-hash":
			got, err = db.DownstreamKey.GetByHash("hash-roundtrip")
		case "list":
			keys, listErr := db.DownstreamKey.List()
			if listErr != nil {
				t.Fatal(listErr)
			}
			for i := range keys {
				if keys[i].ID == id {
					got = &keys[i]
				}
			}
		}
		if err != nil || got == nil {
			t.Fatalf("%s read: %+v err=%v", read, got, err)
		}
		if got.QuotaTotalTokens != 5000 || got.ModelAllowlist != "gpt-4o,claude-3" || got.RouteGroupName != "vip" {
			t.Fatalf("%s read = %+v, want quota 5000 / allowlist gpt-4o,claude-3 / route group vip", read, got)
		}
	}
}

// TestGroupGetReturnsCopy guards the cache discipline: a caller mutating the
// returned group must never corrupt the cached entry other requests share.
func TestGroupGetReturnsCopy(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.Group.Upsert("shared", 500, 10, 0, 0); err != nil {
		t.Fatal(err)
	}
	first, err := db.Group.Get("shared")
	if err != nil || first == nil {
		t.Fatalf("get: %v", err)
	}
	first.QuotaUsedTokens = 9999
	first.QuotaTotalTokens = 1

	second, err := db.Group.Get("shared")
	if err != nil || second == nil {
		t.Fatalf("second get: %v", err)
	}
	if second.QuotaUsedTokens != 0 || second.QuotaTotalTokens != 500 {
		t.Fatalf("cached group polluted by caller mutation: %+v", second)
	}
}
