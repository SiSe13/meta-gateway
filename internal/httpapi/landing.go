package httpapi

import (
	"net/http"
)

// handleLanding 将根路径导向控制台，与本地开发首页保持一致。
func handleLanding(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Location", "/console")
	w.WriteHeader(http.StatusTemporaryRedirect)
}

// handleRobots 限制 API 抓取；控制台允许抓取以便读取其 noindex 标记。
func handleRobots(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if request.Method != http.MethodHead {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\nDisallow: /admin\nDisallow: /auth\nDisallow: /me\nDisallow: /v1\nSitemap: https://ai.balbo.cn/sitemap.xml\n"))
	}
}

// handleSitemap 返回公开落地页的站点地图。
func handleSitemap(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if request.Method != http.MethodHead {
		_, _ = w.Write([]byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\"><url><loc>https://ai.balbo.cn/</loc></url></urlset>\n"))
	}
}
