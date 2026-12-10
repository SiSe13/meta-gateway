package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPIgnoresUntrustedForwardingHeader(t *testing.T) {
	resolver, _ := newClientIPResolver([]string{"10.0.0.0/8"}, nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "198.51.100.10:1234"
	request.Header.Set("X-Forwarded-For", "203.0.113.7")
	resolver.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if got := ClientIP(r).String(); got != "198.51.100.10" {
			t.Fatalf("client IP=%s", got)
		}
	})).ServeHTTP(httptest.NewRecorder(), request)
}

func TestClientIPWalksTrustedProxyChain(t *testing.T) {
	resolver, _ := newClientIPResolver([]string{"10.0.0.0/8"}, nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.2:1234"
	request.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	resolver.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if got := ClientIP(r).String(); got != "203.0.113.7" {
			t.Fatalf("client IP=%s", got)
		}
	})).ServeHTTP(httptest.NewRecorder(), request)
}

func TestClientIPFallsBackOnMalformedChain(t *testing.T) {
	resolver, _ := newClientIPResolver([]string{"10.0.0.0/8"}, nil)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.2:1234"
	request.Header.Set("X-Forwarded-For", "not-an-ip")
	resolver.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if got := ClientIP(r).String(); got != "10.0.0.2" {
			t.Fatalf("client IP=%s", got)
		}
	})).ServeHTTP(httptest.NewRecorder(), request)
}

// 回归：客户端在 X-Forwarded-For 最左侧前置乱码，不得让解析退回代理 IP
// （否则可绕过按 IP 限流，并与所有用户共用一个限流桶）。
func TestClientIPIgnoresGarbagePrefixInChain(t *testing.T) {
	cases := map[string]string{
		"garbage, 203.0.113.7, 10.0.0.1":   "203.0.113.7",
		"198.51.100.1, bad, 203.0.113.7":   "203.0.113.7",
		"203.0.113.7, 10.0.0.1, not-an-ip": "10.0.0.2",
	}
	resolver, _ := newClientIPResolver([]string{"10.0.0.0/8"}, nil)
	for header, want := range cases {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.RemoteAddr = "10.0.0.2:1234"
		request.Header.Set("X-Forwarded-For", header)
		resolver.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if got := ClientIP(r).String(); got != want {
				t.Fatalf("header=%q client IP=%s want %s", header, got, want)
			}
		})).ServeHTTP(httptest.NewRecorder(), request)
	}
}
