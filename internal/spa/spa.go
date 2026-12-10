// Package spa serves a go:embed-ed single-page application bundle.
//
// The admin console uses it for SPA fallback, path normalization, cache policy
// and method handling. Keeping these independent of go:embed makes them
// testable with an in-memory filesystem.
package spa

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// gzipMinSize 以下的文件压缩收益不抵开销，原样返回。
const gzipMinSize = 1024

// Handler serves files from fsys for requests beneath prefix, which must end
// with "/". shell names the SPA entry document inside fsys; it is a parameter
// because the bundler names the output after its source file.
//
// Unknown paths without a file extension fall back to the shell so that
// client-side routes survive a reload. Unknown paths that look like assets
// (i.e. carry an extension) stay 404s rather than being answered with HTML,
// which would turn a missing stylesheet into a confusing MIME error.
func Handler(fsys fs.FS, prefix, shell string) http.Handler {
	// 嵌入资源运行期不可变：每个文件首次命中时压缩一次并缓存，之后零开销。
	var gzCache sync.Map // name -> []byte（nil 表示不值得压缩）
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		name := strings.TrimPrefix(r.URL.Path, prefix)
		name = strings.TrimPrefix(path.Clean("/"+name), "/")
		if name == "." || name == "" {
			name = shell
		}
		file, statErr := fs.Stat(fsys, name)
		if statErr != nil || file.IsDir() {
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			name = shell
		}
		content, readErr := fs.ReadFile(fsys, name)
		if readErr != nil {
			http.Error(w, "web UI unavailable", http.StatusInternalServerError)
			return
		}
		contentType := mime.TypeByExtension(path.Ext(name))
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		if name == shell {
			// The shell must never be cached: it names the hashed asset files,
			// so a stale shell points at assets that no longer exist.
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			// Everything else is content-addressed by the bundler.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		body := content
		if compressible(contentType) && len(content) >= gzipMinSize {
			// 无论本次是否压缩，缓存都必须按 Accept-Encoding 区分。
			w.Header().Add("Vary", "Accept-Encoding")
			if acceptsGzip(r.Header.Get("Accept-Encoding")) {
				if z := gzipped(&gzCache, name, content); z != nil {
					w.Header().Set("Content-Encoding", "gzip")
					body = z
				}
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	})
}

// compressible 仅对文本类资源压缩；图片、字体等已压缩格式再压只浪费 CPU。
func compressible(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.HasPrefix(ct, "text/") ||
		strings.Contains(ct, "javascript") ||
		strings.Contains(ct, "json") ||
		strings.Contains(ct, "svg") ||
		strings.Contains(ct, "wasm")
}

// acceptsGzip 解析 Accept-Encoding，显式 q=0 视为拒绝。
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		coding := strings.ToLower(strings.TrimSpace(fields[0]))
		if coding != "gzip" && coding != "*" {
			continue
		}
		refused := false
		for _, param := range fields[1:] {
			param = strings.ReplaceAll(strings.TrimSpace(param), " ", "")
			if q, ok := strings.CutPrefix(strings.ToLower(param), "q="); ok {
				if v, err := strconv.ParseFloat(q, 64); err == nil && v == 0 {
					refused = true
				}
			}
		}
		if !refused {
			return true
		}
	}
	return false
}

// gzipped 返回缓存的压缩结果；压缩失败或没有变小时返回 nil，调用方回退原文。
func gzipped(cache *sync.Map, name string, content []byte) []byte {
	if v, ok := cache.Load(name); ok {
		return v.([]byte)
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	var result []byte
	if err == nil {
		if _, err = zw.Write(content); err == nil && zw.Close() == nil && buf.Len() < len(content) {
			result = buf.Bytes()
		}
	}
	cache.Store(name, result)
	return result
}
