package store_test

import "testing"

// TestPruneProxyLogsAndUsageByAge 验证按保留天数清理：过期删除、新记录与 key_id=0 记录保留、0 天不清理。
func TestPruneProxyLogsAndUsageByAge(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO proxy_logs (request_id, channel_id, model, status, created_at) VALUES ('old', 1, 'm', 200, datetime('now','-40 days'))`,
		`INSERT INTO proxy_logs (request_id, channel_id, model, status, created_at) VALUES ('new', 1, 'm', 200, datetime('now'))`,
		`INSERT INTO team_requests (request_id, user_id, key_id, path, status, latency_ms, created_at) VALUES ('old', 1, 1, '/v1/chat/completions', 200, 10, datetime('now','-40 days'))`,
		`INSERT INTO team_requests (request_id, user_id, key_id, path, status, latency_ms, created_at) VALUES ('new', 1, 1, '/v1/chat/completions', 200, 10, datetime('now'))`,
		`INSERT INTO usage_records (request_id, downstream_key_id, channel_id, model, created_at) VALUES ('old', 0, 1, 'm', datetime('now','-400 days'))`,
		`INSERT INTO usage_records (request_id, downstream_key_id, channel_id, model, created_at) VALUES ('new', 0, 1, 'm', datetime('now'))`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.PruneProxyLogs(0); err != nil || n != 0 {
		t.Fatalf("PruneProxyLogs(0) = %d, %v; want 0", n, err)
	}
	if n, err := db.PruneTeamRequests(0); err != nil || n != 0 {
		t.Fatalf("PruneTeamRequests(0) = %d, %v; want 0", n, err)
	}
	if n, err := db.PruneProxyLogs(30); err != nil || n != 1 {
		t.Fatalf("PruneProxyLogs(30) = %d, %v; want 1", n, err)
	}
	if n, err := db.PruneTeamRequests(30); err != nil || n != 1 {
		t.Fatalf("PruneTeamRequests(30) = %d, %v; want 1", n, err)
	}
	if n, err := db.PruneUsageRecords(365); err != nil || n != 1 {
		t.Fatalf("PruneUsageRecords(365) = %d, %v; want 1", n, err)
	}
	for _, table := range []string{"proxy_logs", "team_requests", "usage_records"} {
		var id string
		if err := db.QueryRow(`SELECT request_id FROM ` + table).Scan(&id); err != nil || id != "new" {
			t.Fatalf("%s remaining = %q, %v; want new", table, id, err)
		}
	}
	// 计费记录不再被 GC 当作孤儿删除（key_id=0 / 渠道已删）。
	res, err := db.GC()
	if err != nil {
		t.Fatal(err)
	}
	if res.UsageRecords != 0 {
		t.Fatalf("GC deleted usage_records = %d, want 0", res.UsageRecords)
	}
}
