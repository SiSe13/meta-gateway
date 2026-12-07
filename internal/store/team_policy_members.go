package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// teamPolicyMemberGrant 保存路由成员新增或恢复时需要同步的授权范围。
// Models 定义可调用模型，Members 是操作员最近一次显式保存时选中的路由成员。
type teamPolicyMemberGrant struct {
	ID                    int64
	Models                []string
	Members               []int64
	AllModels             bool
	MemberGrantsUpdatedAt string
}

func loadTeamPolicyMemberGrants(ex sqlExecutor) ([]teamPolicyMemberGrant, error) {
	rows, err := ex.Query(`SELECT id, models_json, members_json, all_models, member_grants_updated_at
		FROM team_policies ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("team policy grants: %w", err)
	}
	defer rows.Close()

	var grants []teamPolicyMemberGrant
	for rows.Next() {
		var grant teamPolicyMemberGrant
		var modelsJSON, membersJSON string
		var allModels int
		if err := rows.Scan(&grant.ID, &modelsJSON, &membersJSON, &allModels, &grant.MemberGrantsUpdatedAt); err != nil {
			return nil, fmt.Errorf("team policy grants scan: %w", err)
		}
		if err := json.Unmarshal([]byte(modelsJSON), &grant.Models); err != nil {
			return nil, fmt.Errorf("team policy %d models: %w", grant.ID, err)
		}
		if err := json.Unmarshal([]byte(membersJSON), &grant.Members); err != nil {
			return nil, fmt.Errorf("team policy %d members: %w", grant.ID, err)
		}
		grant.AllModels = allModels != 0
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("team policy grants rows: %w", err)
	}
	return grants, nil
}

func (g teamPolicyMemberGrant) allowsRoute(pattern string) bool {
	if g.AllModels {
		return true
	}
	for _, model := range g.Models {
		// 路由名可能是 gpt-* 这类通配模式；授权分组保存的是用户可见的
		// 具体模型，因此按路由匹配规则判断某个允许模型是否落到该路由。
		if MatchModelPattern(strings.TrimSpace(pattern), strings.TrimSpace(model)) {
			return true
		}
	}
	return false
}

func appendMemberGrant(ids []int64, memberID int64) ([]int64, bool) {
	for _, id := range ids {
		if id == memberID {
			return ids, false
		}
	}
	return append(ids, memberID), true
}

func updateTeamPolicyMemberGrant(ex sqlExecutor, grant teamPolicyMemberGrant) error {
	encoded, err := json.Marshal(grant.Members)
	if err != nil {
		return fmt.Errorf("team policy %d members encode: %w", grant.ID, err)
	}
	if _, err := ex.Exec(`UPDATE team_policies SET members_json=? WHERE id=?`, string(encoded), grant.ID); err != nil {
		return fmt.Errorf("team policy %d members update: %w", grant.ID, err)
	}
	return nil
}

// grantRouteMemberToTeamPolicies 在同一事务内为已允许该路由的授权分组补成员。
// 它只扩展现有模型范围，避免新发现或恢复的渠道带出未授权模型。
func grantRouteMemberToTeamPolicies(ex sqlExecutor, memberID, routeID int64) error {
	var pattern string
	if err := ex.QueryRow(`SELECT r.model_pattern
		FROM route_members rm JOIN routes r ON r.id=rm.route_id
		WHERE rm.id=? AND rm.route_id=?`, memberID, routeID).Scan(&pattern); err != nil {
		return fmt.Errorf("team policy member route: %w", err)
	}
	grants, err := loadTeamPolicyMemberGrants(ex)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if !grant.allowsRoute(pattern) {
			continue
		}
		next, changed := appendMemberGrant(grant.Members, memberID)
		if !changed {
			continue
		}
		grant.Members = next
		if err := updateTeamPolicyMemberGrant(ex, grant); err != nil {
			return err
		}
	}
	return nil
}

type recoveredRouteMember struct {
	ID      int64
	RouteID int64
}

// recoverAndGrantRouteMembers 在事务内恢复成员并补回允许其模型的团队授权。
func recoverAndGrantRouteMembers(tx *sql.Tx, query string, args ...any) (int, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return 0, err
	}
	var recovered []recoveredRouteMember
	for rows.Next() {
		var member recoveredRouteMember
		if err := rows.Scan(&member.ID, &member.RouteID); err != nil {
			rows.Close()
			return 0, err
		}
		recovered = append(recovered, member)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for _, member := range recovered {
		if err := grantRouteMemberToTeamPolicies(tx, member.ID, member.RouteID); err != nil {
			return 0, err
		}
	}
	return len(recovered), nil
}

// ReconcileTeamPolicyModelMembers 修复自动补成员上线前创建的分组授权。
// 已有显式保存时间的分组跳过启动修复，避免覆盖操作员后来主动收窄的范围；
// 这些分组之后新增或恢复的成员由正常写入路径同步。
func (db *DB) ReconcileTeamPolicyModelMembers() (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("team policy member reconcile begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	grants, err := loadTeamPolicyMemberGrants(tx)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(`SELECT rm.id, r.model_pattern
		FROM route_members rm JOIN routes r ON r.id=rm.route_id
		ORDER BY rm.id`)
	if err != nil {
		return 0, fmt.Errorf("team policy members: %w", err)
	}
	type memberFact struct {
		ID      int64
		Pattern string
	}
	var members []memberFact
	for rows.Next() {
		var member memberFact
		if err := rows.Scan(&member.ID, &member.Pattern); err != nil {
			rows.Close()
			return 0, fmt.Errorf("team policy member scan: %w", err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("team policy member rows: %w", err)
	}
	rows.Close()

	added := 0
	for _, grant := range grants {
		if strings.TrimSpace(grant.MemberGrantsUpdatedAt) != "" {
			continue
		}
		changed := false
		for _, member := range members {
			if !grant.allowsRoute(member.Pattern) {
				continue
			}
			next, appended := appendMemberGrant(grant.Members, member.ID)
			if !appended {
				continue
			}
			grant.Members = next
			added++
			changed = true
		}
		if changed {
			if err := updateTeamPolicyMemberGrant(tx, grant); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("team policy member reconcile commit: %w", err)
	}
	return added, nil
}
