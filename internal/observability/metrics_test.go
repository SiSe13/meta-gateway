package observability

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestRegistryUsesBoundedHTTPLabels(t *testing.T) {
	registry := NewRegistry()
	registry.ObserveHTTP("GET", "/admin/sites/{id}", 200, 25*time.Millisecond)
	registry.RateLimited("admin")
	var output bytes.Buffer
	if err := registry.WritePrometheus(&output, true); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{
		`balbo_ready 1`, `meta_gateway_ready 1`,
		`balbo_http_requests_total{method="GET"`, `meta_gateway_http_requests_total{method="GET"`,
		`balbo_rate_limit_rejections_total{scope="admin"} 1`, `meta_gateway_rate_limit_rejections_total{scope="admin"} 1`,
		`route="/admin/sites/{id}"`, `status_class="2xx"`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("missing %q in %s", expected, text)
		}
	}
}
