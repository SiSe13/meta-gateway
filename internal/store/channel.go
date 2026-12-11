package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lan/balbo/internal/domain"
)

// externalCheckinPlatform marks the site family the check-in page creates for
// generic external check-in entries. Those sites never have a channel, so the
// "last channel deleted ⇒ schedule off" rule must leave them alone.
const externalCheckinPlatform = "external-checkin"

// ErrChannelSiteDisabled 表示所属站点停用时尝试启用渠道。
var ErrChannelSiteDisabled = errors.New("cannot enable a channel while its site is disabled")

// ChannelStore provides CRUD operations for channels.
type ChannelStore struct {
	db *sql.DB
	// onCredentialsChanged is wired by DB: a channel delete can turn off a
	// site's check-in schedule with a direct UPDATE, which the credential cache
	// would otherwise keep serving as still enabled.
	onCredentialsChanged func()
}

// channelSelectColumns is the one projection of a channel row: exactly the
// columns scanChannel reads. Every query that returns a whole channel selects
// this constant, so a column added to the table cannot be read by one query and
// silently stay zero for another.
const channelSelectColumns = `id, site_id, credential_id, name, base_url, models_csv, group_name, priority, weight, status, type_hint, max_reasoning_effort, payload_rules, max_concurrent, non_stream_timeout_seconds, stream_policy, proxy_url, header_override, system_prompt, retry_config, consecutive_failures, stable_first, stable_first_requests, model_sync_mode, COALESCE(upstream_path_override, ''), upstream_path_map, upstream_request_map, upstream_response_map, call_policy, keepalive_enabled, keepalive_idle_days, last_real_call_at, usage_limit_cost, usage_limit_tokens, usage_used_cost, usage_used_tokens, usage_limit_hit, usage_limit_hit_at, created_at, updated_at`

func scanChannel(scanner interface {
	Scan(dest ...any) error
}, r *domain.Channel) error {
	var stableFirst int
	var keepaliveEnabled sql.NullInt64
	if err := scanner.Scan(
		&r.ID,
		&r.SiteID,
		&r.CredentialID,
		&r.Name,
		&r.BaseURL,
		&r.ModelsCSV,
		&r.GroupName,
		&r.Priority,
		&r.Weight,
		&r.Status,
		&r.TypeHint,
		&r.MaxReasoningEffort,
		&r.PayloadRules,
		&r.MaxConcurrent,
		&r.NonStreamTimeoutSeconds,
		&r.StreamPolicy,
		&r.ProxyURL,
		&r.HeaderOverride,
		&r.SystemPrompt,
		&r.RetryConfig,
		&r.ConsecutiveFailures,
		&stableFirst,
		&r.StableFirstRequests,
		&r.ModelSyncMode,
		&r.UpstreamPathOverride,
		&r.UpstreamPathMap,
		&r.UpstreamRequestMap,
		&r.UpstreamResponseMap,
		&r.CallPolicy,
		&keepaliveEnabled,
		&r.KeepaliveIdleDays,
		scanNullTime(&r.LastRealCallAt),
		&r.UsageLimitCost,
		&r.UsageLimitTokens,
		&r.UsageUsedCost,
		&r.UsageUsedTokens,
		&r.UsageLimitHit,
		&r.UsageLimitHitAt,
		scanTime(&r.CreatedAt),
		scanTime(&r.UpdatedAt),
	); err != nil {
		return err
	}
	r.StableFirst = stableFirst != 0
	r.KeepaliveEnabled = optionalBool(keepaliveEnabled)
	r.ModelSyncMode = domain.NormalizeModelSyncMode(r.ModelSyncMode)
	return nil
}

// optionalBool maps the tri-state keepalive column onto a pointer: NULL means
// "inherit the site", which is not the same answer as 0 ("off, by my own
// decision") in the console.
func optionalBool(v sql.NullInt64) *bool {
	if !v.Valid {
		return nil
	}
	value := v.Int64 != 0
	return &value
}

// optionalBoolValue is the write side of optionalBool: nil stores NULL.
func optionalBoolValue(v *bool) any {
	if v == nil {
		return nil
	}
	return boolInt(*v)
}

// List 返回渠道完整配置列表。
func (s *ChannelStore) List() ([]domain.Channel, error) {
	return listChannels(s.db)
}

// listChannels 通过数据库或事务读取完整渠道投影。
func listChannels(query sqlExecutor) ([]domain.Channel, error) {
	rows, err := query.Query(`SELECT ` + channelSelectColumns + ` FROM channels ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("channel list: %w", err)
	}
	defer rows.Close()

	var result []domain.Channel
	for rows.Next() {
		var r domain.Channel
		if err := scanChannel(rows, &r); err != nil {
			return nil, fmt.Errorf("channel scan: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListOverviews returns the operational state needed by the channel workspace.
func (s *ChannelStore) ListOverviews(now time.Time) ([]domain.ChannelOverview, error) {
	rows, err := s.db.Query(`SELECT
		c.id, c.site_id, c.credential_id, c.name, c.base_url, c.models_csv, c.group_name,
		c.priority, c.weight, c.status, c.type_hint, c.header_override, c.system_prompt, c.retry_config,
		-- Per-channel overrides surfaced by the edit drawer. They must match
		-- scanChannel(): a column missing here silently round-trips as its
		-- zero value, so saving the edit form would wipe the stored config.
		c.model_sync_mode, c.max_reasoning_effort, c.payload_rules, c.max_concurrent, c.non_stream_timeout_seconds, c.stream_policy, c.proxy_url,
		COALESCE(c.upstream_path_override, ''), COALESCE(c.upstream_path_map, ''), COALESCE(c.upstream_request_map, ''), COALESCE(c.upstream_response_map, ''),
		-- The call policy and keepalive window are edited in the connection drawer,
		-- so they must round-trip here or saving the drawer would blank them.
		c.call_policy, c.keepalive_enabled, c.keepalive_idle_days, c.last_real_call_at,
		-- The usage budget is edited in the connection drawer, so it must round-trip
		-- here too (the counters and the hit marker are the drawer's read-out).
		c.usage_limit_cost, c.usage_limit_tokens, c.usage_used_cost, c.usage_used_tokens, c.usage_limit_hit, c.usage_limit_hit_at,
		c.stable_first, c.created_at, c.updated_at,
		COALESCE(cred.kind, ''),
		CASE WHEN EXISTS (
			SELECT 1 FROM credentials user_checkin
			WHERE user_checkin.site_id = c.site_id
			  AND user_checkin.status = 'enabled'
			  AND (user_checkin.secret_enc <> '' OR user_checkin.cookie_enc <> '')
			  AND lower(user_checkin.kind) IN ('access_token', 'session')
			  AND user_checkin.checkin_enabled = 1
		) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (
			SELECT 1 FROM credentials user_cred
			WHERE user_cred.site_id = c.site_id
			  AND user_cred.status = 'enabled'
			  AND (user_cred.secret_enc <> '' OR user_cred.cookie_enc <> '')
			  AND lower(user_cred.kind) IN ('access_token', 'session')
		) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (
			SELECT 1 FROM credentials user_id_cred
			WHERE user_id_cred.site_id = c.site_id
			  AND user_id_cred.status = 'enabled'
			  AND (user_id_cred.secret_enc <> '' OR user_id_cred.cookie_enc <> '')
			  AND lower(user_id_cred.kind) IN ('access_token', 'session')
			  AND json_valid(user_id_cred.meta_json)
			  AND CAST(json_extract(user_id_cred.meta_json, '$.platform_user_id') AS INTEGER) > 0
		) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (
			SELECT 1 FROM credentials key_cred
			WHERE key_cred.site_id = c.site_id
			  AND key_cred.status = 'enabled'
			  AND key_cred.secret_enc <> ''
			  AND lower(key_cred.kind) = 'api_key'
		) OR (cred.id IS NOT NULL AND cred.status = 'enabled' AND cred.secret_enc <> '' AND lower(cred.kind) = 'api_key')
		THEN 1 ELSE 0 END,
		CASE WHEN site.id IS NOT NULL AND site.status = 'enabled' THEN 1 ELSE 0 END,
		CASE WHEN (
			cred.id IS NOT NULL AND cred.status = 'enabled' AND cred.secret_enc <> ''
			AND cred.site_id = c.site_id AND lower(cred.kind) = 'api_key'
		) OR EXISTS (
			SELECT 1 FROM credentials pool_cred
			WHERE pool_cred.site_id = c.site_id
			  AND pool_cred.status = 'enabled'
			  AND pool_cred.secret_enc <> ''
			  AND lower(pool_cred.kind) = 'api_key'
		) THEN 1 ELSE 0 END,
		-- Adopted models, not routes. Counting route_id collapsed every member a
		-- channel contributes to one route into a single number, so a channel
		-- serving four models under one (shared-alias) route read as "selected
		-- 1". Mirrors how the edit drawer resolves adoption: member {"real":…}
		-- wins, then the route's {"real":…}, then the route pattern.
		(SELECT COUNT(DISTINCT COALESCE(
			NULLIF(TRIM(CASE WHEN json_valid(rm.mapping_json) THEN json_extract(rm.mapping_json, '$.real') END), ''),
			NULLIF(TRIM(CASE WHEN json_valid(r.mapping_json) THEN json_extract(r.mapping_json, '$.real') END), ''),
			r.model_pattern))
		   FROM route_members rm JOIN routes r ON r.id = rm.route_id
		  WHERE rm.channel_id = c.id),
		(SELECT COUNT(*) FROM discovered_models dm WHERE dm.channel_id = c.id AND dm.available = 1),
		(SELECT COUNT(*) FROM (
			SELECT dm.model_name
			  FROM discovered_models dm
			 WHERE dm.channel_id = c.id AND dm.available = 1
			UNION
			SELECT COALESCE(
				NULLIF(TRIM(CASE WHEN json_valid(rm.mapping_json) THEN json_extract(rm.mapping_json, '$.real') END), ''),
				NULLIF(TRIM(CASE WHEN json_valid(r.mapping_json) THEN json_extract(r.mapping_json, '$.real') END), ''),
				r.model_pattern)
			  FROM route_members rm JOIN routes r ON r.id = rm.route_id
			 WHERE rm.channel_id = c.id
		)),
		-- 启用数同样按模型去重，和模型管理抽屉的“已启用”口径一致。
		(SELECT COUNT(DISTINCT COALESCE(
			NULLIF(TRIM(CASE WHEN json_valid(rm.mapping_json) THEN json_extract(rm.mapping_json, '$.real') END), ''),
			NULLIF(TRIM(CASE WHEN json_valid(r.mapping_json) THEN json_extract(r.mapping_json, '$.real') END), ''),
			r.model_pattern))
		   FROM route_members rm JOIN routes r ON r.id = rm.route_id
		  WHERE rm.channel_id = c.id AND rm.enabled = 1),
		(SELECT dm.checked_at FROM discovered_models dm WHERE dm.channel_id = c.id ORDER BY dm.checked_at DESC, dm.id DESC LIMIT 1),
		COALESCE((SELECT dm.latency_ms FROM discovered_models dm WHERE dm.channel_id = c.id ORDER BY dm.checked_at DESC, dm.id DESC LIMIT 1), 0),
		COALESCE((SELECT dm.source FROM discovered_models dm WHERE dm.channel_id = c.id ORDER BY dm.checked_at DESC, dm.id DESC LIMIT 1), ''),
		(SELECT COUNT(*) FROM route_members rm WHERE rm.channel_id = c.id),
		(SELECT COUNT(*) FROM route_members rm WHERE rm.channel_id = c.id AND rm.enabled = 1),
		(SELECT COUNT(*) FROM route_members rm WHERE rm.channel_id = c.id AND rm.enabled = 1 AND rm.cooldown_until > ?),
		COALESCE((SELECT SUM(rm.fail_count) FROM route_members rm WHERE rm.channel_id = c.id), 0),
		COALESCE((SELECT rm.last_error FROM route_members rm WHERE rm.channel_id = c.id AND rm.last_error <> '' ORDER BY rm.updated_at DESC, rm.id DESC LIMIT 1), ''),
		c.last_probe_at,
		COALESCE(c.last_probe_ok, 0),
		COALESCE(c.last_probe_error, ''),
		c.last_ping_at,
		COALESCE(c.last_ping_ok, 0),
		COALESCE(c.last_ping_error, ''),
		COALESCE(c.last_ping_ms, 0),
		c.last_account_probe_at,
		COALESCE(c.last_account_probe_ok, 0),
		COALESCE(c.last_account_probe_error, ''),
		COALESCE(site.platform, '')
		FROM channels c
		LEFT JOIN sites site ON site.id = c.site_id
		LEFT JOIN credentials cred ON cred.id = c.credential_id
		ORDER BY c.priority DESC, c.id`,
		now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, fmt.Errorf("channel overview list: %w", err)
	}
	defer rows.Close()

	var result []domain.ChannelOverview
	for rows.Next() {
		var overview domain.ChannelOverview
		var checkinEnabled, hasUserCredential, hasPlatformUserID, hasAPIKey, siteUsable, credentialUsable, lastProbeOK, stableFirst, lastPingOK, lastAccountProbeOK int
		var keepaliveEnabled sql.NullInt64
		if err := rows.Scan(
			&overview.Channel.ID,
			&overview.Channel.SiteID,
			&overview.Channel.CredentialID,
			&overview.Channel.Name,
			&overview.Channel.BaseURL,
			&overview.Channel.ModelsCSV,
			&overview.Channel.GroupName,
			&overview.Channel.Priority,
			&overview.Channel.Weight,
			&overview.Channel.Status,
			&overview.Channel.TypeHint,
			&overview.Channel.HeaderOverride,
			&overview.Channel.SystemPrompt,
			&overview.Channel.RetryConfig,
			&overview.Channel.ModelSyncMode,
			&overview.Channel.MaxReasoningEffort,
			&overview.Channel.PayloadRules,
			&overview.Channel.MaxConcurrent,
			&overview.Channel.NonStreamTimeoutSeconds,
			&overview.Channel.StreamPolicy,
			&overview.Channel.ProxyURL,
			&overview.Channel.UpstreamPathOverride,
			&overview.Channel.UpstreamPathMap,
			&overview.Channel.UpstreamRequestMap,
			&overview.Channel.UpstreamResponseMap,
			&overview.Channel.CallPolicy,
			&keepaliveEnabled,
			&overview.Channel.KeepaliveIdleDays,
			scanNullTime(&overview.Channel.LastRealCallAt),
			&overview.Channel.UsageLimitCost,
			&overview.Channel.UsageLimitTokens,
			&overview.Channel.UsageUsedCost,
			&overview.Channel.UsageUsedTokens,
			&overview.Channel.UsageLimitHit,
			&overview.Channel.UsageLimitHitAt,
			&stableFirst,
			scanTime(&overview.Channel.CreatedAt),
			scanTime(&overview.Channel.UpdatedAt),
			&overview.CredentialKind,
			&checkinEnabled,
			&hasUserCredential,
			&hasPlatformUserID,
			&hasAPIKey,
			&siteUsable,
			&credentialUsable,
			&overview.ModelCount,
			&overview.DiscoveredModelCount,
			&overview.TotalModelCount,
			&overview.EnabledModelCount,
			scanNullTime(&overview.LastCheckedAt),
			&overview.LastLatencyMs,
			&overview.DiscoverySource,
			&overview.RouteCount,
			&overview.EnabledMemberCount,
			&overview.CoolingMemberCount,
			&overview.FailureCount,
			&overview.LastError,
			scanNullTime(&overview.LastProbeAt),
			&lastProbeOK,
			&overview.LastProbeError,
			scanNullTime(&overview.LastPingAt),
			&lastPingOK,
			&overview.LastPingError,
			&overview.LastPingMs,
			scanNullTime(&overview.LastAccountProbeAt),
			&lastAccountProbeOK,
			&overview.LastAccountProbeError,
			&overview.SitePlatform,
		); err != nil {
			return nil, fmt.Errorf("channel overview scan: %w", err)
		}
		overview.CheckinEnabled = checkinEnabled != 0
		overview.HasUserCredential = hasUserCredential != 0
		overview.HasPlatformUserID = hasPlatformUserID != 0
		overview.LastProbeOK = lastProbeOK != 0
		overview.LastPingOK = lastPingOK != 0
		overview.LastAccountProbeOK = lastAccountProbeOK != 0
		overview.HasAPIKey = hasAPIKey != 0
		overview.SiteUsable = siteUsable != 0
		overview.CredentialUsable = credentialUsable != 0
		overview.Channel.StableFirst = stableFirst != 0
		overview.Channel.KeepaliveEnabled = optionalBool(keepaliveEnabled)
		// Mirror scanChannel(): the drawer's radio group has no "unset" state,
		// so an unknown/empty column must still read back as manual.
		overview.Channel.ModelSyncMode = domain.NormalizeModelSyncMode(overview.Channel.ModelSyncMode)
		overview.HealthState = DeriveHealthState(overview)
		overview.HealthReason = DeriveHealthReason(overview)
		overview.ConnectivityState = DeriveConnectivityState(overview)
		overview.AccountState = DeriveAccountState(overview)
		result = append(result, overview)
	}
	return result, rows.Err()
}

// HealthCounts 对应 DeriveHealthState 的健康分支，只聚合状态栏需要的数据。
func (s *ChannelStore) HealthCounts(now time.Time) (total, healthy int, err error) {
	err = s.db.QueryRow(`WITH troubled AS (
		SELECT DISTINCT channel_id FROM route_members WHERE fail_count > 0 OR (enabled=1 AND cooldown_until > ?)
	) SELECT COUNT(*), COUNT(*) FILTER (WHERE c.status NOT IN ('disabled','auto_disabled')
	  AND c.last_probe_ok=1 AND COALESCE(c.last_probe_error,'')<>? AND t.channel_id IS NULL)
	  FROM channels c LEFT JOIN troubled t ON t.channel_id=c.id`, now.UTC().Format(time.RFC3339Nano), domain.CategoryProbeSlow).Scan(&total, &healthy)
	return
}

// ListEnabled returns all enabled channels.
func (s *ChannelStore) ListEnabled() ([]domain.Channel, error) {
	rows, err := s.db.Query(`SELECT `+channelSelectColumns+` FROM channels WHERE status = ? ORDER BY priority, id`, domain.StatusEnabled)
	if err != nil {
		return nil, fmt.Errorf("channel list enabled: %w", err)
	}
	defer rows.Close()

	var result []domain.Channel
	for rows.Next() {
		var r domain.Channel
		if err := scanChannel(rows, &r); err != nil {
			return nil, fmt.Errorf("channel scan: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListAutoDisabled returns channels currently parked by the auto-disable
// circuit (recovery-probe candidates).
func (s *ChannelStore) ListAutoDisabled() ([]domain.Channel, error) {
	rows, err := s.db.Query(`SELECT `+channelSelectColumns+` FROM channels WHERE status = ? ORDER BY id`, domain.StatusAutoDisabled)
	if err != nil {
		return nil, fmt.Errorf("channel list auto disabled: %w", err)
	}
	defer rows.Close()

	var result []domain.Channel
	for rows.Next() {
		var r domain.Channel
		if err := scanChannel(rows, &r); err != nil {
			return nil, fmt.Errorf("channel scan: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// ListProbeable returns channels eligible for connectivity probing: enabled
// channels plus auto-disabled ones (passive recovery candidates). Manually
// disabled channels are never probed — manual intent wins.
func (s *ChannelStore) ListProbeable() ([]domain.Channel, error) {
	rows, err := s.db.Query(`SELECT `+channelSelectColumns+` FROM channels WHERE status IN (?, ?) ORDER BY priority, id`, domain.StatusEnabled, domain.StatusAutoDisabled)
	if err != nil {
		return nil, fmt.Errorf("channel list probeable: %w", err)
	}
	defer rows.Close()

	var result []domain.Channel
	for rows.Next() {
		var r domain.Channel
		if err := scanChannel(rows, &r); err != nil {
			return nil, fmt.Errorf("channel scan: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *ChannelStore) GetByID(id int64) (*domain.Channel, error) {
	row := s.db.QueryRow(`SELECT `+channelSelectColumns+` FROM channels WHERE id = ?`, id)
	var r domain.Channel
	if err := scanChannel(row, &r); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("channel get: %w", err)
	}
	return &r, nil
}

func (s *ChannelStore) Create(c *domain.Channel) (int64, error) {
	syncMode := domain.NormalizeModelSyncMode(c.ModelSyncMode)
	if strings.TrimSpace(c.ModelSyncMode) == "" {
		syncMode = s.defaultModelSyncMode()
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("channel create begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureChannelSiteEnabled(tx, c.SiteID, c.Status); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO channels (site_id, credential_id, name, base_url, models_csv, group_name, priority, weight, status, type_hint, max_reasoning_effort, payload_rules, max_concurrent, non_stream_timeout_seconds, stream_policy, proxy_url, upstream_path_override, upstream_path_map, upstream_request_map, upstream_response_map, header_override, system_prompt, retry_config, stable_first, model_sync_mode, call_policy, keepalive_enabled, keepalive_idle_days, usage_limit_cost, usage_limit_tokens) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.SiteID, c.CredentialID, c.Name, c.BaseURL, c.ModelsCSV, c.GroupName, c.Priority, c.Weight, c.Status, c.TypeHint, c.MaxReasoningEffort, c.PayloadRules, c.MaxConcurrent, c.NonStreamTimeoutSeconds, c.StreamPolicy, c.ProxyURL, c.UpstreamPathOverride, c.UpstreamPathMap, c.UpstreamRequestMap, c.UpstreamResponseMap, c.HeaderOverride, c.SystemPrompt, c.RetryConfig, boolInt(c.StableFirst), syncMode, c.CallPolicy, optionalBoolValue(c.KeepaliveEnabled), c.KeepaliveIdleDays, c.UsageLimitCost, c.UsageLimitTokens)
	if err != nil {
		return 0, fmt.Errorf("channel create: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("channel create id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("channel create commit: %w", err)
	}
	return id, nil
}

type channelSiteQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func ensureChannelSiteEnabled(queryer channelSiteQueryer, siteID *int64, status string) error {
	if status != domain.StatusEnabled || siteID == nil || *siteID <= 0 {
		return nil
	}
	var siteStatus string
	if err := queryer.QueryRow(`SELECT status FROM sites WHERE id=?`, *siteID).Scan(&siteStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("channel site %d not found", *siteID)
		}
		return fmt.Errorf("channel site status: %w", err)
	}
	if siteStatus != domain.StatusEnabled {
		return ErrChannelSiteDisabled
	}
	return nil
}

// defaultModelSyncMode is the Admin-configured mode for channels created
// without an explicit model_sync_mode; a missing row or any error falls back
// to manual.
func (s *ChannelStore) defaultModelSyncMode() string {
	var mode string
	if err := s.db.QueryRow(`SELECT default_model_sync_mode FROM runtime_settings WHERE id = 1`).Scan(&mode); err != nil {
		return domain.ModelSyncModeManual
	}
	return domain.NormalizeModelSyncMode(mode)
}

type channelUpdateField struct {
	name  string
	value any
}

func channelConfigurationFields(c *domain.Channel) []channelUpdateField {
	return []channelUpdateField{
		{"site_id", c.SiteID}, {"credential_id", c.CredentialID}, {"name", c.Name},
		{"base_url", c.BaseURL}, {"models_csv", c.ModelsCSV}, {"group_name", c.GroupName},
		{"priority", c.Priority}, {"weight", c.Weight}, {"status", c.Status}, {"type_hint", c.TypeHint},
		{"max_reasoning_effort", c.MaxReasoningEffort}, {"payload_rules", c.PayloadRules},
		{"max_concurrent", c.MaxConcurrent}, {"non_stream_timeout_seconds", c.NonStreamTimeoutSeconds},
		{"stream_policy", c.StreamPolicy}, {"proxy_url", c.ProxyURL},
		{"upstream_path_override", c.UpstreamPathOverride}, {"upstream_path_map", c.UpstreamPathMap},
		{"upstream_request_map", c.UpstreamRequestMap}, {"upstream_response_map", c.UpstreamResponseMap},
		{"header_override", c.HeaderOverride}, {"system_prompt", c.SystemPrompt},
		{"retry_config", c.RetryConfig}, {"stable_first", boolInt(c.StableFirst)},
		{"model_sync_mode", domain.NormalizeModelSyncMode(c.ModelSyncMode)}, {"call_policy", c.CallPolicy},
		{"keepalive_enabled", optionalBoolValue(c.KeepaliveEnabled)}, {"keepalive_idle_days", c.KeepaliveIdleDays},
		{"usage_limit_cost", c.UsageLimitCost}, {"usage_limit_tokens", c.UsageLimitTokens},
	}
}

func (s *ChannelStore) Update(c *domain.Channel) error {
	fields := make(map[string]bool)
	for _, field := range channelConfigurationFields(c) {
		fields[field.name] = true
	}
	return s.UpdateFields(c, fields)
}

// UpdateFields writes only the supplied channel configuration fields. The
// budget and recovery effects remain in the same transaction as the update.
func (s *ChannelStore) UpdateFields(c *domain.Channel, fields map[string]bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("channel update begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The budget columns are not the caller's to send. The counters are a cache
	// of the ledger and the hit marker says whether this channel was parked by
	// its own limit, so read what is stored; when limits change or a parked
	// channel is manually enabled, re-derive counters and enforce the ledger.
	var prevLimitCost, usedCost float64
	var prevLimitTokens, usedTokens int64
	var prevStatus, hit, hitAt string
	var storedSiteID sql.NullInt64
	if err := tx.QueryRow(`SELECT usage_limit_cost, usage_limit_tokens, usage_used_cost, usage_used_tokens, status, usage_limit_hit, usage_limit_hit_at, site_id FROM channels WHERE id = ?`, c.ID).
		Scan(&prevLimitCost, &prevLimitTokens, &usedCost, &usedTokens, &prevStatus, &hit, &hitAt, &storedSiteID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sql.ErrNoRows
		}
		return fmt.Errorf("channel update budget: %w", err)
	}
	status := prevStatus
	if fields["status"] {
		status = c.Status
	}
	effectiveSiteID := storedSiteID
	if fields["site_id"] {
		effectiveSiteID = sql.NullInt64{}
		if c.SiteID != nil && *c.SiteID > 0 {
			effectiveSiteID = sql.NullInt64{Int64: *c.SiteID, Valid: true}
		}
	}
	if effectiveSiteID.Valid && (fields["status"] || fields["site_id"]) {
		if err := ensureChannelSiteEnabled(tx, &effectiveSiteID.Int64, status); err != nil {
			return err
		}
	}
	limitCost, limitTokens := prevLimitCost, prevLimitTokens
	if fields["usage_limit_cost"] {
		limitCost = c.UsageLimitCost
	}
	if fields["usage_limit_tokens"] {
		limitTokens = c.UsageLimitTokens
	}
	previousHit, previousHitAt := hit, hitAt
	limitsChanged := prevLimitCost != limitCost || prevLimitTokens != limitTokens
	checkBudget := limitsChanged || (status == domain.StatusEnabled && prevStatus != domain.StatusEnabled)
	if checkBudget {
		if err := tx.QueryRow(`SELECT COALESCE(SUM(cost), 0), COALESCE(SUM(total_tokens), 0) FROM usage_records WHERE channel_id = ?`, c.ID).
			Scan(&usedCost, &usedTokens); err != nil {
			return fmt.Errorf("channel update usage: %w", err)
		}
		hit = UsageLimitHit(usedCost, usedTokens, limitCost, limitTokens)
		hitAt = ""
		if hit != "" {
			if previousHit == hit {
				hitAt = previousHitAt
			} else {
				hitAt = time.Now().UTC().Format("2006-01-02 15:04:05")
			}
			if status != domain.StatusDisabled {
				status = domain.StatusAutoDisabled
			}
		} else if limitsChanged && prevStatus == domain.StatusAutoDisabled && previousHit != "" && status == domain.StatusAutoDisabled {
			// 只有预算触发的自动停用可随额度恢复；故障停用和人工停用不能被额度编辑释放。
			status = domain.StatusEnabled
		}
	}

	sets := make([]string, 0, len(fields)+5)
	args := make([]any, 0, len(fields)+5)
	for _, field := range channelConfigurationFields(c) {
		if !fields[field.name] {
			continue
		}
		switch field.name {
		case "status":
			field.value = status
		case "usage_limit_cost":
			field.value = limitCost
		case "usage_limit_tokens":
			field.value = limitTokens
		}
		sets = append(sets, field.name+"=?")
		args = append(args, field.value)
	}
	if checkBudget {
		if !fields["status"] {
			sets = append(sets, "status=?")
			args = append(args, status)
		}
		sets = append(sets, "usage_used_cost=?", "usage_used_tokens=?", "usage_limit_hit=?", "usage_limit_hit_at=?")
		args = append(args, usedCost, usedTokens, hit, hitAt)
	}
	if len(sets) == 0 {
		return tx.Commit()
	}
	sets = append(sets, "updated_at=datetime('now')")
	args = append(args, c.ID)
	result, err := tx.Exec(`UPDATE channels SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...)
	if err != nil {
		return fmt.Errorf("channel update: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("channel update rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}

	memberSets := make([]string, 0, 2)
	memberArgs := make([]any, 0, 3)
	if fields["priority"] {
		memberSets = append(memberSets, "priority=?")
		memberArgs = append(memberArgs, c.Priority)
	}
	if fields["weight"] {
		memberSets = append(memberSets, "weight=?")
		memberArgs = append(memberArgs, c.Weight)
	}
	if len(memberSets) > 0 {
		memberSets = append(memberSets, "updated_at=datetime('now')")
		memberArgs = append(memberArgs, c.ID)
		if _, err = tx.Exec(`UPDATE route_members SET `+strings.Join(memberSets, ", ")+`
			WHERE channel_id=? AND auto=1 AND manual_override=0`, memberArgs...); err != nil {
			return fmt.Errorf("channel update automatic members: %w", err)
		}
	}
	// 手动重新启用渠道或调高额度释放渠道时，探测留下的成员停机标记必须
	// 与渠道状态一起提交，避免第二次写入失败后永久停留在“渠道可用但无成员”。
	if prevStatus != domain.StatusEnabled && status == domain.StatusEnabled {
		if _, err := recoverChannelAutoDisabledMembers(tx, c.ID); err != nil {
			return fmt.Errorf("channel update recover members: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("channel update commit: %w", err)
	}
	return nil
}

// MoveGroupToDefault 将指定分组中的渠道原子地移入默认分组。
func (s *ChannelStore) MoveGroupToDefault(name string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "default" {
		return 0, errors.New("channel group must be a non-default name")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("channel group delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.Exec(`UPDATE channels SET group_name='default', updated_at=datetime('now') WHERE TRIM(group_name)=?`, name)
	if err != nil {
		return 0, fmt.Errorf("channel group delete: %w", err)
	}
	moved, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("channel group delete count: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("channel group delete commit: %w", err)
	}
	return moved, nil
}

// Delete removes a channel, and with it the site's check-in schedule when this
// was the site's last channel.
//
// The credential a check-in runs with (and its cookie/token) lives on the site,
// not on the channel, so deleting a connection used to leave checkin_enabled=1
// behind: the daily job kept calling an upstream the operator had just removed
// and the check-in page grew one transport failure per day, forever. A schedule
// belongs to the connection, so the last channel leaving turns it off.
//
// Nothing else is deleted. The site, its credentials and its check-in history
// stay, so re-adding a connection to the same base URL reuses them (site lookup
// is by base URL) and the operator can switch the schedule back on from the
// drawer — with the token still in place.
func (s *ChannelStore) Delete(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("channel delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	routeIDs, err := routeIDsForChannels(tx,
		`SELECT DISTINCT route_id FROM route_members WHERE channel_id = ?`, id)
	if err != nil {
		return fmt.Errorf("channel delete routes: %w", err)
	}
	// Resolve the site before the row is gone: the check-in cleanup below is an
	// UPDATE over that site's credentials.
	var siteID sql.NullInt64
	if err := tx.QueryRow(`SELECT site_id FROM channels WHERE id = ?`, id).Scan(&siteID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("channel delete site: %w", err)
	}
	// Discovered models + route_members cascade via FK.
	result, err := tx.Exec(`DELETE FROM channels WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("channel delete: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("channel delete rows: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	if siteID.Valid {
		// Only when no channel remains (other channels keep the site's account
		// in use) and never for the external check-in family, which has no
		// channels by design. Reversible: checkin_enabled is a flag, and the
		// credential itself is untouched.
		if _, err := tx.Exec(`UPDATE credentials SET checkin_enabled = 0, updated_at = datetime('now')
			WHERE site_id = ? AND checkin_enabled = 1
			  AND NOT EXISTS (SELECT 1 FROM channels WHERE site_id = ?)
			  AND EXISTS (SELECT 1 FROM sites WHERE id = ? AND platform <> ?)`,
			siteID.Int64, siteID.Int64, siteID.Int64, externalCheckinPlatform); err != nil {
			return fmt.Errorf("channel delete checkin cleanup: %w", err)
		}
	}
	if err := deleteRoutesIfEmpty(tx, routeIDs); err != nil {
		return fmt.Errorf("channel delete empty routes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("channel delete commit: %w", err)
	}
	if siteID.Valid && s.onCredentialsChanged != nil {
		s.onCredentialsChanged()
	}
	return nil
}

// RecordProbeSuccess marks the channel as recently verified by discovery/probe.
// AutoDisable marks a channel auto_disabled unless it is already manually
// disabled (manual intent wins). No-op when the channel is enabled.
func (s *ChannelStore) AutoDisable(channelID int64) error {
	res, err := s.db.Exec(`UPDATE channels SET status = ?, consecutive_failures = 0 WHERE id = ? AND status = ?`,
		domain.StatusAutoDisabled, channelID, domain.StatusEnabled)
	if err != nil {
		return fmt.Errorf("channel auto disable: %w", err)
	}
	// Also clear per-member cooldowns so recovery probing is not blocked.
	affected, _ := res.RowsAffected()
	if affected > 0 {
		if _, err := s.db.Exec(`UPDATE route_members SET cooldown_until = NULL WHERE channel_id = ?`, channelID); err != nil {
			return fmt.Errorf("channel auto disable clear cooldown: %w", err)
		}
	}
	return nil
}

// RecoverAutoDisabled restores an auto-disabled channel and its automatically
// parked route members to enabled. It returns true when the channel was
// actually transitioned (was auto-disabled).
func (s *ChannelStore) RecoverAutoDisabled(channelID int64) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("channel recover begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE channels SET status = ? WHERE id = ? AND status = ?`,
		domain.StatusEnabled, channelID, domain.StatusAutoDisabled)
	if err != nil {
		return false, fmt.Errorf("channel recover: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("channel recover rows: %w", err)
	}
	if n > 0 {
		if _, err := recoverChannelAutoDisabledMembers(tx, channelID); err != nil {
			return false, fmt.Errorf("channel recover members: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("channel recover commit: %w", err)
	}
	return n > 0, nil
}

// recoverChannelAutoDisabledMembers 在调用方事务内恢复探测关闭的成员并补团队授权。
func recoverChannelAutoDisabledMembers(tx *sql.Tx, channelID int64) (int, error) {
	// 探测关闭会写 auto_disabled，人工关闭会清掉该标记；这里只恢复探测拥有
	// 的停机状态，人工关闭的成员始终保留。
	recovered, err := recoverAndGrantRouteMembers(tx, `UPDATE route_members
		SET enabled=1, auto_disabled=0, last_error='', updated_at=datetime('now')
		WHERE channel_id=? AND enabled=0 AND auto_disabled=1
		RETURNING id, route_id`, channelID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE route_members
		SET fail_count=0, cooldown_until=NULL, last_error=''
		WHERE channel_id=?`, channelID); err != nil {
		return 0, err
	}
	return recovered, nil
}

// RecordRelayFailure increments the channel consecutive-failure counter and
// returns the new value.
func (s *ChannelStore) RecordRelayFailure(channelID int64) (int, error) {
	var next int
	if err := s.db.QueryRow(`UPDATE channels SET consecutive_failures = consecutive_failures + 1 WHERE id = ? RETURNING consecutive_failures`, channelID).Scan(&next); err != nil {
		// SQLite supports RETURNING since 3.35; fall back for older builds.
		if _, err2 := s.db.Exec(`UPDATE channels SET consecutive_failures = consecutive_failures + 1 WHERE id = ?`, channelID); err2 != nil {
			return 0, fmt.Errorf("channel relay failure: %w", err2)
		}
		_ = s.db.QueryRow(`SELECT consecutive_failures FROM channels WHERE id = ?`, channelID).Scan(&next)
	}
	return next, nil
}

// RecordRelaySuccess resets the channel consecutive-failure counter.
func (s *ChannelStore) RecordRelaySuccess(channelID int64) error {
	if _, err := s.db.Exec(`UPDATE channels SET consecutive_failures = 0 WHERE id = ?`, channelID); err != nil {
		return fmt.Errorf("channel relay success: %w", err)
	}
	return nil
}

// RecordGraySuccess counts a successful relay attempt on a stable-first
// (grayscale) channel. When the counter reaches promoteAfter with no
// consecutive failures, the channel is promoted (grayscale mark cleared) and
// promoted=true is returned. Non-grayscale channels are a no-op.
func (s *ChannelStore) RecordGraySuccess(channelID int64, promoteAfter int) (bool, error) {
	if promoteAfter <= 0 {
		return false, nil
	}
	res, err := s.db.Exec(`UPDATE channels SET stable_first_requests = stable_first_requests + 1 WHERE id = ? AND stable_first = 1`, channelID)
	if err != nil {
		return false, fmt.Errorf("channel gray success: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil // not marked (or already promoted)
	}
	var count, failures int
	if err := s.db.QueryRow(`SELECT stable_first_requests, consecutive_failures FROM channels WHERE id = ?`, channelID).Scan(&count, &failures); err != nil {
		return false, fmt.Errorf("channel gray read: %w", err)
	}
	if count >= promoteAfter && failures == 0 {
		if _, err := s.db.Exec(`UPDATE channels SET stable_first = 0, stable_first_requests = 0 WHERE id = ?`, channelID); err != nil {
			return false, fmt.Errorf("channel gray promote: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// DeriveHealthState computes the five-state channel health machine
// (Metapi-inspired): disabled > unhealthy > degraded > healthy > unknown.
func DeriveHealthState(overview domain.ChannelOverview) string {
	switch overview.Channel.Status {
	case domain.StatusDisabled:
		return domain.HealthStateDisabled
	case domain.StatusAutoDisabled:
		return domain.HealthStateUnhealthy
	}
	if !overview.LastProbeOK {
		// No probe record at all → not yet evaluated.
		if overview.LastProbeAt == nil && overview.FailureCount == 0 {
			return domain.HealthStateUnknown
		}
		return domain.HealthStateUnhealthy
	}
	if overview.LastProbeError == domain.CategoryProbeSlow || overview.FailureCount > 0 || overview.CoolingMemberCount > 0 {
		return domain.HealthStateDegraded
	}
	return domain.HealthStateHealthy
}

// DeriveHealthReason explains the business-health verdict without exposing
// secrets or raw upstream error text. The UI combines this stable category
// with overview counters to provide an actionable explanation.
func DeriveHealthReason(overview domain.ChannelOverview) string {
	switch overview.Channel.Status {
	case domain.StatusDisabled:
		return "manual_disabled"
	case domain.StatusAutoDisabled:
		return "auto_disabled"
	}
	if !overview.LastProbeOK {
		if overview.LastProbeAt == nil && overview.FailureCount == 0 {
			return "not_checked"
		}
		switch overview.LastProbeError {
		case domain.CategoryUpstreamUnauthorized, domain.CategoryAccountBanned:
			return "authentication_failed"
		case domain.CategoryUserTokenNotForModels:
			return "credential_scope"
		case domain.CategoryCredentialUnavailable:
			return "credential_unavailable"
		case domain.CategoryInvalidBaseURL:
			return "invalid_base_url"
		default:
			return "probe_failed"
		}
	}
	if overview.LastProbeError == domain.CategoryProbeSlow {
		return "probe_slow"
	}
	if overview.CoolingMemberCount > 0 {
		return "route_cooling"
	}
	if overview.FailureCount > 0 {
		return "route_failures"
	}
	return "probe_ok"
}

// DeriveConnectivityState computes the network-layer verdict from the latest
// persisted Ping. A false boolean without a timestamp is the legacy zero
// value, not an observed failure.
func DeriveConnectivityState(overview domain.ChannelOverview) string {
	if overview.LastPingAt == nil {
		return domain.ConnectivityStateUnknown
	}
	if overview.LastPingOK {
		return domain.ConnectivityStateReachable
	}
	return domain.ConnectivityStateUnreachable
}

// DeriveAccountState computes the credential-layer verdict from the latest
// account (access_token/session) probe. Independent of health/connectivity so
// a dead token is visible even while the network and model probe pass.
func DeriveAccountState(overview domain.ChannelOverview) string {
	if overview.LastAccountProbeAt == nil {
		return domain.AccountStateUnknown
	}
	if overview.LastAccountProbeOK {
		return domain.AccountStateOK
	}
	switch overview.LastAccountProbeError {
	case domain.CategoryUpstreamUnauthorized:
		return domain.AccountStateInvalid
	case domain.CategoryAccountBanned:
		return domain.AccountStateBanned
	case domain.CategoryRateLimited:
		return domain.AccountStateRateLimited
	default:
		return domain.AccountStateFailed
	}
}

func (s *ChannelStore) RecordProbeSuccess(channelID int64, at time.Time) error {
	return s.RecordProbeSuccessWithVerdict(channelID, at, "")
}

// RecordProbeSuccessWithVerdict records a successful business probe and an
// optional non-error verdict such as probe_slow. Keeping the verdict beside
// the probe timestamp lets the overview API expose health-sweep degradation
// consistently with manual probes.
func (s *ChannelStore) RecordProbeSuccessWithVerdict(channelID int64, at time.Time, verdict string) error {
	_, err := s.db.Exec(`UPDATE channels SET last_probe_at=?, last_probe_ok=1, last_probe_error=?, updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), verdict, channelID)
	if err != nil {
		return fmt.Errorf("channel probe success: %w", err)
	}
	return nil
}

// RecordRateLimited parks a channel until the given time (429 verdict); the
// channel is excluded from routing while parked.
func (s *ChannelStore) RecordRateLimited(channelID int64, until time.Time) error {
	_, err := s.db.Exec(`UPDATE channels SET rate_limited_until = ?, updated_at = datetime('now') WHERE id = ?`,
		until.UTC().Format(time.RFC3339Nano), channelID)
	if err != nil {
		return fmt.Errorf("channel rate limit: %w", err)
	}
	return nil
}

// ClearRateLimit lifts a channel's rate-limit pause (probe success or admin).
func (s *ChannelStore) ClearRateLimit(channelID int64) error {
	_, err := s.db.Exec(`UPDATE channels SET rate_limited_until = NULL, updated_at = datetime('now') WHERE id = ?`, channelID)
	if err != nil {
		return fmt.Errorf("channel clear rate limit: %w", err)
	}
	return nil
}

// RecordProbeFailure stores a redacted discovery/probe failure category for UI health.
func (s *ChannelStore) RecordProbeFailure(channelID int64, at time.Time, category string) error {
	if category == "" {
		category = domain.CategoryUpstreamFailure
	}
	_, err := s.db.Exec(`UPDATE channels SET last_probe_at=?, last_probe_ok=0, last_probe_error=?, updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), category, channelID)
	if err != nil {
		return fmt.Errorf("channel probe failure: %w", err)
	}
	return nil
}

// RecordPingSuccess stores a successful connectivity ping (network reachability).
func (s *ChannelStore) RecordPingSuccess(channelID int64, at time.Time, latencyMs int) error {
	_, err := s.db.Exec(`UPDATE channels SET last_ping_at=?, last_ping_ok=1, last_ping_error='', last_ping_ms=?, updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), latencyMs, channelID)
	if err != nil {
		return fmt.Errorf("channel ping success: %w", err)
	}
	return nil
}

// RecordAccountProbeSuccess records a successful access_token/session identity
// probe. It writes dedicated columns so the business probe verdict
// (last_probe_*) stays untouched.
func (s *ChannelStore) RecordAccountProbeSuccess(channelID int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE channels SET last_account_probe_at=?, last_account_probe_ok=1, last_account_probe_error='', updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), channelID)
	if err != nil {
		return fmt.Errorf("channel account probe success: %w", err)
	}
	return nil
}

// RecordAccountProbeFailure records a failed access_token/session identity
// probe with a redacted category (e.g. upstream_unauthorized, account_banned,
// rate_limited).
func (s *ChannelStore) RecordAccountProbeFailure(channelID int64, at time.Time, category string) error {
	if category == "" {
		category = domain.CategoryUpstreamFailure
	}
	_, err := s.db.Exec(`UPDATE channels SET last_account_probe_at=?, last_account_probe_ok=0, last_account_probe_error=?, updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), category, channelID)
	if err != nil {
		return fmt.Errorf("channel account probe failure: %w", err)
	}
	return nil
}

// RecordPingFailure stores a failed connectivity ping with a redacted category.
func (s *ChannelStore) RecordPingFailure(channelID int64, at time.Time, category string) error {
	if category == "" {
		category = domain.ConnectivityStateUnreachable
	}
	_, err := s.db.Exec(`UPDATE channels SET last_ping_at=?, last_ping_ok=0, last_ping_error=?, last_ping_ms=0, updated_at=datetime('now') WHERE id=?`,
		at.UTC().Format(time.RFC3339Nano), category, channelID)
	if err != nil {
		return fmt.Errorf("channel ping failure: %w", err)
	}
	return nil
}
