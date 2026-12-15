package store

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

const DefaultModelAutoAdoptMinSites = 3

type modelAdoptionRules struct {
	minSites         int
	include, exclude []string
	sites            map[string]int
}

func ValidateModelAdoptionRules(minSites int, patterns string) error {
	_, err := parseModelAdoptionRules(minSites, patterns)
	return err
}

func parseModelAdoptionRules(minSites int, patterns string) (modelAdoptionRules, error) {
	rules := modelAdoptionRules{minSites: minSites}
	if minSites < 0 || minSites > 100 {
		return rules, fmt.Errorf("model_auto_adopt_min_sites must be between 0 and 100")
	}
	if len(patterns) > 8192 {
		return rules, fmt.Errorf("model_auto_adopt_patterns must be at most 8192 bytes")
	}
	for lineNo, line := range strings.Split(patterns, "\n") {
		pattern := strings.TrimSpace(line)
		if pattern == "" || strings.HasPrefix(pattern, "#") {
			continue
		}
		pattern, excluded := strings.CutPrefix(pattern, "!")
		pattern = strings.TrimSpace(pattern)
		if pattern == "" || len(pattern) > 200 {
			return rules, fmt.Errorf("model_auto_adopt_patterns line %d must contain a pattern of 1 to 200 bytes", lineNo+1)
		}
		if excluded {
			rules.exclude = append(rules.exclude, pattern)
		} else {
			rules.include = append(rules.include, pattern)
		}
	}
	return rules, nil
}

// 手动确认优先于两种同步模式。上游返回的通配符也不能用来建立精确路由。
func (r modelAdoptionRules) requiresReview(model string) bool {
	if strings.TrimSpace(model) == "" || strings.ContainsAny(model, "*?") {
		return true
	}
	for _, pattern := range r.exclude {
		if MatchModelPattern(pattern, model) {
			return true
		}
	}
	return false
}

// 自动同步只额外接入未命中任何规则的模型。预览规则时不包含这种兜底。
func (r modelAdoptionRules) shouldAdopt(model, mode string) bool {
	if r.requiresReview(model) {
		return false
	}
	if mode == domain.ModelSyncModeAuto || (r.minSites > 0 && r.sites[model] >= r.minSites) {
		return true
	}
	for _, pattern := range r.include {
		if MatchModelPattern(pattern, model) {
			return true
		}
	}
	return false
}

func (r modelAdoptionRules) matches(model string) bool {
	return r.shouldAdopt(model, domain.ModelSyncModeManual)
}

func readModelAdoptionRules(q sqlExecutor) (modelAdoptionRules, error) {
	minSites := DefaultModelAutoAdoptMinSites
	var patterns string
	err := q.QueryRow(`SELECT model_auto_adopt_min_sites, model_auto_adopt_patterns
		FROM runtime_settings WHERE id=1 AND has_override=1`).Scan(&minSites, &patterns)
	if err != nil && err != sql.ErrNoRows {
		return modelAdoptionRules{}, err
	}
	return parseModelAdoptionRules(minSites, patterns)
}

// 同步时只统计本渠道清单涉及的名称。变化面板传 0，批量计算所有待接入项的覆盖面。
func loadModelAdoptionRules(q sqlExecutor, channelID int64) (modelAdoptionRules, error) {
	rules, err := readModelAdoptionRules(q)
	if err != nil || (rules.minSites == 0 && channelID != 0) {
		return rules, err
	}
	// 同站点的多个渠道和密钥只计一次。未归属站点的旧渠道按渠道单独计数。
	query := `SELECT d.model_name, COUNT(DISTINCT COALESCE(c.site_id, -c.id))
		FROM discovered_models d JOIN channels c ON c.id=d.channel_id
		LEFT JOIN sites s ON s.id=c.site_id
		WHERE d.available=1 AND c.status='enabled' AND (c.site_id IS NULL OR s.status='enabled')
		AND d.model_name IN `
	var args []any
	if channelID == 0 {
		query += `(SELECT model_name FROM model_changes WHERE kind='added' AND status='pending')`
	} else {
		query += `(SELECT model_name FROM discovered_models WHERE channel_id=? AND available=1)`
		args = append(args, channelID)
	}
	rows, err := q.Query(query+` GROUP BY d.model_name`, args...)
	if err != nil {
		return rules, err
	}
	defer rows.Close()
	rules.sites = make(map[string]int)
	for rows.Next() {
		var name string
		var count int
		if err := rows.Scan(&name, &count); err != nil {
			return rules, err
		}
		rules.sites[name] = count
	}
	return rules, rows.Err()
}
