package store

import (
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

const DefaultModelAutoAdoptMinSites = 3

var trailingVersionPattern = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)*)$`)

type modelAdoptionRules struct {
	minSites                 int
	include, exclude, reject []modelAdoptionRule
	sites                    map[string]int
}

type modelAdoptionRule struct {
	pattern string
	version *modelVersionRule
	fold    bool
}

type modelVersionRule struct {
	family   string
	version  []uint64
	operator string
	fold     bool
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
		pattern := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if pattern == "" || strings.HasPrefix(pattern, "#") {
			continue
		}
		pattern, manual := strings.CutPrefix(pattern, "!")
		pattern, rejected := strings.CutPrefix(pattern, "-")
		pattern = strings.TrimSpace(pattern)
		if pattern == "" || len(pattern) > 200 {
			return rules, fmt.Errorf("model_auto_adopt_patterns line %d must contain a pattern of 1 to 200 bytes", lineNo+1)
		}
		if (manual || rejected) && strings.ContainsAny(pattern, "*?") && looksLikeSnapshotName(pattern) {
			return rules, fmt.Errorf("model_auto_adopt_patterns line %d: use an exact name for dated snapshots; wildcards cannot exclude published snapshots", lineNo+1)
		}
		rule := modelAdoptionRule{pattern: pattern}
		if strings.HasPrefix(pattern, "@icase:") {
			namePattern := strings.TrimPrefix(pattern, "@icase:")
			if manual || rejected {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: @icase requires an auto-adopt rule", lineNo+1)
			}
			if namePattern == "" || strings.HasPrefix(namePattern, "@") {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: @icase must be followed by a plain name pattern", lineNo+1)
			}
			rule = modelAdoptionRule{pattern: namePattern, fold: true}
		} else if strings.HasPrefix(pattern, "@icase@version") {
			versionRule, err := parseModelVersionRule(strings.TrimPrefix(pattern, "@icase"))
			if err != nil {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: %w", lineNo+1, err)
			}
			if manual || rejected {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: @icase requires an auto-adopt rule", lineNo+1)
			}
			versionRule.fold = true
			rule.version = &versionRule
		} else if strings.HasPrefix(pattern, "@version") {
			versionRule, err := parseModelVersionRule(pattern)
			if err != nil {
				return rules, fmt.Errorf("model_auto_adopt_patterns line %d: %w", lineNo+1, err)
			}
			rule.version = &versionRule
		}
		if rejected {
			rules.reject = append(rules.reject, rule)
		} else if manual {
			rules.exclude = append(rules.exclude, rule)
		} else {
			rules.include = append(rules.include, rule)
		}
	}
	return rules, nil
}

// A name such as gpt-6.3-20261201 is already advertised by the provider, while
// gpt-6.3 is usually only a moving alias. Rules that select the exact snapshot
// would therefore adopt stale releases; named aliases such as -latest remain valid.
func looksLikeSnapshotName(pattern string) bool {
	for _, token := range strings.FieldsFunc(pattern, func(char rune) bool {
		return char == '/' || char == ':' || char == ',' || char == '|'
	}) {
		token = strings.TrimLeft(token, "!@+")
		for index := 0; index < len(token); index++ {
			if token[index] < '2' || token[index] > '9' {
				continue
			}
			end := index
			for end < len(token) && isASCIIDigit(token[end]) {
				end++
			}
			if end-index >= 8 {
				return true
			}
			index = end
		}
	}
	return false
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
	decimal := trailingVersionPattern.FindStringSubmatchIndex(reference)
	if decimal == nil {
		return "", nil, false
	}
	start := decimal[2]
	family := reference[:start]
	if family == "" || strings.HasSuffix(family, ".") || strings.ContainsAny(family, "*?,") ||
		strings.ContainsAny(family, "|:;=") {
		return "", nil, false
	}
	hasFamily := false
	for _, char := range family {
		if (char < '0' || char > '9') && char != '.' {
			hasFamily = true
			break
		}
	}
	if !hasFamily || isASCIIDigit(family[len(family)-1]) {
		return "", nil, false
	}
	if family == "gpt" {
		family = "gpt-"
	}
	if family[0] == '-' {
		family = family[1:]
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
	if r.fold {
		model = strings.ToLower(model)
		return MatchModelPattern(strings.ToLower(r.pattern), model)
	}
	if r.version != nil {
		return r.version.matches(model)
	}
	return MatchModelPattern(r.pattern, model)
}

func (r modelVersionRule) matches(model string) bool {
	for _, match := range r.matchVersions(model) {
		suffix, version := match.suffix, match.version
		if strings.Contains(suffix, "-live-") || strings.HasSuffix(suffix, "-live") ||
			strings.Contains(suffix, "-realtime-") || strings.HasSuffix(suffix, "-realtime") {
			continue
		}
		if hasSpecializedVersionVariant(suffix, r.family) {
			continue
		}
		if compareVersion(version, r.version, r.operator) {
			return true
		}
	}
	return false
}

type modelVersionMatch struct {
	suffix  string
	version []uint64
}

func (r modelVersionRule) matchVersions(model string) []modelVersionMatch {
	family := r.family
	if r.fold {
		model = strings.ToLower(model)
		family = strings.ToLower(family)
	}
	candidates := []string{model, strings.ReplaceAll(model, "/", "-"), lastPathSegment(model)}
	if position := strings.Index(model, "/"); position >= 0 {
		candidates = append(candidates, strings.ReplaceAll(model[position+1:], "/", "-"))
	}
	var matches []modelVersionMatch
	for _, candidate := range candidates {
		for offset := 0; offset < len(candidate); {
			index := strings.Index(candidate[offset:], family)
			if index < 0 {
				break
			}
			start := offset + index
			if start == 0 || strings.ContainsRune("/:_-. ", rune(candidate[start-1])) {
				suffix := candidate[start+len(family):]
				if start == 0 && len(suffix) > 0 && (suffix[0] == '-' || suffix[0] == '_') {
					suffix = suffix[1:]
				}
				if version, ok := parseModelVersionPrefix(suffix, family); ok {
					matches = append(matches, modelVersionMatch{suffix: suffix, version: version})
				}
			}
			offset = start + 1
		}
	}
	return matches
}

func hasSpecializedVersionVariant(suffix, family string) bool {
	if hasVariantTag(suffix, "beam") || hasVariantTag(suffix, "vl") {
		return true
	}
	versionStart := 0
	if len(suffix) > 0 && (suffix[0] == '-' || suffix[0] == '_') {
		versionStart++
	}
	for versionStart < len(suffix) && (isASCIIDigit(suffix[versionStart]) || strings.ContainsRune(".-_", rune(suffix[versionStart]))) {
		versionStart++
	}
	if suffix[versionStart:] == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(family), "qwen") && (versionStart == len(suffix) || suffix[versionStart] != '-') {
		return false
	}
	for _, tag := range strings.FieldsFunc(suffix, func(char rune) bool {
		return char == '-' || char == '_' || char == '.' || char == '/' || char == ':'
	}) {
		switch strings.ToLower(tag) {
		case "image", "omni", "live", "realtime", "beam", "tts", "audio",
			"embed", "embedding", "rerank", "reranker", "ocr", "transcribe", "transcription":
			return true
		}
	}
	return false
}

func hasVariantTag(suffix, target string) bool {
	for _, tag := range strings.FieldsFunc(suffix, func(char rune) bool {
		return !(char >= 'a' && char <= 'z') && !(char >= 'A' && char <= 'Z') && !(char >= '0' && char <= '9')
	}) {
		if strings.EqualFold(tag, target) {
			return true
		}
	}
	return false
}

func lastPathSegment(model string) string {
	return model[strings.LastIndexAny(model, "/")+1:]
}

func parseModelVersionPrefix(model, family string) ([]uint64, bool) {
	start := 0
	if len(model) > 0 && (model[0] == '-' || model[0] == '_') {
		if !strings.HasSuffix(family, "-") {
			start++
		}
	}
	end := start
	for end < len(model) && isASCIIDigit(model[end]) {
		end++
	}
	if end == start {
		return nil, false
	}
	if end < len(model) && model[end] == '-' {
		dashEnd := end + 1
		for dashEnd < len(model) && model[dashEnd] == '-' {
			dashEnd++
		}
		if dashEnd == end+1 || dashEnd == len(model) || !isASCIIDigit(model[dashEnd]) {
			dashEnd = end
		}
		first := model[start:end]
		if first == "" {
			return nil, false
		}
		if dashEnd != end {
			firstStart := start
			firstEnd := end
			start = dashEnd
			end = start
			for end < len(model) && isASCIIDigit(model[end]) {
				end++
			}
			if end < len(model) && !strings.ContainsRune("-_/: ", rune(model[end])) {
				return nil, false
			}
			left, leftOK := parseDottedVersion(first)
			right, rightOK := parseDottedVersion(model[start:end])
			if leftOK && rightOK {
				return append(left, right...), true
			}
			start = firstStart
			end = firstEnd
		}
	}
	for end < len(model) && model[end] == '.' && end+1 < len(model) && isASCIIDigit(model[end+1]) {
		end++
		for end < len(model) && isASCIIDigit(model[end]) {
			end++
		}
	}
	if end < len(model) && model[end] == '.' {
		// 供应商常用 gpt-6.1-terra.20261201 这类发布代号；版本号后的小数标签不代表更高版本。
		return parseDottedVersion(model[start:end])
	}
	if end < len(model) && model[end] == '-' && end+1 < len(model) && !isASCIIDigit(model[end+1]) {
		tag := strings.SplitN(model[end+1:], "-", 2)[0]
		if len(tag) >= 8 {
			numbered := true
			for _, char := range tag {
				numbered = numbered && char >= '0' && char <= '9'
			}
			if numbered {
				return nil, false
			}
		}
		return parseDottedVersion(model[start:end])
	}
	if end < len(model) && !strings.ContainsRune("-_/: ", rune(model[end])) {
		return nil, false
	}
	return parseDottedVersion(model[start:end])
}

func compareVersion(left, right []uint64, operator string) bool {
	comparison := compareDottedVersions(left, right)
	switch operator {
	case ">=":
		return comparison >= 0
	case ">":
		return comparison > 0
	case "<=":
		return comparison <= 0
	case "<":
		return comparison < 0
	default:
		return false
	}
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

func (r modelAdoptionRules) isRejected(model string) bool {
	for _, pattern := range r.reject {
		if pattern.matches(model) {
			return true
		}
	}
	return false
}

// 手动确认优先于自动接入；拒绝规则最优先。上游返回的通配符也不能用来建立精确路由。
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

// 自动同步只额外接入未被手动确认或拒绝的模型。预览规则时不包含这种兜底。
func (r modelAdoptionRules) shouldAdopt(model, mode string) bool {
	if r.isRejected(model) {
		return false
	}
	if r.requiresReview(model) {
		return false
	}
	for _, pattern := range r.include {
		if pattern.matches(model) {
			return true
		}
	}
	return mode == domain.ModelSyncModeAuto || (r.minSites > 0 && r.sites[model] >= r.minSites)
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
