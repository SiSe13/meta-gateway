package store

import (
	"database/sql"
	"strings"
	"time"
)

type AuditEvent struct {
	ID           int64     `json:"id"`
	RequestID    string    `json:"request_id,omitempty"`
	ActorKind    string    `json:"actor_kind"`
	ActorID      *int64    `json:"actor_id,omitempty"`
	ActorName    string    `json:"actor_name,omitempty"`
	Action       string    `json:"action"`
	ResourceKind string    `json:"resource_kind,omitempty"`
	ResourceID   *int64    `json:"resource_id,omitempty"`
	ResourceName string    `json:"resource_name,omitempty"`
	Outcome      string    `json:"outcome"`
	StatusCode   int       `json:"status_code"`
	Category     string    `json:"category,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

type AuditEventStore struct{ db *sql.DB }

// AuditFilter 系统日志筛选条件；空字段表示不限。
type AuditFilter struct {
	Action       string // 精确匹配操作类型
	Outcome      string // success / failure
	ResourceKind string // 对象类型
}

func (s *AuditEventStore) Insert(event *AuditEvent) error {
	_, err := s.db.Exec(`INSERT INTO audit_events
        (request_id, actor_kind, actor_id, actor_name, action, resource_kind, resource_id, outcome, status_code, category)
        VALUES (?, ?, ?, CASE
          WHEN ? = 'admin' THEN COALESCE((SELECT NULLIF(admin_username, '') FROM operator_preferences WHERE id = 1), 'admin')
          WHEN ? = 'user' THEN COALESCE((SELECT NULLIF(name, '') FROM team_users WHERE id = ?),
                                        (SELECT username FROM team_users WHERE id = ?), '')
          ELSE ''
        END, ?, ?, ?, ?, ?, ?)`, event.RequestID, event.ActorKind, event.ActorID,
		event.ActorKind, event.ActorKind, event.ActorID, event.ActorID,
		event.Action, event.ResourceKind, event.ResourceID, event.Outcome, event.StatusCode, event.Category)
	return err
}

func (s *AuditEventStore) List(limit int, beforeID int64, filter AuditFilter) ([]AuditEvent, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	query := `SELECT id, request_id, actor_kind, actor_id,
        COALESCE(NULLIF(actor_name, ''), CASE actor_kind
          WHEN 'admin' THEN COALESCE((SELECT NULLIF(admin_username, '') FROM operator_preferences WHERE id = 1), 'admin')
          WHEN 'user' THEN COALESCE((SELECT NULLIF(name, '') FROM team_users WHERE id = audit_events.actor_id),
                                    (SELECT username FROM team_users WHERE id = audit_events.actor_id), '')
          ELSE ''
        END),
        action, resource_kind, resource_id,
        CASE resource_kind
          WHEN 'channel' THEN COALESCE((SELECT name FROM channels WHERE id = audit_events.resource_id), '')
          WHEN 'site' THEN COALESCE((SELECT name FROM sites WHERE id = audit_events.resource_id), '')
          WHEN 'route' THEN COALESCE((SELECT model_pattern FROM routes WHERE id = audit_events.resource_id), '')
          WHEN 'downstream_key' THEN COALESCE((SELECT name FROM downstream_keys WHERE id = audit_events.resource_id), '')
          WHEN 'credential' THEN COALESCE(
              (SELECT NULLIF(CASE WHEN json_valid(meta_json)
                                  THEN json_extract(meta_json, '$.name') END, '')
                 FROM credentials WHERE id = audit_events.resource_id),
              (SELECT name FROM sites WHERE id =
                 (SELECT site_id FROM credentials WHERE id = audit_events.resource_id)), '')
          WHEN 'team' THEN CASE
            WHEN action LIKE 'team.user.%' OR action LIKE 'team.users.%'
              OR action IN ('team.owner.create', 'team.password.change', 'team.oauth.unlink',
                            'team.preferences.update', 'team.sessions.revoke')
              THEN COALESCE((SELECT NULLIF(name, '') FROM team_users WHERE id = audit_events.resource_id),
                            (SELECT username FROM team_users WHERE id = audit_events.resource_id), '')
            WHEN action LIKE 'team.key.%'
              THEN COALESCE((SELECT name FROM downstream_keys WHERE id = audit_events.resource_id), '')
            WHEN action LIKE 'team.policy.%'
              THEN COALESCE((SELECT name FROM team_policies WHERE id = audit_events.resource_id), '')
            WHEN action LIKE 'team.plan.%' OR action LIKE 'team.route.%'
              THEN COALESCE((SELECT name FROM team_route_plans WHERE id = audit_events.resource_id), '')
            WHEN action LIKE 'team.code.%' OR action LIKE 'team.invite.%'
              THEN COALESCE((SELECT NULLIF(label, '') FROM team_invites WHERE id = audit_events.resource_id), '')
            ELSE ''
          END
          WHEN 'route_member' THEN COALESCE((SELECT routes.model_pattern || ' / ' || channels.name
              FROM route_members
              JOIN routes ON routes.id = route_members.route_id
              JOIN channels ON channels.id = route_members.channel_id
              WHERE route_members.id = audit_events.resource_id), '')
          ELSE ''
        END,
        outcome, status_code, category, created_at FROM audit_events`
	args := []any{}
	conds := []string{}
	if beforeID > 0 {
		conds = append(conds, "id < ?")
		args = append(args, beforeID)
	}
	if filter.Action != "" {
		conds = append(conds, "action = ?")
		args = append(args, filter.Action)
	}
	if filter.Outcome != "" {
		conds = append(conds, "outcome = ?")
		args = append(args, filter.Outcome)
	}
	if filter.ResourceKind != "" {
		conds = append(conds, "resource_kind = ?")
		args = append(args, filter.ResourceKind)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]AuditEvent, 0)
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(&event.ID, &event.RequestID, &event.ActorKind, &event.ActorID, &event.ActorName,
			&event.Action, &event.ResourceKind, &event.ResourceID, &event.ResourceName, &event.Outcome,
			&event.StatusCode, &event.Category, scanTime(&event.CreatedAt)); err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *AuditEventStore) Cleanup(now time.Time, retentionDays, maxRows int) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var total int64
	if retentionDays > 0 {
		cutoff := now.UTC().AddDate(0, 0, -retentionDays).Format(time.RFC3339Nano)
		// SQLite's datetime('now') uses a space separator while Go's RFC3339
		// uses 'T'. A raw TEXT comparison therefore gives the wrong result for
		// rows from the normal insert path. julianday normalizes both forms.
		result, err := tx.Exec(`DELETE FROM audit_events WHERE julianday(created_at) < julianday(?)`, cutoff)
		if err != nil {
			return total, err
		}
		count, _ := result.RowsAffected()
		total += count
	}
	if maxRows > 0 {
		// 保留最新 maxRows 条：找到第 maxRows+1 新的记录 ID，删除它及更早的记录。
		// 相比 NOT IN (... LIMIT ?) 只走一次主键索引，大表上不会退化。
		result, err := tx.Exec(`DELETE FROM audit_events WHERE id <=
            (SELECT id FROM audit_events ORDER BY id DESC LIMIT 1 OFFSET ?)`, maxRows)
		if err != nil {
			return total, err
		}
		count, _ := result.RowsAffected()
		total += count
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return total, nil
}
