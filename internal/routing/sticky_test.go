package routing

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
)

func stickyCandidate(id, priority, weight int64) domain.RoutingCandidate {
	c := candidate(id, priority, weight)
	c.Channel.Name = "ch"
	return c
}

func TestStickyStoreBindLookupExpiry(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	clock := fakeClock{now: now}
	store := NewStickyStore(10*time.Minute, clock)

	if _, ok := store.Lookup("sess-1", now); ok {
		t.Fatal("empty store must not hit")
	}
	store.Bind("sess-1", 42, now)
	channelID, ok := store.Lookup("sess-1", now)
	if !ok || channelID != 42 {
		t.Fatalf("expected bound channel 42, got %d ok=%v", channelID, ok)
	}
	// TTL expiry: one nanosecond past the window the binding is gone.
	if _, ok := store.Lookup("sess-1", now.Add(10*time.Minute+time.Nanosecond)); ok {
		t.Fatal("binding must expire after TTL")
	}
	// Refresh keeps the binding alive.
	store.Bind("sess-1", 42, now.Add(9*time.Minute))
	if _, ok := store.Lookup("sess-1", now.Add(10*time.Minute)); !ok {
		t.Fatal("refreshed binding must survive within the new window")
	}
	if _, ok := store.Lookup("sess-1", now.Add(19*time.Minute+time.Nanosecond)); ok {
		t.Fatal("refreshed binding must expire after its window")
	}
}

func TestStickyStoreStatsAndSnapshot(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	store := NewStickyStore(time.Minute, fakeClock{now: now})
	store.Bind("private-session-a", 1, now)
	store.Bind("private-session-b", 2, now)
	store.RecordHit()
	store.RecordHit()
	store.RecordEscape()
	stats := store.Stats()
	if stats.BoundSessions != 2 || stats.Binds != 2 || stats.Hits != 2 || stats.Escapes != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	snapshot := store.Snapshot(10)
	if len(snapshot) != 2 {
		t.Fatalf("expected 2 snapshot entries, got %d", len(snapshot))
	}
	format := regexp.MustCompile(`^S-[0-9A-V]{13}$`)
	fingerprints := make(map[string]bool, len(snapshot))
	previousFingerprint := ""
	for i, entry := range snapshot {
		if strings.Contains(entry.Key, "private-session") || !format.MatchString(entry.Key) {
			t.Fatalf("snapshot must expose only a session fingerprint, got %q", entry.Key)
		}
		if i > 0 && previousFingerprint > entry.Key {
			t.Fatalf("equal-expiry entries must be sorted by fingerprint: %+v", snapshot)
		}
		previousFingerprint = entry.Key
		fingerprints[entry.Key] = true
	}
	if len(fingerprints) != 2 {
		t.Fatalf("distinct sessions must have distinct fingerprints: %+v", snapshot)
	}
	nextSnapshot := store.Snapshot(10)
	if len(nextSnapshot) != len(snapshot) {
		t.Fatalf("snapshot entry count changed: first=%d second=%d", len(snapshot), len(nextSnapshot))
	}
	for _, entry := range nextSnapshot {
		if !fingerprints[entry.Key] {
			t.Fatalf("session fingerprints must remain stable across snapshots: first=%+v unexpected=%q", snapshot, entry.Key)
		}
	}
	// Expired entries are pruned from stats and snapshots.
	store2 := NewStickyStore(time.Minute, fakeClock{now: now})
	store2.Bind("old", 1, now.Add(-2*time.Minute))
	stats2 := store2.Stats()
	if stats2.BoundSessions != 0 {
		t.Fatalf("expired entry must be pruned, got %d", stats2.BoundSessions)
	}
}

func TestStickyStoreUnbindIf(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	store := NewStickyStore(time.Minute, fakeClock{now: now})
	store.Bind("sess-1", 12, now)

	if store.UnbindIf("sess-1", 13, now) {
		t.Fatal("绑定到渠道 12 时不应撤销渠道 13")
	}
	if got, ok := store.Lookup("sess-1", now); !ok || got != 12 {
		t.Fatalf("错误渠道不应影响现有绑定，got=%d ok=%v", got, ok)
	}
	if !store.UnbindIf("sess-1", 12, now) {
		t.Fatal("当前绑定应被撤销")
	}
	if _, ok := store.Lookup("sess-1", now); ok {
		t.Fatal("撤销后不应再命中粘性会话")
	}
}

func TestSelectStickyPrefersBoundChannel(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		stickyCandidate(1, 10, 1), stickyCandidate(2, 10, 100),
	}}
	clock := fakeClock{now: now}
	store := NewStickyStore(time.Minute, clock)
	selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{1}})
	selector.SetSticky(store, true)

	// Without a session the heavy channel wins; with a bound session the
	// bound channel wins even though its weight is tiny.
	decision, err := selector.Select(context.Background(), "model", nil)
	if err != nil || decision.Selected.Channel.ID != 2 {
		t.Fatalf("no-session pick must use weights, got %+v err=%v", decision.Selected, err)
	}
	store.Bind("sess-1", 1, now)
	decision, err = selector.SelectSticky(context.Background(), "model", nil, "sess-1")
	if err != nil || decision.Selected.Channel.ID != 1 {
		t.Fatalf("sticky pick must prefer bound channel 1, got %+v err=%v", decision.Selected, err)
	}
	if !decision.StickyHit {
		t.Fatalf("expected sticky hit, got %+v", decision.Explanation)
	}
	if store.Stats().Hits != 1 {
		t.Fatalf("expected 1 hit, got %+v", store.Stats())
	}
}

// TestStickySessionRouteOverride pins the per-model tri-state: a route can
// force affinity on where the gateway default is off, and off where it is on.
// An opted-out route must not even count hits/escapes, so the store statistics
// keep meaning "requests affinity actually looked at".
func TestStickySessionRouteOverride(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	forceOn, forceOff := true, false
	cases := []struct {
		name       string
		override   *bool
		defaultOn  bool
		wantActive bool
	}{
		{name: "inherits the default when off", defaultOn: false, wantActive: false},
		{name: "inherits the default when on", defaultOn: true, wantActive: true},
		{name: "route forces on while the default is off", override: &forceOn, defaultOn: false, wantActive: true},
		{name: "route forces off while the default is on", override: &forceOff, defaultOn: true, wantActive: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{
				route: &domain.Route{ID: 1, StickySession: tc.override},
				candidates: []domain.RoutingCandidate{
					stickyCandidate(1, 10, 1), stickyCandidate(2, 10, 100),
				},
			}
			clock := fakeClock{now: now}
			store := NewStickyStore(time.Minute, clock)
			selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{1}})
			selector.SetSticky(store, tc.defaultOn)
			store.Bind("sess-1", 1, now)

			decision, err := selector.SelectSticky(context.Background(), "model", nil, "sess-1")
			if err != nil {
				t.Fatal(err)
			}
			if decision.StickyActive != tc.wantActive {
				t.Fatalf("StickyActive=%v, want %v", decision.StickyActive, tc.wantActive)
			}
			if (decision.StickySessionOverride == nil) != (tc.override == nil) {
				t.Fatalf("override not mirrored onto the explanation: %+v", decision.StickySessionOverride)
			}
			// Affinity on: the tiny bound channel wins. Off: the weighted draw
			// (value 1 into weights 1/100) picks the heavy one.
			wantChannel := int64(2)
			if tc.wantActive {
				wantChannel = 1
			}
			if decision.Selected.Channel.ID != wantChannel {
				t.Fatalf("picked channel %d, want %d", decision.Selected.Channel.ID, wantChannel)
			}
			stats := store.Stats()
			if !tc.wantActive && (stats.Hits != 0 || stats.Escapes != 0) {
				t.Fatalf("an opted-out route must not touch sticky stats: %+v", stats)
			}
			if tc.wantActive && stats.Hits != 1 {
				t.Fatalf("expected 1 hit, got %+v", stats)
			}
		})
	}
}

func TestSelectStickyEscapesOnCooldown(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	cooling := stickyCandidate(1, 10, 100)
	until := now.Add(time.Hour)
	cooling.Member.CooldownUntil = &until
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		cooling, stickyCandidate(2, 10, 100),
	}}
	clock := fakeClock{now: now}
	store := NewStickyStore(time.Minute, clock)
	selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{0}})
	selector.SetSticky(store, true)
	store.Bind("sess-1", 1, now)

	decision, err := selector.SelectSticky(context.Background(), "model", nil, "sess-1")
	if err != nil || decision.Selected.Channel.ID != 2 {
		t.Fatalf("escape must pick the healthy channel, got %+v err=%v", decision.Selected, err)
	}
	if decision.StickyHit {
		t.Fatal("escape must not count as a hit")
	}
	if decision.StickyReason != string(ReasonCoolingDown) {
		t.Fatalf("expected cooldown escape reason, got %q", decision.StickyReason)
	}
	if store.Stats().Escapes != 1 {
		t.Fatalf("expected 1 escape, got %+v", store.Stats())
	}
}

func TestSelectStickyEscapesOnExcluded(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		stickyCandidate(1, 10, 100), stickyCandidate(2, 10, 100),
	}}
	clock := fakeClock{now: now}
	store := NewStickyStore(time.Minute, clock)
	selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{0}})
	selector.SetSticky(store, true)
	store.Bind("sess-1", 1, now)

	// Channel 1 was already attempted in this request: sticky must escape.
	decision, err := selector.SelectSticky(context.Background(), "model", map[int64]struct{}{1: {}}, "sess-1")
	if err != nil || decision.Selected.Channel.ID != 2 {
		t.Fatalf("escape must pick channel 2, got %+v err=%v", decision.Selected, err)
	}
	if decision.StickyReason != string(ReasonExcluded) {
		t.Fatalf("expected excluded escape reason, got %q", decision.StickyReason)
	}
}

func TestSelectStickyIgnoresExpiredBinding(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		stickyCandidate(1, 10, 1), stickyCandidate(2, 10, 100),
	}}
	clock := fakeClock{now: now}
	store := NewStickyStore(5*time.Minute, clock)
	selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{1}})
	selector.SetSticky(store, true)
	store.Bind("sess-1", 1, now.Add(-10*time.Minute)) // bound before the store existed

	decision, err := selector.SelectSticky(context.Background(), "model", nil, "sess-1")
	if err != nil || decision.Selected.Channel.ID != 2 {
		t.Fatalf("expired binding must not stick, got %+v err=%v", decision.Selected, err)
	}
	if decision.StickyHit || decision.StickyReason != "" {
		t.Fatalf("expired binding must leave no trace, got %+v", decision.Explanation)
	}
}

func TestSelectStickyWithoutStoreIsNormal(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		stickyCandidate(1, 10, 1), stickyCandidate(2, 10, 100),
	}}
	selector := NewWithDependencies(repo, fakeClock{now: now}, &fakeRandom{values: []int{1}})
	// No SetSticky call: sticky must be a no-op.
	decision, err := selector.SelectSticky(context.Background(), "model", nil, "sess-1")
	if err != nil || decision.Selected.Channel.ID != 2 {
		t.Fatalf("without store the pick must be normal, got %+v err=%v", decision.Selected, err)
	}
	if decision.StickyHit || decision.SessionKey != "sess-1" {
		t.Fatalf("unexpected sticky fields: %+v", decision.Explanation)
	}
}

func TestExplainWithSessionAnnotates(t *testing.T) {
	now := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	repo := fakeRepo{route: &domain.Route{ID: 1}, candidates: []domain.RoutingCandidate{
		stickyCandidate(1, 10, 100), stickyCandidate(2, 10, 100),
	}}
	clock := fakeClock{now: now}
	store := NewStickyStore(time.Minute, clock)
	selector := NewWithDependencies(repo, clock, &fakeRandom{values: []int{0}})
	selector.SetSticky(store, true)
	store.Bind("sess-1", 1, now)

	explanation, err := selector.ExplainWithSession(context.Background(), "model", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if explanation.SessionKey != "sess-1" || explanation.StickyChannelID == nil || *explanation.StickyChannelID != 1 || !explanation.StickyHit {
		t.Fatalf("expected sticky annotations, got %+v", explanation)
	}
	// Explain must not mutate counters (no selection happened).
	if stats := store.Stats(); stats.Hits != 0 || stats.Escapes != 0 {
		t.Fatalf("explain must not count, got %+v", stats)
	}
}
