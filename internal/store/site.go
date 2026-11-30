package store

import (
	"database/sql"
	"fmt"
	"sync"

	"github.com/lan/meta-gateway/internal/domain"
)

// SiteStore provides CRUD operations for sites.
//
// Sites are near-static configuration read on every relay attempt
// (resolveForward / resolveUpstreamURL), so reads are served from an
// in-process cache invalidated by every write path.
type SiteStore struct {
	db *sql.DB
	// onDelete is wired by DB so cascaded credentials cannot remain in the
	// credential hot-path cache after a site is removed.
	onDelete func()

	mu   sync.RWMutex
	byID map[int64]*domain.Site
	// generation changes after every durable write/cache clear. A cache miss
	// may only publish the row it read while this value is unchanged; otherwise
	// an older query could repopulate a value that a concurrent write removed.
	generation uint64
}

func newSiteStore(db *sql.DB) *SiteStore {
	return &SiteStore{db: db, byID: make(map[int64]*domain.Site)}
}

// ClearCache drops every cached site (used after bulk imports that write
// sites outside this store).
func (s *SiteStore) ClearCache() {
	s.mu.Lock()
	s.byID = make(map[int64]*domain.Site)
	s.generation++
	s.mu.Unlock()
}

func (s *SiteStore) cachePutIfGeneration(site *domain.Site, generation uint64) {
	if site == nil || site.ID <= 0 {
		return
	}
	cloned := *site
	s.mu.Lock()
	if s.generation == generation {
		s.byID[cloned.ID] = &cloned
	}
	s.mu.Unlock()
}

func (s *SiteStore) invalidate(id int64) {
	s.mu.Lock()
	delete(s.byID, id)
	s.generation++
	s.mu.Unlock()
}

// siteSelectColumns is the one projection of a site row. Both List and GetByID
// select it so a column cannot be added to one query and silently stay zero in
// the other — the failure mode the channel projections already cost us once.
const siteSelectColumns = `id, name, base_url, platform, status,
	probe_source_kind, probe_source_url, probe_auto, probe_source_config, probe_source_enabled, probe_last_run_at, probe_last_error,
	call_policy, keepalive_enabled, keepalive_idle_days, keepalive_safety_margin_days,
	keepalive_model, keepalive_prompt, keepalive_max_tokens, keepalive_daily_cap, keepalive_quiet_hours,
	created_at, updated_at`

// scanSite reads siteSelectColumns. It is shared by every whole-site query for
// the same reason the column list is.
func scanSite(scanner interface {
	Scan(dest ...any) error
}, r *domain.Site) error {
	var probeEnabled, probeAuto, keepaliveEnabled sql.NullInt64
	if err := scanner.Scan(&r.ID, &r.Name, &r.BaseURL, &r.Platform, &r.Status,
		&r.ProbeSourceKind, &r.ProbeSourceURL, &probeAuto, &r.ProbeSourceConfig, &probeEnabled,
		scanNullTime(&r.ProbeLastRunAt), &r.ProbeLastError,
		&r.CallPolicy, &keepaliveEnabled, &r.KeepaliveIdleDays, &r.KeepaliveSafetyMarginDays,
		&r.KeepaliveModel, &r.KeepalivePrompt, &r.KeepaliveMaxTokens, &r.KeepaliveDailyCap, &r.KeepaliveQuietHours,
		scanTime(&r.CreatedAt), scanTime(&r.UpdatedAt)); err != nil {
		return err
	}
	r.ProbeSourceEnabled = probeEnabled.Int64 != 0
	r.ProbeAuto = probeAuto.Int64 != 0
	r.KeepaliveEnabled = keepaliveEnabled.Int64 != 0
	return nil
}

func (s *SiteStore) List() ([]domain.Site, error) {
	rows, err := s.db.Query(`SELECT ` + siteSelectColumns + ` FROM sites ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("site list: %w", err)
	}
	defer rows.Close()

	var result []domain.Site
	for rows.Next() {
		var r domain.Site
		if err := scanSite(rows, &r); err != nil {
			return nil, fmt.Errorf("site list scan: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *SiteStore) GetByID(id int64) (*domain.Site, error) {
	var generation uint64
	if id > 0 {
		s.mu.RLock()
		cached, ok := s.byID[id]
		generation = s.generation
		s.mu.RUnlock()
		if ok {
			cloned := *cached
			return &cloned, nil
		}
	}
	row := s.db.QueryRow(`SELECT `+siteSelectColumns+` FROM sites WHERE id = ?`, id)
	var r domain.Site
	if err := scanSite(row, &r); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("site get: %w", err)
	}
	s.cachePutIfGeneration(&r, generation)
	return &r, nil
}

func (s *SiteStore) Create(site *domain.Site) (int64, error) {
	// The probe-source columns are written by UpdateSiteProbeSource only: a site
	// row edited through this form must not be able to blank them.
	res, err := s.db.Exec(`INSERT INTO sites (name, base_url, platform, status) VALUES (?, ?, ?, ?)`,
		site.Name, site.BaseURL, site.Platform, site.Status)
	if err != nil {
		return 0, fmt.Errorf("site create: %w", err)
	}
	id, err := res.LastInsertId()
	if err == nil {
		site.ID = id
		s.invalidate(id)
		_, _ = s.GetByID(id)
	}
	return id, err
}

func (s *SiteStore) Update(site *domain.Site) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("site update begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`UPDATE sites SET name=?, base_url=?, platform=?, status=?, updated_at=datetime('now') WHERE id=?`,
		site.Name, site.BaseURL, site.Platform, site.Status, site.ID); err != nil {
		return fmt.Errorf("site update: %w", err)
	}
	// Metapi-style cascade: disabling a site disables all of its enabled
	// channels (a dead site's channels must not linger in the routing pool).
	if site.Status == domain.StatusDisabled {
		if _, err = tx.Exec(`UPDATE channels SET status=?, updated_at=datetime('now') WHERE site_id=? AND status=?`,
			domain.StatusDisabled, site.ID, domain.StatusEnabled); err != nil {
			return fmt.Errorf("site update cascade channels: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("site update commit: %w", err)
	}
	s.invalidate(site.ID)
	_, _ = s.GetByID(site.ID)
	return nil
}

func (s *SiteStore) Delete(id int64) error {
	// 站点与渠道的部分历史表没有外键，必须在级联删除渠道前主动清理。
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("site delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 清理通过渠道归属的记录；site_id=0 的全局规则与其他站点数据保留。
	channelRecords := []struct {
		table string
		query string
		args  []any
	}{
		{"proxy_logs", `DELETE FROM proxy_logs WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"usage_records", `DELETE FROM usage_records WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"balance_history", `DELETE FROM balance_history WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"channel_health_history", `DELETE FROM channel_health_history WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"channel_model_blocks", `DELETE FROM channel_model_blocks WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"probe_results", `DELETE FROM probe_results WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"model_health", `DELETE FROM model_health WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"finance_snapshots", `DELETE FROM finance_snapshots WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"error_passthrough_rules", `DELETE FROM error_passthrough_rules WHERE channel_id != 0 AND channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"decision_snapshots", `DELETE FROM decision_snapshots WHERE selected_channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"route_request_outcomes", `DELETE FROM route_request_outcomes WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"keepalive_events", `DELETE FROM keepalive_events WHERE site_id = ? OR channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id, id}},
	}
	for _, record := range channelRecords {
		if _, err := tx.Exec(record.query, record.args...); err != nil {
			return fmt.Errorf("site delete %s: %w", record.table, err)
		}
	}

	// 这些表只保存 site_id / run_id 普通列，不会随站点外键自动删除。
	siteRecords := []struct {
		table string
		query string
		args  []any
	}{
		{"site_probe_samples", `DELETE FROM site_probe_samples WHERE site_id = ? OR run_id IN (SELECT id FROM site_probe_runs WHERE site_id = ?)`, []any{id, id}},
		{"site_probe_runs", `DELETE FROM site_probe_runs WHERE site_id = ?`, []any{id}},
		{"site_probe_heartbeats", `DELETE FROM site_probe_heartbeats WHERE site_id = ?`, []any{id}},
		{"site_announcements", `DELETE FROM site_announcements WHERE site_id = ?`, []any{id}},
		{"price_quotes", `DELETE FROM price_quotes WHERE site_id = ?
			AND id NOT IN (SELECT COALESCE(json_extract(payload, '$.quote_id'), 0) FROM billing_rules)`, []any{id}},
	}
	for _, record := range siteRecords {
		if _, err := tx.Exec(record.query, record.args...); err != nil {
			return fmt.Errorf("site delete %s: %w", record.table, err)
		}
	}

	if _, err := tx.Exec(`DELETE FROM sites WHERE id = ?`, id); err != nil {
		return fmt.Errorf("site delete: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM routes WHERE id NOT IN (SELECT DISTINCT route_id FROM route_members)`); err != nil {
		return fmt.Errorf("site delete empty routes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("site delete commit: %w", err)
	}
	s.invalidate(id)
	if s.onDelete != nil {
		s.onDelete()
	}
	return nil
}

// UpdateCallPolicy writes the call policy and the keepalive window.
//
// It is a dedicated method for the same reason UpdateSiteProbeSource is: the
// site form does not show these columns, and a save from that form must not be
// able to blank them.
func (s *SiteStore) UpdateCallPolicy(site *domain.Site) error {
	if _, err := s.db.Exec(`UPDATE sites SET call_policy=?, keepalive_enabled=?, keepalive_idle_days=?,
			keepalive_safety_margin_days=?, keepalive_model=?, keepalive_prompt=?, keepalive_max_tokens=?,
			keepalive_daily_cap=?, keepalive_quiet_hours=?, updated_at=datetime('now') WHERE id=?`,
		site.CallPolicy, boolInt(site.KeepaliveEnabled), site.KeepaliveIdleDays, site.KeepaliveSafetyMarginDays,
		site.KeepaliveModel, site.KeepalivePrompt, site.KeepaliveMaxTokens, site.KeepaliveDailyCap,
		site.KeepaliveQuietHours, site.ID); err != nil {
		return fmt.Errorf("site call policy: %w", err)
	}
	s.invalidate(site.ID)
	_, _ = s.GetByID(site.ID)
	return nil
}
