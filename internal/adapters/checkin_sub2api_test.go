package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSub2APICheckinUsesBearerAndBrowserContext(t *testing.T) {
	var gotMethod, gotPath, gotAuthorization, gotCookie, gotOrigin, gotReferer, gotUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuthorization = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotUserAgent = r.Header.Get("User-Agent")
		_, _ = io.WriteString(w, `{"success":true}`)
	}))
	defer server.Close()

	result, err := NewSub2APICheckinAdapter(server.Client()).Checkin(context.Background(), CheckinInput{
		BaseURL:        server.URL,
		Secret:         "private-access-token",
		Cookie:         "must-not-be-sent",
		PlatformUserID: 42,
	})
	if err != nil || result.Outcome != CheckinSuccess {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/checkin" {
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

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/user/checkin" {
			t.Errorf("path=%q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	}))
	defer server.Close()
	_, err = NewSub2APICheckinAdapter(server.Client()).Checkin(context.Background(), CheckinInput{
		BaseURL: server.URL, Secret: "token", CheckinPath: "/api/v1/user/checkin",
	})
	if err != nil {
		t.Fatal(err)
	}
}
