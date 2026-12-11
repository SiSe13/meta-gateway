package routing

import (
	"crypto/sha256"
	"encoding/base32"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// StickyStore keeps a TTL-bounded in-process map of session key -> preferred
// channel. It is the affinity source for sticky routing and is safe for
// concurrent use from the relay path. Entries expire after the configured TTL,
// so a stale binding never pins a channel forever.
type StickyStore struct {
	mu      sync.Mutex
	entries map[string]stickyEntry
	ttl     time.Duration
	clock   Clock
	hits    atomic.Int64
	binds   atomic.Int64
	escapes atomic.Int64
}

const maxStickyEntries = 10000

// DefaultStickyTTL is the binding lifetime used when the runtime setting is
// unusable (unset, or left at its placeholder while sticky was off). The store
// is always installed now so that a route can opt a single model in, which
// means a non-positive TTL can reach it from a config that never bothered to
// set one — a zero TTL would expire every binding on the next request.
const DefaultStickyTTL = 30 * time.Minute

type stickyEntry struct {
	ChannelID int64
	ExpiresAt time.Time
}

// StickyStats is the admin-facing summary of sticky routing activity.
type StickyStats struct {
	BoundSessions int   `json:"bound_sessions"`
	Hits          int64 `json:"hits"`
	Binds         int64 `json:"binds"`
	Escapes       int64 `json:"escapes"`
}

// StickyEntrySnapshot is one live affinity binding for the admin UI.
type StickyEntrySnapshot struct {
	// Key 是稳定的会话指纹，不包含路由使用的原始会话标识。
	Key       string    `json:"key"`
	ChannelID int64     `json:"channel_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

var stickyKeyEncoding = base32.HexEncoding.WithPadding(base32.NoPadding)

// NewStickyStore creates a sticky store with the given TTL. A nil clock falls
// back to the real system clock.
func NewStickyStore(ttl time.Duration, clock Clock) *StickyStore {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	if clock == nil {
		clock = systemClock{}
	}
	return &StickyStore{entries: make(map[string]stickyEntry), ttl: ttl, clock: clock}
}

// TTL returns the configured entry lifetime.
func (s *StickyStore) TTL() time.Duration { return s.ttl }

// Lookup returns the bound channel for a session key, expiring stale entries
// on access.
func (s *StickyStore) Lookup(key string, now time.Time) (int64, bool) {
	if key == "" {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	if !ok {
		return 0, false
	}
	if !entry.ExpiresAt.After(now) {
		delete(s.entries, key)
		return 0, false
	}
	return entry.ChannelID, true
}

// Bind records (or refreshes) the affinity between a session key and a
// channel. Refreshing on every successful relay keeps long conversations
// sticky without ever exceeding the TTL window of inactivity.
func (s *StickyStore) Bind(key string, channelID int64, now time.Time) {
	if key == "" || channelID <= 0 {
		return
	}
	s.mu.Lock()
	s.pruneLocked(now)
	if _, exists := s.entries[key]; !exists && len(s.entries) >= maxStickyEntries {
		// Evict the least recently extended binding. Bind refreshes expiry, so
		// the earliest expiry is the least useful entry to retain.
		var oldestKey string
		var oldest time.Time
		for candidate, entry := range s.entries {
			if oldestKey == "" || entry.ExpiresAt.Before(oldest) {
				oldestKey = candidate
				oldest = entry.ExpiresAt
			}
		}
		if oldestKey != "" {
			delete(s.entries, oldestKey)
		}
	}
	s.entries[key] = stickyEntry{ChannelID: channelID, ExpiresAt: now.Add(s.ttl)}
	s.mu.Unlock()
	s.binds.Add(1)
}

// UnbindIf 删除指定会话绑定的渠道；仅当当前绑定仍是该渠道时删除。
//
// 失败请求可能在并发期间已有新的成功请求改绑到其他渠道，因此不能直接
// 无条件删除整个会话。返回值表示本次是否确实撤销了绑定。
func (s *StickyStore) UnbindIf(key string, channelID int64, now time.Time) bool {
	if key == "" || channelID <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	if !ok {
		return false
	}
	if !entry.ExpiresAt.After(now) {
		delete(s.entries, key)
		return false
	}
	if entry.ChannelID != channelID {
		return false
	}
	delete(s.entries, key)
	return true
}

// RecordHit counts a sticky hit; RecordEscape counts a bound session that had
// to fail over (the bound channel was unavailable).
func (s *StickyStore) RecordHit()    { s.hits.Add(1) }
func (s *StickyStore) RecordEscape() { s.escapes.Add(1) }

// Stats returns the current counters and the live bound-session count.
func (s *StickyStore) Stats() StickyStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.clock.Now())
	return StickyStats{
		BoundSessions: len(s.entries),
		Hits:          s.hits.Load(),
		Binds:         s.binds.Load(),
		Escapes:       s.escapes.Load(),
	}
}

// Snapshot returns live bindings ordered by expiry (bounded) for the admin UI.
func (s *StickyStore) Snapshot(limit int) []StickyEntrySnapshot {
	if limit <= 0 {
		limit = 100
	}
	s.mu.Lock()
	s.pruneLocked(s.clock.Now())
	out := make([]StickyEntrySnapshot, 0, len(s.entries))
	for key, entry := range s.entries {
		out = append(out, StickyEntrySnapshot{Key: key, ChannelID: entry.ChannelID, ExpiresAt: entry.ExpiresAt})
	}
	s.mu.Unlock()
	for i := range out {
		out[i].Key = stickyKeyFingerprint(out[i].Key)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExpiresAt.Equal(out[j].ExpiresAt) {
			return out[i].Key < out[j].Key
		}
		return out[i].ExpiresAt.Before(out[j].ExpiresAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func stickyKeyFingerprint(key string) string {
	digest := sha256.Sum256([]byte(key))
	return "S-" + stickyKeyEncoding.EncodeToString(digest[:8])
}

func (s *StickyStore) pruneLocked(now time.Time) {
	for key, entry := range s.entries {
		if !entry.ExpiresAt.After(now) {
			delete(s.entries, key)
		}
	}
}
