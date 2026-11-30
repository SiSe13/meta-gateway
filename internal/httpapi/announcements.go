package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lan/meta-gateway/internal/store"
)

type announcementHandler struct{ db *store.DB }

// RegisterPublic 仅公开已发布公告，供登录页或控制台展示。
func (h *announcementHandler) RegisterPublic(r interface {
	Get(string, http.HandlerFunc)
}) {
	r.Get("/announcements", h.published)
}

// Register 将公告管理接口挂在管理员鉴权组内。
func (h *announcementHandler) Register(r interface {
	Get(string, http.HandlerFunc)
	Post(string, http.HandlerFunc)
	Delete(string, http.HandlerFunc)
}) {
	r.Get("/announcements", h.list)
	r.Post("/announcements", h.save)
	r.Delete("/announcements/{id}", h.delete)
}

// list 返回管理端公告列表，包含已下架的公告。
func (h *announcementHandler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.db.Announcements(true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "announcement_list_failed")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// published 返回网站当前公开发布的公告。
func (h *announcementHandler) published(w http.ResponseWriter, r *http.Request) {
	items, err := h.db.Announcements(false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "announcement_list_failed")
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// save 新建或更新公告，并限制标题与正文长度。
func (h *announcementHandler) save(w http.ResponseWriter, r *http.Request) {
	var item store.Announcement
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&item); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body")
		return
	}
	item.Title = strings.TrimSpace(item.Title)
	if item.Title == "" || len([]rune(item.Title)) > 120 || len([]rune(item.Body)) > 4000 {
		writeError(w, http.StatusBadRequest, "invalid_announcement")
		return
	}
	if item.Tone != "warn" {
		item.Tone = "info"
	}
	saved, err := h.db.SaveAnnouncement(item)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "announcement_save_failed")
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

// delete 删除指定公告，找不到时返回 404。
func (h *announcementHandler) delete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	if err := h.db.DeleteAnnouncement(id); err != nil {
		if errors.Is(err, store.ErrAnnouncementNotFound) {
			writeError(w, http.StatusNotFound, "announcement_not_found")
			return
		}
		writeError(w, http.StatusInternalServerError, "announcement_delete_failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
