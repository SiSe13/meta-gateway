package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/lan/meta-gateway/internal/proxy"
	"github.com/lan/meta-gateway/internal/relay"
)

type responseHeaderTimeoutError struct{}

func (responseHeaderTimeoutError) Error() string   { return "http2: timeout awaiting response headers" }
func (responseHeaderTimeoutError) Timeout() bool   { return true }
func (responseHeaderTimeoutError) Temporary() bool { return true }

func TestWriteUpstreamResultMapsInternalTimeouts(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		want     int
		wantBody string
	}{
		{name: "deadline", err: context.DeadlineExceeded, want: 504},
		{name: "canceled", err: context.Canceled, want: 502},
		{name: "model too long", err: proxy.ErrModelTooLong, want: 400},
		{
			name:     "response header timeout",
			err:      responseHeaderTimeoutError{},
			want:     504,
			wantBody: "upstream response header timeout",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			writeUpstreamResult(recorder, context.Background(), "request", &relay.Result{Err: test.err}, false, nil, nil, nil)
			if recorder.Code != test.want {
				t.Fatalf("status=%d, want %d", recorder.Code, test.want)
			}
			if test.wantBody != "" && !strings.Contains(recorder.Body.String(), test.wantBody) {
				t.Fatalf("body=%q, want it to contain %q", recorder.Body.String(), test.wantBody)
			}
		})
	}
}

func TestWriteUpstreamResultSuppressesClientCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := httptest.NewRecorder()
	writeUpstreamResult(recorder, ctx, "request", &relay.Result{Err: context.Canceled}, false, nil, nil, nil)
	if recorder.Code != 200 {
		t.Fatalf("client cancellation wrote status=%d, want no response", recorder.Code)
	}
}

func TestWriteUpstreamResultNormalizesInvalidStatus(t *testing.T) {
	for _, status := range []int{0, 1000} {
		t.Run("status-"+strconv.Itoa(status), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			writeUpstreamResult(recorder, context.Background(), "request", &relay.Result{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("")),
			}, false, nil, nil, nil)
			if recorder.Code != 502 {
				t.Fatalf("status=%d, want 502", recorder.Code)
			}
		})
	}
}

func TestWriteUpstreamResultPreservesJSONWhenUpstreamIgnoresStream(t *testing.T) {
	const payload = `{"object":"response","status":"completed","output":[]}`
	recorder := httptest.NewRecorder()
	result := &relay.Result{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}

	writeUpstreamResult(recorder, context.Background(), "json-stream", result, true, nil, nil, nil)

	if recorder.Code != http.StatusOK || recorder.Body.String() != payload {
		t.Fatalf("status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("content-type=%q want application/json", got)
	}
}
