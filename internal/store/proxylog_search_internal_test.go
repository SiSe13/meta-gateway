package store

import (
	"testing"

	"github.com/lan/balbo/internal/domain"
)

// 空 request_id 的历史日志必须按行隔离，不能被当成同一请求链。
func TestProxyLogSearchKeepsBlankRequestIDsDistinct(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if !db.ProxyLog.fts.Available(db.DB) {
		t.Skip("FTS5 is unavailable in this SQLite build")
	}

	matchedID, err := db.ProxyLog.Insert(&domain.ProxyLog{
		ErrorDetail: "distinctive blank-id search marker",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProxyLog.Insert(&domain.ProxyLog{
		ErrorDetail: "unrelated legacy error",
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := db.ProxyLog.ListFilter(ProxyLogFilter{Query: "distinctive", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != matchedID {
		t.Fatalf("FTS results = %+v, want only row %d", rows, matchedID)
	}
}

// LIKE 降级搜索也必须逐行处理 request_id 为空的历史日志。
func TestProxyLogLikeSearchKeepsBlankRequestIDsDistinct(t *testing.T) {
	db, err := OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	unavailable := false
	db.ProxyLog.fts.ready = &unavailable

	matchedID, err := db.ProxyLog.Insert(&domain.ProxyLog{
		ErrorDetail: "distinctive blank-id search marker",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ProxyLog.Insert(&domain.ProxyLog{
		ErrorDetail: "unrelated legacy error",
	}); err != nil {
		t.Fatal(err)
	}

	rows, err := db.ProxyLog.ListFilter(ProxyLogFilter{Query: "distinctive", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != matchedID {
		t.Fatalf("LIKE results = %+v, want only row %d", rows, matchedID)
	}
}
