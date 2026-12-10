package store

import (
	"testing"
	"time"
)

func TestAuditEventListAndCleanup(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, action := range []string{"site.create", "channel.update", "route.delete"} {
		if err := db.AuditEvent.Insert(&AuditEvent{ActorKind: "admin", Action: action, Outcome: "success", StatusCode: 200}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.AuditEvent.List(2, 0, AuditFilter{})
	if err != nil || len(events) != 2 || events[0].ID <= events[1].ID {
		t.Fatalf("events=%v err=%v", events, err)
	}
	removed, err := db.AuditEvent.Cleanup(time.Now(), 0, 1)
	if err != nil || removed != 2 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	events, _ = db.AuditEvent.List(100, 0, AuditFilter{})
	if len(events) != 1 || events[0].Action != "route.delete" {
		t.Fatalf("events=%v", events)
	}
}

func TestAuditEventListResolvesActorAndResourceNames(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`INSERT INTO team_users(username, name, password_hash, policy_id)
		VALUES ('operator1', '操作员甲', 'test', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sites(name, base_url, platform) VALUES ('上游站点', 'https://up.example', 'new-api')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO channels(site_id, name, base_url) VALUES (1, '主力通道', 'https://up.example')`); err != nil {
		t.Fatal(err)
	}
	actorID, resourceID := int64(1), int64(1)
	if err := db.AuditEvent.Insert(&AuditEvent{
		ActorKind: "user", ActorID: &actorID, Action: "admin.channel.create",
		ResourceKind: "channel", ResourceID: &resourceID, Outcome: "failure", StatusCode: 422,
	}); err != nil {
		t.Fatal(err)
	}

	events, err := db.AuditEvent.List(10, 0, AuditFilter{})
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	if events[0].ActorName != "操作员甲" || events[0].ResourceName != "主力通道" {
		t.Fatalf("resolved names actor=%q resource=%q", events[0].ActorName, events[0].ResourceName)
	}
	if _, err := db.Exec(`INSERT INTO downstream_keys(name, token_hash) VALUES ('调用令牌', 'audit-test-hash')`); err != nil {
		t.Fatal(err)
	}
	if err := db.AuditEvent.Insert(&AuditEvent{ActorKind: "admin", Action: "admin.downstream_key.update", ResourceKind: "downstream_key", ResourceID: &resourceID, Outcome: "success", StatusCode: 200}); err != nil {
		t.Fatal(err)
	}
	events, err = db.AuditEvent.List(1, 0, AuditFilter{})
	if err != nil || len(events) != 1 || events[0].ResourceName != "调用令牌" {
		t.Fatalf("token audit=%+v err=%v", events, err)
	}
}

func TestAuditEventCleanupAppliesAgeThenCount(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)
	for i, createdAt := range []time.Time{now.AddDate(0, 0, -91), now.Add(-time.Hour), now.Add(-time.Minute)} {
		result, err := db.Exec(`INSERT INTO audit_events
            (actor_kind, action, outcome, status_code, created_at) VALUES ('system', ?, 'success', 200, ?)`,
			"event."+string(rune('a'+i)), createdAt.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			t.Fatalf("inserted rows=%d", affected)
		}
	}
	removed, err := db.AuditEvent.Cleanup(now, 90, 1)
	if err != nil || removed != 2 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	events, err := db.AuditEvent.List(100, 0, AuditFilter{})
	if err != nil || len(events) != 1 || events[0].Action != "event.c" {
		t.Fatalf("events=%v err=%v", events, err)
	}
}

func TestAuditEventCleanupNormalizesSQLiteDatetimeFormat(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO audit_events
		(actor_kind, action, outcome, status_code, created_at)
		VALUES ('system', 'old', 'success', 200, '2026-07-12 11:59:59')`); err != nil {
		t.Fatal(err)
	}
	removed, err := db.AuditEvent.Cleanup(now, 1, 0)
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
}

func TestP7MigrationCreatesOperationalTables(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, table := range []string{"audit_events", "backup_records"} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("table %s count=%d err=%v", table, count, err)
		}
	}
}

func TestBackupRecordList(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.BackupRecord.Insert(&BackupRecord{Name: "backup.db", Status: "success", SizeBytes: 42, Checksum: "abc"}); err != nil {
		t.Fatal(err)
	}
	records, err := db.BackupRecord.List(10)
	if err != nil || len(records) != 1 || records[0].Name != "backup.db" {
		t.Fatalf("records=%v err=%v", records, err)
	}
}
