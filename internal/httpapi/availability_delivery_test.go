package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/proxy"
	"github.com/lan/balbo/internal/relay"
	"github.com/lan/balbo/internal/store"
	"github.com/lan/balbo/internal/usage"
)

type brokenObservationBody struct{}

func (brokenObservationBody) Read([]byte) (int, error) { return 0, errors.New("upstream stream broke") }
func (brokenObservationBody) Close() error             { return nil }

func TestObservedDeliveryDistinguishesCompleteBrokenAndCanceled(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "alias", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	handler := &RelayHandler{db: db}
	for _, tc := range []struct {
		name, want, wantBrief, wantDetail string
		body                              io.ReadCloser
		stream, canceled                  bool
	}{
		{"complete", "ok", "", "", io.NopCloser(strings.NewReader(`{"choices":[]}`)), false, false},
		{"broken", "failed", "response_body_interrupted", "upstream_response_body_interrupted", brokenObservationBody{}, false, false},
		{"broken-stream", "failed", "stream_interrupted", "upstream_stream_interrupted", brokenObservationBody{}, true, false},
		{"canceled", "canceled", "", "", io.NopCloser(strings.NewReader(`{"choices":[]}`)), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			logID, err := db.ProxyLog.Insert(&domain.ProxyLog{RequestID: tc.name, ChannelID: 8, MemberID: 9, RouteID: routeID, Model: "alias", UpstreamModel: "real", Status: 200})
			if err != nil {
				t.Fatal(err)
			}
			handler.writeObservedUpstreamResult(httptest.NewRecorder(), ctx, proxy.Request{RequestID: tc.name, Model: "alias", OpenAIPath: "chat/completions"},
				&proxy.AttemptMeta{RouteID: routeID, MemberID: 9, ChannelID: 8, UpstreamModel: "real", AttemptLogID: logID, RouteGroup: "default"}, &relay.Result{StatusCode: 200, Body: tc.body}, tc.stream, nil, nil, nil)
			var outcome, logOutcome string
			if err := db.QueryRow(`SELECT outcome FROM route_request_outcomes WHERE request_id=?`, tc.name).Scan(&outcome); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT completion_outcome FROM proxy_logs WHERE request_id=?`, tc.name).Scan(&logOutcome); err != nil {
				t.Fatal(err)
			}
			if tc.wantBrief != "" {
				var status int
				var brief, detail string
				if err := db.QueryRow(`SELECT status, error_brief, error_detail FROM proxy_logs WHERE request_id=?`, tc.name).Scan(&status, &brief, &detail); err != nil {
					t.Fatal(err)
				}
				if status != 200 || brief != tc.wantBrief || detail != tc.wantDetail {
					t.Fatalf("broken response log = status %d brief %q detail %q", status, brief, detail)
				}
			}
			if outcome != tc.want || logOutcome != tc.want {
				t.Fatalf("outcome=%s log=%s want %s", outcome, logOutcome, tc.want)
			}
		})
	}
}

func TestObservedStreamingLatencyIncludesFirstByteAndQueueOnce(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "alias", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	logID, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "stream-queue", ChannelID: 8, MemberID: 9, RouteID: routeID,
		Model: "alias", UpstreamModel: "real", Status: 200, Stream: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &RelayHandler{db: db}
	started := time.Now().Add(-2500 * time.Millisecond)
	handler.writeObservedUpstreamResult(
		httptest.NewRecorder(),
		context.Background(),
		proxy.Request{RequestID: "stream-queue", Model: "alias", OpenAIPath: "responses", StartedAt: started},
		&proxy.AttemptMeta{RouteID: routeID, MemberID: 9, ChannelID: 8, UpstreamModel: "real", AttemptLogID: logID},
		&relay.Result{
			StatusCode:  http.StatusOK,
			LatencyMs:   900,
			FirstByteMs: 2200,
			QueueMs:     700,
			Body:        io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\"}\n\n")),
		},
		true, nil, nil, nil,
	)
	var latency, queue int
	var elapsed int
	if err := db.QueryRow(`SELECT latency_ms, elapsed_ms, queue_ms FROM proxy_logs WHERE id=?`, logID).Scan(&latency, &elapsed, &queue); err != nil {
		t.Fatal(err)
	}
	if queue != 700 {
		t.Fatalf("queue_ms=%d, want 700", queue)
	}
	if latency < 2900 {
		t.Fatalf("latency_ms=%d, want >= first-byte + queue (2900)", latency)
	}
	if elapsed < 2500 {
		t.Fatalf("elapsed_ms=%d, want >= relay entry wall clock (2500)", elapsed)
	}
}

// The usage summary uses usage_records.status for compatibility with records
// written before proxy_logs existed; for live rows the final completion
// outcome is authoritative.
func TestObservedDeliveryFailureFeedsUsageSummary(t *testing.T) {
	db, err := store.OpenTest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	routeID, err := db.Route.Create(&domain.Route{ModelPattern: "alias", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	logID, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "delivery-usage-broken", ChannelID: 8, MemberID: 9,
		RouteID: routeID, Model: "alias", Status: 200, Stream: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Usage.Insert(&domain.UsageRecord{
		RequestID: "delivery-usage-broken", Model: "alias", TotalTokens: 10, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	handler := &RelayHandler{db: db}
	handler.writeObservedUpstreamResult(
		httptest.NewRecorder(), context.Background(),
		proxy.Request{RequestID: "delivery-usage-broken", Model: "alias", OpenAIPath: "responses"},
		&proxy.AttemptMeta{RouteID: routeID, MemberID: 9, ChannelID: 8, AttemptLogID: logID},
		&relay.Result{StatusCode: http.StatusOK, LatencyMs: 0,
			MeteredUsage: func() usage.Tokens { return usage.Tokens{} }, Body: brokenObservationBody{}},
		true, nil, nil, nil,
	)
	summary, err := db.Usage.SummaryRange(store.UsageScope{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if summary.OkCount != 0 || summary.OtherCount != 1 {
		t.Fatalf("broken stream summary = %+v, want ok=0 other=1", summary)
	}
}
