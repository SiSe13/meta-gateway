package store_test

import (
	"testing"

	"github.com/lan/meta-gateway/internal/domain"
)

// 删除自定义渠道分组时只迁移标签，不应触碰默认分组或其他分组。
func TestChannelMoveGroupToDefault(t *testing.T) {
	db := openTestDB(t)
	create := func(name, group string) int64 {
		t.Helper()
		id, err := db.Channel.Create(&domain.Channel{
			Name: name, GroupName: group, Status: domain.StatusEnabled,
		})
		if err != nil {
			t.Fatalf("create channel %q: %v", name, err)
		}
		return id
	}

	paidIDs := []int64{
		create("paid-one", "paid"),
		create("paid-two", " paid "),
	}
	defaultID := create("default", "default")
	otherID := create("other", "internal")

	moved, err := db.Channel.MoveGroupToDefault("paid")
	if err != nil {
		t.Fatalf("move group: %v", err)
	}
	if moved != int64(len(paidIDs)) {
		t.Fatalf("moved = %d, want %d", moved, len(paidIDs))
	}
	for _, id := range paidIDs {
		channel, err := db.Channel.GetByID(id)
		if err != nil || channel == nil || channel.GroupName != "default" {
			t.Fatalf("channel %d group = %+v, err=%v; want default", id, channel, err)
		}
	}
	for id, want := range map[int64]string{defaultID: "default", otherID: "internal"} {
		channel, err := db.Channel.GetByID(id)
		if err != nil || channel == nil || channel.GroupName != want {
			t.Fatalf("channel %d group = %+v, err=%v; want %q", id, channel, err, want)
		}
	}
}

// 删除请求不能把默认分组中的渠道再次迁移或清空分组。
func TestChannelMoveDefaultGroupIsRejected(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.Channel.MoveGroupToDefault("default"); err == nil {
		t.Fatal("moving the default group should be rejected")
	}
	if _, err := db.Channel.MoveGroupToDefault("  "); err == nil {
		t.Fatal("moving an empty group should be rejected")
	}
}
