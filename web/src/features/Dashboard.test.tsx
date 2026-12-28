import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, useLocation } from "react-router-dom";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { Dashboard, DashboardView, MEMBER_DASHBOARD_CAPS } from "./Dashboard";
import { memberDashboardSource } from "../member/MemberDashboardSource";

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location">{location.search}</div>;
}

/** Every endpoint the overview touches, so the range wiring is observable. */
function renderDashboard(initialEntry = "/") {
  const windowed: { path: string; params: URLSearchParams }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      const path = url.pathname;
      let body: unknown = [];
      if (path === "/readyz") return new Response("ok", { status: 200 });
      if (path === "/admin/usage/summary") {
        if (url.searchParams.get("since")) windowed.push({ path, params: url.searchParams });
        body = {
          request_count: url.searchParams.get("since") ? 40 : 4000,
          prompt_tokens: 10,
          completion_tokens: 20,
          total_tokens: 1000,
          cache_read_tokens: 250,
          cache_creation_tokens: 5,
          ok_count: 38,
          client_error_count: 1,
          server_error_count: 1,
          other_count: 0,
          cost: 1.5,
        };
      } else if (path === "/admin/usage/series") {
        windowed.push({ path, params: url.searchParams });
        const since = new Date("2026-09-17T00:00:00.000Z");
        body = {
          since: since.toISOString(),
          until: new Date("2026-09-18T00:00:00.000Z").toISOString(),
          bucket_seconds: 3600,
          requests: [1, 5, 0, 9],
          failed: [0, 1, 0, 2],
          tokens: [10, 50, 0, 90],
          prompt_tokens: [1, 5, 0, 9],
          completion_tokens: [9, 45, 0, 81],
          cache_read_tokens: [0, 0, 0, 0],
          cache_creation_tokens: [0, 0, 0, 0],
          cost: [0.1, 0.5, 0, 0.9],
        };
      } else if (path === "/admin/usage/top-models") {
        windowed.push({ path, params: url.searchParams });
        body = [
          { model: "gpt-image-2", requests: 9, total_tokens: 900, cost: 0.9, failed: 2 },
          { model: "gemini-flash", requests: 4, total_tokens: 400, cost: 0.4, failed: 0 },
        ];
      } else if (path === "/admin/channels/overview") {
        const relay = (id: number, health: string, date: string) => ({
          channel: {
            id,
            name: `relay-${health}-${id}`,
            status: health === "disabled" ? "disabled" : "enabled",
            created_at: `${date}T00:00:00Z`,
          },
          health_state: health,
        });
        body = [
          relay(1, "degraded", "2026-09-17"),
          relay(7, "healthy", "2026-09-11"),
          relay(2, "healthy", "2026-09-16"),
          relay(3, "unhealthy", "2026-09-15"),
          relay(4, "disabled", "2026-09-14"),
          relay(5, "unknown", "2026-09-13"),
          relay(6, "healthy", "2026-09-16"),
        ];
      } else if (path === "/admin/channels" || path === "/admin/downstream-keys") {
        body = [];
      } else if (path === "/admin/proxy-logs") {
        body = [
          {
            id: 1,
            request_id: "req-1",
            channel_id: 1,
            route_id: 54,
            route_pattern: "gpt-image-*",
            model: "gpt-image-2",
            status: 200,
            latency_ms: 900,
            attempt: 1,
            created_at: new Date().toISOString(),
          },
        ];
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
            <Dashboard />
            <LocationProbe />
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { windowed, ...utils };
}

describe("dashboard time range", () => {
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

  it("drives the series, ranking and summary with the resolved window", async () => {
    const { windowed, container } = renderDashboard();
    await screen.findAllByText("gpt-image-2");
    const series = windowed.filter((r) => r.path === "/admin/usage/series");
    expect(series.length).toBeGreaterThan(0);
    // The default window is 24h; the server-side aggregate must be windowed.
    expect(series.at(-1)!.params.get("since")).toBeTruthy();
    expect(series.at(-1)!.params.get("until")).toBeTruthy();
    // The ranking is aggregated in SQL, so the model name is not derived from
    // a truncated page of usage rows.
    expect(screen.getAllByText("gpt-image-2").length).toBeGreaterThan(0);
    expect(screen.getByText("gemini-flash")).toBeInTheDocument();
    expect(container.querySelector(".endpoint-strip")).toBeNull();
  });

  it("shows the matched route name instead of its internal ID in recent logs", async () => {
    renderDashboard();

    const recentRequest = await screen.findByRole("link", {
      name: "gpt-image-2 · gpt-image-*",
    });
    expect(recentRequest).toHaveAttribute("href", "/models?model=gpt-image-2");
    expect(screen.queryByText("#54")).not.toBeInTheDocument();
    expect(screen.getByText("0.900 s")).toBeInTheDocument();
    expect(screen.queryByText("900ms")).not.toBeInTheDocument();
  });

  it("orders channels by health, then newest first and highest ID for ties", async () => {
    renderDashboard();
    const links = await screen.findAllByRole("link", { name: /^relay-/ });
    expect(links.map((link) => link.textContent)).toEqual([
      "relay-healthy-6",
      "relay-healthy-2",
      "relay-healthy-7",
      "relay-unknown-5",
      "relay-degraded-1",
      "relay-unhealthy-3",
      "relay-disabled-4",
    ]);
  });

  it("re-anchors every windowed query when a preset is picked", async () => {
    const { windowed } = renderDashboard();
    await screen.findAllByText("gpt-image-2");
    const before = windowed.filter((r) => r.path === "/admin/usage/series").at(-1)!;
    const beforeSince = new Date(before.params.get("since")!).getTime();

    fireEvent.click(screen.getByRole("tab", { name: "30 days" }));

    await waitFor(() => {
      const latest = windowed.filter((r) => r.path === "/admin/usage/series").at(-1)!;
      const span =
        new Date(latest.params.get("until")!).getTime() -
        new Date(latest.params.get("since")!).getTime();
      // 30 days, not the previous 24 hours.
      expect(span).toBeGreaterThan(29 * 24 * 3600_000);
    });
    const after = windowed.filter((r) => r.path === "/admin/usage/series").at(-1)!;
    expect(new Date(after.params.get("since")!).getTime()).toBeLessThan(beforeSince);
    expect(screen.getByTestId("location").textContent).toContain("range=30d");
  });

  // The window control used to own a full-width bar above the fold; it now
  // lives in the chart panel header, next to the readout it explains.
  it("keeps the window control inside the chart panel header", async () => {
    const { container } = renderDashboard();
    await screen.findAllByText("gpt-image-2");
    expect(container.querySelector(".dashboard-range-bar")).toBeNull();
    const header = container.querySelector(".cockpit-chart-header");
    const picker = header?.querySelector(".time-range");
    expect(picker).not.toBeNull();
    expect(
      header!.compareDocumentPosition(picker!) & Node.DOCUMENT_POSITION_CONTAINED_BY,
    ).toBeTruthy();
  });

  it("zooms into a single bucket by requesting that sub-window", async () => {
    const { windowed, container } = renderDashboard();
    await screen.findAllByText("gpt-image-2");
    const bars = container.querySelectorAll(".chart-bar:not(.is-failed)");
    expect(bars.length).toBeGreaterThan(0);
    const countBefore = windowed.filter((r) => r.path === "/admin/usage/series").length;
    fireEvent.click(bars[1]!);

    await waitFor(() => {
      const series = windowed.filter((r) => r.path === "/admin/usage/series");
      expect(series.length).toBeGreaterThan(countBefore);
      const span =
        new Date(series.at(-1)!.params.get("until")!).getTime() -
        new Date(series.at(-1)!.params.get("since")!).getTime();
      // The drill-down asks for one hour (the bucket size of the overview).
      expect(span).toBe(3600_000);
      expect(series.at(-1)!.params.get("buckets")).toBe("12");
    });
    // The chart header switches to the detail view and offers a way back.
    expect(screen.getByLabelText("Back to overview")).toBeInTheDocument();
  });
});

/** 个人总览只显示本人用量，不恢复已删除的接入信息区或管理端指标。 */
describe("member overview", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("shows the member's own usage without operator controls", async () => {
    localStorage.setItem("balbo.admin-token", "test-token");
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = new URL(String(input), "http://localhost").pathname;
        let body: unknown = [];
        if (path === "/me") {
          body = {
            user: {
              id: 7,
              username: "lan",
              name: "Lan",
              role: "member",
              policy_id: 2,
              policy_ids: [2],
              max_keys: 10,
              rpm: 120,
            },
            policies: [{ id: 2, name: "Standard", all_models: true }],
            branding: { name: "Balbo", api_base_url: "https://gw.example/v1" },
            credit: {
              total: 5000000,
              used: 2000000,
              available: 3000000,
              unlimited: false,
              cost_total: 50,
              cost_used: 4.92,
              cost_available: 45.08,
              cost_unlimited: false,
            },
          };
        } else if (path === "/me/usage/summary") {
          body = {
            request_count: 12,
            prompt_tokens: 100,
            completion_tokens: 50,
            total_tokens: 150,
            cache_read_tokens: 0,
            cache_creation_tokens: 0,
            ok_count: 11,
            client_error_count: 1,
            server_error_count: 0,
            other_count: 0,
            cost: 0.4,
          };
        } else if (path === "/me/usage/series") {
          body = {
            since: new Date("2026-10-06T00:00:00.000Z").toISOString(),
            until: new Date("2026-10-07T00:00:00.000Z").toISOString(),
            bucket_seconds: 3600,
            requests: [1, 2, 3],
            failed: [0, 0, 1],
            tokens: [10, 20, 30],
            prompt_tokens: [6, 12, 18],
            completion_tokens: [4, 8, 12],
            cache_read_tokens: [0, 0, 0],
            cache_creation_tokens: [0, 0, 0],
            cost: [0.01, 0.02, 0.03],
          };
        }
        return new Response(JSON.stringify(body), {
          headers: { "Content-Type": "application/json" },
        });
      }),
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider>
          <SessionProvider>
            <MemoryRouter initialEntries={["/"]}>
              <DashboardView source={memberDashboardSource} caps={MEMBER_DASHBOARD_CAPS} />
            </MemoryRouter>
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    // 个人总览沿用用量卡片，数据来自成员接口，账户额度已移到个人资料页。
    expect(await screen.findByText("$0.4000")).toBeInTheDocument();
    expect(screen.getByText("92%")).toBeInTheDocument();
    expect(screen.queryByText("https://gw.example/v1")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /New token/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Browse models/ })).not.toBeInTheDocument();
    expect(
      vi.mocked(fetch).mock.calls.every(([url]) => {
        const path = new URL(String(url), "http://localhost").pathname;
        return path.startsWith("/me/") || path === "/me";
      }),
    ).toBe(true);
    expect(screen.queryByText("维护通知")).not.toBeInTheDocument();

    // None of the operator's instrumentation, and none of the brand flourishes.
    expect(screen.queryByText("Channel health")).not.toBeInTheDocument();
    expect(
      screen.queryByText("Clients call this URL with a downstream token."),
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Replay/ })).not.toBeInTheDocument();
  });

  it("does not request or display member usage when usage visibility is disabled", async () => {
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <I18nProvider>
          <MemoryRouter>
            <DashboardView
              source={memberDashboardSource}
              caps={MEMBER_DASHBOARD_CAPS}
              usageVisible={false}
            />
          </MemoryRouter>
        </I18nProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Usage records are currently unavailable.")).toBeInTheDocument();
    expect(fetcher).not.toHaveBeenCalled();
  });
});
