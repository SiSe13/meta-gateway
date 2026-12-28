package checkin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/webhook"
)

func TestScheduledCheckinAlertsUnconfirmedResult(t *testing.T) {
	var calls atomic.Int32
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	service := New(nil, nil, nil)
	service.SetNotifier(webhook.New(server.URL, 0))
	if !service.notifyScheduledCheckinFailure(t.Context(), "Demo", SourceScheduled, StatusUnconfirmed, "unconfirmed", "readback failed") {
		t.Fatal("unconfirmed scheduled result must send an alert")
	}
	if calls.Load() != 1 || !strings.Contains(body, "签到待确认") || !strings.Contains(body, "Demo") {
		t.Fatalf("calls=%d body=%q", calls.Load(), body)
	}

	if service.notifyScheduledCheckinFailure(t.Context(), "Demo", SourceManual, StatusFailed, "invalid_payload", "manual run") {
		t.Fatal("manual check-in must not send a scheduled alert")
	}
}

func TestNormalizeAdapterErrorPreservesLegacyUnconfirmed(t *testing.T) {
	status, category, message := normalizeAdapterError(&adapters.CheckinError{
		Kind:     adapters.ErrorUnconfirmed,
		Category: "legacy_unconfirmed",
		Message:  "no status endpoint",
	})
	if status != StatusUnconfirmed || category != "legacy_unconfirmed" || message != "no status endpoint" {
		t.Fatalf("status=%q category=%q message=%q", status, category, message)
	}

	status, category, _ = normalizeAdapterError(&adapters.CheckinError{
		Kind:    adapters.ErrorUnconfirmed,
		Message: "readback failed",
	})
	if status != StatusUnconfirmed || category != "unconfirmed" {
		t.Fatalf("status=%q category=%q", status, category)
	}
}
