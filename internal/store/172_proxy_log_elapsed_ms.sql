-- 记录从请求进入网关到下游交付完成的墙钟耗时。
-- 与单次上游尝试的 latency_ms 分开，避免把本地转换和多跳等待重复算入上游延迟。
ALTER TABLE proxy_logs ADD COLUMN elapsed_ms INTEGER NOT NULL DEFAULT 0;
