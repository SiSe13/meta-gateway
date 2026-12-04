package store

import (
	"fmt"
	"strings"
)

// LoginSupportSettings holds the contact details shown on the sign-in page.
type LoginSupportSettings struct {
	WeChatID string `json:"wechat_id"`
	QRImage  string `json:"qr_image"`
}

// LoginSupportSettingsStore persists the single login contact configuration.
type LoginSupportSettingsStore struct{ db *DB }

func (s *LoginSupportSettingsStore) Get() (*LoginSupportSettings, error) {
	settings := &LoginSupportSettings{}
	err := s.db.QueryRow(`SELECT wechat_id, qr_image
		FROM login_support_settings WHERE id = 1`).Scan(
		&settings.WeChatID,
		&settings.QRImage,
	)
	if err != nil {
		return nil, fmt.Errorf("login support settings get: %w", err)
	}
	return settings, nil
}

func (s *LoginSupportSettingsStore) Save(settings LoginSupportSettings) error {
	settings.WeChatID = strings.TrimSpace(settings.WeChatID)
	settings.QRImage = strings.TrimSpace(settings.QRImage)
	if len(settings.WeChatID) > 128 {
		return fmt.Errorf("wechat id is too long")
	}
	_, err := s.db.Exec(`
		INSERT INTO login_support_settings (id, wechat_id, qr_image, updated_at)
		VALUES (1, ?, ?, datetime('now'))
		ON CONFLICT(id) DO UPDATE SET
			wechat_id = excluded.wechat_id,
			qr_image = excluded.qr_image,
			updated_at = datetime('now')`, settings.WeChatID, settings.QRImage)
	if err != nil {
		return fmt.Errorf("login support settings save: %w", err)
	}
	return nil
}
