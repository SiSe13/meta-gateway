-- 记录本地并发队列耗时；它包含在 latency_ms 内，便于从总耗时中分离排队与上游执行。
ALTER TABLE proxy_logs ADD COLUMN queue_ms INTEGER NOT NULL DEFAULT 0;
