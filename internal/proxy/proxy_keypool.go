// Package proxy orchestrates routing, retries, upstream relay, and attempt logs.
package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/lan/meta-gateway/internal/domain"
	"github.com/lan/meta-gateway/internal/relay"
)

// upstreamKey is one entry of a channel's key pool: the plaintext secret to
// send, plus the credential row it came from. The id rides along so the attempt
// log can name the key that served the request ("cc #141") without ever
// storing the secret.
type upstreamKey struct {
	Secret       string
	CredentialID int64
}

// resolveAPIKeyPool builds the ordered list of plaintext API keys for a channel.
//
// The pool is the site's enabled pool-capable credentials — bound credential
// included — ordered by priority: keys sharing a priority form a tier, tiers
// are exhausted top-down, and inside a tier the starting key rotates
// (round-robin) so equal-priority keys share the traffic instead of pinning it
// on the first one.
//
// Credentials that cannot serve the requested model are skipped: a models_csv
// allowlist that does not cover it, or — when no explicit allowlist exists — a
// key whose recorded discovery set never listed it (empty model = no
// filtering). Brief upstream failures only demote a key within this channel;
// they never remove it from the pool or affect another channel sharing it.
//
// The discovered-set hint is best effort: when NOTHING claims the model (a
// renamed/aliased/custom name no key ever listed), the pool fails open with
// the model-blind selection — the explicit models_csv allowlists still apply.
// A wrong-group key just draws a missable 404 upstream and failover moves on;
// a hard credential error would misreport a naming problem as an auth one.
func (s *Service) resolveAPIKeyPool(channel domain.Channel, model string) ([]upstreamKey, error) {
	keys, err := s.filterAPIKeyPool(channel, model)
	if len(keys) > 0 {
		return keys, nil
	}
	if model != "" {
		// Nothing claimed the model: fail open with the model-blind pool.
		keys, err = s.filterAPIKeyPool(channel, "")
		if len(keys) > 0 {
			return keys, nil
		}
	}
	if err == nil {
		err = ErrCredential
	}
	return nil, err
}

func (s *Service) filterAPIKeyPool(channel domain.Channel, model string) ([]upstreamKey, error) {
	seen := make(map[int64]struct{})
	var usable []domain.Credential
	// Per-credential discovered model sets for the channel's site. nil means
	// "no sets loaded" (cache hit on empty site or lookup error): the naive
	// allowlist filter stays authoritative.
	var modelSets map[int64]map[string]struct{}
	if channel.SiteID != nil {
		modelSets, _ = s.db.Credential.ModelSetsBySite(*channel.SiteID)
	}

	appendCredential := func(credential *domain.Credential) {
		if credential == nil {
			return
		}
		if _, exists := seen[credential.ID]; exists {
			return
		}
		if credential.Status != domain.StatusEnabled || len(credential.SecretEnc) == 0 {
			return
		}
		// Bearer-style kinds only: api_key plus session/access_token (the
		// latter can 401 → refresh-retry through the check-in machinery).
		kind := strings.ToLower(strings.TrimSpace(credential.Kind))
		if kind != "api_key" && kind != "session" && kind != "access_token" {
			return
		}
		if !modelAllowedByKey(model, credential.ModelsCSV) {
			return
		}
		// A key without an explicit allowlist is only trusted for models it
		// has actually listed. modelSets is keyed by credential id; a missing
		// entry means no successful snapshot recorded sets for this key, so it
		// stays usable (the pool fallback preserves current behaviour).
		if strings.TrimSpace(credential.ModelsCSV) == "" && model != "" {
			if set, ok := modelSets[credential.ID]; ok && len(set) > 0 {
				if _, serves := set[model]; !serves {
					return
				}
			}
		}
		seen[credential.ID] = struct{}{}
		usable = append(usable, *credential)
	}

	if channel.CredentialID != nil {
		bound, err := s.db.Credential.GetByID(*channel.CredentialID)
		if err == nil {
			appendCredential(bound)
		}
	}
	if channel.SiteID != nil {
		pool, err := s.db.Credential.ListEnabledAPIKeysBySite(*channel.SiteID)
		if err != nil && len(usable) == 0 {
			return nil, ErrCredential
		}
		for index := range pool {
			appendCredential(&pool[index])
		}
	}
	return s.orderAndDecryptPool(usable, channel.ID)
}

// orderAndDecryptPool turns the usable credentials into the final try order:
// tiers by priority (highest first), rotating the starting key inside each tier
// so equal-priority keys share the load. Credentials whose secret cannot be
// decrypted are dropped silently — that is local key material, not an upstream
// signal — and an empty result is reported as an unavailable credential.
func (s *Service) orderAndDecryptPool(usable []domain.Credential, channelID int64) ([]upstreamKey, error) {
	sort.SliceStable(usable, func(i, j int) bool {
		if usable[i].Priority != usable[j].Priority {
			return usable[i].Priority > usable[j].Priority
		}
		return usable[i].ID < usable[j].ID
	})
	// One advance per resolution; every tier of this pool shares the offset.
	offset := s.keyPoolCursor.Add(1) - 1
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	keys := make([]upstreamKey, 0, len(usable))
	for start := 0; start < len(usable); {
		end := start
		for end < len(usable) && usable[end].Priority == usable[start].Priority {
			end++
		}
		tier := usable[start:end]
		var healthy, cooling []domain.Credential
		for _, credential := range tier {
			if s.upstreamKeyFailed(channelID, credential.ID, now) {
				cooling = append(cooling, credential)
			} else {
				healthy = append(healthy, credential)
			}
		}
		for _, group := range [][]domain.Credential{healthy, cooling} {
			shift := 0
			if len(group) > 1 {
				shift = int(offset % uint64(len(group)))
			}
			for index := range group {
				credential := group[(shift+index)%len(group)]
				plaintext, err := s.enc.Decrypt(string(credential.SecretEnc))
				if err != nil || len(plaintext) == 0 {
					continue
				}
				keys = append(keys, upstreamKey{Secret: string(plaintext), CredentialID: credential.ID})
			}
		}
		start = end
	}
	if len(keys) == 0 {
		return nil, ErrCredential
	}
	return keys, nil
}

// upstreamKeyFailed 返回 Key 是否仍处于短期失败窗口。
func (s *Service) upstreamKeyFailed(channelID, credentialID int64, now time.Time) bool {
	if channelID <= 0 || credentialID <= 0 {
		return false
	}
	key := upstreamKeyFailureKey{channelID: channelID, credentialID: credentialID}
	s.upstreamKeyMu.Lock()
	defer s.upstreamKeyMu.Unlock()
	failure, ok := s.upstreamKeyFailures[key]
	if !ok {
		return false
	}
	if !failure.Until.After(now) {
		delete(s.upstreamKeyFailures, key)
		return false
	}
	return true
}

// shouldDemoteUpstreamKey 判断这次失败是否该记到 Key 头上。
//
// 调用方自己断开、请求已过期、本地适配器报错，都不是上游 Key 的问题：
// 把它们也算进失败窗口，会让一个健康 Key 因为客户端取消被排到队尾。
// 只有真正打到上游之后才失败的请求才算（包括上游超时——那时 ctx 仍活着）。
func shouldDemoteUpstreamKey(ctx context.Context, result *relay.Result) bool {
	if result == nil || result.Err == nil {
		return false
	}
	if errors.Is(result.Err, errFirstByteTimeout) {
		return false
	}
	if isLocalFailure(result.Err) {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(result.Err, context.Canceled) {
		return false
	}
	return true
}

// markUpstreamKeyFailure 把失败 Key 暂时排到同优先级末尾，窗口最多一分钟。
func (s *Service) markUpstreamKeyFailure(channelID, credentialID int64) {
	if channelID <= 0 || credentialID <= 0 {
		return
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	s.upstreamKeyMu.Lock()
	defer s.upstreamKeyMu.Unlock()
	if s.upstreamKeyFailures == nil {
		s.upstreamKeyFailures = make(map[upstreamKeyFailureKey]upstreamKeyFailure)
	}
	for key, failure := range s.upstreamKeyFailures {
		if !failure.Until.After(now) {
			delete(s.upstreamKeyFailures, key)
		}
	}
	key := upstreamKeyFailureKey{channelID: channelID, credentialID: credentialID}
	failure := s.upstreamKeyFailures[key]
	failure.Streak++
	delay := 15 * time.Second
	if failure.Streak > 1 {
		delay = time.Minute
	}
	failure.Until = now.Add(delay)
	if _, exists := s.upstreamKeyFailures[key]; !exists && len(s.upstreamKeyFailures) >= 4096 {
		var oldest upstreamKeyFailureKey
		var oldestUntil time.Time
		for candidate, state := range s.upstreamKeyFailures {
			if oldestUntil.IsZero() || state.Until.Before(oldestUntil) {
				oldest, oldestUntil = candidate, state.Until
			}
		}
		delete(s.upstreamKeyFailures, oldest)
	}
	s.upstreamKeyFailures[key] = failure
}

// clearUpstreamKeyFailure 在成功请求后恢复 Key 的正常轮转。
func (s *Service) clearUpstreamKeyFailure(channelID, credentialID int64) {
	if channelID <= 0 || credentialID <= 0 {
		return
	}
	s.upstreamKeyMu.Lock()
	delete(s.upstreamKeyFailures, upstreamKeyFailureKey{channelID: channelID, credentialID: credentialID})
	s.upstreamKeyMu.Unlock()
}

// modelAllowedByKey reports whether a key's model allowlist (models_csv)
// permits serving the model. Empty allowlist = all models; entries support
// "*" suffix wildcards ("gpt-4*" matches "gpt-4o"). An empty model skips
// filtering entirely.
func modelAllowedByKey(model, modelsCSV string) bool {
	if strings.TrimSpace(model) == "" || strings.TrimSpace(modelsCSV) == "" {
		return true
	}
	for _, part := range strings.Split(modelsCSV, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasSuffix(part, "*") {
			if strings.HasPrefix(model, strings.TrimSuffix(part, "*")) {
				return true
			}
		} else if part == model {
			return true
		}
	}
	return false
}

// keyFingerprint hashes an upstream api key so the in-memory failure tables
// never hold (or log) the plaintext secret.
func keyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}
