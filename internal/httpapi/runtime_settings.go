package httpapi

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/lan/balbo/internal/runtimeconfig"
)

// RuntimeSettingsHandler exposes effective runtime parameters and accepts Admin overrides.
type RuntimeSettingsHandler struct {
	controller *runtimeconfig.Controller
}

func NewRuntimeSettingsHandler(controller *runtimeconfig.Controller) *RuntimeSettingsHandler {
	return &RuntimeSettingsHandler{controller: controller}
}

func (h *RuntimeSettingsHandler) Register(r chi.Router) {
	r.Get("/runtime-settings", h.getRuntimeSettings)
	r.Put("/runtime-settings", h.putRuntimeSettings)
	r.Post("/runtime-settings/reset", h.resetRuntimeSettings)
}

func (h *RuntimeSettingsHandler) getRuntimeSettings(w http.ResponseWriter, _ *http.Request) {
	if h.controller == nil {
		writeError(w, http.StatusInternalServerError, "runtime settings unavailable")
		return
	}
	writeJSON(w, http.StatusOK, h.controller.Snapshot())
}

func (h *RuntimeSettingsHandler) putRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	if h.controller == nil {
		writeError(w, http.StatusInternalServerError, "runtime settings unavailable")
		return
	}
	// 旧控制台保存其他配置时不要清掉已有的接入规则，显式传 0 或空串仍可关闭。
	current := h.controller.Snapshot().Editable
	body := runtimeconfig.Editable{
		ModelAutoAdoptMinSites: current.ModelAutoAdoptMinSites,
		ModelAutoAdoptPatterns: current.ModelAutoAdoptPatterns,
	}
	defer r.Body.Close()
	if err := decodeJSON(w, r, &body, 0, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	snapshot, err := h.controller.Update(body)
	if err != nil {
		// 校验错误按类型识别，不再依赖文案关键词（如 "is not valid JSON" 曾被误判为 500）。
		var validationErr *runtimeconfig.ValidationError
		if errors.As(err, &validationErr) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to update runtime settings")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (h *RuntimeSettingsHandler) resetRuntimeSettings(w http.ResponseWriter, _ *http.Request) {
	if h.controller == nil {
		writeError(w, http.StatusInternalServerError, "runtime settings unavailable")
		return
	}
	snapshot, err := h.controller.ClearOverride()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to reset runtime settings")
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}
