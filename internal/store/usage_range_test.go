package store_test

import (
	"math"
	"testing"
	"time"

	"github.com/lan/balbo/internal/domain"
	"github.com/lan/balbo/internal/store"
)

// backdate moves a freshly inserted row onto an explicit created_at. Both
// usage_records and proxy_logs default created_at to datetime('now'), so a
// range test has to rewrite it afterwards.
func backdate(t *testing.T, db *store.DB, table string, id int64, at time.Time) {
	t.Helper()
	if _, err := db.Exec(`UPDATE `+table+` SET created_at = ? WHERE id = ?`,
		at.UTC().Format("2006-01-02 15:04:05"), id); err != nil {
		t.Fatalf("backdate %s: %v", table, err)
	}
}

func seedUsage(t *testing.T, db *store.DB, requestID, model string, tokens int, status int, cost float64, at time.Time) int64 {
	t.Helper()
	id, err := db.Usage.Insert(&domain.UsageRecord{
		RequestID:   requestID,
		ChannelID:   1,
		Model:       model,
		Path:        "chat/completions",
		TotalTokens: tokens,
		Status:      status,
		Cost:        cost,
	})
	if err != nil {
		t.Fatalf("seed usage %s: %v", requestID, err)
	}
	backdate(t, db, "usage_records", id, at)
	return id
}

// A range must actually exclude rows outside it — an RFC3339 bound formatted
// naively would string-compare greater than every stored row and quietly
// return zeros (or everything).
func TestUsageSummaryRangeExcludesOutsideWindow(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	seedUsage(t, db, "old", "gpt-a", 100, 200, 0.1, now.Add(-3*time.Hour))
	seedUsage(t, db, "inside", "gpt-a", 200, 200, 0.2, now.Add(-30*time.Minute))
	seedUsage(t, db, "new", "gpt-a", 400, 500, 0.4, now.Add(-time.Minute))

	since := now.Add(-time.Hour)
	until := now.Add(-10 * time.Minute)
	summary, err := db.Usage.SummaryRange(store.UsageScope{}, &since, &until)
	if err != nil {
		t.Fatalf("summary range: %v", err)
	}
	if summary.RequestCount != 1 || summary.TotalTokens != 200 {
		t.Fatalf("range summary = %+v, want 1 request / 200 tokens", summary)
	}
	if diff := summary.Cost - 0.2; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("range cost = %v, want 0.2", summary.Cost)
	}

	all, err := db.Usage.SummaryRange(store.UsageScope{}, nil, nil)
	if err != nil {
		t.Fatalf("summary all: %v", err)
	}
	if all.RequestCount != 3 || all.TotalTokens != 700 {
		t.Fatalf("unbounded summary = %+v, want 3 requests / 700 tokens", all)
	}

	// SummarySince keeps working as the open-ended special case.
	recent, err := db.Usage.SummarySince(store.UsageScope{}, &since)
	if err != nil {
		t.Fatalf("summary since: %v", err)
	}
	if recent.RequestCount != 2 {
		t.Fatalf("since summary requests = %d, want 2", recent.RequestCount)
	}
}

// A response that delivered HTTP 200 but failed while streaming must not be
// presented as a success by the dashboard aggregates.
func TestUsageSummaryAndSeriesMarkDeliveryFailure(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	since := now.Add(-time.Hour)
	until := now.Add(time.Minute)

	seedUsage(t, db, "delivery-success", "gpt-a", 10, 200, 0.1, now.Add(-10*time.Minute))
	seedUsage(t, db, "delivery-failed", "gpt-a", 10, 200, 0.1, now.Add(-9*time.Minute))
	seedUsage(t, db, "legacy", "gpt-a", 10, 200, 0.1, now.Add(-8*time.Minute))
	seedUsage(t, db, "delivery-canceled", "gpt-a", 10, 200, 0.1, now.Add(-7*time.Minute))
	seedUsage(t, db, "delivery-pending", "gpt-a", 10, 200, 0.1, now.Add(-6*time.Minute))

	insertLog := func(requestID string, outcome string, latency int) int64 {
		t.Helper()
		id, err := db.ProxyLog.Insert(&domain.ProxyLog{
			RequestID: requestID, ChannelID: 1, Model: "gpt-a",
			Status: 200, LatencyMs: latency, CompletionOutcome: outcome,
		})
		if err != nil {
			t.Fatal(err)
		}
		backdate(t, db, "proxy_logs", id, now.Add(-time.Minute))
		return id
	}
	insertLog("delivery-success", "ok", 100000)
	finalID := insertLog("delivery-success", "ok", 100)
	if err := db.ProxyLog.MarkSuperseded("delivery-success", finalID); err != nil {
		t.Fatal(err)
	}
	insertLog("delivery-failed", "failed", 20)
	insertLog("delivery-canceled", "canceled", 30)
	insertLog("delivery-pending", "pending", 40)

	summary, err := db.Usage.SummaryRange(store.UsageScope{}, &since, &until)
	if err != nil {
		t.Fatal(err)
	}
	if summary.RequestCount != 5 || summary.OkCount != 2 ||
		summary.ServerErrorCount != 0 || summary.OtherCount != 3 {
		t.Fatalf("summary = %+v, want 5 requests / 2 ok / 3 incomplete deliveries", summary)
	}
	if summary.AvgLatencyMs != 100 {
		t.Fatalf("avg latency = %d, want 100 (failed delivery must be excluded)", summary.AvgLatencyMs)
	}

	series, err := db.Usage.Series(store.UsageScope{}, since, until, 24)
	if err != nil {
		t.Fatal(err)
	}
	var failed int
	for _, value := range series.Failed {
		failed += value
	}
	if failed != 3 {
		t.Fatalf("series failed count = %d, want 3", failed)
	}

	rows, err := db.Usage.TopModels(store.UsageScope{}, &since, &until, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Failed != 3 {
		t.Fatalf("top model failed count = %+v, want 3", rows)
	}
}

// KeyUsageByWindow 应按令牌分别计算今日和近 30 天的 token 与费用。
func TestUsageKeyWindowTotals(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	todaySince := now.Add(-6 * time.Hour)
	thirtyDaysSince := now.Add(-30 * 24 * time.Hour)
	seedKeyUsage := func(requestID string, keyID int64, tokens int, cost float64, at time.Time) {
		t.Helper()
		id := seedUsage(t, db, requestID, "gpt-a", tokens, 200, cost, at)
		if _, err := db.Exec(`UPDATE usage_records SET downstream_key_id=? WHERE id=?`, keyID, id); err != nil {
			t.Fatalf("assign usage to key %d: %v", keyID, err)
		}
	}
	seedKeyUsage("today-a", 11, 100, 0.2, now.Add(-time.Hour))
	seedKeyUsage("recent-a", 11, 200, 0.4, now.Add(-20*24*time.Hour))
	seedKeyUsage("old-a", 11, 400, 0.8, now.Add(-40*24*time.Hour))
	seedKeyUsage("today-b", 12, 50, 0.1, now.Add(-2*time.Hour))

	totals, err := db.Usage.KeyUsageByWindow(todaySince, thirtyDaysSince)
	if err != nil {
		t.Fatalf("key usage windows: %v", err)
	}
	if got := totals[11]; got.TodayTokens != 100 || math.Abs(got.TodayCost-0.2) > 1e-9 || got.MonthTokens != 300 || math.Abs(got.MonthCost-0.6) > 1e-9 {
		t.Fatalf("key 11 windows = %+v, want today 100/0.2 and 30-day 300/0.6", got)
	}
	if got := totals[12]; got.TodayTokens != 50 || got.MonthTokens != 50 || math.Abs(got.TodayCost-0.1) > 1e-9 || math.Abs(got.MonthCost-0.1) > 1e-9 {
		t.Fatalf("key 12 windows = %+v, want 50/0.1 in both windows", got)
	}
}

// The series endpoint powers the overview chart, so buckets must be
// contiguous, epoch-aligned and complete even where no request landed.
func TestUsageSeriesBucketsAndAlignment(t *testing.T) {
	db := openTestDB(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-4 * time.Hour)
	seedUsage(t, db, "s1", "gpt-a", 10, 200, 0.01, base.Add(5*time.Minute))
	seedUsage(t, db, "s2", "gpt-a", 20, 500, 0.02, base.Add(10*time.Minute))
	seedUsage(t, db, "s3", "gpt-b", 30, 200, 0.03, base.Add(2*time.Hour+5*time.Minute))

	series, err := db.Usage.Series(store.UsageScope{}, base, base.Add(4*time.Hour), 4)
	if err != nil {
		t.Fatalf("series: %v", err)
	}
	if series.BucketSeconds != 3600 {
		t.Fatalf("bucket seconds = %d, want 3600", series.BucketSeconds)
	}
	if len(series.Requests) != len(series.Tokens) || len(series.Requests) != len(series.Cost) || len(series.Requests) != len(series.Failed) {
		t.Fatalf("series arrays are not parallel: %d/%d/%d/%d",
			len(series.Requests), len(series.Tokens), len(series.Cost), len(series.Failed))
	}
	if got := series.Since.Minute(); got != 0 {
		t.Fatalf("series start is not hour-aligned: %s", series.Since)
	}
	if len(series.Requests) < 5 {
		t.Fatalf("series length = %d, want >= 5 buckets for a 4h span", len(series.Requests))
	}
	if series.Requests[0] != 2 || series.Failed[0] != 1 {
		t.Fatalf("first bucket = %d requests / %d failed, want 2/1", series.Requests[0], series.Failed[0])
	}
	if series.Tokens[0] != 30 {
		t.Fatalf("first bucket tokens = %d, want 30", series.Tokens[0])
	}
	if series.Requests[2] != 1 {
		t.Fatalf("bucket at +2h = %d requests, want 1", series.Requests[2])
	}
	if series.Requests[1] != 0 {
		t.Fatalf("empty bucket should stay 0, got %d", series.Requests[1])
	}
	var total int
	for _, n := range series.Requests {
		total += n
	}
	if total != 3 {
		t.Fatalf("series total = %d, want 3", total)
	}
}

func TestUsageSeriesHonorsUnalignedRangeStart(t *testing.T) {
	db := openTestDB(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	since := base.Add(16 * time.Minute)
	until := base.Add(time.Hour)
	seedUsage(t, db, "before-window", "gpt-a", 10, 200, 0.01, base.Add(15*time.Minute+30*time.Second))
	seedUsage(t, db, "inside-window", "gpt-a", 20, 200, 0.02, base.Add(16*time.Minute+30*time.Second))

	series, err := db.Usage.Series(store.UsageScope{}, since, until, 4)
	if err != nil {
		t.Fatalf("series: %v", err)
	}
	var total int
	for _, n := range series.Requests {
		total += n
	}
	if total != 1 {
		t.Fatalf("series total = %d, want only the request inside the exact range", total)
	}
	if series.Requests[0] != 1 {
		t.Fatalf("first partial bucket = %d requests, want 1", series.Requests[0])
	}
}

func TestUsageTopModelsRanksInsideWindow(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	seedUsage(t, db, "m1", "gpt-heavy", 900, 200, 0, now.Add(-10*time.Minute))
	seedUsage(t, db, "m2", "gpt-heavy", 100, 500, 0, now.Add(-20*time.Minute))
	seedUsage(t, db, "m3", "gpt-light", 50, 200, 0, now.Add(-30*time.Minute))
	seedUsage(t, db, "m4", "gpt-ancient", 99999, 200, 0, now.Add(-48*time.Hour))

	since := now.Add(-time.Hour)
	rows, err := db.Usage.TopModels(store.UsageScope{}, &since, nil, 8)
	if err != nil {
		t.Fatalf("top models: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("top models = %d rows, want 2 (the 48h-old row must be excluded)", len(rows))
	}
	if rows[0].Model != "gpt-heavy" || rows[0].Requests != 2 || rows[0].Tokens != 1000 || rows[0].Failed != 1 {
		t.Fatalf("top row = %+v", rows[0])
	}
	if rows[1].Model != "gpt-light" {
		t.Fatalf("second row = %+v", rows[1])
	}
}

func TestProxyLogFilterTimeRange(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	insert := func(requestID string, latency int, at time.Time) int64 {
		id, err := db.ProxyLog.Insert(&domain.ProxyLog{
			RequestID: requestID,
			ChannelID: 1,
			Model:     "gpt-a",
			Status:    200,
			LatencyMs: latency,
			Attempt:   1,
		})
		if err != nil {
			t.Fatalf("insert log: %v", err)
		}
		backdate(t, db, "proxy_logs", id, at)
		return id
	}
	insert("inside", 120, now.Add(-20*time.Minute))
	insert("outside", 9000, now.Add(-5*time.Hour))

	since := now.Add(-time.Hour)
	until := now
	rows, err := db.ProxyLog.ListFilter(store.ProxyLogFilter{Since: &since, Until: &until, Limit: 50})
	if err != nil {
		t.Fatalf("list filter: %v", err)
	}
	if len(rows) != 1 || rows[0].RequestID != "inside" {
		t.Fatalf("range filter returned %d rows (%+v)", len(rows), rows)
	}

	hist, err := db.ProxyLog.LatencyHistogram(1000, &since, &until)
	if err != nil {
		t.Fatalf("histogram: %v", err)
	}
	if hist.Matched != 1 || hist.Total != 1 {
		t.Fatalf("windowed histogram matched=%d total=%d, want 1/1", hist.Matched, hist.Total)
	}
	if hist.P95Ms != 120 {
		t.Fatalf("windowed p95 = %d, want 120", hist.P95Ms)
	}

	all, err := db.ProxyLog.LatencyHistogram(1000, nil, nil)
	if err != nil {
		t.Fatalf("unbounded histogram: %v", err)
	}
	if all.Matched != 2 || all.SlowCount != 1 {
		t.Fatalf("unbounded histogram matched=%d slow=%d, want 2/1", all.Matched, all.SlowCount)
	}
	if all.SampleSize != 1000 {
		t.Fatalf("sample size = %d, want 1000", all.SampleSize)
	}
}

// The average response time cannot come from usage_records (it has no latency):
// it is averaged from proxy_logs over the rows that answered 2xx, so a request
// that failed over into a success reads once instead of twice, and the failed
// attempt's timeout does not drag the number up.
func TestUsageSummaryAverageLatency(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Minute)
	since := now.Add(-time.Hour)
	until := now

	insertLog := func(requestID string, status, latency int, at time.Time) {
		t.Helper()
		id, err := db.ProxyLog.Insert(&domain.ProxyLog{
			RequestID: requestID, ChannelID: 1, Model: "gpt-a",
			Status: status, LatencyMs: latency, Attempt: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		backdate(t, db, "proxy_logs", id, at)
	}
	// Two successes inside the window, one of them after a failed attempt.
	seedUsage(t, db, "req-fast", "gpt-a", 10, 200, 0.01, now.Add(-30*time.Minute))
	seedUsage(t, db, "req-slow", "gpt-a", 10, 200, 0.01, now.Add(-20*time.Minute))
	insertLog("req-fast", 200, 100, now.Add(-30*time.Minute))
	insertLog("req-slow", 500, 9000, now.Add(-21*time.Minute))
	insertLog("req-slow", 200, 300, now.Add(-20*time.Minute))
	// The end-to-end wall clock is the aggregate's latency when present, while
	// the row's own upstream latency remains independent.
	endToEnd, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "req-end-to-end", ChannelID: 1, Model: "gpt-a",
		Status: 200, LatencyMs: 0, ElapsedMs: 1000, Attempt: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "proxy_logs", endToEnd, now.Add(-19*time.Minute))
	// Only the final row represents the request in aggregate views. A
	// superseded 2xx hop must not add a second latency sample.
	seedUsage(t, db, "req-repeated-success", "gpt-a", 10, 200, 0.01, now.Add(-10*time.Minute))
	firstSuccess, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "req-repeated-success", ChannelID: 1, Model: "gpt-a",
		Status: 200, LatencyMs: 100000, Attempt: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "proxy_logs", firstSuccess, now.Add(-10*time.Minute))
	finalSuccess, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "req-repeated-success", ChannelID: 2, Model: "gpt-a",
		Status: 200, LatencyMs: 600, Attempt: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "proxy_logs", finalSuccess, now.Add(-10*time.Minute))
	if err := db.ProxyLog.MarkSuperseded("req-repeated-success", finalSuccess); err != nil {
		t.Fatal(err)
	}
	if firstSuccess == finalSuccess {
		t.Fatal("expected distinct attempt rows")
	}
	// A failure and an out-of-window success must not contribute.
	insertLog("req-dead", 502, 60000, now.Add(-10*time.Minute))
	insertLog("req-old", 200, 5000, now.Add(-3*time.Hour))
	// A different key's traffic is out of scope when the summary is scoped.
	// Both tables are written for it: usage_records is what carries the scope
	// (and its own success count), proxy_logs is what carries the latency.
	otherKeyUsage, err := db.Usage.Insert(&domain.UsageRecord{
		RequestID: "req-other", ChannelID: 1, Model: "gpt-a", Path: "chat/completions",
		TotalTokens: 10, Status: 200, Cost: 0.01, DownstreamKeyID: 99,
	})
	if err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "usage_records", otherKeyUsage, now.Add(-15*time.Minute))
	otherKeyLog, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "req-other", ChannelID: 1, Model: "gpt-a", Status: 200, LatencyMs: 4000,
		DownstreamKeyID: 99,
	})
	if err != nil {
		t.Fatal(err)
	}
	backdate(t, db, "proxy_logs", otherKeyLog, now.Add(-15*time.Minute))

	summary, err := db.Usage.SummaryRange(store.UsageScope{}, &since, &until)
	if err != nil {
		t.Fatal(err)
	}
	if summary.AvgLatencyMs != 1200 {
		t.Fatalf("avg latency = %d, want 1200 ((100+300+600+4000+1000)/5)", summary.AvgLatencyMs)
	}
	keyID := int64(99)
	scoped, err := db.Usage.SummaryRange(store.UsageScope{DownstreamKeyID: &keyID}, &since, &until)
	if err != nil {
		t.Fatal(err)
	}
	if scoped.AvgLatencyMs != 4000 {
		t.Fatalf("scoped avg latency = %d, want the other key's 4000", scoped.AvgLatencyMs)
	}

	// Nothing succeeded in this window: the summary reports no latency at all
	// instead of a confident zero.
	emptyWindow := now.Add(-5 * time.Minute)
	none, err := db.Usage.SummaryRange(store.UsageScope{}, &until, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = emptyWindow
	if none.OkCount != 0 || none.AvgLatencyMs != 0 {
		t.Fatalf("empty window = %+v, want no samples", none)
	}
}

func TestCompleteStreamRecalculatesTokensPerSecond(t *testing.T) {
	db := openTestDB(t)
	id, err := db.ProxyLog.Insert(&domain.ProxyLog{
		RequestID: "stream-tps", Model: "gpt-a", Status: 200, Stream: true,
		CompletionTokens: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ProxyLog.UpdateMetaByRequestID("stream-tps", 1000, "cli", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.ProxyLog.CompleteStreamByID(id, 3000, 3000, 500, "ok", "", ""); err != nil {
		t.Fatal(err)
	}
	var tps float64
	if err := db.QueryRow(`SELECT tokens_per_second FROM proxy_logs WHERE id=?`, id).Scan(&tps); err != nil {
		t.Fatal(err)
	}
	if got := math.Round(tps); got != 67 {
		t.Fatalf("tokens_per_second = %.3f, want 66.7 (100 tokens / 1.5s after first byte and queue)", tps)
	}
}
