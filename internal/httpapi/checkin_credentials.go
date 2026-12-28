package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lan/balbo/internal/adapters"
)

// checkinCredentialView is the operator-facing row for one schedulable
// credential. It deliberately carries the site and latest run, so the console
// can explain a task without joining a channel row and a credential list.
type checkinCredentialView struct {
	CredentialID     int64      `json:"credential_id"`
	SiteID           int64      `json:"site_id"`
	SiteName         string     `json:"site_name"`
	SiteBaseURL      string     `json:"site_base_url"`
	SitePlatform     string     `json:"site_platform"`
	Kind             string     `json:"kind"`
	AuthMode         string     `json:"auth_mode,omitempty"`
	Status           string     `json:"status"`
	CheckinEnabled   bool       `json:"checkin_enabled"`
	CheckinSupported bool       `json:"checkin_supported"`
	NeedsPlatformID  bool       `json:"needs_platform_user_id"`
	HasPlatformID    bool       `json:"has_platform_user_id"`
	HasCredential    bool       `json:"has_credential"`
	CredentialReady  bool       `json:"credential_ready"`
	RequiredField    string     `json:"required_field,omitempty"`
	LastRunAt        *time.Time `json:"last_run_at,omitempty"`
	LastRunStatus    string     `json:"last_run_status,omitempty"`
	LastRunCategory  string     `json:"last_run_category,omitempty"`
}

// listCheckinCredentials returns every account credential that could become a
// check-in task, including disabled ones. API keys and passwords are excluded
// because they cannot be check-in credentials.
func (h *CheckinHandler) listCheckinCredentials(w http.ResponseWriter, r *http.Request) {
	sites, err := h.db.Site.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list sites")
		return
	}
	result := make([]checkinCredentialView, 0)
	for _, site := range sites {
		credentials, listErr := h.db.Credential.ListBySite(site.ID)
		if listErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to list check-in credentials")
			return
		}
		profile := adapters.SiteProfileFor("", site.Platform)
		for _, credential := range credentials {
			kind := strings.ToLower(strings.TrimSpace(credential.Kind))
			if kind != "session" && kind != "access_token" {
				continue
			}
			platformType := adapters.CanonicalPlatform(site.Platform)
			view := checkinCredentialView{
				CredentialID:     credential.ID,
				SiteID:           site.ID,
				SiteName:         site.Name,
				SiteBaseURL:      site.BaseURL,
				SitePlatform:     site.Platform,
				Kind:             kind,
				AuthMode:         credential.AuthMode,
				Status:           credential.Status,
				CheckinEnabled:   credential.CheckinEnabled,
				CheckinSupported: profile.Checkin,
				// One-API shares the New-API family but does not send a user-id
				// header (Registry registers its adapter with userHeader=false).
				NeedsPlatformID: profile.Checkin &&
					profile.Family == adapters.FamilyNewAPI &&
					platformType != "one-api",
				HasCredential: len(credential.SecretEnc) > 0 || len(credential.CookieEnc) > 0,
			}
			if platformType == "sub2api" {
				view.CredentialReady = len(credential.SecretEnc) > 0 &&
					strings.EqualFold(credential.Kind, "access_token") &&
					(strings.TrimSpace(credential.AuthMode) == "" || strings.EqualFold(credential.AuthMode, "access_token"))
				view.RequiredField = "access_token"
			} else {
				view.CredentialReady = view.HasCredential
			}
			meta := parseCredentialMeta(credential.MetaJSON)
			view.HasPlatformID = meta.PlatformUserID > 0
			result = append(result, view)
		}
	}

	// One bounded query per credential avoids the global 500-row history cap:
	// a quiet credential must remain "never ran" only when it truly has no row.
	if latest, logErr := h.db.CheckinLog.LatestByCredential(); logErr == nil {
		for index := range result {
			if log, ok := latest[result[index].CredentialID]; ok {
				ranAt := log.RanAt
				result[index].LastRunAt = &ranAt
				result[index].LastRunStatus = log.Status
				result[index].LastRunCategory = log.Category
			}
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].CheckinEnabled != result[j].CheckinEnabled {
			return result[i].CheckinEnabled
		}
		if result[i].SiteName != result[j].SiteName {
			return result[i].SiteName < result[j].SiteName
		}
		return result[i].CredentialID < result[j].CredentialID
	})
	writeJSON(w, http.StatusOK, result)
}

// parseCredentialMeta is intentionally narrow: it only extracts the non-secret
// identity fields needed by the task list. It accepts both bare numbers and
// numeric strings, matching check-in execution and credential normalization.
func parseCredentialMeta(raw string) struct {
	PlatformUserID int64
} {
	var out struct {
		PlatformUserID int64
	}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.UseNumber()
	var meta struct {
		PlatformUserID *any `json:"platform_user_id"`
	}
	if decoder.Decode(&meta) != nil || meta.PlatformUserID == nil {
		return out
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return out
	}
	if id, ok := adapters.CoercePlatformUserID(*meta.PlatformUserID); ok {
		out.PlatformUserID = id
	}
	return out
}
