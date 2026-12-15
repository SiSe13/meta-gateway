package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

func TestAdminModelChangesHTTP(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	channel, err := db.Channel.Create(&domain.Channel{Name: "upstream", Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeAuto, Weight: 100})
	if err != nil {
		t.Fatal(err)
	}
	sync := func(models ...string) {
		t.Helper()
		if _, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{ChannelID: channel, Models: models, CheckedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	sync("old")
	sync("new")
	h := &AdminHandler{db: db}
	router := chi.NewRouter()
	router.Route("/admin", h.Register)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, "/admin/models/changes"+path, bytes.NewReader(raw))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	response := call(http.MethodGet, "", nil)
	if response.Code != 200 {
		t.Fatalf("list: %d %s", response.Code, response.Body)
	}
	var changes store.ModelChanges
	if err := json.Unmarshal(response.Body.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	var removed store.ModelChange
	for _, x := range changes.Items {
		if x.Kind == "removed" {
			removed = x
		}
	}
	if len(removed.Members) != 1 || changes.Summary.Removed != 1 {
		t.Fatalf("response: %+v", changes)
	}
	req := store.ModelChangeRequest{ChangeIDs: []int64{removed.ID}, MemberIDs: []int64{removed.Members[0].MemberID}, TargetChannelID: channel, TargetModel: "new"}
	response = call(http.MethodPost, "/preview", req)
	if response.Code != 200 {
		t.Fatalf("preview: %d %s", response.Code, response.Body)
	}
	var preview store.ModelChangePreview
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	req.PreviewToken = preview.PreviewToken
	sync("new")
	response = call(http.MethodPost, "/apply", req)
	if response.Code != 409 {
		t.Fatalf("stale: %d %s", response.Code, response.Body)
	}
	req.TargetModel = "missing"
	response = call(http.MethodPost, "/preview", req)
	if response.Code != 409 {
		t.Fatalf("target: %d", response.Code)
	}
	req.TargetModel = "new"
	response = call(http.MethodPost, "/preview", req)
	if response.Code != 200 {
		t.Fatalf("preview: %s", response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	req.PreviewToken = preview.PreviewToken
	response = call(http.MethodPost, "/apply", req)
	if response.Code != 200 {
		t.Fatalf("apply: %d %s", response.Code, response.Body)
	}
	response = call(http.MethodPost, "/ignore", map[string]any{"ids": []int64{removed.ID}})
	if response.Code != 409 {
		t.Fatalf("ignore applied: %d", response.Code)
	}
	response = call(http.MethodPost, "/preview", map[string]any{})
	if response.Code != 400 {
		t.Fatalf("invalid request: %d", response.Code)
	}
	response = call(http.MethodGet, "", nil)
	if err := json.Unmarshal(response.Body.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	for _, x := range changes.Items {
		if x.ID == removed.ID && x.Status != "applied" {
			t.Fatalf("status: %+v", x)
		}
	}
}

func TestAdminAdoptModelChanges(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := db.Channel.Create(&domain.Channel{Name: "manual", Status: domain.StatusEnabled, Weight: 75, Priority: 4})
	if err != nil {
		t.Fatal(err)
	}
	for _, models := range [][]string{nil, {"popular", "rare", "stale"}} {
		if _, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{ChannelID: id, Models: models, CheckedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := db.ModelChanges()
	if err != nil || len(changes.Items) != 3 {
		t.Fatalf("changes=%+v err=%v", changes, err)
	}
	ids := map[string]int64{}
	for _, item := range changes.Items {
		ids[item.ModelName] = item.ID
	}
	if err := db.RuntimeSettings.Save(&store.RuntimeSettingsRow{HasOverride: true, ModelAutoAdoptPatterns: "popular\nstale"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE discovered_models SET available=0 WHERE model_name='stale'`); err != nil {
		t.Fatal(err)
	}
	changes, err = db.ModelChanges()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range changes.Items {
		if item.MatchesRules != (item.ModelName == "popular") {
			t.Fatalf("匹配预览应排除已失效的记录: %+v", item)
		}
	}
	h := &AdminHandler{db: db}
	router := chi.NewRouter()
	router.Route("/admin", h.Register)
	adopt := func(matchesOnly bool, selected ...int64) store.ModelAdoptionResult {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"ids": selected, "matches_only": matchesOnly})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/admin/models/changes/adopt", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var result store.ModelAdoptionResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("adopt: %d %s", w.Code, w.Body)
		}
		return result
	}
	if got := adopt(true, ids["rare"], ids["popular"], ids["stale"]); got.Adopted != 1 || len(got.Skipped) != 2 || got.Skipped[0] != ids["rare"] || got.Skipped[1] != ids["stale"] {
		t.Fatalf("未重新核对规则或可用性: %+v", got)
	}
	if got := adopt(false, ids["popular"], ids["rare"]); got.Adopted != 1 || len(got.Skipped) != 1 || got.Skipped[0] != ids["popular"] {
		t.Fatalf("人工接入或重复提交: %+v", got)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM route_members WHERE channel_id=? AND weight=75 AND priority=4 AND enabled=1`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("未保留渠道配置: %v %v", count, err)
	}
}

func TestAdminModelDiscardHTTP(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	channel, err := db.Channel.Create(&domain.Channel{Name: "upstream", Status: domain.StatusEnabled, ModelSyncMode: domain.ModelSyncModeManual, Weight: 100})
	if err != nil {
		t.Fatal(err)
	}
	sync := func(models ...string) {
		t.Helper()
		if _, err := db.DiscoveredModel.Reconcile(t.Context(), store.ReconcileInput{ChannelID: channel, Models: models, CheckedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	sync("old")
	route, err := db.Route.Create(&domain.Route{ModelPattern: "public", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	member, err := db.RouteMember.Create(&domain.RouteMember{RouteID: route, ChannelID: channel, MappingJSON: `{"real":"old"}`, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	sync("new")
	h := &AdminHandler{db: db}
	router := chi.NewRouter()
	router.Route("/admin", h.Register)
	call := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/admin/models/changes"+path, bytes.NewReader(raw))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	list := func() store.ModelChanges {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/admin/models/changes", nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Fatalf("list: %d %s", response.Code, response.Body)
		}
		var changes store.ModelChanges
		if err := json.Unmarshal(response.Body.Bytes(), &changes); err != nil {
			t.Fatal(err)
		}
		return changes
	}
	var removed store.ModelChange
	for _, x := range list().Items {
		if x.Kind == "removed" {
			removed = x
		}
	}
	if len(removed.Members) != 1 || !removed.Members[0].Deletable {
		t.Fatalf("removal: %+v", removed)
	}
	if response := call("/discard-apply", store.ModelChangeDiscardRequest{ChangeIDs: []int64{removed.ID}, MemberIDs: []int64{member}}); response.Code != 409 {
		t.Fatalf("tokenless apply: %d", response.Code)
	}
	response := call("/discard-preview", store.ModelChangeDiscardRequest{ChangeIDs: []int64{removed.ID}, MemberIDs: []int64{member}})
	if response.Code != 200 {
		t.Fatalf("preview: %d %s", response.Code, response.Body)
	}
	var preview store.ModelChangeDiscardPreview
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if len(preview.Items) != 1 || preview.Routes != 1 || !preview.Items[0].RouteDeleted {
		t.Fatalf("preview: %+v", preview)
	}
	response = call("/discard-apply", store.ModelChangeDiscardRequest{ChangeIDs: []int64{removed.ID}, MemberIDs: []int64{member}, PreviewToken: preview.PreviewToken})
	if response.Code != 200 {
		t.Fatalf("apply: %d %s", response.Code, response.Body)
	}
	var result store.ModelChangeDiscardResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 || result.Routes != 1 {
		t.Fatalf("result: %+v", result)
	}
	if route, err := db.Route.GetByID(route); err != nil || route != nil {
		t.Fatalf("route kept: %+v %v", route, err)
	}
	for _, x := range list().Items {
		if x.ID == removed.ID && x.Status != "applied" {
			t.Fatalf("status: %+v", x)
		}
	}
	if response := call("/discard-preview", map[string]any{}); response.Code != 400 {
		t.Fatalf("invalid request: %d", response.Code)
	}
}
