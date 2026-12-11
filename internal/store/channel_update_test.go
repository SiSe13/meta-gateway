package store_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/lan/balbo/internal/domain"
)

func TestChannelPatchPreservesConcurrentOmittedFields(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{
		Name: "channel", BaseURL: "https://api.example.com", ModelsCSV: "old-model",
		Status: domain.StatusEnabled, Priority: 3, Weight: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "model", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	memberID, err := db.RouteMember.Create(&domain.RouteMember{
		RouteID: routeID, ChannelID: channelID, Priority: 77, Weight: 88,
		Enabled: true, Auto: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := db.Channel.GetByID(channelID)
	if err != nil || stale == nil {
		t.Fatalf("get channel: channel=%+v err=%v", stale, err)
	}

	if _, err := db.Exec(`UPDATE channels SET models_csv='new-model' WHERE id=?`, channelID); err != nil {
		t.Fatal(err)
	}
	stale.Name = "renamed"
	if err := db.Channel.UpdateFields(stale, map[string]bool{"name": true}); err != nil {
		t.Fatalf("patch name: %v", err)
	}
	updated, err := db.Channel.GetByID(channelID)
	if err != nil || updated == nil {
		t.Fatalf("get updated channel: channel=%+v err=%v", updated, err)
	}
	member, err := db.RouteMember.GetByID(memberID)
	if err != nil || member == nil {
		t.Fatalf("get member: member=%+v err=%v", member, err)
	}
	if updated.Name != "renamed" || updated.ModelsCSV != "new-model" {
		t.Fatalf("channel patch overwrote an omitted field: name=%q models=%q", updated.Name, updated.ModelsCSV)
	}
	if member.Priority != 77 || member.Weight != 88 {
		t.Fatalf("unrelated patch resynchronized automatic member: priority=%d weight=%d", member.Priority, member.Weight)
	}

	stale, err = db.Channel.GetByID(channelID)
	if err != nil || stale == nil {
		t.Fatalf("get channel before priority patch: channel=%+v err=%v", stale, err)
	}
	stale.Priority = 9
	if err := db.Channel.UpdateFields(stale, map[string]bool{"priority": true}); err != nil {
		t.Fatalf("patch priority: %v", err)
	}
	member, err = db.RouteMember.GetByID(memberID)
	if err != nil || member == nil {
		t.Fatalf("get member after priority patch: member=%+v err=%v", member, err)
	}
	if member.Priority != 9 || member.Weight != 88 {
		t.Fatalf("priority patch resynchronized unrelated member fields: priority=%d weight=%d", member.Priority, member.Weight)
	}
}

func TestChannelPatchReturnsNotFoundAfterDelete(t *testing.T) {
	db := openTestDB(t)
	channelID, err := db.Channel.Create(&domain.Channel{
		Name: "channel", BaseURL: "https://api.example.com", Status: domain.StatusEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	channel, err := db.Channel.GetByID(channelID)
	if err != nil || channel == nil {
		t.Fatalf("get channel: channel=%+v err=%v", channel, err)
	}
	if err := db.Channel.Delete(channelID); err != nil {
		t.Fatal(err)
	}
	channel.Name = "stale update"
	if err := db.Channel.UpdateFields(channel, map[string]bool{"name": true}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("update deleted channel error = %v, want sql.ErrNoRows", err)
	}
}
