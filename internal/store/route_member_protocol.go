package store

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

var ErrInvalidUpstreamProtocolMember = errors.New("select current group members with exact upstream models")

// SetUpstreamProtocol stores the protocol by exact channel and upstream model,
// preserving settings for every other model on the same channel.
func (s *RouteMemberStore) SetUpstreamProtocol(routeID int64, group string, ids []int64, protocol string) error {
	if len(ids) == 0 {
		return ErrInvalidUpstreamProtocolMember
	}
	if !domain.ValidUpstreamProtocol(protocol) {
		return ErrInvalidUpstreamProtocolMember
	}
	uniqueIDs := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return ErrInvalidUpstreamProtocolMember
		}
		if _, exists := uniqueIDs[id]; exists {
			return ErrInvalidUpstreamProtocolMember
		}
		uniqueIDs[id] = struct{}{}
	}
	protocol = strings.ToLower(strings.TrimSpace(protocol))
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
		c.upstream_protocol_models FROM route_members rm
		JOIN routes r ON r.id=rm.route_id JOIN channels c ON c.id=rm.channel_id
		WHERE rm.route_id=? AND rm.id IN (`+placeholders(len(ids))+`) ORDER BY rm.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byChannel := make(map[int64]map[string]string)
	count := 0
	for rows.Next() {
		var channelID int64
		var memberGroup, memberMap, pattern, routeMap, protocolsJSON string
		if err := rows.Scan(&channelID, &memberGroup, &memberMap, &pattern, &routeMap, &protocolsJSON); err != nil {
			return err
		}
		model := domain.ResolveUpstreamModel(pattern, memberMap, routeMap)
		if NormalizeMemberGroup(memberGroup) != NormalizeMemberGroup(group) || !domain.ValidDirectChatModel(model) {
			return ErrInvalidUpstreamProtocolMember
		}
		models, seen := byChannel[channelID]
		if !seen {
			models = make(map[string]string)
			if strings.TrimSpace(protocolsJSON) != "" {
				if err := json.Unmarshal([]byte(protocolsJSON), &models); err != nil || models == nil {
					return ErrInvalidUpstreamProtocolMember
				}
			}
		}
		models[model] = protocol
		byChannel[channelID] = models
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(ids) {
		return ErrInvalidUpstreamProtocolMember
	}
	for channelID, models := range byChannel {
		encoded, err := json.Marshal(models)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE channels SET upstream_protocol_models=?, updated_at=datetime('now') WHERE id=?`, string(encoded), channelID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
