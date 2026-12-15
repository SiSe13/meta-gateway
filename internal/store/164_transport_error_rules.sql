-- 已有规则只匹配上游 HTTP 响应，不能误匹配网关记录的 502。
ALTER TABLE error_passthrough_rules ADD COLUMN error_type TEXT NOT NULL DEFAULT 'http';
