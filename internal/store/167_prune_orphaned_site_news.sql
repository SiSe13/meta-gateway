-- 旧版替换导入可能留下已删除站点的公告。
DELETE FROM site_announcements
WHERE site_id NOT IN (SELECT id FROM sites);

-- 独立配置的站点仍可读公告。旧库无法区分删除连接和从未接入，
-- 对仍有凭据的无渠道站点只暂停采集和展示，不删除历史数据。
ALTER TABLE sites ADD COLUMN news_requires_channel INTEGER NOT NULL DEFAULT 0;
UPDATE sites SET news_requires_channel = 1
WHERE EXISTS (SELECT 1 FROM credentials WHERE site_id = sites.id)
  AND NOT EXISTS (SELECT 1 FROM channels WHERE site_id = sites.id);

-- 连接重新建立即可恢复，手动添加和导入共用同一判断。
CREATE VIEW site_news_sources AS
SELECT * FROM sites s
WHERE s.news_requires_channel = 0
   OR EXISTS (SELECT 1 FROM channels WHERE site_id = s.id);
