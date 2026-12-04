CREATE TABLE IF NOT EXISTS login_support_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    wechat_id TEXT NOT NULL DEFAULT 'sun_960203',
    qr_image TEXT NOT NULL DEFAULT '/console/contact-wechat.jpg',
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT OR IGNORE INTO login_support_settings (id, wechat_id, qr_image)
VALUES (1, 'sun_960203', '/console/contact-wechat.jpg');
