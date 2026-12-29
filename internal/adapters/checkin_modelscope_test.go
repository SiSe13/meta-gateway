package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestModelScopeCheckinConfirmsDailyEarn(t *testing.T) {
	var loggedIn bool
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "m_session_id=ms-token" || r.Header.Get("Authorization") != "Bearer ms-token" {
			t.Fatalf("cookie=%q authorization=%q", r.Header.Get("Cookie"), r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case modelScopeLoginInfoPath:
			loggedIn = true
			_, _ = io.WriteString(w, `{"success":true,"data":{"NickName":"demo"}}`)
		case modelScopeTransactionsPath:
			if !loggedIn {
				t.Fatal("transactions queried before login")
			}
			day := now.In(time.FixedZone("CST", 8*60*60)).Format("2006-01-02")
			_, _ = io.WriteString(w, `{"success":true,"data":{"records":[{"type":"EARN","rule_key":"daily_active","gmt_created":"`+day+`T08:00:00+08:00","total_amount":200}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewModelScopeCheckinAdapter(server.Client())
	adapter.now = func() time.Time { return now }
	result, evidence, err := adapter.CheckinWithEvidence(context.Background(), CheckinInput{
		BaseURL: server.URL, Secret: "ms-token",
	})
	if err != nil || result.Outcome != CheckinSuccess || result.Reward != "200" || !evidence.Verified {
		t.Fatalf("result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}

func TestModelScopeCheckinRequiresDailyLedgerConfirmation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelScopeLoginInfoPath:
			_, _ = io.WriteString(w, `{"success":true,"data":{"NickName":"demo"}}`)
		case modelScopeTransactionsPath:
			_, _ = io.WriteString(w, `{"success":true,"data":{"records":[]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewModelScopeCheckinAdapter(server.Client())
	adapter.now = func() time.Time { return time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC) }
	_, _, err := adapter.CheckinWithEvidence(context.Background(), CheckinInput{
		BaseURL: server.URL, Secret: "ms-token",
	})
	var checkinErr *CheckinError
	if !errors.As(err, &checkinErr) || checkinErr.Kind != ErrorUnconfirmed {
		t.Fatalf("err=%v, want unconfirmed", err)
	}
}
