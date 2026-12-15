package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lan/balbo/internal/domain"
)

// DiscoveredModelStore owns discovery snapshots and route reconciliation.
type DiscoveredModelStore struct {
	db *sql.DB
	// credential invalidates the per-site model-set cache after snapshots
	// rewrite a key's recorded models.
	credential *CredentialStore
}

type ReconcileInput struct {
	ChannelID int64
	Models    []string
	// CredentialModels records which models each credential could list in this
	// successful snapshot (key -> model names). It is persisted so routing can
	// pick a key that actually serves the requested model.
	CredentialModels map[int64][]string
	// RefreshCredentialID 表示本次仅刷新一个凭据；渠道快照仍合并其他 Key 最近已知的模型。
	RefreshCredentialID int64
	// PartialDiscovery marks a snapshot taken while only some of the channel's
	// API keys returned a model list. Removals recorded from such a snapshot
	// may be false positives (an unreachable key hides its models from the
	// merge), so they are flagged and do not advance the confirmation counter.
	PartialDiscovery bool
	// PruneMissingModels 在完整刷新时清理当前渠道已下架模型的绑定；只记录快照时可保留供人工迁移。
	PruneMissingModels bool
	Source             string
	LatencyMs          int
	CheckedAt          time.Time
}

type ReconcileResult struct {
	CreatedRoutes  int `json:"created_routes"`
	CreatedMembers int `json:"created_members"`
	DeletedMembers int `json:"deleted_members"`
	DeletedRoutes  int `json:"deleted_routes"`
}

// List 返回指定渠道或全部渠道的发现模型快照。
func (s *DiscoveredModelStore) List(channelID *int64) ([]domain.DiscoveredModel, error) {
	return listDiscoveredModels(s.db, channelID)
}

// ListWithRules 让管理页在取消勾选时识别下次同步会重新接入的模型。
func (s *DiscoveredModelStore) ListWithRules(channelID int64) ([]domain.DiscoveredModel, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	models, err := listDiscoveredModels(tx, &channelID)
	if err != nil || len(models) == 0 {
		return models, err
	}
	rules, err := loadModelAdoptionRules(tx, channelID)
	if err != nil {
		return nil, err
	}
	for i := range models {
		models[i].MatchesRules = models[i].Available && rules.matches(models[i].ModelName)
	}
	return models, nil
}

// listDiscoveredModels 通过数据库或事务读取模型发现快照。
func listDiscoveredModels(queryer sqlExecutor, channelID *int64) ([]domain.DiscoveredModel, error) {
	query := `SELECT id, channel_id, model_name, available, source, latency_ms, checked_at FROM discovered_models`
	var args []any
	if channelID != nil {
		query += ` WHERE channel_id = ?`
		args = append(args, *channelID)
	}
	query += ` ORDER BY channel_id, model_name`
	rows, err := queryer.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("discovered model list: %w", err)
	}
	defer rows.Close()
	result := make([]domain.DiscoveredModel, 0)
	for rows.Next() {
		var model domain.DiscoveredModel
		var available int
		if err := rows.Scan(&model.ID, &model.ChannelID, &model.ModelName, &available, &model.Source, &model.LatencyMs, scanTime(&model.CheckedAt)); err != nil {
			return nil, fmt.Errorf("discovered model scan: %w", err)
		}
		model.Available = available != 0
		result = append(result, model)
	}
	return result, rows.Err()
}

// Reconcile replaces one channel's successful snapshot and updates automatic routing atomically.
func (s *DiscoveredModelStore) Reconcile(ctx context.Context, input ReconcileInput) (result ReconcileResult, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("discovery reconcile begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	var priority, weight int
	var enabled bool
	var syncMode string
	if err = tx.QueryRowContext(ctx, `SELECT priority, weight, model_sync_mode,
		status='enabled' AND (site_id IS NULL OR EXISTS(SELECT 1 FROM sites WHERE id=channels.site_id AND status='enabled'))
		FROM channels WHERE id = ?`, input.ChannelID).Scan(&priority, &weight, &syncMode, &enabled); err != nil {
		return result, fmt.Errorf("discovery reconcile channel: %w", err)
	}
	syncMode = domain.NormalizeModelSyncMode(syncMode)

	oldModels := make([]string, 0)
	rows, queryErr := tx.QueryContext(ctx, `SELECT model_name FROM discovered_models WHERE channel_id = ? ORDER BY model_name`, input.ChannelID)
	if queryErr != nil {
		return result, fmt.Errorf("discovery reconcile old snapshot: %w", queryErr)
	}
	for rows.Next() {
		var model string
		if scanErr := rows.Scan(&model); scanErr != nil {
			_ = rows.Close()
			return result, fmt.Errorf("discovery reconcile old model: %w", scanErr)
		}
		oldModels = append(oldModels, model)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return result, fmt.Errorf("discovery reconcile old models: %w", err)
	}
	_ = rows.Close()

	checkedAt := input.CheckedAt.UTC().Format(time.RFC3339Nano)
	if input.RefreshCredentialID > 0 {
		input.Models, err = mergeCredentialRefreshModels(ctx, tx, input, oldModels)
		if err != nil {
			return result, fmt.Errorf("discovery credential merge: %w", err)
		}
	}
	if err = recordModelChanges(tx, input, oldModels); err != nil {
		return result, err
	}
	freshModels := map[string]bool{}
	if input.RefreshCredentialID > 0 {
		for _, model := range input.CredentialModels[input.RefreshCredentialID] {
			freshModels[model] = true
		}
		if len(input.Models) == 0 {
			_, err = tx.ExecContext(ctx, `DELETE FROM discovered_models WHERE channel_id=?`, input.ChannelID)
		} else {
			models := make(map[string]bool, len(input.Models))
			for _, model := range input.Models {
				models[model] = true
			}
			args := append([]any{input.ChannelID}, modelArgs(models)...)
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(models)), ",")
			_, err = tx.ExecContext(ctx, `DELETE FROM discovered_models WHERE channel_id=? AND model_name NOT IN (`+placeholders+`)`, args...)
		}
		if err != nil {
			return result, fmt.Errorf("discovery reconcile clear snapshot: %w", err)
		}
	} else if _, err = tx.ExecContext(ctx, `DELETE FROM discovered_models WHERE channel_id = ?`, input.ChannelID); err != nil {
		return result, fmt.Errorf("discovery reconcile clear snapshot: %w", err)
	}
	// A renamed upstream model is already adopted. Recreating its original
	// route on every sync would duplicate weights and evade the old cooldown.
	aliases := map[string]bool{}
	aliasRows, aliasErr := tx.QueryContext(ctx, `SELECT m.mapping_json,r.mapping_json
		FROM route_members m JOIN routes r ON r.id=m.route_id WHERE m.channel_id=?`, input.ChannelID)
	if aliasErr != nil {
		return result, aliasErr
	}
	for aliasRows.Next() {
		var memberMap, routeMap string
		if aliasErr = aliasRows.Scan(&memberMap, &routeMap); aliasErr != nil {
			aliasRows.Close()
			return result, aliasErr
		}
		real := domain.ResolveUpstreamModel("", memberMap, routeMap)
		if real != "" {
			aliases[real] = true
		}
	}
	aliasErr = aliasRows.Err()
	aliasRows.Close()
	if aliasErr != nil {
		return result, aliasErr
	}

	for _, model := range input.Models {
		if input.RefreshCredentialID == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO discovered_models (channel_id, model_name, available, source, latency_ms, checked_at) VALUES (?, ?, 1, ?, ?, ?)`,
				input.ChannelID, model, input.Source, input.LatencyMs, checkedAt)
		} else if freshModels[model] {
			_, err = tx.ExecContext(ctx, `INSERT INTO discovered_models (channel_id, model_name, available, source, latency_ms, checked_at)
				VALUES (?, ?, 1, ?, ?, ?)
				ON CONFLICT(channel_id,model_name) DO UPDATE SET available=1,source=excluded.source,
				latency_ms=excluded.latency_ms,checked_at=excluded.checked_at`,
				input.ChannelID, model, input.Source, input.LatencyMs, checkedAt)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO discovered_models (channel_id, model_name, available, source, latency_ms, checked_at) VALUES (?, ?, 1, ?, ?, ?)`,
				input.ChannelID, model, input.Source, input.LatencyMs, checkedAt)
		}
		if err != nil {
			return result, fmt.Errorf("discovery reconcile insert snapshot: %w", err)
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE channels SET models_csv = ?, updated_at = datetime('now') WHERE id = ?`, strings.Join(input.Models, ","), input.ChannelID); err != nil {
		return result, fmt.Errorf("discovery reconcile channel models: %w", err)
	}

	// Persist per-credential visibility for this successful snapshot. Keys that
	// failed to list models in this pass keep their previously recorded set
	// (stale-but-known beats empty); keys absent from the map are untouched.
	for credentialID, models := range input.CredentialModels {
		if _, err = tx.ExecContext(ctx, `DELETE FROM credential_models WHERE credential_id = ?`, credentialID); err != nil {
			return result, fmt.Errorf("discovery reconcile clear credential models: %w", err)
		}
		for _, model := range models {
			if _, err = tx.ExecContext(ctx, `INSERT INTO credential_models (credential_id, model_name, checked_at) VALUES (?, ?, ?)`, credentialID, model, checkedAt); err != nil {
				return result, fmt.Errorf("discovery reconcile insert credential model: %w", err)
			}
		}
	}

	// 写完快照再按站点去重统计，本次成功同步的清单也参与判断。
	var rules modelAdoptionRules
	if enabled {
		if syncMode == domain.ModelSyncModeAuto {
			rules, err = readModelAdoptionRules(tx)
		} else {
			rules, err = loadModelAdoptionRules(tx, input.ChannelID)
		}
		if err != nil {
			return result, fmt.Errorf("discovery reconcile model adoption rules: %w", err)
		}
	}
	for _, model := range input.Models {
		if !enabled || aliases[model] || (input.RefreshCredentialID > 0 && !freshModels[model]) || !rules.shouldAdopt(model, syncMode) {
			continue
		}
		if err = adoptDiscoveredModel(ctx, tx, model, input.ChannelID, priority, weight, &result); err != nil {
			return result, err
		}
	}

	// 只有完整成功的刷新才能证明模型已下架，部分 Key 失败时不得清理绑定。
	if input.PruneMissingModels && !input.PartialDiscovery {
		if err = settleModelChanges(tx, input, &result); err != nil {
			return result, err
		}
	}

	if err = tx.Commit(); err != nil {
		return result, fmt.Errorf("discovery reconcile commit: %w", err)
	}
	// Offline cache of the per-key model sets changed inside this transaction;
	// drop the stale cached copy so the next relay sees the fresh sets.
	for credentialID := range input.CredentialModels {
		s.credential.InvalidateModelSetFor(credentialID)
	}
	return result, nil
}

// 自动同步与手动批量接入共用同一条写入路径，保留已有成员的停用状态和跨渠道替换。
func adoptDiscoveredModel(ctx context.Context, tx *sql.Tx, model string, channelID int64, priority, weight int, result *ReconcileResult) error {
	var routeID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM routes WHERE model_pattern = ?`, model).Scan(&routeID)
	if err == sql.ErrNoRows {
		created, err := tx.ExecContext(ctx, `INSERT INTO routes (model_pattern, enabled) VALUES (?, 1)`, model)
		if err != nil {
			return fmt.Errorf("discovery reconcile create route: %w", err)
		}
		routeID, err = created.LastInsertId()
		if err != nil {
			return fmt.Errorf("discovery reconcile route id: %w", err)
		}
		result.CreatedRoutes++
	} else if err != nil {
		return fmt.Errorf("discovery reconcile route: %w", err)
	} else {
		var bound bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM route_members m WHERE m.route_id=? AND
			(m.channel_id=? OR EXISTS(SELECT 1 FROM model_change_remaps x WHERE x.member_id=m.id AND x.source_channel_id=?)))`, routeID, channelID, channelID).Scan(&bound)
		if err != nil || bound {
			return err
		}
	}
	_, err = createRouteMember(tx, &domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Priority: priority, Weight: weight, Enabled: true, Auto: true,
	})
	if err != nil {
		return fmt.Errorf("discovery reconcile create member: %w", err)
	}
	result.CreatedMembers++
	return nil
}

func mergeCredentialRefreshModels(
	ctx context.Context,
	tx *sql.Tx,
	input ReconcileInput,
	oldModels []string,
) ([]string, error) {
	selected, ok := input.CredentialModels[input.RefreshCredentialID]
	if !ok || len(input.CredentialModels) != 1 {
		return nil, fmt.Errorf("single-credential refresh requires exactly one credential model set")
	}
	var siteID int64
	if err := tx.QueryRowContext(ctx, `SELECT c.site_id FROM credentials c
		JOIN channels ch ON ch.site_id=c.site_id
		WHERE ch.id=? AND c.id=? AND lower(c.kind)='api_key'
		AND c.status='enabled' AND c.secret_enc<>''`,
		input.ChannelID, input.RefreshCredentialID).Scan(&siteID); err != nil {
		return nil, fmt.Errorf("credential is not an enabled API key for channel site: %w", err)
	}

	tracked := make(map[string]struct{})
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT cm.model_name FROM credential_models cm
		JOIN credentials c ON c.id=cm.credential_id
		WHERE c.site_id=? AND lower(c.kind)='api_key'`, siteID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			rows.Close()
			return nil, err
		}
		tracked[model] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	merged := make(map[string]struct{}, len(oldModels)+len(selected))
	for _, model := range oldModels {
		if _, known := tracked[model]; !known {
			// Keep legacy/manual snapshot entries that have no per-key owner.
			merged[model] = struct{}{}
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT cm.model_name FROM credential_models cm
		JOIN credentials c ON c.id=cm.credential_id
		WHERE c.site_id=? AND lower(c.kind)='api_key' AND c.id<>?`,
		siteID, input.RefreshCredentialID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			rows.Close()
			return nil, err
		}
		merged[model] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, model := range selected {
		merged[model] = struct{}{}
	}

	result := make([]string, 0, len(merged))
	for model := range merged {
		result = append(result, model)
	}
	sort.Strings(result)
	return result, nil
}

const discoveryMissingReason = "discovery_confirmed_missing"

// settleModelChanges 只处理本渠道本次完整清单能确定的变化，包括升级前积压的待处理记录。
func settleModelChanges(tx *sql.Tx, input ReconcileInput, result *ReconcileResult) error {
	if _, err := tx.Exec(`DELETE FROM channel_model_blocks WHERE channel_id=? AND reason=? AND model IN
		(SELECT model_name FROM discovered_models WHERE channel_id=?)`, input.ChannelID, discoveryMissingReason, input.ChannelID); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT x.id,x.model_name,x.kind FROM model_changes x
		WHERE x.channel_id=? AND x.status='pending' AND
		((x.kind='added' AND EXISTS (SELECT 1 FROM discovered_models d WHERE d.channel_id=x.channel_id AND d.model_name=x.model_name))
		OR (x.kind='removed' AND x.miss_count>=? AND NOT EXISTS (SELECT 1 FROM discovered_models d WHERE d.channel_id=x.channel_id AND d.model_name=x.model_name)))`,
		input.ChannelID, ModelChangeConfirmSynces)
	if err != nil {
		return err
	}
	type change struct {
		id          int64
		model, kind string
	}
	var pending []change
	for rows.Next() {
		var c change
		if err := rows.Scan(&c.id, &c.model, &c.kind); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(pending) == 0 {
		return err
	}
	members, err := changeMembers(tx, input.ChannelID)
	if err != nil {
		return err
	}
	affected := map[int64]bool{}
	for _, c := range pending {
		status := "resolved"
		matched := false
		for _, m := range members {
			if m.UpstreamModel != c.model && (m.UpstreamModel != "" || !MatchModelPattern(m.ModelPattern, c.model)) {
				continue
			}
			matched = true
			if c.kind == "added" {
				break
			}
			status = "applied"
			if !m.Deletable {
				// 保留共享通配绑定，仅阻止该渠道继续接收这个已下架的模型。
				if _, err := tx.Exec(`INSERT OR IGNORE INTO channel_model_blocks(channel_id,model,reason,created_at) VALUES(?,?,?,?)`,
					input.ChannelID, c.model, discoveryMissingReason, input.CheckedAt.UTC().Format(time.RFC3339Nano)); err != nil {
					return err
				}
				continue
			}
			if err := deleteRouteMember(tx, m.MemberID); err != nil {
				return err
			}
			result.DeletedMembers++
			affected[m.RouteID] = true
		}
		if c.kind == "added" && !matched {
			// 手动接入且尚无绑定的新增模型，留给站长选择。
			continue
		}
		if _, err := tx.Exec(`UPDATE model_changes SET status=? WHERE id=?`, status, c.id); err != nil {
			return err
		}
	}
	for routeID := range affected {
		var remaining int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM route_members WHERE route_id=?`, routeID).Scan(&remaining); err != nil {
			return err
		}
		if remaining == 0 {
			if err := deleteRoute(tx, routeID); err != nil {
				return err
			}
			result.DeletedRoutes++
		}
	}
	return nil
}
