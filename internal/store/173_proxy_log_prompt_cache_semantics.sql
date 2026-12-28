-- 记录 prompt_tokens 是否已经包含缓存读取；用于在前端还原普通输入 token。
-- 不修改原有 quota/token 总数，避免改变既有配额和账单语义。
ALTER TABLE proxy_logs ADD COLUMN prompt_includes_cache_read INTEGER NOT NULL DEFAULT 0;
