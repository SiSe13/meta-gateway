package store

import (
	"errors"
	"slices"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

var ErrInvalidChatMember = errors.New("select current group members with exact OpenAI-compatible upstream models")

// SetDirectChat 在同一事务中解析真实模型并增删渠道名单，保留同渠道未选中的其他模型。
func (s *RouteMemberStore) SetDirectChat(routeID int64, group string, ids []int64, enabled bool, supported func(string, string) bool) error {
	if len(ids) == 0 {
		return ErrInvalidChatMember
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := []any{routeID}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.Query(`SELECT rm.channel_id, rm.group_name, rm.mapping_json, r.model_pattern, r.mapping_json,
		COALESCE(NULLIF(trim(c.type_hint), ''), site.platform, ''), c.responses_to_chat_models FROM route_members rm
		JOIN routes r ON r.id=rm.route_id JOIN channels c ON c.id=rm.channel_id
		LEFT JOIN sites site ON site.id=c.site_id
		WHERE rm.route_id=? AND rm.id IN (`+placeholders(len(ids))+`) ORDER BY rm.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byChannel := make(map[int64][]string)
	count := 0
	for rows.Next() {
		var channelID int64
		var memberGroup, memberMap, pattern, routeMap, hint, csv string
		if err := rows.Scan(&channelID, &memberGroup, &memberMap, &pattern, &routeMap, &hint, &csv); err != nil {
			return err
		}
		model := domain.ResolveUpstreamModel(pattern, memberMap, routeMap)
		if NormalizeMemberGroup(memberGroup) != NormalizeMemberGroup(group) || !supported(hint, model) {
			return ErrInvalidChatMember
		}
		models, seen := byChannel[channelID]
		if !seen {
			models = domain.SplitCSV(csv)
		}
		if enabled {
			if !slices.Contains(models, model) {
				models = append(models, model)
			}
		} else {
			models = slices.DeleteFunc(models, func(name string) bool { return name == model })
		}
		byChannel[channelID] = models
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(ids) {
		return ErrInvalidChatMember
	}
	for channelID, models := range byChannel {
		if _, err := tx.Exec(`UPDATE channels SET responses_to_chat_models=?, updated_at=datetime('now') WHERE id=?`, strings.Join(models, ","), channelID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
