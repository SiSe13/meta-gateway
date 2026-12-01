-- 旧记录未区分站点奖励与原始配额，保留空值而不回填猜测结果。
ALTER TABLE checkin_logs ADD COLUMN reward_kind TEXT NOT NULL DEFAULT '';
