package httpapi

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/lan/meta-gateway/internal/store"
)

const maxLoginSupportImageBytes = 512 << 10

func (h *AdminHandler) loginSupportSettings(w http.ResponseWriter, _ *http.Request) {
	settings, err := h.db.LoginSupport.Get()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "settings_unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, settings)
}

func (h *AdminHandler) saveLoginSupportSettings(w http.ResponseWriter, r *http.Request) {
	var settings store.LoginSupportSettings
	if err := decodeJSON(w, r, &settings, maxLoginSupportImageBytes*2, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	settings.WeChatID = strings.TrimSpace(settings.WeChatID)
	settings.QRImage = strings.TrimSpace(settings.QRImage)
	if len(settings.WeChatID) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_wechat_id")
		return
	}
	if !validLoginSupportQR(settings.QRImage) {
		writeError(w, http.StatusBadRequest, "invalid_qr_image")
		return
	}
	if err := h.db.LoginSupport.Save(settings); err != nil {
		writeError(w, http.StatusInternalServerError, "settings_save_failed")
		return
	}
	saved, err := h.db.LoginSupport.Get()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "settings_unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, saved)
}

func validLoginSupportQR(value string) bool {
	if value == "" || value == "/console/contact-wechat.jpg" {
		return true
	}
	var mime string
	var encoded string
	switch {
	case strings.HasPrefix(value, "data:image/jpeg;base64,"):
		mime = "image/jpeg"
		encoded = strings.TrimPrefix(value, "data:image/jpeg;base64,")
	case strings.HasPrefix(value, "data:image/png;base64,"):
		mime = "image/png"
		encoded = strings.TrimPrefix(value, "data:image/png;base64,")
	default:
		return false
	}
	if len(encoded) == 0 || len(encoded) > base64.StdEncoding.EncodedLen(maxLoginSupportImageBytes) {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) > maxLoginSupportImageBytes {
		return false
	}
	if mime == "image/jpeg" {
		return len(decoded) >= 3 && decoded[0] == 0xff && decoded[1] == 0xd8 && decoded[2] == 0xff
	}
	return len(decoded) >= 8 && string(decoded[:8]) == "\x89PNG\r\n\x1a\n"
}
