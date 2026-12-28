package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSub2APICheckinUsesBearerAndBrowserContext(t *testing.T) {
	var gotMethod, gotPath, gotAuthorization, gotCookie, gotOrigin, gotReferer, gotUserAgent string
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/redeem/checkin/status":
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuthorization = r.Header.Get("Authorization")
			gotCookie = r.Header.Get("Cookie")
			gotOrigin = r.Header.Get("Origin")
			gotReferer = r.Header.Get("Referer")
			gotUserAgent = r.Header.Get("User-Agent")
			if claimed {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":true,"reward_amount":"5"}}`)
			} else {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":false,"reward_amount":"5"}}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/redeem/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5","new_balance":"10","checked_in_at":"2026-12-25T00:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, err := adapter.Checkin(context.Background(), CheckinInput{
		BaseURL:        server.URL,
		Secret:         "private-access-token",
		Cookie:         "must-not-be-sent",
		PlatformUserID: 42,
	})
	if err != nil || result.Outcome != CheckinSuccess {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/v1/redeem/checkin/status" {
		t.Fatalf("request=%s %s", gotMethod, gotPath)
	}
	if gotAuthorization != "Bearer private-access-token" || gotCookie != "" {
		t.Fatalf("auth=%q cookie=%q", gotAuthorization, gotCookie)
	}
	if gotOrigin != server.URL || gotReferer != server.URL+"/checkin/?user_id=42" {
		t.Fatalf("origin=%q referer=%q", gotOrigin, gotReferer)
	}
	if gotUserAgent != defaultCheckinUserAgent {
		t.Fatalf("user-agent=%q", gotUserAgent)
	}
}

func TestSub2APICheckinHonorsConfiguredPathAndNeedsAccessToken(t *testing.T) {
	adapter := NewSub2APICheckinAdapter(http.DefaultClient)
	_, err := adapter.Checkin(context.Background(), CheckinInput{
		BaseURL: "https://sub2api.example", Cookie: "session-cookie",
	})
	var checkinErr *CheckinError
	if !errors.As(err, &checkinErr) || !strings.Contains(checkinErr.Message, "requires a user access token") {
		t.Fatalf("cookie-only check-in error=%v", err)
	}

	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/redeem/checkin/status":
			if claimed {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":true}}`)
			} else {
				_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":false}}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/user/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5","new_balance":"10","checked_in_at":"2026-12-25T00:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	adapter = NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	_, err = adapter.Checkin(context.Background(), CheckinInput{
		BaseURL: server.URL, Secret: "token", CheckinPath: "/api/v1/user/checkin",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSub2APICheckinFallsBackToLegacyPathWhenStatusIsMissing(t *testing.T) {
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/checkin":
			if claimed {
				_, _ = io.WriteString(w, `{"success":true,"data":{"checked_in":true,"reward":3}}`)
			} else {
				_, _ = io.WriteString(w, `{"success":true,"data":{"checked_in":false,"reward":0}}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5","new_balance":"10","checked_in_at":"2026-12-25T00:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, err := adapter.Checkin(t.Context(), CheckinInput{
		BaseURL: server.URL, Secret: "token",
	})
	if err != nil || result.Category != "checked_in" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSub2APICheckinFallsBackToLegacyPathWhenStatusReturnsHTML(t *testing.T) {
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/redeem/checkin/status":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<!doctype html><html><body><div id="app"></div></body></html>`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/checkin":
			if claimed {
				_, _ = io.WriteString(w, `{"success":true,"data":{"checked_in":true,"reward":3}}`)
			} else {
				_, _ = io.WriteString(w, `{"success":true,"data":{"checked_in":false,"reward":0}}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5","new_balance":"10","checked_in_at":"2026-12-25T00:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, err := adapter.Checkin(t.Context(), CheckinInput{
		BaseURL: server.URL, Secret: "token",
	})
	if err != nil || result.Category != "checked_in" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSub2APICheckinRequiresStatusReadback(t *testing.T) {
	claimed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/redeem/checkin/status":
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":false}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/redeem/checkin":
			claimed = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5","new_balance":"10","checked_in_at":"2026-12-25T00:00:00Z"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	result, err := adapter.Checkin(t.Context(), CheckinInput{
		BaseURL: server.URL, Secret: "token",
	})
	var checkinErr *CheckinError
	if !claimed || result.Outcome != "" || !errors.As(err, &checkinErr) || checkinErr.Kind != ErrorUnconfirmed {
		t.Fatalf("claimed=%t result=%+v err=%v", claimed, result, err)
	}
}

func TestSub2APICheckinRejectsIncompleteClaimReceipt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/redeem/checkin/status":
			_, _ = io.WriteString(w, `{"success":true,"data":{"enabled":true,"checked_in_today":false}}`)
		case "/api/v1/redeem/checkin":
			_, _ = io.WriteString(w, `{"success":true,"data":{"reward_amount":"5"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewSub2APICheckinAdapter(server.Client())
	adapter.wait = func(context.Context, time.Duration) error { return nil }
	_, _, err := adapter.CheckinWithEvidence(t.Context(), CheckinInput{
		BaseURL: server.URL, Secret: "token",
	})
	var checkinErr *CheckinError
	if !errors.As(err, &checkinErr) || checkinErr.Kind != ErrorUnconfirmed {
		t.Fatalf("err=%v, want unconfirmed", err)
	}
}
