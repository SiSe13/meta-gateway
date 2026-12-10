package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// 嵌套路由下审计记录的资源类型与 id 必须配对：
// 旧实现把 POST /sites/{siteId}/credentials 记成「凭据 + 站点 id」，系统日志会解析出错误的对象名。
func TestAuditResourcePairsKindWithMatchingID(t *testing.T) {
	cases := []struct {
		pattern, path, wantKind string
		wantID                  int64
	}{
		{"/sites/{siteId}/credentials", "/sites/5/credentials", "site", 5},
		{"/sites/{siteId}/credentials/{id}/reveal", "/sites/5/credentials/9/reveal", "credential", 9},
		{"/routes/{routeId}/members", "/routes/3/members", "route", 3},
		{"/route-members/{id}", "/route-members/11", "route_member", 11},
		{"/channels/{id}/duplicate", "/channels/7/duplicate", "channel", 7},
	}
	for _, tc := range cases {
		var gotKind string
		var gotID *int64
		r := chi.NewRouter()
		r.Post(tc.pattern, func(w http.ResponseWriter, req *http.Request) {
			gotKind, gotID = auditResource(req)
		})
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, tc.path, nil))
		if gotKind != tc.wantKind || gotID == nil || *gotID != tc.wantID {
			t.Errorf("%s: kind=%q id=%v, want %q/%d", tc.path, gotKind, gotID, tc.wantKind, tc.wantID)
		}
	}
}
