package main

import (
	"net/http/httptest"
	"testing"

	"github.com/lan/balbo/internal/adapters"
)

// 使用实际适配器验证首次签到回读成功，再次查询不会重复领取。
func TestNewAPICheckinReadback(t *testing.T) {
	server := httptest.NewServer(newMockHandler())
	defer server.Close()
	adapter := adapters.NewNewAPICheckinAdapter("new-api", server.Client(), true)
	input := adapters.CheckinInput{BaseURL: server.URL + "/ok", Secret: secret, PlatformUserID: 42}
	result, evidence, err := adapter.CheckinWithEvidence(t.Context(), input)
	if err != nil || !evidence.ClaimSent || !evidence.Verified || result.Outcome != adapters.CheckinSuccess || result.Reward != "7" {
		t.Fatalf("first check-in: result=%+v evidence=%+v err=%v", result, evidence, err)
	}
	result, evidence, err = adapter.CheckinWithEvidence(t.Context(), input)
	if err != nil || evidence.ClaimSent || !evidence.Verified || result.Category != "already_checked_in" {
		t.Fatalf("repeat check-in: result=%+v evidence=%+v err=%v", result, evidence, err)
	}
}
