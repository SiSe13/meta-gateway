package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/lan/balbo/internal/domain"
)

// TeamConcurrencyLimit 读取已提交的账户上限，用于校验可能过期的鉴权快照。
func (s *DownstreamKeyStore) TeamConcurrencyLimit(ctx context.Context, userID int64) (int, error) {
	var limit int
	err := s.db.QueryRowContext(ctx, `SELECT max_concurrent FROM team_users WHERE id=?`, userID).Scan(&limit)
	return limit, err
}

// ResolveTeamAccess deliberately bypasses the key cache. Mode, account and
// grants are checked for every new team request; changes cannot leave stale
// authorization in the legacy key cache.
func (s *DownstreamKeyStore) ResolveTeamAccess(key *domain.DownstreamKey) (*domain.TeamAccess, error) {
	if key.UserID == 0 {
		return nil, nil
	}
	if err := expireTeamCodeGrants(s.db, key.UserID, time.Now()); err != nil {
		return nil, errors.New("team account quota unavailable")
	}
	var canRoute, showRouting int
	var canConfigure int
	var preferencesJSON string
	a := &domain.TeamAccess{UserID: key.UserID, MemberIDs: make(map[int64]bool)}
	err := s.db.QueryRow(`SELECT u.max_concurrent,u.rpm,u.allow_routing,
		COALESCE(json_extract(s.branding_json,'$.show_routing'),1),
		u.allow_request_preferences,u.preferences_json,u.quota_total_tokens,u.quota_used_tokens,u.quota_total_cost,u.quota_used_cost
		FROM team_users u JOIN team_settings s ON s.id=1
		WHERE u.id=? AND u.status='active' AND s.mode='team'`, key.UserID).
		Scan(&a.MaxConcurrent, &a.RPM, &canRoute, &showRouting, &canConfigure, &preferencesJSON,
			&a.QuotaTotalTokens, &a.QuotaUsedTokens, &a.QuotaTotalCost, &a.QuotaUsedCost)
	if err != nil {
		return nil, errors.New("team access unavailable")
	}
	a.AllowRouting = canRoute != 0 && showRouting != 0
	a.AllowRequestPreferences = canConfigure != 0
	// 多个授权分组采用并集：任一分组允许的模型或渠道即属于账户权限。
	rows, err := s.db.Query(`SELECT p.models_json,p.members_json,p.all_models FROM team_policies p
		JOIN team_user_policies up ON up.policy_id=p.id WHERE up.user_id=? ORDER BY p.id`, key.UserID)
	if err != nil {
		return nil, errors.New("invalid team policy")
	}
	for rows.Next() {
		var models, members string
		var all int
		var groupModels []string
		var ids []int64
		if rows.Scan(&models, &members, &all) != nil || json.Unmarshal([]byte(models), &groupModels) != nil || json.Unmarshal([]byte(members), &ids) != nil {
			rows.Close()
			return nil, errors.New("invalid team policy")
		}
		a.AllModels = a.AllModels || all != 0
		a.Models = append(a.Models, groupModels...)
		for _, id := range ids {
			a.MemberIDs[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, errors.New("invalid team policy")
	}
	rows.Close()
	if canConfigure != 0 {
		var preferences domain.UserRequestPreferences
		if json.Unmarshal([]byte(preferencesJSON), &preferences) != nil || !preferences.Valid() {
			return nil, errors.New("invalid user request preferences")
		}
		a.DisableFailover = preferences.Failover == "off"
		a.RetryLimit = preferences.MaxRetries
	}
	planID := key.TeamPlanID
	implicit := planID == 0
	if implicit {
		// Every user has at most one default arrangement (partial unique index),
		// and keys that never chose a plan ride it. Its absence is the normal
		// case for a member who never rearranged anything, not an error.
		_ = s.db.QueryRow(`SELECT id FROM team_route_plans WHERE user_id=? AND is_default=1`, key.UserID).Scan(&planID)
	}
	if planID != 0 {
		if !a.AllowRouting {
			// Revoking member or global routing access withdraws the arrangement,
			// not the key; explicit bindings must be removed before they can relay.
			// A key riding its implicit default instead falls back to site routing.
			if implicit {
				return a, nil
			}
			return nil, errors.New("personal routing permission revoked")
		}
		var raw string
		if err := s.db.QueryRow(`SELECT members_json FROM team_route_plans WHERE id=? AND user_id=?`, planID, key.UserID).Scan(&raw); err != nil {
			if key.TeamPlanID == 0 {
				return a, nil
			}
			return nil, errors.New("route plan unavailable")
		}
		var arrangement domain.TeamRouteArrangement
		if json.Unmarshal([]byte(raw), &arrangement) != nil || !arrangement.Valid() {
			return nil, errors.New("invalid route plan")
		}
		a.Plan = make(map[int64]domain.TeamRouteMember)
		a.PlanModels = make(map[string]bool, len(arrangement.Routes))
		for model, members := range arrangement.Routes {
			if len(members) == 0 {
				continue
			}
			a.PlanModels[model] = true
			for index, member := range members {
				if member.Disabled || member.Weight <= 0 {
					continue
				}
				a.Plan[member.ID] = domain.TeamRouteMember{
					ID:       member.ID,
					Priority: domain.ArrangementPriority(index),
					Weight:   member.Weight,
				}
			}
		}
	}
	return a, nil
}
