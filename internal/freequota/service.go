// Package freequota fetches and caches the public FreeTokens-Daily inventory.
package freequota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultSourceURL = "https://raw.githubusercontent.com/L0NE-6/FreeTokens-Daily/main/inventory.json"
	defaultTTL       = 30 * time.Minute
	maxResponseBytes = 4 << 20
	maxItems         = 500
)

// Inventory is the public snapshot shape published by FreeTokens-Daily.
type Inventory struct {
	Source        string         `json:"source"`
	SourceBytes   int            `json:"source_bytes"`
	Count         int            `json:"count"`
	CoverageCount map[string]int `json:"coverage_counts"`
	Items         []Item         `json:"items"`
}

// Item is one public offer. Optional fields stay empty when the source omits
// them; Balbo does not infer a missing date or eligibility from another field.
type Item struct {
	Index          int    `json:"index"`
	Section        string `json:"section"`
	Title          string `json:"title"`
	Provider       string `json:"provider"`
	Amount         string `json:"amount"`
	How            string `json:"how"`
	UsableFor      string `json:"usable_for"`
	Threshold      string `json:"threshold"`
	Expiry         string `json:"expiry"`
	Deadline       string `json:"deadline"`
	VerifiedAt     string `json:"verified_at"`
	URL            string `json:"url"`
	Coverage       string `json:"coverage"`
	CoverageTarget string `json:"coverage_target"`
}

// Service keeps a bounded, expiring in-memory snapshot. The inventory is
// informational and is never executed or written into the gateway database.
type Service struct {
	client    *http.Client
	sourceURL string
	ttl       time.Duration
	now       func() time.Time

	mu        sync.Mutex
	inventory *Inventory
	fetchedAt time.Time
}

// NewService creates the remote inventory reader with an explicit HTTP client.
func NewService(client *http.Client) *Service {
	if client == nil {
		client = http.DefaultClient
	}
	return &Service{
		client:    client,
		sourceURL: defaultSourceURL,
		ttl:       defaultTTL,
		now:       time.Now,
	}
}

// Get returns the cached inventory until ttl expires. refresh bypasses the
// cache, while failures leave no partially decoded snapshot behind.
func (s *Service) Get(ctx context.Context, refresh bool) (*Inventory, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if !refresh && s.inventory != nil && now.Before(s.fetchedAt.Add(s.ttl)) {
		return cloneInventory(s.inventory), s.fetchedAt, nil
	}

	requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, s.sourceURL, nil)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("free quota source request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Balbo-FreeQuota/1")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("free quota source fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, time.Time{}, fmt.Errorf("free quota source returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("free quota source read: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, time.Time{}, errors.New("free quota source response is too large")
	}

	var next Inventory
	if err := json.Unmarshal(body, &next); err != nil {
		return nil, time.Time{}, fmt.Errorf("free quota source JSON: %w", err)
	}
	if err := validateInventory(&next); err != nil {
		return nil, time.Time{}, err
	}
	s.inventory = &next
	s.fetchedAt = now.UTC()
	return cloneInventory(&next), s.fetchedAt, nil
}

// validateInventory rejects a successful HTTP response that is not a complete
// inventory document. This keeps a vendor error page or truncated response from
// replacing a previously cached snapshot.
func validateInventory(inv *Inventory) error {
	if inv.Count <= 0 || inv.Count > maxItems || len(inv.Items) != inv.Count {
		return fmt.Errorf("free quota inventory count is invalid: count=%d items=%d", inv.Count, len(inv.Items))
	}
	if strings.TrimSpace(inv.Source) == "" {
		return errors.New("free quota inventory source is empty")
	}
	for index, item := range inv.Items {
		if item.Index <= 0 || strings.TrimSpace(item.Title) == "" || strings.TrimSpace(item.Provider) == "" {
			return fmt.Errorf("free quota item %d is incomplete", index+1)
		}
		if strings.TrimSpace(item.Coverage) == "" {
			return fmt.Errorf("free quota item %d has no coverage category", item.Index)
		}
		for previous := 0; previous < index; previous++ {
			if inv.Items[previous].Index == item.Index {
				return fmt.Errorf("free quota item index %d is duplicated", item.Index)
			}
		}
	}
	return nil
}

// cloneInventory prevents callers from mutating the cached document.
func cloneInventory(inv *Inventory) *Inventory {
	if inv == nil {
		return nil
	}
	copy := *inv
	copy.Items = append([]Item(nil), inv.Items...)
	if inv.CoverageCount != nil {
		copy.CoverageCount = make(map[string]int, len(inv.CoverageCount))
		for key, value := range inv.CoverageCount {
			copy.CoverageCount[key] = value
		}
	}
	return &copy
}
