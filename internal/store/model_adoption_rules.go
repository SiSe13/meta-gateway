package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

const DefaultModelAutoAdoptMinSites = 3

type modelAdoptionRules struct {
	minSites         int
	include, exclude []modelAdoptionRule
	sites            map[string]int
}

type modelAdoptionRule struct {
	pattern string
	version *modelVersionRule
}

type modelVersionRule struct {
	family   string
	version  []uint64
	operator string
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
		rule := modelAdoptionRule{pattern: pattern}
		if strings.HasPrefix(pattern, "@version") {
			versionRule, err := parseModelVersionRule(pattern)
			if err != nil {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: %w", lineNo+1, err)
			}
			rule.version = &versionRule
		}
		if excluded {
			rules.exclude = append(rules.exclude, rule)
		} else {
			rules.include = append(rules.include, rule)
		}
	}
	return rules, nil
}

func parseModelVersionRule(pattern string) (modelVersionRule, error) {
	var rule modelVersionRule
	spec, reference, ok := strings.Cut(strings.TrimPrefix(pattern, "@version"), ":")
	if !ok {
		return rule, fmt.Errorf("version rule must use @version>=:<model>-<version>")
	}
	switch spec {
	case ">=", ">", "<=", "<":
		rule.operator = spec
	default:
		return rule, fmt.Errorf("version rule operator must be >=, >, <=, or <")
	}
	rule.family, rule.version, ok = splitVersionReference(reference)
	if !ok {
		return rule, fmt.Errorf("version rule needs a model family and a dotted numeric version, for example @version>=:gpt-6.3")
	}
	return rule, nil
}

func splitVersionReference(reference string) (string, []uint64, bool) {
	if reference == "" || strings.TrimSpace(reference) != reference {
		return "", nil, false
	}
	start := len(reference)
	for start > 0 && (isASCIIDigit(reference[start-1]) || reference[start-1] == '.') {
		start--
	}
	if start == len(reference) {
		return "", nil, false
	}
	family := reference[:start]
	if family == "" || strings.HasSuffix(family, ".") || strings.ContainsAny(family, "*?") {
		return "", nil, false
	}
	hasFamily := false
	for _, char := range family {
		if (char < '0' || char > '9') && char != '.' {
			hasFamily = true
			break
		}
	}
	if !hasFamily {
		return "", nil, false
	}
	version, ok := parseDottedVersion(reference[start:])
	if !ok {
		return "", nil, false
	}
	return family, version, true
}

func parseDottedVersion(raw string) ([]uint64, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) == 0 {
		return nil, false
	}
	version := make([]uint64, len(parts))
	for index, part := range parts {
		if part == "" {
			return nil, false
		}
		for _, char := range part {
			if char < '0' || char > '9' {
				return nil, false
			}
		}
		value, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return nil, false
		}
		version[index] = value
	}
	return version, true
}

func isASCIIDigit(char byte) bool {
	return char >= '0' && char <= '9'
}

func (r modelAdoptionRule) matches(model string) bool {
	if r.version != nil {
		return r.version.matches(model)
	}
	return MatchModelPattern(r.pattern, model)
}

func (r modelVersionRule) matches(model string) bool {
	for offset := 0; offset < len(model); {
		index := strings.Index(model[offset:], r.family)
		if index < 0 {
			return false
		}
		start := offset + index
		if start == 0 || strings.ContainsRune("/:_-. ", rune(model[start-1])) {
			remaining := model[start+len(r.family):]
			if version, ok := parseModelVersionPrefix(remaining); ok {
				comparison := compareDottedVersions(version, r.version)
				switch r.operator {
				case ">=":
					if comparison >= 0 {
						return true
					}
				case ">":
					if comparison > 0 {
						return true
					}
				case "<=":
					if comparison <= 0 {
						return true
					}
				case "<":
					if comparison < 0 {
						return true
					}
				}
			}
		}
		offset = start + 1
	}
	return false
}

func parseModelVersionPrefix(model string) ([]uint64, bool) {
	end := 0
	for end < len(model) && isASCIIDigit(model[end]) {
		end++
	}
	if end == 0 {
		return nil, false
	}
	for end < len(model) && model[end] == '.' && end+1 < len(model) && isASCIIDigit(model[end+1]) {
		end++
		for end < len(model) && isASCIIDigit(model[end]) {
			end++
		}
	}
	if end < len(model) && !strings.ContainsRune("-_/:", rune(model[end])) {
		return nil, false
	}
	return parseDottedVersion(model[:end])
}

func compareDottedVersions(left, right []uint64) int {
	count := max(len(left), len(right))
	for index := 0; index < count; index++ {
		leftPart, rightPart := uint64(0), uint64(0)
		if index < len(left) {
			leftPart = left[index]
		}
		if index < len(right) {
			rightPart = right[index]
		}
		if leftPart < rightPart {
			return -1
		}
		if leftPart > rightPart {
			return 1
		}
	}
	return 0
}

// 手动确认优先于两种同步模式。上游返回的通配符也不能用来建立精确路由。
func (r modelAdoptionRules) requiresReview(model string) bool {
	if strings.TrimSpace(model) == "" || strings.ContainsAny(model, "*?") {
		return true
	}
	for _, pattern := range r.exclude {
		if pattern.matches(model) {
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
		if pattern.matches(model) {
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
