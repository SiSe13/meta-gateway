package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lan/balbo/internal/routing"
)

func TestDecisionSnapshotDoesNotPersistSessionKey(t *testing.T) {
	decision := routing.Decision{
		Explanation: routing.Explanation{
			Model:      "model",
			SessionKey: "member:4:key:9:private-session",
			StickyHit:  true,
		},
	}
	payload, err := json.Marshal(decisionSnapshotPayload{
		Explanation: decisionSnapshotExplanation(decision),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "private-session") || strings.Contains(string(payload), `"session_key"`) {
		t.Fatalf("decision snapshot contains raw session data: %s", payload)
	}
	if !strings.Contains(string(payload), `"sticky_hit":true`) {
		t.Fatalf("redaction removed useful routing explanation: %s", payload)
	}
}
