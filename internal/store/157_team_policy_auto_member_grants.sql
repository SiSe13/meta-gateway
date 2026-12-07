-- 记录操作员上次显式调整渠道授权的时间。授权分组允许某模型后，
-- 该时间之后新增或恢复的路由成员会自动补入分组；空值兼容旧数据。
ALTER TABLE team_policies ADD COLUMN member_grants_updated_at TEXT NOT NULL DEFAULT '';
