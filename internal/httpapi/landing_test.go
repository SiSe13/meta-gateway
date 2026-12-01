package httpapi_test

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lan/meta-gateway/internal/config"
	"github.com/lan/meta-gateway/internal/crypto"
	"github.com/lan/meta-gateway/internal/httpapi"
	"github.com/lan/meta-gateway/internal/store"
)

// TestConsoleEntry 验证根路径和旧入口都直接进入控制台。
func TestConsoleEntry(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	enc, err := crypto.New("public-seo-test-master-key-at-least-32-characters")
	if err != nil {
		t.Fatal(err)
	}
	router := httpapi.NewTestRouter(t, &config.Config{BackupDir: t.TempDir()}, db, enc)

	for _, path := range []string{"/", "/landing"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(method, path, nil))
			if response.Code != http.StatusTemporaryRedirect || response.Header().Get("Location") != "/console" {
				t.Errorf("%s %s: status=%d location=%q", method, path, response.Code, response.Header().Get("Location"))
			}
			if response.Body.Len() != 0 {
				t.Errorf("%s %s returned an unexpected body", method, path)
			}
		}
	}

	for _, path := range []string{"/console", "/console/keys", "/console/index.html"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `<meta name="robots" content="noindex, nofollow"`) {
			t.Errorf("%s must serve a console shell with noindex: status=%d", path, response.Code)
		}
	}

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	for _, want := range []string{"Disallow: /admin\n", "Disallow: /v1\n", "Sitemap: https://ai.balbo.cn/sitemap.xml\n"} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("robots.txt missing %q", want)
		}
	}

	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	var sitemap struct {
		XMLName xml.Name `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
		URLs    []string `xml:"url>loc"`
	}
	if err := xml.Unmarshal(response.Body.Bytes(), &sitemap); err != nil {
		t.Fatal(err)
	}
	if len(sitemap.URLs) != 1 || sitemap.URLs[0] != "https://ai.balbo.cn/" {
		t.Fatalf("sitemap URLs = %+v, want only the public landing page", sitemap.URLs)
	}
}
