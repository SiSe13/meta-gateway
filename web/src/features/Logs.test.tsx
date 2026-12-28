import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { I18nProvider } from "../i18n";
import { SessionProvider, useSession } from "../session";
import { ToastProvider } from "../toast";
import { Logs } from "./Logs";
import { buildRequestDiagnostic, logQueueMs, logTotalLatencyMs } from "./logs/diagnostic";

function LocationProbe() {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <div data-testid="location">{location.search}</div>
      <button onClick={() => navigate("/logs?model=gpt-image-2&q=req-image")}>
        Follow log link
      </button>
      <button onClick={() => navigate(-1)}>Go back</button>
    </>
  );
}

function ConnectedLogs() {
  const { client } = useSession();
  return client ? <Logs /> : null;
}

function renderLogs(initialEntry = "/logs", rows?: unknown[]) {
  const requests: URLSearchParams[] = [];
  const histogramRequests: URLSearchParams[] = [];
  const paths: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      paths.push(url.pathname);
      let body: unknown = [];
      if (url.pathname === "/admin/relay/live") {
        const events = (rows ?? []).map(
          (row) => `event: request\ndata: ${JSON.stringify(row)}\n\n`,
        );
        return new Response(events.join(""), { headers: { "Content-Type": "text/event-stream" } });
      } else if (url.pathname === "/admin/proxy-logs") {
        requests.push(url.searchParams);
        const logRows = rows ?? [
          {
            id: 2,
            request_id: "req-fast",
            model: "fast-model",
            status: 200,
            latency_ms: 100,
            attempt: 1,
            client_ip: "203.0.113.7",
          },
          {
            id: 1,
            request_id: "req-slow",
            model: "slow-model",
            status: 502,
            latency_ms: 6000,
            attempt: 1,
          },
        ];
        body =
          url.searchParams.get("slow_only") === "true"
            ? logRows.filter((row) => Number((row as { latency_ms?: number }).latency_ms) >= 5000)
            : logRows;
      } else if (url.pathname === "/admin/downstream-keys") {
        // The log page resolves downstream_key_id → name for both the token
        // filter and the expanded row's chain.
        body = [
          { id: 9, name: "cli-token", enabled: true, created_at: "2026-09-01T00:00:00Z" },
          { id: 4, name: "web-app", enabled: true, created_at: "2026-09-01T00:00:00Z" },
        ];
      } else if (url.pathname === "/admin/decision-snapshot") {
        body = {
          id: 1,
          request_id: url.searchParams.get("request_id"),
          model: "gpt-5",
          route_id: 7,
          selected_channel_id: 3,
          attempt: 1,
          payload: {
            routing_mode: "latency",
            sticky_reason: "cooling_down",
            candidates: [
              {
                eligible: true,
                score: 95,
                candidate: { channel: { id: 3, name: "主线路" } },
              },
              {
                eligible: false,
                reasons: ["member_disabled"],
                candidate: { channel: { id: 4, name: "备用线路" } },
              },
            ],
            replay_decisions: [
              {
                stage: "upstream_response_received_downstream_not_started",
                error_class: "upstream_status_402",
                allow_cross_channel_failover: true,
                reason_code: "no_alternative_candidate",
              },
              {
                stage: "no_response",
                error_class: "replay_stopped_upstream_accepted_stream_failed",
                allow_cross_channel_failover: false,
                reason_code: "upstream_accepted_stream_failed",
              },
              {
                stage: "upstream_response_received_downstream_not_started",
                error_class: "upstream_status",
                allow_key_rotation: true,
                allow_cross_channel_failover: true,
                reason_code: "key_rotation_after_refusal",
              },
            ],
          },
          created_at: "2026-09-30T10:00:00Z",
        };
      } else if (url.pathname.endsWith("/latency-histogram")) {
        histogramRequests.push(url.searchParams);
        body = {
          buckets: [1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0],
          total: 2,
          slow_count: 1,
          p50_ms: 100,
          p95_ms: 6000,
          p99_ms: 6000,
          matched: 2,
          sample_size: 20000,
        };
      }
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const utils = render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <SessionProvider>
          <MemoryRouter initialEntries={[initialEntry]}>
            <ToastProvider>
              <Logs />
            </ToastProvider>
            <LocationProbe />
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { requests, histogramRequests, paths, ...utils };
}

function enterDateSegment(label: string, segmentType: string, value: string) {
  const group = screen.getByRole("group", { name: label });
  const segment = group.querySelector<HTMLElement>(`[data-type="${segmentType}"]`);
  if (!segment) throw new Error(`Missing ${segmentType} segment in ${label} date picker`);
  segment.focus();
  for (const digit of value) {
    fireEvent(
      segment,
      new InputEvent("beforeinput", {
        bubbles: true,
        cancelable: true,
        inputType: "insertText",
        data: digit,
      }),
    );
  }
}

describe("proxy log filters", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("does not offer a row window above the API limit", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");

    fireEvent.click(screen.getByRole("button", { name: "Rows loaded" }));
    expect(await screen.findByRole("option", { name: "500 rows" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "1000 rows" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("option", { name: "500 rows" }));

    await waitFor(() => expect(requests.at(-1)?.get("limit")).toBe("500"));
  });

  it("navigates admin log views through links and restores the filters on back", async () => {
    renderLogs("/logs?model=fast-model&channel_id=7&status=success");
    const navigation = within(screen.getByRole("navigation", { name: "Logs" }));
    const requestLogs = navigation.getByRole("link", { name: "Request Logs" });
    const live = navigation.getByRole("link", { name: "Live Trace" });
    const discovery = navigation.getByRole("link", { name: "Model Discovery" });
    expect(requestLogs).toHaveAttribute("aria-current", "page");
    expect(live).toHaveAttribute("href", "/logs?tab=live");
    fireEvent.click(live);
    expect(live).toHaveAttribute("aria-current", "page");
    fireEvent.click(discovery);
    expect(discovery).toHaveAttribute("aria-current", "page");
    fireEvent.click(screen.getByRole("button", { name: "Go back" }));
    fireEvent.click(screen.getByRole("button", { name: "Go back" }));
    expect(requestLogs).toHaveAttribute("aria-current", "page");
    expect(screen.getByTestId("location")).toHaveTextContent("model=fast-model");
    expect(await screen.findByText("fast-model")).toBeInTheDocument();
  });

  it("displays target channel names from live events without interpreting them as IDs", async () => {
    const frame = {
      model: "sample",
      protocol: "openai",
      started_at: new Date().toISOString(),
      duration_ms: 20,
      round: 1,
      status: "success",
    };
    renderLogs("/logs?tab=live", [
      { ...frame, request_id: "req-a", target_channel: "上海上游" },
      { ...frame, request_id: "req-b", target_channel: "007" },
    ]);
    expect(await screen.findByRole("cell", { name: /上海上游/ })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: /007/ })).toBeInTheDocument();
  });

  it("keeps keyword search separate from exact model filtering", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");
    expect(screen.getByRole("button", { name: "Reset" })).toBeInTheDocument();
    fireEvent.change(screen.getByRole("textbox", { name: "Search errors / paths / request ID" }), {
      target: { value: " quota " },
    });
    const filterBar = document.querySelector(".log-filter-main");
    expect(filterBar).toContainElement(screen.getByRole("textbox", { name: "Model" }));
    expect(screen.queryByRole("textbox", { name: "Upstream request ID" })).not.toBeInTheDocument();
    const actionRow = document.querySelector(".log-filter-action-row");
    const actionButtons = within(actionRow as HTMLElement)
      .getAllByRole("button")
      .map((button) => button.textContent?.trim());
    expect(actionButtons).toEqual(["Reset", "Query", "Export CSV"]);
    expect(screen.getByRole("button", { name: "Reset" }).querySelector("svg")).toBeNull();
    expect(actionRow).toContainElement(screen.getByRole("button", { name: "Reset" }));
    expect(actionRow).toContainElement(screen.getByRole("button", { name: "Query" }));
    expect(actionRow).toContainElement(screen.getByRole("button", { name: "Export CSV" }));
    expect(screen.getByRole("button", { name: "Status" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Type" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Request IP" })).toBeInTheDocument();
    fireEvent.change(screen.getByRole("textbox", { name: "Model" }), {
      target: { value: " gpt-image-2 " },
    });
    expect(requests).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Query" }));
    await waitFor(() =>
      expect(Object.fromEntries(requests.at(-1)!)).toMatchObject({
        q: "quota",
        model: "gpt-image-2",
      }),
    );
    expect(requests.at(-1)!.has("upstream_request_id")).toBe(false);
  });

  it("drops the retired upstream request ID URL filter", async () => {
    const { requests } = renderLogs("/logs?upstream_request_id=up-old");
    await screen.findByText("fast-model");
    await waitFor(() => expect(screen.getByTestId("location")).not.toHaveTextContent("upstream"));
    expect(requests.at(-1)!.has("upstream_request_id")).toBe(false);
  });

  it("shows the token name, combined token usage and second-based durations", async () => {
    renderLogs("/logs", [
      {
        id: 8,
        request_id: "req-view-only",
        downstream_key_id: 9,
        model: "gpt-5",
        status: 200,
        latency_ms: 1472,
        first_byte_ms: 300,
        stream: true,
        total_tokens: 120,
        prompt_tokens: 100,
        completion_tokens: 20,
        cache_read_tokens: 50,
        reasoning_effort: "high",
        attempt: 1,
      },
    ]);

    expect(await screen.findByText("cli-token")).toBeInTheDocument();
    expect(screen.queryByText("req-view-only")).not.toBeInTheDocument();
    expect(screen.getByText("Cache ↓ 50")).toBeInTheDocument();
    expect(screen.getByText("1.5s")).toBeInTheDocument();
    expect(screen.getByTitle("Input / output")).toHaveTextContent("100 / 20");
    expect(screen.getByText("0.300 s")).toBeInTheDocument();
    expect(screen.getByText("High (high)")).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Reasoning effort" })).toBeInTheDocument();
    expect(screen.getByRole("columnheader", { name: "Latency" })).toBeInTheDocument();
  });

  it("does not call an upstream HTTP rejection an incomplete stream", async () => {
    renderLogs("/logs", [
      {
        id: 45,
        request_id: "req-concurrency-reject",
        model: "deepseek-v4.1-flash-1214",
        status: 400,
        latency_ms: 12000,
        queue_ms: 900,
        attempt: 1,
        stream: true,
        completion_outcome: "failed",
        error_brief: "upstream_concurrency_limit",
        error_detail: "upstream reported that its concurrency limit was reached",
        first_byte_ms: 0,
      },
    ]);
    await screen.findByText("deepseek-v4.1-flash-1214");
    expect(screen.getByText("Upstream concurrency limit")).toBeInTheDocument();
    expect(screen.queryByText("Stream incomplete")).not.toBeInTheDocument();
    expect(screen.getByText("0.9s")).toBeInTheDocument();
  });

  it("submits the same filters from the form and clears slow-only too", async () => {
    const { requests } = renderLogs("/logs?model=old&q=quota&status=failed");
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("switch", { name: "Slow only (≥5s)" }));
    await waitFor(() => expect(screen.queryByText("fast-model")).not.toBeInTheDocument());
    expect(screen.getByText("slow-model")).toBeInTheDocument();
    await waitFor(() => expect(requests.at(-1)!.get("slow_only")).toBe("true"));
    expect(screen.getByTestId("location")).toHaveTextContent("slow_only=true");
    const search = screen.getByRole("textbox", { name: "Search errors / paths / request ID" });
    fireEvent.change(search, { target: { value: "new-error" } });
    fireEvent.submit(search.closest("form")!);
    await waitFor(() => expect(requests.at(-1)!.get("q")).toBe("new-error"));
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    await waitFor(() => expect(requests.at(-1)!.get("slow_only")).toBeNull());
    expect(screen.getByRole("switch", { name: "Slow only (≥5s)" })).not.toBeChecked();
    expect(screen.getByRole("button", { name: "Status" })).toHaveTextContent("All statuses");
    expect(screen.getByTestId("location")).toBeEmptyDOMElement();
    expect(await screen.findByText("fast-model")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reset" })).toBeInTheDocument();
  });

  it("applies status, request type and client IP filters", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");
    expect(screen.queryByRole("button", { name: "More filters" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Status" }));
    fireEvent.click(await screen.findByRole("option", { name: "Successful" }));
    fireEvent.click(screen.getByRole("button", { name: "Type" }));
    fireEvent.click(await screen.findByRole("option", { name: "Stream" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Request IP" }), {
      target: { value: "203.0.113.7" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Query" }));

    await waitFor(() => {
      expect(requests.at(-1)?.get("status")).toBe("success");
      expect(requests.at(-1)?.get("request_type")).toBe("stream");
      expect(requests.at(-1)?.get("client_ip")).toBe("203.0.113.7");
    });
  });

  it("uses a concise empty result instead of guessing whether logs exist", async () => {
    renderLogs("/logs?q=does-not-exist", []);

    expect(await screen.findByText("No request records")).toBeInTheDocument();
    expect(screen.getByText("Adjust the filters and search again.")).toBeInTheDocument();
    expect(screen.queryByText("Rows do exist — they just do not match.")).not.toBeInTheDocument();
  });

  it("keeps Reset available when an applied filter is erased but not submitted", async () => {
    renderLogs("/logs?model=old");
    await screen.findByText("fast-model");
    fireEvent.change(screen.getByRole("textbox", { name: "Model" }), { target: { value: "" } });
    expect(screen.getByRole("button", { name: "Reset" })).toBeInTheDocument();
  });

  it("treats the time range as a filter and clears a custom range", async () => {
    const { requests, container } = renderLogs(
      "/logs?range=custom&from=2026-10-01T00:00:00.000Z&to=2026-10-02T00:00:00.000Z",
      [],
    );
    await screen.findByText("No request records");
    const filterBar = within(container.querySelector(".log-filter-bar")!);
    expect(filterBar.getByRole("button", { name: "Reset" })).toBeInTheDocument();
    expect(requests[0]?.get("since")).toBe("2026-10-01T00:00:00.000Z");

    fireEvent.click(filterBar.getByRole("button", { name: "Reset" }));
    await waitFor(() => expect(screen.getByTestId("location")).toBeEmptyDOMElement());
    await waitFor(() => expect(requests.at(-1)?.get("since")).toBeTruthy());
    expect(screen.queryByText("No request records")).not.toBeInTheDocument();
  });

  // "Which token made this call" is the one dimension the row cannot imply:
  // the id is logged, the name is not, so both the filter and the expanded row
  // read it back from the token list.
  it("filters the list by client token and clears it again", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("button", { name: "Token" }));
    fireEvent.click(screen.getByRole("option", { name: "cli-token" }));
    await waitFor(() => expect(requests.at(-1)!.get("downstream_key_id")).toBe("9"));
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    await waitFor(() => expect(requests.at(-1)!.get("downstream_key_id")).toBeNull());
    expect(screen.getByRole("button", { name: "Token" })).toHaveTextContent("All tokens");
  });

  it("shows the token filter when the URL already carries a token filter", async () => {
    renderLogs("/logs?downstream_key_id=9");
    await screen.findByText("fast-model");
    expect(screen.getByRole("button", { name: "Token" })).toHaveTextContent("cli-token");
  });

  it("updates drafts when a link navigates to different log filters", async () => {
    renderLogs("/logs?model=old");
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("button", { name: "Follow log link" }));
    expect(screen.getByRole("textbox", { name: "Model" })).toHaveValue("gpt-image-2");
    expect(screen.getByRole("textbox", { name: "Search errors / paths / request ID" })).toHaveValue(
      "req-image",
    );
    expect(screen.queryByRole("textbox", { name: "Upstream request ID" })).not.toBeInTheDocument();
  });
});

describe("log row drill-down", () => {
  it("shows the resolved client IP in request records", async () => {
    renderLogs();

    expect(await screen.findByText("fast-model")).toBeInTheDocument();
    expect(screen.getByText("203.0.113.7")).toBeInTheDocument();
  });

  it("expands legacy rows with blank request IDs independently", async () => {
    renderLogs("/logs", [
      { id: 2, request_id: "", model: "legacy-one", status: 200, attempt: 1 },
      { id: 1, request_id: "", model: "legacy-two", status: 200, attempt: 1 },
    ]);

    const firstModel = await screen.findByText("legacy-one");
    fireEvent.click(firstModel);

    await waitFor(() => expect(document.querySelectorAll(".log-decision-row")).toHaveLength(1));
    expect(firstModel.closest("tr")?.nextElementSibling).toHaveClass("log-decision-row");

    const secondModel = screen.getByText("legacy-two");
    fireEvent.click(secondModel);
    await waitFor(() => expect(document.querySelectorAll(".log-decision-row")).toHaveLength(1));
    expect(secondModel.closest("tr")?.nextElementSibling).toHaveClass("log-decision-row");
  });

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  // A request that failed over used to appear once per channel and the operator
  // had to stitch the walk together from request ids. Now the list carries ONE
  // row whose trail names every stop, and expanding it shows what each stop said.
  it("shows the failover walk in the row and its per-hop errors when expanded", async () => {
    renderLogs("/logs", [
      {
        id: 9,
        request_id: "req-failover",
        model: "gpt-5",
        status: 200,
        latency_ms: 900,
        attempt: 2,
        channel_id: 3,
        created_at: "2026-09-30T10:00:00Z",
        attempts: [
          {
            log_id: 7,
            attempt: 1,
            channel_id: 1,
            model: "gpt-5",
            status: 429,
            latency_ms: 120,
            error_brief: "upstream_status_429",
            error_detail: "rate limited by upstream",
            created_at: "2026-09-30T10:00:00Z",
          },
          {
            log_id: 8,
            attempt: 1,
            key_retries: 1,
            channel_id: 2,
            model: "gpt-5",
            status: 502,
            latency_ms: 300,
            error_brief: "upstream_status_502",
            error_detail: "bad gateway from origin",
            created_at: "2026-09-30T10:00:01Z",
          },
          {
            log_id: 9,
            attempt: 2,
            channel_id: 3,
            model: "gpt-5",
            status: 200,
            latency_ms: 900,
            created_at: "2026-09-30T10:00:02Z",
            final: true,
          },
        ],
      },
    ]);
    await screen.findByText("gpt-5");

    // The compact trail lives in the channel cell: stops in walk order, failed
    // ones carrying their status.
    expect(screen.getByText("3 attempts")).toBeInTheDocument();
    expect(screen.getAllByText("Unnamed channel").length).toBeGreaterThan(0);
    expect(screen.queryByText("#1")).not.toBeInTheDocument();
    expect(screen.getByText("429")).toBeInTheDocument();
    expect(screen.getByText("502")).toBeInTheDocument();

    fireEvent.click(screen.getByText("gpt-5"));
    expect(await screen.findByText("Failover chain")).toBeInTheDocument();
    expect(screen.getByText("3 hops")).toBeInTheDocument();
    expect(screen.getByText("rate limited by upstream")).toBeInTheDocument();
    expect(screen.getByText("bad gateway from origin")).toBeInTheDocument();
    expect(screen.getByText("final")).toBeInTheDocument();
    // The walk is numbered, so a screenshot-free bug report can cite a hop.
    expect(screen.getByText("attempt 1")).toBeInTheDocument();
    expect(screen.getByText("attempt 3")).toBeInTheDocument();
  });

  it("labels a failed final hop as the last attempt, not the final answer", async () => {
    renderLogs("/logs", [
      {
        id: 10,
        request_id: "req-failed-final-hop",
        model: "gpt-5",
        status: 502,
        latency_ms: 500,
        attempt: 2,
        channel_id: 3,
        created_at: "2026-09-30T10:00:00Z",
        attempts: [
          {
            log_id: 9,
            attempt: 1,
            channel_id: 2,
            model: "gpt-5",
            status: 502,
            latency_ms: 300,
            error_detail: "upstream timeout",
            created_at: "2026-09-30T10:00:00Z",
          },
          {
            log_id: 10,
            attempt: 2,
            channel_id: 3,
            model: "gpt-5",
            status: 502,
            latency_ms: 500,
            error_detail: "context canceled",
            created_at: "2026-09-30T10:00:00Z",
            final: true,
          },
        ],
      },
    ]);

    fireEvent.click(await screen.findByText("gpt-5"));
    expect(await screen.findByText("Failover chain")).toBeInTheDocument();
    expect(screen.getByText("last attempt")).toBeInTheDocument();
    expect(screen.queryByText("final")).not.toBeInTheDocument();
  });

  it("distinguishes persistent reasoning from the requested effort", async () => {
    localStorage.setItem("balbo.locale", "zh-CN");
    const rows = [
      { reasoning_effort: "disabled" },
      { reasoning_effort: "disabled", reasoning_persistent: true },
      { reasoning_persistent: true },
      { reasoning_effort: "xhigh", reasoning_persistent: true, mapped_reasoning_effort: "high" },
    ];
    renderLogs(
      "/logs",
      rows.map((fields, id) => ({
        id,
        request_id: `req-${id}`,
        model: `model-${id}`,
        status: 200,
        latency_ms: 100,
        attempt: 1,
        ...fields,
      })),
    );
    await screen.findByText("model-1");
    expect(screen.getByText("已关闭 (disabled)")).toBeInTheDocument();
    expect(screen.getByText("已关闭 (disabled) · 持续 (persistent)")).toBeInTheDocument();
    expect(screen.getByText("持续 (persistent)")).toBeInTheDocument();
    expect(screen.getByText("极高 (xhigh) · 持续 (persistent)")).toBeInTheDocument();
    const expectedDetails = [
      { effort: "已关闭 (disabled)" },
      { effort: "已关闭 (disabled)", persistent: true },
      { persistent: true },
      { effort: "极高 (xhigh) → 高 (high)", persistent: true },
    ];
    for (const [id, expected] of expectedDetails.entries()) {
      fireEvent.click(screen.getByText(`model-${id}`));
      const details = within(document.querySelector(".log-details") as HTMLElement);
      if (expected.effort) {
        expect(details.getByText("推理强度")).toBeInTheDocument();
        expect(details.getByText(expected.effort)).toBeInTheDocument();
      } else {
        expect(details.queryByText("推理强度")).not.toBeInTheDocument();
      }
      if (expected.persistent) {
        expect(details.getByText("持续模式")).toBeInTheDocument();
        expect(details.getByText("持续 (persistent)")).toBeInTheDocument();
      } else {
        expect(details.queryByText("持续模式")).not.toBeInTheDocument();
      }
    }
  });

  it("shows routing modes and decision reasons in Chinese", async () => {
    localStorage.setItem("balbo.locale", "zh-CN");
    renderLogs("/logs", [
      {
        id: 12,
        request_id: "req-decision",
        model: "gpt-5",
        status: 200,
        latency_ms: 400,
        reasoning_effort: "xhigh",
        mapped_reasoning_effort: "high",
        attempt: 1,
        channel_id: 3,
        created_at: "2026-09-30T10:00:00Z",
      },
    ]);

    expect(
      await screen.findByText("极高 (xhigh)", { selector: ".log-effort" }),
    ).toBeInTheDocument();
    fireEvent.click(await screen.findByText("gpt-5"));
    expect(await screen.findByText("路由决策")).toBeInTheDocument();
    expect(screen.getByText("极高 (xhigh) → 高 (high)")).toBeInTheDocument();
    expect(screen.getByText("延迟优先")).toBeInTheDocument();
    expect(screen.getByText("粘性未中：冷却中")).toBeInTheDocument();
    expect(screen.getAllByText("跨渠道重试未获准").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("允许跨渠道重试（如仍有可用渠道）")).toBeInTheDocument();
    expect(screen.getByText("请求允许切换，但当前没有其他可用渠道")).toBeInTheDocument();
    expect(screen.getByText("当前失败允许尝试 Key 池中的下一个密钥")).toBeInTheDocument();
    expect(
      screen.getByText("上游已返回 2xx，但流首字节超时；为避免重复执行和重复计费，已停止切换"),
    ).toBeInTheDocument();
    expect(screen.getByText("成员已停用")).toBeInTheDocument();
    expect(screen.queryByText("latency")).not.toBeInTheDocument();
    expect(screen.queryByText("cooling_down")).not.toBeInTheDocument();
    expect(screen.queryByText("member_disabled")).not.toBeInTheDocument();
  });

  // A row answers "what happened"; the operator still has to ask "for whom,
  // through what, and to which endpoint". The expansion carries that chain plus
  // the forensics the collapsed row has no room for.
  it("expands into the request chain and the row's details", async () => {
    renderLogs("/logs", [
      {
        id: 5,
        request_id: "req-chain",
        model: "gpt-5",
        status: 200,
        latency_ms: 1472,
        attempt: 2,
        channel_id: 3,
        route_id: 7,
        route_pattern: "gpt-*",
        path: "chat/completions",
        client_family: "claude-cli",
        client_ua: "claude-cli/2.1.207 (external, sdk-cli)",
        stream: true,
        first_byte_ms: 300,
        downstream_key_id: 9,
        session_id: "S-4E26GV4NT6R5C",
        upstream_url: "https://up.example.com/v1/chat/completions",
        upstream_model: "gpt-5-real",
        upstream_request_id: "up-777",
        key_fingerprint: "9f2c41ab77de0088",
        tokens_per_second: 42.5,
        upstream_key_id: 141,
        upstream_key_name: "cc",
        prompt_tokens: 100,
        completion_tokens: 20,
        total_tokens: 120,
        reasoning_effort: "max",
        mapped_reasoning_effort: "high",
        created_at: "2026-09-30T10:00:00Z",
      },
    ]);
    await screen.findByText("gpt-5");
    expect(screen.getByText("Unnamed channel")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Unnamed channel" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open connection" })).not.toBeInTheDocument();
    expect(screen.getByText("Unnamed channel")).not.toHaveTextContent("https://up.example.com");
    fireEvent.click(screen.getByRole("button", { name: "Upstream connection" }));
    expect(await screen.findByRole("dialog", { name: "Upstream connection" })).toHaveTextContent(
      "https://up.example.com/v1/chat/completions",
    );
    fireEvent.click(screen.getByText("gpt-5"));

    expect(await screen.findByText("Request chain")).toBeInTheDocument();
    // Scoped to the chain: the token filter select carries the same name as an
    // <option>, and the collapsed row is still on screen.
    const chain = document.querySelector(".log-chain") as HTMLElement;
    const details = document.querySelector(".log-details") as HTMLElement;
    // Token id → name, read back from the token list.
    expect(within(chain).getByText("cli-token")).toBeInTheDocument();
    // The hop is a link to the token, through the Keys page's search box —
    // that page has no per-row detail view to link to.
    expect(within(chain).getByRole("link", { name: "cli-token" })).toHaveAttribute(
      "href",
      "/keys?search=cli-token",
    );
    // The stored path is the relay's endpoint name; the client's ingress path
    // has the /v1 prefix it is mounted under.
    expect(within(chain).getByText("/v1/chat/completions")).toBeInTheDocument();
    expect(within(chain).getByRole("link", { name: "gpt-*" })).toHaveAttribute(
      "href",
      "/models?model=gpt-*",
    );
    expect(within(chain).getByText("Unnamed channel")).toBeInTheDocument();
    expect(within(chain).queryByRole("link", { name: "Unnamed channel" })).not.toBeInTheDocument();
    expect(within(chain).queryByText(/^#\d+$/)).not.toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "gpt-*" })).toHaveLength(2);
    // The ingress hop names the client by its raw User-Agent rather than by the
    // coarse bucket: the bucket only covers clients the classifier was taught,
    // and the string is what identifies everyone else.
    expect(
      within(chain).getByText(/claude-cli\/2\.1\.207 \(external, sdk-cli\)/),
    ).toBeInTheDocument();
    expect(
      within(chain).getByText("https://up.example.com/v1/chat/completions"),
    ).toBeInTheDocument();
    // Which upstream key served it: the id is stored, the name is joined in, and
    // the hop goes straight to that channel's key list (?keys= deep-link).
    expect(within(chain).getByText("cc")).toBeInTheDocument();
    expect(within(chain).queryByText("#141")).not.toBeInTheDocument();
    expect(within(chain).getByRole("link", { name: "cc" })).toHaveAttribute(
      "href",
      "/channels?keys=3",
    );
    // Details: what the upstream called it, what it cost, which key served it.
    expect(within(details).getByText("up-777")).toBeInTheDocument();
    expect(within(details).getByText("S-4E26GV4NT6R5C")).toBeInTheDocument();
    expect(within(details).queryByText(/^team:4:key:5:/)).not.toBeInTheDocument();
    expect(within(details).getByText("42.5 tok/s")).toBeInTheDocument();
    expect(within(details).getByText("9f2c41ab77de0088")).toBeInTheDocument();
    expect(within(details).getByText("Max (max) → High (high)")).toBeInTheDocument();
    expect(within(details).getByText("100 / 20")).toBeInTheDocument();
  });

  // "unknown" is the same answer for every caller the classifier has not been
  // taught, so the column falls back to the raw User-Agent: a row still says who
  // called instead of saying nothing. The family stays the label when it is
  // known (above), which keeps one scannable word per recognized client.
  it("names an unrecognized client by its raw User-Agent", async () => {
    renderLogs("/logs", [
      {
        id: 6,
        request_id: "req-unknown",
        model: "gpt-5",
        status: 200,
        latency_ms: 100,
        attempt: 1,
        client_family: "unknown",
        client_ua: "Zed/0.200.0",
        created_at: "2026-09-30T10:00:00Z",
      },
    ]);
    // The row arrives with the query; the client cell is the assertion.
    await screen.findByText("gpt-5");
    const cell = document.querySelector(".log-client") as HTMLElement;
    expect(cell.textContent).toBe("Zed/0.200.0");
    // The exact string stays one hover away for recognized clients too.
    expect(cell).toHaveAttribute("title", "Zed/0.200.0");
  });

  // 三色竖条使用原有耗时阈值，边界值与零耗时均有明确状态。
  it.each([
    [0, "", "0.0s"],
    [4999, "", "5.0s"],
    [5000, "is-warn", "5.0s"],
    [8999, "is-warn", "9.0s"],
    [9000, "is-slow", "9.0s"],
  ])("colors the duration at %i ms", async (latency, tone, display) => {
    renderLogs("/logs", [
      {
        id: 5,
        request_id: "req-bar",
        model: "gpt-5",
        status: 200,
        latency_ms: latency,
        attempt: 1,
        channel_id: 3,
      },
    ]);
    await screen.findByText("gpt-5");
    const duration = screen.getByText(display).closest(".log-duration");
    const stack = duration?.closest(".log-latency-stack");
    expect(duration).toHaveClass("log-duration");
    expect(duration?.className).toBe(`log-latency-line log-duration${tone ? ` ${tone}` : ""}`);
    if (tone) expect(stack).toHaveClass(tone);
    else expect(stack).not.toHaveClass("is-warn", "is-slow");
    expect(duration?.parentElement).toHaveAttribute(
      "title",
      "Total includes upstream attempts, stream delivery, and concurrency queue. Green below 5s, amber from 5s to under 9s, red at 9s and above.",
    );
  });

  it("combines latency data and exposes per-request token and cost breakdowns", async () => {
    const now = new Date();
    const createdAt = new Date(now.getTime() - 60 * 60 * 1000).toISOString();
    const row = {
      id: 10,
      request_id: "req-detail",
      model: "gpt-5",
      status: 200,
      latency_ms: 140000,
      first_byte_ms: 1840,
      stream: true,
      tokens_per_second: 54.2,
      path: "/v1/responses/compact",
      client_ip: "203.0.113.9",
      prompt_tokens: 3111,
      completion_tokens: 7601,
      total_tokens: 143704,
      cache_read_tokens: 132992,
      cache_creation_tokens: 0,
      cost: 0.00095531,
      billing: [
        {
          status: "settled",
          cost: 0.00095531,
          prompt_tokens: 3111,
          completion_tokens: 7601,
          total_tokens: 143704,
          cache_read_tokens: 132992,
          cache_creation_tokens: 0,
          evidence: {
            source: "manual",
            ratio: 0.01,
            ordinary_input_tokens: 3111,
            cache_read_tokens: 132992,
            cache_write_tokens: 0,
            rates: {
              input_per_1k: 2,
              output_per_1k: 10,
              cache_per_1k: 0.1,
              cache_write_per_1k: 2,
              per_request: 0,
              multiplier: 1,
              timezone: "UTC",
            },
          },
        },
      ],
      attempt: 1,
      channel_id: 3,
      route_id: 4,
      route_pattern: "gpt-5",
      created_at: createdAt,
    };
    const { container } = renderLogs("/logs", [row]);
    await screen.findByText("gpt-5", { selector: "strong" });
    expect(screen.getByText("1.840 s")).toBeInTheDocument();
    expect(screen.getByText("2m 20s")).toBeInTheDocument();
    expect(screen.getByText("54.2 tok/s")).toBeInTheDocument();
    expect(screen.getByText("Stream")).toBeInTheDocument();
    expect(screen.getByText("Compaction")).toBeInTheDocument();

    const headers = Array.from(container.querySelectorAll("thead th"), (cell) => cell.textContent);
    expect(headers.indexOf("Request IP")).toBe(headers.indexOf("Channel") + 1);
    expect(headers).toContain("Latency");
    expect(headers).not.toContain("Type");
    const statusCell = container.querySelector(".log-status-cell");
    expect(statusCell).toHaveTextContent("200");
    expect(statusCell?.querySelector(".log-kind-badges")).toHaveTextContent("Stream");
    expect(statusCell?.querySelector(".log-kind-badges")).toHaveTextContent("Compaction");
    expect(headers.indexOf("Cost")).toBeLessThan(headers.indexOf("Latency"));
    expect(container.querySelector(".logs-table")).toBeInTheDocument();

    const tokenDetails = screen.getByRole("button", { name: "Token details" });
    fireEvent.click(tokenDetails);
    expect(tokenDetails).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByText("Total tokens")).toBeInTheDocument();
    expect(screen.getByText("132,992")).toBeInTheDocument();
    expect(screen.queryByText("Cache write tokens")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Token details" }));
    fireEvent.click(screen.getByRole("button", { name: "Cost details" }));
    expect(await screen.findByText("Input cost")).toBeInTheDocument();
    expect(screen.getByText("Output cost")).toBeInTheDocument();
    expect(screen.getByText("Cache read cost")).toBeInTheDocument();
    expect(screen.getByText("Raw cost")).toBeInTheDocument();
    expect(screen.getByText("User charge")).toBeInTheDocument();
    expect(screen.getByText("Input cost").nextElementSibling).toHaveAttribute("data-tone", "input");
    expect(screen.getByText("Output cost").nextElementSibling).toHaveAttribute(
      "data-tone",
      "output",
    );
    expect(screen.getByText("Cache read cost").nextElementSibling).toHaveAttribute(
      "data-tone",
      "cache",
    );
    expect(screen.getByText("User charge").nextElementSibling).toHaveAttribute(
      "data-tone",
      "total",
    );
    expect(screen.getByText("After multipliers").nextElementSibling).toHaveAttribute(
      "data-tone",
      "calculated",
    );
  });

  it("shows ordinary input separately from cache reads when prompt_tokens includes cache", async () => {
    const { container } = renderLogs("/logs", [
      {
        id: 11,
        request_id: "req-cache-split",
        model: "gpt-6.3-astra",
        status: 200,
        latency_ms: 1000,
        prompt_tokens: 69468,
        prompt_includes_cache_read: true,
        completion_tokens: 977,
        total_tokens: 70445,
        cache_read_tokens: 64512,
        cache_creation_tokens: 1536,
        attempt: 1,
        created_at: new Date().toISOString(),
      },
    ]);
    await screen.findByText("gpt-6.3-astra");
    const summary = container.querySelector(".log-token-summary");
    expect(summary).toHaveTextContent("4,956 / 977");
    expect(summary).toHaveTextContent("64,512");
    fireEvent.click(screen.getByRole("button", { name: "Token details" }));
    expect(await screen.findByText("Cache write tokens")).toBeInTheDocument();
    expect(screen.getByText("1,536")).toBeInTheDocument();
  });

  it("colors the latency bar independently from first-byte and total latency", async () => {
    renderLogs("/logs", [
      {
        id: 12,
        request_id: "req-latency-bar",
        model: "gpt-5",
        status: 200,
        stream: true,
        first_byte_ms: 6200,
        latency_ms: 11000,
        attempt: 1,
      },
    ]);
    await screen.findByText("gpt-5");
    const stack = document.querySelector(".log-latency-stack");
    expect(stack).toHaveClass("has-first-byte", "first-byte-is-warn", "is-slow");
    expect(stack?.querySelector(".is-first-byte")).toHaveClass("is-warn");
    expect(stack?.querySelector(".log-duration")).toHaveClass("is-slow");
  });

  // 未命名密钥使用文字兜底，不展示数据库编号。
  it("shows an unnamed upstream key without its id", async () => {
    renderLogs("/logs", [
      {
        id: 8,
        request_id: "req-unnamed",
        model: "gpt-5",
        status: 200,
        latency_ms: 700,
        attempt: 1,
        channel_id: 3,
        upstream_key_id: 181,
        key_fingerprint: "76cd89af5347720d",
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-5"));
    await screen.findByText("Request chain");
    const chain = document.querySelector(".log-chain") as HTMLElement;
    const hop = chain.querySelectorAll(".log-chain-step")[4] as HTMLElement;
    expect(hop.querySelector(".log-chain-label")?.textContent).toBe("Upstream key");
    expect(hop.querySelector(".log-chain-value")?.textContent).toBe("Unnamed key");
    expect(hop.querySelector(".log-chain-note")).toBeNull();
  });

  // A row written before the id column existed still knows the key by hash.
  // Showing a blank hop would read as "no key was used", so the fingerprint
  // takes the value slot and the note says why.
  it("falls back to the key fingerprint on a row with no key id", async () => {
    renderLogs("/logs", [
      {
        id: 7,
        request_id: "req-legacy",
        model: "gpt-5",
        status: 200,
        latency_ms: 900,
        attempt: 1,
        channel_id: 3,
        key_fingerprint: "9f2c41ab77de0088",
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-5"));
    await screen.findByText("Request chain");
    const chain = document.querySelector(".log-chain") as HTMLElement;
    expect(within(chain).getByText("9f2c41ab77de0088")).toBeInTheDocument();
    expect(
      within(chain).getByText("fingerprint only — this row predates key logging"),
    ).toBeInTheDocument();
  });

  // A failed attempt meters no tokens: "0 / 0" would read like a model that
  // answered with none, so the split stays out of the sheet.
  it("omits the token split for an attempt that metered nothing", async () => {
    renderLogs("/logs", [
      {
        id: 6,
        request_id: "req-fail",
        model: "gpt-5",
        status: 503,
        latency_ms: 403,
        attempt: 1,
        channel_id: 3,
        error_detail: '{"error":"busy"}',
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-5"));
    await screen.findByText("Details");
    expect(screen.queryByText("0 / 0")).not.toBeInTheDocument();
    expect(screen.getByText('{"error":"busy"}')).toBeInTheDocument();
  });

  it("shows persisted request diagnostics and copies a credential-safe report", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    renderLogs("/logs", [
      {
        id: 9,
        request_id: "req-share",
        model: "gpt-5",
        path: "responses",
        status: 502,
        latency_ms: 820,
        attempt: 2,
        client_ip: "203.0.113.7",
        client_ua: "private-client",
        session_id: "private-session",
        key_fingerprint: "private-key-fingerprint",
        upstream_request_id: "upstream-123",
        attempts: [
          {
            log_id: 8,
            attempt: 1,
            channel_id: 4,
            model: "gpt-5",
            upstream_model: "gpt-5-real",
            upstream_protocol: "messages",
            upstream_url: "https://user:password@example.com/v1/messages?token=secret#private",
            status: 429,
            latency_ms: 320,
            error_brief: "upstream_status",
            error_detail: "rate limited",
          },
          {
            log_id: 9,
            attempt: 2,
            channel_id: 5,
            model: "gpt-5",
            upstream_protocol: "chat",
            status: 502,
            latency_ms: 500,
            error_detail: "upstream timeout",
            final: true,
          },
        ],
      },
    ]);

    fireEvent.click(await screen.findByRole("button", { name: /open diagnostic details/i }));
    const drawer = await screen.findByRole("dialog");
    expect(within(drawer).getByText("Client origin")).toBeInTheDocument();
    expect(within(drawer).getByText("203.0.113.7")).toBeInTheDocument();
    expect(within(drawer).getByText("private-client")).toBeInTheDocument();
    expect(within(drawer).getByText("private-session")).toBeInTheDocument();
    expect(within(drawer).getByText("private-key-fingerprint")).toBeInTheDocument();
    expect(within(drawer).getByText("/v1/responses")).toBeInTheDocument();
    expect(within(drawer).getByText("messages")).toBeInTheDocument();
    expect(within(drawer).getByText("https://example.com/v1/messages")).toBeInTheDocument();
    expect(drawer.querySelector(".request-diagnostic-http.is-server-error")).toHaveTextContent(
      "502",
    );
    expect(
      drawer.querySelectorAll(".request-diagnostic-http.is-client-error")[0],
    ).toHaveTextContent("429");
    expect(within(drawer).getByText(/upstream_status: rate limited/)).toBeInTheDocument();
    expect(within(drawer).getAllByText("upstream timeout").length).toBeGreaterThan(0);
    expect(
      await within(drawer).findByText(
        "The request allows failover, but there is no other eligible channel",
      ),
    ).toBeInTheDocument();
    expect(within(drawer).queryByText(/# Balbo request diagnostics/)).not.toBeInTheDocument();
    expect(within(drawer).queryByText("password")).not.toBeInTheDocument();
    expect(within(drawer).queryByText("token=secret")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /copy diagnostic details/i }));
    await waitFor(() =>
      expect(writeText).toHaveBeenCalledWith(expect.stringContaining("Request ID: req-share")),
    );
    const report = writeText.mock.calls[0]?.[0] as string;
    expect(report).toContain("messages");
    expect(report).toContain("https://example.com/v1/messages");
    expect(report).toContain("Routing: no other eligible candidate channel");
    expect(report).not.toContain("password");
    expect(report).not.toContain("token=secret");
    expect(report).not.toContain("203.0.113.7");
    expect(report).not.toContain("private-client");
    expect(report).not.toContain("private-session");
    expect(report).not.toContain("private-key-fingerprint");
  });
});

describe("diagnostic report builder", () => {
  it("adds every attempt when reporting total latency", () => {
    const log = {
      id: 1,
      request_id: "req-total-latency",
      channel_id: 2,
      model: "m",
      status: 400,
      latency_ms: 2523,
      attempt: 2,
      created_at: "2026-12-24T06:37:32Z",
      attempts: [
        {
          log_id: 1,
          attempt: 1,
          channel_id: 1,
          model: "m",
          status: 502,
          latency_ms: 62169,
          created_at: "2026-12-24T06:37:32Z",
        },
        {
          log_id: 2,
          attempt: 2,
          channel_id: 2,
          model: "m",
          status: 400,
          latency_ms: 2523,
          created_at: "2026-12-24T06:37:34Z",
          final: true,
        },
      ],
    };
    expect(logTotalLatencyMs(log)).toBe(64692);
    expect(buildRequestDiagnostic(log)).toContain("- Total latency: 64692 ms");
  });

  it("adds queued time from non-final hops and uses the completed final hop", () => {
    const log = {
      id: 2,
      request_id: "req-queued",
      channel_id: 2,
      model: "m",
      status: 200,
      latency_ms: 12000,
      queue_ms: 400,
      attempt: 2,
      created_at: "2026-12-25T00:00:00Z",
      attempts: [
        {
          log_id: 1,
          attempt: 1,
          channel_id: 1,
          model: "m",
          status: 503,
          latency_ms: 2000,
          queue_ms: 500,
          created_at: "2026-12-25T00:00:00Z",
        },
        {
          log_id: 2,
          attempt: 2,
          channel_id: 2,
          model: "m",
          status: 200,
          latency_ms: 12000,
          queue_ms: 400,
          created_at: "2026-12-25T00:00:03Z",
          final: true,
        },
      ],
    };
    expect(logTotalLatencyMs(log)).toBe(14500);
    const report = buildRequestDiagnostic(log);
    expect(report).toContain("- Local concurrency queue: 900 ms");
    expect(report.split("Local concurrency queue:").length - 1).toBe(1);
  });

  it("uses complete-chain aggregates when middle hops were truncated", () => {
    const log = {
      id: 2,
      request_id: "req-truncated",
      channel_id: 2,
      model: "m",
      status: 503,
      latency_ms: 3000,
      queue_ms: 300,
      attempt_count: 45,
      attempts_total_latency_ms: 63000,
      attempts_total_queue_ms: 9000,
      attempts_truncated: true,
      attempt: 45,
      created_at: "2026-12-25T00:00:00Z",
      attempts: [
        {
          log_id: 1,
          attempt: 1,
          channel_id: 1,
          model: "m",
          status: 503,
          latency_ms: 500,
          queue_ms: 500,
          created_at: "2026-12-25T00:00:00Z",
        },
        {
          log_id: 2,
          attempt: 45,
          channel_id: 2,
          model: "m",
          status: 503,
          latency_ms: 3000,
          queue_ms: 300,
          created_at: "2026-12-25T00:01:00Z",
          final: true,
        },
      ],
    };
    expect(logTotalLatencyMs(log)).toBe(63000);
    expect(logQueueMs(log)).toBe(9000);
    expect(buildRequestDiagnostic(log)).toContain("- Total latency: 63000 ms");
  });

  it("prefers the final end-to-end elapsed time over per-hop sums", () => {
    const log = {
      id: 3,
      request_id: "req-elapsed",
      channel_id: 2,
      model: "m",
      status: 200,
      latency_ms: 12000,
      elapsed_ms: 13750,
      queue_ms: 400,
      attempt: 2,
      created_at: "2026-12-25T00:00:00Z",
      attempts_total_latency_ms: 14500,
      attempts_total_queue_ms: 900,
    };
    expect(logTotalLatencyMs(log)).toBe(13750);
  });

  it("strips credentials, query, and fragment from upstream URLs", () => {
    const report = buildRequestDiagnostic({
      id: 1,
      request_id: "req-safe",
      channel_id: 1,
      model: "m",
      status: 200,
      latency_ms: 4,
      attempt: 1,
      created_at: "2026-12-21T00:00:00Z",
      upstream_url: "https://user:secret@host.test/path?api_key=secret#private",
    });
    expect(report).toContain("https://host.test/path");
    expect(report).not.toContain("secret");
    expect(report).not.toContain("private");
  });

  it("writes a no-alternative routing fact only when the snapshot recorded it", () => {
    const base = {
      id: 1,
      request_id: "req-no-alt",
      channel_id: 1,
      model: "m",
      status: 402,
      latency_ms: 4,
      attempt: 1,
      created_at: "2026-12-21T00:00:00Z",
    };
    expect(buildRequestDiagnostic(base)).not.toContain("Routing:");
    expect(buildRequestDiagnostic(base, true)).toContain(
      "Routing: no other eligible candidate channel",
    );
  });
});

describe("log page reading order", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  // The range controls belong with the distribution, while export belongs
  // with the filters that determine which rows are downloaded.
  it("keeps the distribution above the log list and export with the filters", async () => {
    const { container } = renderLogs();
    await screen.findByText("fast-model");
    const panel = container.querySelector(".latency-panel");
    const list = container.querySelector(".logs-split .list-shell");
    expect(panel).not.toBeNull();
    expect(list).not.toBeNull();
    expect(panel!.compareDocumentPosition(list!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(container.querySelector(".logs-overview")).not.toBeInTheDocument();
    expect(container.querySelector(".log-filter-bar")).toContainElement(
      screen.getByRole("button", { name: "Export CSV" }),
    );
  });

  it("keeps the distribution collapsed by default and lets the reader open it", async () => {
    const { container } = renderLogs();
    await screen.findByText("fast-model");
    const panel = container.querySelector(".latency-panel");
    const list = container.querySelector(".logs-split");
    const toggle = screen.getByRole("button", { name: "Expand" });
    expect(panel).not.toBeNull();
    expect(list).not.toBeNull();
    expect(panel!.compareDocumentPosition(list!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByText("95% of requests finish within")).not.toBeVisible();
    fireEvent.click(toggle);
    expect(screen.getByRole("button", { name: "Collapse" })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
    expect(screen.getByText("95% of requests finish within")).toBeInTheDocument();
    expect(screen.getByText("99% of requests finish within")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Collapse" }));
    expect(screen.getByRole("button", { name: "Expand" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    expect(screen.getByText("95% of requests finish within")).not.toBeVisible();
  });

  it("scopes both the list and the distribution to the selected range", async () => {
    const { requests, histogramRequests } = renderLogs();
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("tab", { name: "15 min" }));
    await waitFor(() => {
      const last = requests.at(-1)!;
      expect(last.get("since")).toBeTruthy();
      expect(last.get("until")).toBeTruthy();
    });
    await waitFor(() => {
      const last = histogramRequests.at(-1)!;
      expect(last.get("since")).toBeTruthy();
      expect(last.get("until")).toBeTruthy();
      // A bounded window asks for a real sample rather than the newest 1,000.
      expect(last.get("sample")).toBe("20000");
    });
  });

  it("keeps a custom absolute window in the URL so it survives a reload", async () => {
    renderLogs();
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("tab", { name: "Custom" }));
    enterDateSegment("From", "month", "09");
    enterDateSegment("From", "day", "17");
    enterDateSegment("From", "year", "2026");
    enterDateSegment("From", "hour", "10");
    enterDateSegment("From", "minute", "00");
    enterDateSegment("To", "month", "09");
    enterDateSegment("To", "day", "17");
    enterDateSegment("To", "year", "2026");
    enterDateSegment("To", "hour", "11");
    enterDateSegment("To", "minute", "30");
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toContain("range=custom"),
    );
    const search = screen.getByTestId("location").textContent ?? "";
    // Second precision is browser-dependent (`step=1` may normalize ":00"
    // away), so assert the minute the user actually picked.
    expect(search).toContain("from=2026-09-17T10%3A00");
    expect(search).toContain("to=2026-09-17T11%3A30");
  }, 10_000);

  it("warns instead of querying an inverted custom window", async () => {
    renderLogs();
    await screen.findByText("fast-model");
    fireEvent.click(screen.getByRole("tab", { name: "Custom" }));
    enterDateSegment("From", "month", "09");
    enterDateSegment("From", "day", "17");
    enterDateSegment("From", "year", "2026");
    enterDateSegment("From", "hour", "12");
    enterDateSegment("To", "month", "09");
    enterDateSegment("To", "day", "17");
    enterDateSegment("To", "year", "2026");
    enterDateSegment("To", "hour", "09");
    expect(screen.getByText("The end time is before the start time")).toBeInTheDocument();
  }, 10_000);
});

describe("shared alias attribution", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  // One client-facing alias can be served by several real upstream models, so
  // after the fact the row is the only place that says which one ran. Losing
  // this makes a round-robin alias unaccountable.
  it("names the real upstream model when an alias stood in for it", async () => {
    renderLogs("/logs", [
      {
        id: 3,
        request_id: "req-a",
        model: "unified",
        upstream_model: "claude-sonnet-4",
        status: 200,
        latency_ms: 10,
        attempt: 1,
      },
      {
        id: 2,
        request_id: "req-b",
        model: "unified",
        upstream_model: "gpt-5-mini",
        status: 200,
        latency_ms: 10,
        attempt: 1,
      },
      {
        id: 1,
        request_id: "req-c",
        model: "plain",
        upstream_model: "plain",
        status: 200,
        latency_ms: 10,
        attempt: 1,
      },
    ]);

    expect(await screen.findByText("origin claude-sonnet-4")).toBeInTheDocument();
    expect(screen.getByText("origin gpt-5-mini")).toBeInTheDocument();
    // The alias is still what the caller sent, so it stays the row's headline.
    expect(screen.getAllByText("unified")).toHaveLength(2);
    // No rewrite happened here — repeating the name as a badge is pure noise.
    expect(screen.queryByText("origin plain")).not.toBeInTheDocument();
  });
});

// 刷新 has to mean "now". A rolling window resolved at the last minute tick
// leaves a request made a second ago outside it, so the button looked dead
// exactly when the operator had just sent something.
describe("logs refresh", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.setSystemTime(new Date("2026-10-09T12:00:00.000Z"));
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
    vi.unstubAllGlobals();
  });

  it("re-anchors the rolling window so the newest rows are inside it", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");
    expect(requests.at(-1)?.get("until")).toBe("2026-10-09T12:00:00.000Z");

    // Five minutes later the operator re-anchors the range: it must end NOW.
    vi.setSystemTime(new Date("2026-10-09T12:05:00.000Z"));
    fireEvent.click(screen.getByRole("button", { name: "Re-anchor to now" }));
    await waitFor(() => expect(requests.at(-1)?.get("until")).toBe("2026-10-09T12:05:00.000Z"));
    // ...and it is still the same 24-hour span, not a window that slid halfway.
    expect(requests.at(-1)?.get("since")).toBe("2026-10-08T12:05:00.000Z");
    // The re-anchor is the refresh, so it is one request per query — not two.
    expect(requests).toHaveLength(2);
  });

  it("queries the newest rows with unchanged filters", async () => {
    const { requests } = renderLogs();
    await screen.findByText("fast-model");

    vi.setSystemTime(new Date("2026-10-09T12:00:30.000Z"));
    fireEvent.click(screen.getByRole("button", { name: "Query" }));
    await waitFor(() => expect(requests.at(-1)?.get("until")).toBe("2026-10-09T12:00:30.000Z"));
    expect(requests).toHaveLength(2);
  });

  it("shows refreshed newest rows after querying from a later page", async () => {
    const rows = Array.from({ length: 21 }, (_, index) => ({
      id: 21 - index,
      request_id: `old-${index}`,
      model: `old-model-${index}`,
      status: 200,
      latency_ms: 100,
      attempt: 1,
    }));
    renderLogs("/logs", rows);
    await screen.findByText("old-model-0");

    fireEvent.click(screen.getByRole("button", { name: "Next page" }));
    expect(await screen.findByText("old-model-20")).toBeInTheDocument();

    rows.splice(
      0,
      rows.length,
      ...Array.from({ length: 21 }, (_, index) => ({
        id: 42 - index,
        request_id: `new-${index}`,
        model: index === 0 ? "newest-model" : `new-model-${index}`,
        status: 200,
        latency_ms: 100,
        attempt: 1,
      })),
    );
    vi.setSystemTime(new Date("2026-10-09T12:00:30.000Z"));
    fireEvent.click(screen.getByRole("button", { name: "Query" }));

    expect(await screen.findByText("newest-model")).toBeInTheDocument();
    expect(screen.getByText("1–20 of 21")).toBeInTheDocument();
  });

  it("refetches an absolute window when its filters are unchanged", async () => {
    const { requests } = renderLogs(
      "/logs?range=custom&from=2026-10-01T00:00:00&to=2026-10-02T00:00:00",
    );
    await screen.findByText("fast-model");
    const before = requests.length;

    fireEvent.click(screen.getByRole("button", { name: "Query" }));
    await waitFor(() => expect(requests.length).toBeGreaterThan(before));
    expect(requests.at(-1)?.get("until")).toBe(requests[0]?.get("until"));
  });

  it("keeps the current rows visible while the rolling window refreshes", async () => {
    renderLogs();
    await screen.findByText("fast-model");

    const fetchMock = vi.mocked(globalThis.fetch);
    const originalFetch = fetchMock.getMockImplementation();
    if (!originalFetch) throw new Error("Expected the logs fetch mock to be installed");
    const callsBeforeRefresh = fetchMock.mock.calls.length;
    let releaseRefresh!: () => void;
    const refreshGate = new Promise<void>((resolve) => {
      releaseRefresh = resolve;
    });
    fetchMock.mockImplementation(async (input) => {
      const path = new URL(String(input), "http://localhost").pathname;
      if (path === "/admin/proxy-logs" || path.endsWith("/latency-histogram")) {
        await refreshGate;
      }
      return originalFetch(input);
    });

    await vi.advanceTimersByTimeAsync(60_000);
    await waitFor(() =>
      expect(fetchMock.mock.calls.length).toBeGreaterThanOrEqual(callsBeforeRefresh + 2),
    );

    expect(screen.getByText("fast-model")).toBeInTheDocument();
    expect(screen.queryByText("Loading")).not.toBeInTheDocument();

    releaseRefresh();
    await waitFor(() => expect(screen.getByText("slow-model")).toBeInTheDocument());
  });

  it("still refreshes an absolute window, which cannot re-anchor", async () => {
    const { requests } = renderLogs(
      "/logs?range=custom&from=2026-10-01T00:00:00&to=2026-10-02T00:00:00",
    );
    await screen.findByText("fast-model");
    const before = requests.length;

    fireEvent.click(screen.getByRole("button", { name: "Re-anchor to now" }));
    await waitFor(() => expect(requests.length).toBeGreaterThan(before));
    // Same window, forced fetch: a fixed range must not drift just because the
    // operator asked to see it again.
    expect(requests.at(-1)?.get("until")).toBe(requests[0]?.get("until"));
  });
});

/**
 * The unfiltered empty state is the first-run door for whoever opened it. A
 * member has no upstream connections to visit, so offering "Go to connections"
 * sent them to a staff-only page; a token and the workbench are the two things
 * they can actually act on.
 */
function renderMemberLogs(initialEntry = "/logs", showUsage = true) {
  localStorage.setItem("balbo.team-console", "1");
  const paths: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      paths.push(url.pathname);
      let body: unknown = [];
      if (url.pathname === "/me") {
        body = {
          user: { id: 7, role: "member" },
          branding: { show_usage: showUsage },
          csrf: "member-csrf",
        };
      } else if (url.pathname.endsWith("/latency-histogram")) {
        body = {
          buckets: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
          total: 0,
          slow_count: 0,
          p50_ms: 0,
          p95_ms: 0,
          p99_ms: 0,
          matched: 0,
          sample_size: 1000,
        };
      }
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <SessionProvider>
          <MemoryRouter initialEntries={[initialEntry]}>
            <ConnectedLogs />
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { paths };
}

describe("log empty-state entry points", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("shows a plain hint without an empty-state card or action buttons", async () => {
    localStorage.setItem("balbo.admin-token", "test-token");
    renderLogs("/logs", []);
    expect(
      await screen.findByText("Send a /v1 request and its records will appear here."),
    ).toHaveClass("logs-empty-hint");
    for (const label of ["Shown", "Failed in view", "Failure rate", "Average latency"]) {
      expect(screen.queryByText(label)).not.toBeInTheDocument();
    }
    expect(screen.getByRole("button", { name: "Re-anchor to now" })).toBeInTheDocument();
    expect(document.querySelector(".logs-overview")).not.toBeInTheDocument();
    expect(document.querySelector(".log-filter-bar")).toContainElement(
      screen.getByRole("button", { name: "Export CSV" }),
    );
    expect(document.querySelector(".empty-hero")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Go to connections" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Create a token" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open workbench" })).not.toBeInTheDocument();
  });

  it("shows the same plain hint for a member", async () => {
    // A team cookie session, no deployment token: SessionProvider restores the
    // member role from /me and Logs binds the member source.
    renderMemberLogs();
    expect(
      await screen.findByText("Send a /v1 request and its records will appear here."),
    ).toHaveClass("logs-empty-hint");
    expect(screen.queryByRole("navigation", { name: "Logs" })).not.toBeInTheDocument();
    expect(document.querySelector(".empty-hero")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Create a token" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open workbench" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Go to connections" })).not.toBeInTheDocument();
  });

  it("does not load member requests when usage visibility is disabled", async () => {
    const { paths } = renderMemberLogs("/logs", false);
    expect(await screen.findByText("Usage records are currently unavailable.")).toBeInTheDocument();
    expect(paths).not.toContain("/me/requests");
    expect(paths).not.toContain("/me/requests/latency-histogram");
  });

  it.each(["live", "discovery", "audit"])(
    "shows personal request logs without admin navigation for ?tab=%s",
    async (tab) => {
      const { paths } = renderMemberLogs(`/logs?tab=${tab}`);
      await waitFor(() => expect(paths).toContain("/me/requests"));
      expect(screen.queryByRole("navigation", { name: "Logs" })).not.toBeInTheDocument();
      expect(paths.filter((path) => path.startsWith("/admin/"))).toEqual([]);
    },
  );

  it("keeps the filtered empty state on clearing filters, never on connections", async () => {
    renderMemberLogs("/logs?model=not-a-model");
    await screen.findByText("No request records");
    // Both the filter bar and the empty hero offer the exit; what matters is
    // that it is the exit, not a connections door.
    expect(screen.getAllByRole("button", { name: "Reset" }).length).toBeGreaterThan(0);
    expect(screen.queryByRole("link", { name: "Create a token" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open workbench" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Go to connections" })).not.toBeInTheDocument();
  });
});

/**
 * The billing explanation rides in with the log list, decoded from the stored
 * rule snapshot. It answers "why this amount" for the REQUEST, so a failed
 * attempt sharing the request id shows the settlement without implying the
 * failed attempt itself was charged.
 */
describe("log billing explanation", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  const settledEvidence = {
    owner: "model:gpt-test",
    revision: 7,
    source: "manual",
    usage_source: "upstream",
    ratio: 1.25,
    evaluated_at: "2026-01-02T03:04:05Z",
    rates: {
      input_per_1k: 1.5,
      output_per_1k: 6,
      cache_per_1k: 0.3,
      cache_write_per_1k: 1.4,
      per_request: 0.02,
      multiplier: 0.75,
      timezone: "Asia/Shanghai",
    },
    ordinary_input_tokens: 300,
    cache_read_tokens: 100,
    cache_write_tokens: 0,
  };

  it("explains the request's amount from the list payload alone", async () => {
    const { paths } = renderLogs("/logs", [
      {
        id: 1,
        request_id: "req-bill",
        model: "gpt-test",
        status: 200,
        latency_ms: 100,
        attempt: 1,
        cost: 0.5,
        billing: [{ status: "settled", evidence: settledEvidence }],
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-test"));

    const billing = document.querySelector(".log-billing") as HTMLElement;
    expect(billing).not.toBeNull();
    expect(within(billing).getByText("Request billing explanation")).toBeInTheDocument();
    expect(within(billing).getByText("Settled")).toBeInTheDocument();
    expect(within(billing).getByText("gpt-test")).toBeInTheDocument();
    expect(within(billing).getByText("7")).toBeInTheDocument();
    // Rates are stored per 1k and read per 1M: 1.5 → $1,500.00.
    expect(within(billing).getByText("$1,500.00")).toBeInTheDocument();
    expect(within(billing).getByText("1.25")).toBeInTheDocument();
    expect(within(billing).getByText("0.75")).toBeInTheDocument();
    expect(within(billing).getByText("Asia/Shanghai")).toBeInTheDocument();
    expect(within(billing).getByText("300")).toBeInTheDocument();
    // The explanation came with the list; expanding must not fetch per row.
    expect(paths.filter((path) => /billing|usage/.test(path))).toEqual([]);
  });

  it("marks an estimated settlement and says when a row has no snapshot", async () => {
    renderLogs("/logs", [
      {
        id: 1,
        request_id: "req-mixed",
        model: "gpt-test",
        status: 200,
        latency_ms: 100,
        attempt: 1,
        billing: [
          {
            status: "estimated",
            evidence: { owner: "model:gpt-test", revision: 9, rates: { input_per_1k: 2 } },
          },
          { status: "legacy", evidence: null },
        ],
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-test"));

    const billing = document.querySelector(".log-billing") as HTMLElement;
    expect(within(billing).getByText("Estimated")).toBeInTheDocument();
    expect(within(billing).getByText("Legacy")).toBeInTheDocument();
    expect(within(billing).getByText("$2,000.00")).toBeInTheDocument();
    // A rate the snapshot does not carry is left out, never shown as $0.00.
    expect(within(billing).queryByText("Output /1M")).not.toBeInTheDocument();
    expect(
      within(billing).getByText("No rule snapshot for this row (predates billing rules)"),
    ).toBeInTheDocument();
    // One snapshot per metered attempt.
    expect(billing.querySelectorAll("dl")).toHaveLength(2);
  });

  it("leaves a row with no billing evidence unchanged", async () => {
    renderLogs("/logs", [
      {
        id: 1,
        request_id: "req-plain",
        model: "gpt-test",
        status: 200,
        latency_ms: 100,
        attempt: 1,
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-test"));
    await screen.findByText("Details");
    expect(screen.queryByText("Request billing explanation")).not.toBeInTheDocument();
  });

  it("never dumps an unreadable snapshot", async () => {
    renderLogs("/logs", [
      {
        id: 1,
        request_id: "req-bad",
        model: "gpt-test",
        status: 200,
        latency_ms: 100,
        attempt: 1,
        billing: [{ status: "settled", evidence: "raw-secret-snapshot" }],
      },
    ]);
    fireEvent.click(await screen.findByText("gpt-test"));

    const billing = document.querySelector(".log-billing") as HTMLElement;
    expect(within(billing).getByText("Settled")).toBeInTheDocument();
    expect(
      within(billing).getByText("No rule snapshot for this row (predates billing rules)"),
    ).toBeInTheDocument();
    expect(screen.queryByText("raw-secret-snapshot")).not.toBeInTheDocument();
  });
});
