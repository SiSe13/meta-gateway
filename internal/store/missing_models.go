package store

import (
	"fmt"
	"strings"

	"github.com/lan/balbo/internal/domain"
)

// MissingModel is a model a channel exposes (via its models_csv or the
// discovery snapshot) that no enabled route covers — traffic for it would
// 404/refuse because routing cannot resolve it.
type MissingModel struct {
	Model       string `json:"model"`
	ChannelID   int64  `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Source      string `json:"source"` // "models_csv" | "discovered"
}

// MissingModels returns the set of channel-exposed models not covered by any
// enabled route (exact match or wildcard). Models.csv and the discovery
// snapshot are unioned per channel; a model is only reported once per
// channel. Empty channels/models.csv are ignored.
func (s *DB) MissingModels() ([]MissingModel, error) {
	rules, err := readModelAdoptionRules(s.DB)
	if err != nil {
		return nil, err
	}
	channels, err := s.Channel.List()
	if err != nil {
		return nil, fmt.Errorf("missing models channels: %w", err)
	}
	discovered, err := s.DiscoveredModel.List(nil)
	if err != nil {
		return nil, fmt.Errorf("missing models discovery: %w", err)
	}
	routes, err := s.Route.ListEnabledPatterns()
	if err != nil {
		return nil, fmt.Errorf("missing models routes: %w", err)
	}

	covered := func(model string) bool {
		for _, pattern := range routes {
			if MatchModelPattern(pattern, model) {
				return true
			}
		}
		return false
	}

	out := make([]MissingModel, 0, 16)
	seen := map[string]struct{}{}
	add := func(channelID int64, name, model, source string) {
		key := fmt.Sprintf("%d|%s", channelID, model)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		if rules.requiresReview(model) || rules.isRejected(model) || covered(model) {
			return
		}
		out = append(out, MissingModel{Model: model, ChannelID: channelID, ChannelName: name, Source: source})
	}
	for _, channel := range channels {
		// 只有全量自动同步承诺为每个候选建立路由。
		if channel.ModelSyncMode != domain.ModelSyncModeAuto {
			continue
		}
		for _, model := range splitCSV(channel.ModelsCSV) {
			add(channel.ID, channel.Name, model, "models_csv")
		}
	}
	for _, model := range discovered {
		if channelSelective(channels, model.ChannelID) {
			continue
		}
		add(model.ChannelID, "", model.ModelName, "discovered")
	}
	return out, nil
}

// AutoSyncModelNames 提供无启用路由时的候选兜底，手动确认项不能出现在下游目录。
func (s *ChannelStore) AutoSyncModelNames() ([]string, error) {
	rules, err := readModelAdoptionRules(s.db)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT models_csv FROM channels c WHERE c.status='enabled' AND c.model_sync_mode='auto'
		AND (c.site_id IS NULL OR EXISTS(SELECT 1 FROM sites WHERE id=c.site_id AND status='enabled')) ORDER BY c.priority,c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var csv string
		if err := rows.Scan(&csv); err != nil {
			return nil, err
		}
		for _, name := range splitCSV(csv) {
			if !rules.requiresReview(name) && !rules.isRejected(name) {
				names = append(names, name)
			}
		}
	}
	return names, rows.Err()
}

func channelSelective(channels []domain.Channel, id int64) bool {
	for _, channel := range channels {
		if channel.ID == id {
			return channel.ModelSyncMode != domain.ModelSyncModeAuto
		}
	}
	return false
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
