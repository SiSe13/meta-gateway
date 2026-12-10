package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lan/meta-gateway/internal/store"
)

type AuditHandler struct {
	db            *store.DB
	retentionDays atomic.Int64
	retentionRows atomic.Int64
}

func NewAuditHandler(db *store.DB, days, rows int) *AuditHandler {
	handler := &AuditHandler{db: db}
	handler.retentionDays.Store(int64(days))
	handler.retentionRows.Store(int64(rows))
	return handler
}

// SetRetention hot-updates cleanup thresholds used by the next cleanup run.
func (h *AuditHandler) SetRetention(days, rows int) {
	if days < 0 {
		days = 0
	}
	if rows < 0 {
		rows = 0
	}
	h.retentionDays.Store(int64(days))
	h.retentionRows.Store(int64(rows))
}

func (h *AuditHandler) Register(r chi.Router) {
	r.Get("/audit-events", h.list)
	r.Post("/audit-events/cleanup", h.cleanup)
}

func (h *AuditHandler) list(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeError(w, 400, "limit must be between 1 and 500")
			return
		}
		limit = parsed
	}
	var before int64
	if raw := r.URL.Query().Get("before_id"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			writeError(w, 400, "invalid before_id")
			return
		}
		before = parsed
	}
	query := r.URL.Query()
	filter := store.AuditFilter{
		Action:       strings.TrimSpace(query.Get("action")),
		Outcome:      strings.TrimSpace(query.Get("outcome")),
		ResourceKind: strings.TrimSpace(query.Get("resource_kind")),
	}
	// 结果只允许已知取值，避免前端拼错参数时静默返回空列表。
	if filter.Outcome != "" && filter.Outcome != "success" && filter.Outcome != "failure" {
		writeError(w, 400, "invalid outcome")
		return
	}
	if len(filter.Action) > 128 || len(filter.ResourceKind) > 64 {
		writeError(w, 400, "filter value too long")
		return
	}
	events, err := h.db.AuditEvent.List(limit, before, filter)
	if err != nil {
		writeError(w, 500, "failed to list audit events")
		return
	}
	writeJSON(w, 200, events)
}

func (h *AuditHandler) cleanup(w http.ResponseWriter, _ *http.Request) {
	days, rows := h.retentionDays.Load(), h.retentionRows.Load()
	removed, err := h.db.AuditEvent.Cleanup(time.Now(), int(days), int(rows))
	if err != nil {
		writeError(w, 500, "audit cleanup failed")
		return
	}
	// 同时返回当前保留阈值：两者都为 0 时前端提示未配置保留策略，而不是只显示删除 0 条。
	writeJSON(w, 200, map[string]int64{"removed": removed, "retention_days": days, "retention_rows": rows})
}
