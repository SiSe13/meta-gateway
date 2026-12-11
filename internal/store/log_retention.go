package store

import (
	"fmt"
	"time"
)

// retentionBatchSize 单批删除行数：分批提交，避免大表清理时长时间持有写锁阻塞请求写入。
const retentionBatchSize = 5000

// PruneProxyLogs 删除早于保留天数的请求日志，返回删除行数；retentionDays<=0 表示不清理。
func (db *DB) PruneProxyLogs(retentionDays int) (int64, error) {
	return db.pruneByCreatedAt("proxy_logs", retentionDays)
}

// PruneTeamRequests removes member request summaries older than the proxy-log
// window. team_requests has no integer id, so the bounded delete uses rowid.
func (db *DB) PruneTeamRequests(retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	cutoff := sqliteUTC(time.Now().AddDate(0, 0, -retentionDays))
	const query = `DELETE FROM team_requests WHERE rowid IN (
		SELECT rowid FROM team_requests WHERE created_at < ? ORDER BY created_at, rowid LIMIT ?)`
	var total int64
	for {
		result, err := db.Exec(query, cutoff, retentionBatchSize)
		if err != nil {
			return total, fmt.Errorf("team_requests prune: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("team_requests prune rows: %w", err)
		}
		total += count
		if count < retentionBatchSize {
			return total, nil
		}
	}
}

// PruneUsageRecords 删除早于保留天数的计费记录，返回删除行数；retentionDays<=0 表示不清理。
func (db *DB) PruneUsageRecords(retentionDays int) (int64, error) {
	return db.pruneByCreatedAt("usage_records", retentionDays)
}

// pruneByCreatedAt 按 created_at 分批删除；table 只接受内部常量，不拼接外部输入。
func (db *DB) pruneByCreatedAt(table string, retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	cutoff := sqliteUTC(time.Now().AddDate(0, 0, -retentionDays))
	query := fmt.Sprintf(`DELETE FROM %s WHERE id IN (SELECT id FROM %s WHERE created_at < ? ORDER BY created_at LIMIT ?)`, table, table)
	var total int64
	for {
		res, err := db.Exec(query, cutoff, retentionBatchSize)
		if err != nil {
			return total, fmt.Errorf("%s prune: %w", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("%s prune rows: %w", table, err)
		}
		total += n
		if n < retentionBatchSize {
			return total, nil
		}
	}
}
