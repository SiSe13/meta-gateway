-- 规则已对所有渠道生效，旧规则模式不额外接入未命中的模型。
UPDATE channels SET model_sync_mode = 'manual' WHERE model_sync_mode = 'rules';
UPDATE runtime_settings SET default_model_sync_mode = 'manual' WHERE default_model_sync_mode = 'rules';
