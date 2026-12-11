package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lan/balbo/internal/routing"
)

func TestStickyStatsRedactsSessionIdentifiers(t *testing.T) {
	const sessionID = "private-customer-session"
	sticky := routing.NewStickyStore(time.Minute, nil)
	sticky.Bind(sessionID, 7, time.Now())
	handler := NewAdminHandler(nil, nil, nil, sticky, nil, nil)

	response := httptest.NewRecorder()
	handler.stickyStats(response, httptest.NewRequest("GET", "/admin/sticky", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if strings.Contains(response.Body.String(), sessionID) {
		t.Fatalf("sticky endpoint exposed the raw session identifier: %s", response.Body.String())
	}

	var body struct {
		Entries []routing.StickyEntrySnapshot `json:"entries"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Entries) != 1 || body.Entries[0].Key == "" {
		t.Fatalf("unexpected sticky entries: %+v", body.Entries)
	}
}
