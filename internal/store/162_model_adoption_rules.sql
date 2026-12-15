-- 只有显式选择 rules 的渠道才读取规则。0 表示不按站点数自动接入。
ALTER TABLE runtime_settings ADD COLUMN model_auto_adopt_min_sites INTEGER NOT NULL DEFAULT 3;
ALTER TABLE runtime_settings ADD COLUMN model_auto_adopt_patterns TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_discovered_models_coverage ON discovered_models(model_name, channel_id) WHERE available = 1;
