package httpapi

import (
	"net/http"
	"strings"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/proxy"
	"github.com/lan/balbo/internal/sitedetect"
)

func (h *AdminHandler) listSites(w http.ResponseWriter, r *http.Request) {
	sites, err := h.db.Site.List()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sites)
}

// endpointPreview resolves the URLs this base would really produce for the
// channel type the operator picked — so the connection editor can show what the
// gateway will actually call BEFORE a mistake turns into a 404.
//
// It exists because the provider presets are only as good as the URL builder: a
// preset whose base landed on the wrong path used to be invisible until the
// first request failed, which is what pushed operators into hand-written
// endpoint overrides. The preview makes the join checkable from the dialog.
//
// The type is part of the question, not decoration. One host can serve OpenAI
// chat, OpenAI Responses or Anthropic Messages, and each joins a base
// differently — Anthropic appends its own `/v1/messages`, Gemini rides the
// version root its base already carries. A preview that answered with the OpenAI
// shape for all of them promised an endpoint the relay never calls (an
// `anthropic` channel was shown `/v1/chat/completions` while it really posts to
// `/v1/messages`).
func (h *AdminHandler) endpointPreview(w http.ResponseWriter, r *http.Request) {
	baseURL := strings.TrimSpace(r.URL.Query().Get("url"))
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "missing url")
		return
	}
	typeHint := strings.TrimSpace(r.URL.Query().Get("type"))
	// The adapter that will serve this channel builds the URL, so the preview
	// cannot drift from the relay; an unknown type falls back exactly like
	// Registry.ResolveForward does.
	adapter, protocol := previewAdapter(typeHint)
	// A base that carries its own endpoint is reported the way the relay will
	// really build it (root + endpoint override), not the way /v1 would join it.
	resolvedBase, endpointOverride, _ := adapters.SplitEndpointBaseURL(baseURL)
	if endpointOverride == "" {
		// A provider profile (TypeSafe's `/v1/systemone`) owns the endpoint its
		// type names and is written onto the channel at save time, so without it
		// the preview would show a join that channel never makes.
		if profile, ok := proxy.LookupProviderProfile(typeHint); ok {
			endpointOverride = strings.TrimSpace(profile.PathOverride)
		}
	}
	// The model list lives at the API root, never under a pasted chat endpoint:
	// `<root>/v1/models` is where discovery really looks, so that is what the
	// dialog reports.
	models, err := adapter.BuildUpstreamURL(resolvedBase, "models")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid base_url")
		return
	}
	chat, err := previewChatURL(adapter, resolvedBase, endpointOverride)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid base_url")
		return
	}
	payload := map[string]any{
		"base_url":   resolvedBase,
		"protocol":   protocol,
		"chat_url":   chat,
		"models_url": models,
		"surfaces":   previewSurfaces(protocol),
	}
	if endpointOverride != "" {
		payload["endpoint_override"] = endpointOverride
	}
	writeJSON(w, http.StatusOK, payload)
}

// previewAdapter picks the forward adapter and the protocol id (the wire shape
// the gateway will speak) for a channel type. The ids are the same families the
// translation matrix uses, and the frontend labels them.
func previewAdapter(typeHint string) (adapters.ForwardAdapter, string) {
	switch adapters.CanonicalFamily(adapters.CanonicalType(typeHint)) {
	case "anthropic":
		return adapters.AnthropicForwardAdapter{}, "anthropic"
	case "gemini":
		return adapters.GeminiForwardAdapter{}, "gemini"
	default:
		// Every OpenAI-compatible brand, every unknown id and `custom` speak the
		// passthrough adapter's protocol; see OpenAICompatibleBrands.
		return adapters.OpenAIPassthroughAdapter{}, "openai"
	}
}

// previewChatURL mirrors proxy.resolveUpstreamURL: an explicit endpoint override
// replaces the path — and on the OpenAI family the join switches to JoinRawPath
// so the base keeps its own API root instead of gaining a `/v1`.
func previewChatURL(adapter adapters.ForwardAdapter, base, override string) (string, error) {
	override = strings.Trim(strings.TrimSpace(override), "/")
	if override == "" {
		switch adapter.Name() {
		case "anthropic":
			return adapter.BuildUpstreamURL(base, "messages")
		case "gemini":
			// The model is only known at request time, and the joiner percent-escapes
			// the placeholder — show it the way an operator writes a model name.
			joined, err := adapter.BuildUpstreamURL(base, "models/{model}:generateContent")
			return strings.Replace(joined, "%7Bmodel%7D", "{model}", 1), err
		default:
			return adapter.BuildUpstreamURL(base, "chat/completions")
		}
	}
	if adapter.Name() == "openai-compatible" {
		return adapters.JoinRawPath(base, override)
	}
	return adapter.BuildUpstreamURL(base, override)
}

// previewSurface is one adaptation rule: which downstream protocols this
// channel serves through something other than its own wire format, and how.
type previewSurface struct {
	// Downstream protocol ids: chat | responses | messages.
	Downstream []string `json:"downstream"`
	// native_fallback = try the upstream's own endpoint first, replay pivoted on
	// 404/405; translated = always converted into the upstream's protocol.
	Mode string `json:"mode"`
}

// previewSurfaces answers the other half of "what does this upstream speak":
// what happens to a client that speaks something else. Only the adaptations are
// listed — the channel's own protocol is the line above it, and repeating that
// row would say nothing.
//
// These are the relay's real rules, not a description of them: an OpenAI-family
// channel probes a native `/v1/responses` and replays on chat/completions when
// the upstream answers 404/405 (proxy's responses fallback), every other family
// goes through the registered translation for its pair.
func previewSurfaces(family string) []previewSurface {
	switch family {
	case "anthropic":
		return []previewSurface{{Downstream: []string{"chat", "responses"}, Mode: "translated"}}
	case "gemini":
		return []previewSurface{{Downstream: []string{"chat", "responses", "messages"}, Mode: "translated"}}
	default:
		return []previewSurface{
			{Downstream: []string{"responses"}, Mode: "native_fallback"},
			{Downstream: []string{"messages"}, Mode: "translated"},
		}
	}
}

// detectSiteType runs the AAH-style site-detection chain against a candidate
// URL and returns the normalized family (new-api/one-api/sub2api/…).
func (h *AdminHandler) detectSiteType(w http.ResponseWriter, r *http.Request) {
	url := strings.TrimSpace(r.URL.Query().Get("url"))
	if url == "" {
		writeError(w, http.StatusBadRequest, "missing url")
		return
	}
	result, err := sitedetect.Detect(r.Context(), h.httpClient, url)
	if err != nil {
		writeError(w, http.StatusBadGateway, "site detection failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// validateSite 校验站点表单：名称必填、base_url 必须是带 host 的 http(s) 地址、状态只允许启用/停用。
func validateSite(site *domain.Site) string {
	site.Name = strings.TrimSpace(site.Name)
	site.BaseURL = strings.TrimSpace(site.BaseURL)
	site.Platform = strings.TrimSpace(site.Platform)
	if site.Name == "" {
		return "name is required"
	}
	if !validHTTPBaseURL(site.BaseURL) {
		return "base_url must be an http(s) URL"
	}
	if site.Status != domain.StatusEnabled && site.Status != domain.StatusDisabled {
		return "invalid status"
	}
	return ""
}

func (h *AdminHandler) createSite(w http.ResponseWriter, r *http.Request) {
	var site domain.Site
	if err := decodeJSON(w, r, &site, 0, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if site.Status == "" {
		site.Status = domain.StatusEnabled
	}
	if msg := validateSite(&site); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	id, err := h.db.Site.Create(&site)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	markAuditResource(r, "site", id)
	created, err := h.db.Site.GetByID(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if created == nil {
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *AdminHandler) getSite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	site, err := h.db.Site.GetByID(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if site == nil {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	writeJSON(w, http.StatusOK, site)
}

func (h *AdminHandler) updateSite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	existing, err := h.db.Site.GetByID(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, "site not found")
		return
	}
	// 用指针区分"未传"与"传空"，保存时只写本次明确提交的字段。
	var req struct {
		Name     *string `json:"name"`
		BaseURL  *string `json:"base_url"`
		Platform *string `json:"platform"`
		Status   *string `json:"status"`
	}
	if err := decodeJSON(w, r, &req, 0, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	site := *existing
	if req.Name != nil {
		site.Name = *req.Name
	}
	if req.BaseURL != nil {
		site.BaseURL = *req.BaseURL
	}
	if req.Platform != nil {
		site.Platform = *req.Platform
	}
	if req.Status != nil {
		site.Status = *req.Status
	}
	if msg := validateSite(&site); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	var name, baseURL, platform, status *string
	if req.Name != nil {
		name = &site.Name
	}
	if req.BaseURL != nil {
		baseURL = &site.BaseURL
	}
	if req.Platform != nil {
		platform = &site.Platform
	}
	if req.Status != nil {
		status = &site.Status
	}
	if err := h.db.Site.UpdateFields(id, name, baseURL, platform, status); err != nil {
		writeStoreError(w, err)
		return
	}
	// base_url / 状态变化（停用会级联停用渠道）都会影响可用模型，需刷新 /v1/models 缓存。
	h.modelsCache.Invalidate()
	updated, err := h.db.Site.GetByID(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if updated == nil {
		writeError(w, http.StatusInternalServerError, "site vanished after update")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// deleteDisconnectedSite 清理指定的历史站点，拒绝级联删除新接入的连接。
func (h *AdminHandler) deleteDisconnectedSite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	deleted, err := h.db.DeleteDisconnectedSite(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !deleted {
		writeError(w, http.StatusConflict, "site is no longer eligible for cleanup")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *AdminHandler) deleteSite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := h.db.Site.Delete(id); err != nil {
		writeStoreError(w, err)
		return
	}
	// 站点删除会级联删除其渠道，与 deleteChannel 一致刷新 /v1/models 缓存。
	h.modelsCache.Invalidate()
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// ---------------------------------------------------------------------------
// Connections (one-shot create: site + credential + channel)
// ---------------------------------------------------------------------------
