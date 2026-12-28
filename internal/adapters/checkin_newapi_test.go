package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestNewAPICheckinRunsStatusClaimReadback(t *testing.T) {
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
			if claimed {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":true,"total_checkins":1}}}`)
			} else {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":false}}}`)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/pow/challenge":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_awarded":1250}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewNewAPICheckinAdapter("new-api", server.Client(), true)
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, evidence, err := adapter.
		CheckinWithEvidence(context.Background(), CheckinInput{BaseURL: server.URL, Secret: "token", PlatformUserID: 42})
	if err != nil || result.Outcome != CheckinSuccess || result.Category != "checked_in" ||
		result.Reward != "1250" || !evidence.Verified || !evidence.ClaimSent {
		t.Fatalf("result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}

func TestNewAPICheckinReadsBackAfterConflictAlreadyChecked(t *testing.T) {
	claimed := false
	postSeen := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
			checked := claimed
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":`+
				strconv.FormatBool(checked)+`}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/pow/challenge":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
			postSeen = true
			claimed = true
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"success":false,"message":"今日已签到"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewNewAPICheckinAdapter("new-api", server.Client(), true)
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, evidence, err := adapter.CheckinWithEvidence(t.Context(), CheckinInput{
		BaseURL: server.URL, Secret: "token", PlatformUserID: 42,
	})
	if err != nil || !postSeen || result.Outcome != CheckinSuccess ||
		result.Category != "already_checked_in" || !evidence.Verified {
		t.Fatalf("result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}

func TestNewAPICheckinDoesNotAcceptClaimWithoutReadback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/checkin":
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":false}}}`)
				return
			}
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_awarded":1250}}`)
		case "/api/user/pow/challenge":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewNewAPICheckinAdapter("new-api", server.Client(), true)
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, evidence, err := adapter.
		CheckinWithEvidence(context.Background(), CheckinInput{BaseURL: server.URL, Secret: "token", PlatformUserID: 42})
	var checkinErr *CheckinError
	if result.Outcome != "" || !evidence.ClaimSent || !errors.As(err, &checkinErr) || checkinErr.Kind != ErrorUnconfirmed {
		t.Fatalf("result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}

func TestNewAPICheckinRejectsClaimWithoutReward(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/checkin":
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":false}}}`)
				return
			}
			_, _ = io.WriteString(w, `{"success":true,"data":{}}`)
		case "/api/user/pow/challenge":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewNewAPICheckinAdapter("new-api", server.Client(), true)
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	_, _, err := adapter.
		CheckinWithEvidence(t.Context(), CheckinInput{BaseURL: server.URL, Secret: "token", PlatformUserID: 42})
	var checkinErr *CheckinError
	if !errors.As(err, &checkinErr) || checkinErr.Kind != ErrorUnconfirmed {
		t.Fatalf("err=%v, want unconfirmed", err)
	}
}

func TestNewAPICheckinSkipsHTMLPowChallenge(t *testing.T) {
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
			checked := claimed
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"stats":{"checked_in_today":`+
				strconv.FormatBool(checked)+`}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/pow/challenge":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><body><div id="app"></div></body></html>`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_awarded":7}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewNewAPICheckinAdapter("new-api", server.Client(), true)
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, evidence, err := adapter.
		CheckinWithEvidence(context.Background(), CheckinInput{BaseURL: server.URL, Secret: "token", PlatformUserID: 42})
	if err != nil || result.Outcome != CheckinSuccess || result.Category != "checked_in" ||
		result.Reward != "7" || !evidence.Verified || !evidence.ClaimSent {
		t.Fatalf("result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}

func TestNewAPICheckinFallsBackToLegacyJSONWhenStatusIsUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/user/pow/challenge" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"success":true,"data":{"reward":2}}`)
	}))
	defer server.Close()

	result, err := NewNewAPICheckinAdapter("one-api", server.Client(), false).
		Checkin(t.Context(), CheckinInput{BaseURL: server.URL, Secret: "token"})
	var checkinErr *CheckinError
	if result.Outcome == CheckinSuccess || !errors.As(err, &checkinErr) ||
		checkinErr.Kind != ErrorUnconfirmed || checkinErr.Category != "legacy_unconfirmed" {
		t.Fatalf("legacy unconfirmed result=%+v err=%v", result, err)
	}
}

func TestNewAPICheckinFallsBackToLegacyJSONWhenStatusReturnsHTML(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><body><div id="app"></div></body></html>`)
			return
		}
		_, _ = io.WriteString(w, `{"success":true,"data":{"reward":3}}`)
	}))
	defer server.Close()

	result, err := NewNewAPICheckinAdapter("one-api", server.Client(), false).
		Checkin(t.Context(), CheckinInput{BaseURL: server.URL, Secret: "token"})
	var checkinErr *CheckinError
	if result.Outcome == CheckinSuccess || !errors.As(err, &checkinErr) ||
		checkinErr.Kind != ErrorUnconfirmed || checkinErr.Category != "legacy_unconfirmed" {
		t.Fatalf("legacy unconfirmed result=%+v err=%v", result, err)
	}
}

func TestNewAPIInactiveMessageDoesNotTreatAccountDisableAsCheckinDisable(t *testing.T) {
	if isInactiveMessage("account disabled by administrator") {
		t.Fatal("an account-level disable must remain a failure, not a check-in skip")
	}
	for _, message := range []string{
		"check-in disabled",
		"Checkin is not enabled",
		"check-in feature is disabled",
		"签到未开启",
		"签到功能未启用",
	} {
		if !isInactiveMessage(message) {
			t.Fatalf("check-in disabled message %q was not recognized", message)
		}
	}
}

func TestNewAPICheckinPropagatesRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"success":false,"message":"rate limited"}`)
	}))
	defer server.Close()

	_, _, err := NewNewAPICheckinAdapter("new-api", server.Client(), true).
		CheckinWithEvidence(t.Context(), CheckinInput{BaseURL: server.URL, Secret: "token", PlatformUserID: 42})
	var checkinErr *CheckinError
	if !errors.As(err, &checkinErr) || checkinErr.RetryAfter != 7*time.Second {
		t.Fatalf("retry-after error=%+v err=%v", checkinErr, err)
	}
}
