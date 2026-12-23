package store

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"

	"github.com/lan/balbo/internal/domain"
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
const siteSelectColumns = `id, name, base_url, platform, status, site_news_enabled,
	probe_source_kind, probe_source_url, probe_auto, probe_source_config, probe_source_enabled, probe_last_run_at, probe_last_error,
	call_policy, keepalive_enabled, keepalive_idle_days, keepalive_safety_margin_days,
	keepalive_model, keepalive_prompt, keepalive_max_tokens, keepalive_daily_cap, keepalive_quiet_hours,
	created_at, updated_at`

// scanSite reads siteSelectColumns. It is shared by every whole-site query for
// the same reason the column list is.
func scanSite(scanner interface {
	Scan(dest ...any) error
}, r *domain.Site) error {
	var probeEnabled, probeAuto, keepaliveEnabled, siteNewsEnabled sql.NullInt64
	if err := scanner.Scan(&r.ID, &r.Name, &r.BaseURL, &r.Platform, &r.Status, &siteNewsEnabled,
		&r.ProbeSourceKind, &r.ProbeSourceURL, &probeAuto, &r.ProbeSourceConfig, &probeEnabled,
		scanNullTime(&r.ProbeLastRunAt), &r.ProbeLastError,
		&r.CallPolicy, &keepaliveEnabled, &r.KeepaliveIdleDays, &r.KeepaliveSafetyMarginDays,
		&r.KeepaliveModel, &r.KeepalivePrompt, &r.KeepaliveMaxTokens, &r.KeepaliveDailyCap, &r.KeepaliveQuietHours,
		scanTime(&r.CreatedAt), scanTime(&r.UpdatedAt)); err != nil {
		return err
	}
	r.SiteNewsEnabled = siteNewsEnabled.Int64 != 0
	r.ProbeSourceEnabled = probeEnabled.Int64 != 0
	r.ProbeAuto = probeAuto.Int64 != 0
	r.KeepaliveEnabled = keepaliveEnabled.Int64 != 0
	return nil
}

func (s *SiteStore) List() ([]domain.Site, error) {
	return s.list(`SELECT ` + siteSelectColumns + ` FROM sites ORDER BY id`)
}

// ListNewsSources 只返回允许采集公告的站点，不影响探测、签到等其他站点列表。
func (s *SiteStore) ListNewsSources() ([]domain.Site, error) {
	return s.list(`SELECT ` + siteSelectColumns + ` FROM site_news_sources ORDER BY id`)
}

// list 读取使用统一站点投影的查询结果。
func (s *SiteStore) list(query string) ([]domain.Site, error) {
	rows, err := s.db.Query(query)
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
	return s.UpdateFields(site.ID, &site.Name, &site.BaseURL, &site.Platform, &site.Status)
}

// UpdateFields writes only the supplied core site fields, so a partial API
// update cannot overwrite a concurrent edit to an omitted field.
func (s *SiteStore) UpdateFields(id int64, name, baseURL, platform, status *string) error {
	sets := make([]string, 0, 5)
	args := make([]any, 0, 5)
	if name != nil {
		sets = append(sets, "name=?")
		args = append(args, *name)
	}
	if baseURL != nil {
		sets = append(sets, "base_url=?")
		args = append(args, *baseURL)
	}
	if platform != nil {
		sets = append(sets, "platform=?")
		args = append(args, *platform)
	}
	if status != nil {
		sets = append(sets, "status=?")
		args = append(args, *status)
	}
	sets = append(sets, "updated_at=datetime('now')")
	args = append(args, id)

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("site update begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.Exec(`UPDATE sites SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...)
	if err != nil {
		return fmt.Errorf("site update: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("site update rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	// Metapi-style cascade: disabling a site disables all of its enabled
	// channels (a dead site's channels must not linger in the routing pool).
	if status != nil && *status == domain.StatusDisabled {
		if _, err = tx.Exec(`UPDATE channels SET status=?, updated_at=datetime('now') WHERE site_id=? AND status=?`,
			domain.StatusDisabled, id, domain.StatusEnabled); err != nil {
			return fmt.Errorf("site update cascade channels: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("site update commit: %w", err)
	}
	s.invalidate(id)
	_, _ = s.GetByID(id)
	return nil
}

// SetSiteNewsEnabled flips the per-site notice-board collection switch. It is
// a dedicated method for the same reason UpdateCallPolicy is: the site form
// does not carry this column, so saving that form must not blank it.
func (s *SiteStore) SetSiteNewsEnabled(id int64, enabled bool) (bool, error) {
	res, err := s.db.Exec(`UPDATE sites SET site_news_enabled = ?, updated_at = datetime('now') WHERE id = ?`, boolInt(enabled), id)
	if err != nil {
		return false, fmt.Errorf("site news enabled: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, nil
	}
	if affected > 0 {
		s.invalidate(id)
		_, _ = s.GetByID(id)
		return true, nil
	}
	// SQLite can report zero changed rows when the stored value already matches;
	// distinguish "already at this value" from a missing site before answering.
	var found int
	if err := s.db.QueryRow(`SELECT 1 FROM sites WHERE id = ?`, id).Scan(&found); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, fmt.Errorf("site news enabled: %w", err)
	}
	s.invalidate(id)
	_, _ = s.GetByID(id)
	return true, nil
}

// Delete 删除站点及其自有数据，目标不存在时返回 sql.ErrNoRows。
func (s *SiteStore) Delete(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("site delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteSiteTx(tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("site delete commit: %w", err)
	}
	s.deleted(id)
	return nil
}

// deleted 在事务提交后同步清除站点和级联删除的凭据缓存。
func (s *SiteStore) deleted(id int64) {
	s.invalidate(id)
	if s.onDelete != nil {
		s.onDelete()
	}
}

// deleteSiteTx 在级联删除渠道前，用原渠道 ID 清理没有外键的历史表。
func deleteSiteTx(tx *sql.Tx, id int64) error {
	routeIDs, err := routeIDsForChannels(tx, `SELECT DISTINCT rm.route_id
		FROM route_members rm JOIN channels c ON c.id = rm.channel_id
		WHERE c.site_id = ?`, id)
	if err != nil {
		return fmt.Errorf("site delete routes: %w", err)
	}

	// 清理通过渠道归属的记录；site_id=0 的全局规则与其他站点数据保留。
	channelRecords := []struct {
		table string
		query string
		args  []any
	}{
		// 请求/计费/选路记录是事后审计数据，删除站点时保留，分别由保留期任务清理。
		{"balance_history", `DELETE FROM balance_history WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"channel_health_history", `DELETE FROM channel_health_history WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"channel_model_blocks", `DELETE FROM channel_model_blocks WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"probe_results", `DELETE FROM probe_results WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"model_health", `DELETE FROM model_health WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"finance_snapshots", `DELETE FROM finance_snapshots WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"error_passthrough_rules", `DELETE FROM error_passthrough_rules WHERE channel_id != 0 AND channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"route_request_outcomes", `DELETE FROM route_request_outcomes WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
		{"keepalive_events", `DELETE FROM keepalive_events WHERE channel_id IN (SELECT id FROM channels WHERE site_id = ?)`, []any{id}},
	}
	for _, record := range channelRecords {
		if _, err := tx.Exec(record.query, record.args...); err != nil {
			return fmt.Errorf("site delete %s: %w", record.table, err)
		}
	}

	if err := deleteSiteOwnedRecords(tx, id); err != nil {
		return fmt.Errorf("site delete records: %w", err)
	}

	result, err := tx.Exec(`DELETE FROM sites WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("site delete: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("site delete rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	if err := deleteRoutesIfEmpty(tx, routeIDs); err != nil {
		return fmt.Errorf("site delete empty routes: %w", err)
	}
	return nil
}

// deleteSiteOwnedRecords 清理没有外键保护的站点级记录，并保留仍被计费规则引用的报价证据。
func deleteSiteOwnedRecords(tx *sql.Tx, id int64) error {
	records := []struct {
		table string
		query string
		args  []any
	}{
		{"keepalive_events", `DELETE FROM keepalive_events WHERE site_id = ?`, []any{id}},
		{"site_probe_samples", `DELETE FROM site_probe_samples WHERE site_id = ? OR run_id IN (SELECT id FROM site_probe_runs WHERE site_id = ?)`, []any{id, id}},
		{"site_probe_runs", `DELETE FROM site_probe_runs WHERE site_id = ?`, []any{id}},
		{"site_probe_heartbeats", `DELETE FROM site_probe_heartbeats WHERE site_id = ?`, []any{id}},
		{"site_probe_external", `DELETE FROM site_probe_external WHERE site_id = ?`, []any{id}},
		{"site_probe_external_history", `DELETE FROM site_probe_external_history WHERE site_id = ?`, []any{id}},
		{"site_announcements", `DELETE FROM site_announcements WHERE site_id = ?`, []any{id}},
		{"price_quotes", `DELETE FROM price_quotes WHERE site_id = ?
			AND id NOT IN (SELECT COALESCE(json_extract(payload, '$.quote_id'), 0) FROM billing_rules)`, []any{id}},
	}
	for _, record := range records {
		if _, err := tx.Exec(record.query, record.args...); err != nil {
			return fmt.Errorf("site delete %s: %w", record.table, err)
		}
	}
	return nil
}

// UpdateCallPolicy writes the call policy and the keepalive window.
//
// It is a dedicated method for the same reason UpdateSiteProbeSource is: the
// site form does not show these columns, and a save from that form must not be
// able to blank them.
func (s *SiteStore) UpdateCallPolicy(site *domain.Site) error {
	result, err := s.db.Exec(`UPDATE sites SET call_policy=?, keepalive_enabled=?, keepalive_idle_days=?,
			keepalive_safety_margin_days=?, keepalive_model=?, keepalive_prompt=?, keepalive_max_tokens=?,
			keepalive_daily_cap=?, keepalive_quiet_hours=?, updated_at=datetime('now') WHERE id=?`,
		site.CallPolicy, boolInt(site.KeepaliveEnabled), site.KeepaliveIdleDays, site.KeepaliveSafetyMarginDays,
		site.KeepaliveModel, site.KeepalivePrompt, site.KeepaliveMaxTokens, site.KeepaliveDailyCap,
		site.KeepaliveQuietHours, site.ID)
	if err != nil {
		return fmt.Errorf("site call policy: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("site call policy rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	s.invalidate(site.ID)
	_, _ = s.GetByID(site.ID)
	return nil
}
