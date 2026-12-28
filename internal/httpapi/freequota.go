package httpapi

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lan/balbo/internal/freequota"
)

// FreeQuotaHandler exposes the public FreeTokens inventory to the console.
type FreeQuotaHandler struct {
	service *freequota.Service
}

// NewFreeQuotaHandler builds the read-only inventory surface.
func NewFreeQuotaHandler(service *freequota.Service) *FreeQuotaHandler {
	return &FreeQuotaHandler{service: service}
}

// Register mounts the inventory endpoints on the authenticated admin router.
func (h *FreeQuotaHandler) Register(r chi.Router) {
	r.Get("/free-quota", h.list)
	r.Post("/free-quota/refresh", h.refresh)
}

// list serves the cached snapshot and fetches one if the cache is empty.
func (h *FreeQuotaHandler) list(w http.ResponseWriter, r *http.Request) {
	inv, fetchedAt, err := h.service.Get(r.Context(), false)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to load free quota inventory")
		return
	}
	writeJSON(w, http.StatusOK, safeFreeQuotaResponse(inv, fetchedAt))
}

// refresh forces a source fetch without altering the cached snapshot on
// failure, so the last known inventory remains available to the operator.
func (h *FreeQuotaHandler) refresh(w http.ResponseWriter, r *http.Request) {
	inv, fetchedAt, err := h.service.Get(r.Context(), true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to refresh free quota inventory")
		return
	}
	writeJSON(w, http.StatusOK, safeFreeQuotaResponse(inv, fetchedAt))
}

// safeFreeQuotaResponse 在第三方清单返回浏览器前，只保留不带内嵌凭据的绝对
// HTTP(S) 链接，避免 javascript:、file: 等协议混入控制台操作。
func safeFreeQuotaResponse(inv *freequota.Inventory, fetchedAt time.Time) map[string]any {
	out := *inv
	out.Items = append([]freequota.Item(nil), inv.Items...)
	for index := range out.Items {
		if !freeQuotaURLAllowed(out.Items[index].URL) {
			out.Items[index].URL = ""
		}
	}
	return map[string]any{"inventory": &out, "fetched_at": fetchedAt}
}

// freeQuotaURLAllowed 只接受不带内嵌凭据的绝对 HTTP(S) URL。
func freeQuotaURLAllowed(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.IsAbs() && parsed.User == nil &&
		(parsed.Scheme == "https" || parsed.Scheme == "http")
}
