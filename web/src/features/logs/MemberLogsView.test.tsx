import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { I18nProvider } from "../../i18n";
import { downloadText } from "../../lib/csv";
import type { ProxyLog } from "../../api/types";
import { LogsView } from "../Logs";
import { MEMBER_LOG_CAPS, type LogFilters, type LogsSource } from "./LogsSource";

vi.mock("../../lib/csv", async (original) => ({
  ...(await original<typeof import("../../lib/csv")>()),
  downloadText: vi.fn(),
}));
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});
it("keeps time filters and refresh without a phantom histogram or upstream filters", async () => {
  localStorage.setItem("balbo.locale", "en");
  const logs = vi.fn().mockResolvedValue([]);
  const source: LogsSource = { logs, keys: vi.fn().mockResolvedValue([]) };
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={qc}>
      <I18nProvider>
        <MemoryRouter>
          <LogsView source={source} caps={MEMBER_LOG_CAPS} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );
  await waitFor(() => expect(logs).toHaveBeenCalledTimes(1));
  expect(screen.getByText("Time range")).toBeInTheDocument();
  expect(screen.queryByText("Duration distribution")).not.toBeInTheDocument();
  expect(container.querySelector(".latency-panel .dashboard-empty")).toBeNull();
  expect(screen.queryByText("All channels")).not.toBeInTheDocument();
  expect(container.querySelector("input[aria-label='Upstream request ID']")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Re-anchor to now" }));
  // One fetch: re-anchoring a rolling window moves the query key, and that IS
  // the refresh.
  await waitFor(() => expect(logs).toHaveBeenCalledTimes(2));
  expect(qc.getQueryState(["proxy-log-histogram"])?.error).toBeUndefined();
});

it("retains the same histogram when an account-scoped source provides it", async () => {
  localStorage.setItem("balbo.locale", "en");
  const histogram = vi.fn().mockResolvedValue({
    buckets: [1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
    total: 1,
    slow_count: 0,
    p50_ms: 100,
    p95_ms: 100,
    p99_ms: 100,
    matched: 1,
    sample_size: 1000,
  });
  const source: LogsSource = {
    logs: vi.fn().mockResolvedValue([]),
    keys: vi.fn().mockResolvedValue([]),
    latencyHistogram: histogram,
  };
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <MemoryRouter>
          <LogsView source={source} caps={MEMBER_LOG_CAPS} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );
  const expandHistogram = screen.getByRole("button", { name: "Expand" });
  expect(expandHistogram).toHaveAttribute("aria-expanded", "false");
  fireEvent.click(expandHistogram);
  expect(await screen.findByRole("img")).toBeInTheDocument();
  expect(screen.getByText("Duration distribution")).toBeInTheDocument();
  expect(histogram).toHaveBeenCalledTimes(1);
  expect(screen.queryByText("All channels")).toBeNull();
});

it("exports the visible slow-only member rows without administrator columns", async () => {
  localStorage.setItem("balbo.locale", "en");
  const rows = [
    {
      id: 1,
      request_id: "fast-id",
      model: "fast-model",
      status: 200,
      latency_ms: 100,
      attempt: 1,
      channel_id: 0,
      created_at: "2026-10-05T00:00:00Z",
    },
    {
      id: 2,
      request_id: "slow-id",
      model: "slow-model",
      status: 200,
      latency_ms: 6000,
      attempt: 1,
      channel_id: 0,
      created_at: "2026-10-05T00:00:00Z",
    },
  ] as ProxyLog[];
  const logs = vi.fn((filters: LogFilters) =>
    Promise.resolve(filters.slow_only ? rows.filter((row) => row.latency_ms >= 5000) : rows),
  );
  const source: LogsSource = {
    logs,
    keys: vi.fn().mockResolvedValue([]),
  };
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <MemoryRouter>
          <LogsView source={source} caps={MEMBER_LOG_CAPS} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );
  await screen.findByText("slow-model");
  fireEvent.click(screen.getByRole("switch", { name: /slow/i }));
  await waitFor(() =>
    expect(logs.mock.calls.at(-1)?.[0]).toEqual(expect.objectContaining({ slow_only: true })),
  );
  await waitFor(() => expect(screen.queryByText("fast-model")).not.toBeInTheDocument());
  fireEvent.click(screen.getByRole("button", { name: /export/i }));
  const content = String(vi.mocked(downloadText).mock.calls[0]?.[1]);
  expect(content).toContain("slow-id");
  expect(content).not.toContain("fast-id");
  const header = content.split("\n")[0];
  expect(header).not.toMatch(/channel|route|upstream/i);
});

it("prevents exporting previous rows while a changed filter is loading", async () => {
  localStorage.setItem("balbo.locale", "en");
  const fastRow = {
    id: 1,
    request_id: "fast-id",
    model: "fast-model",
    status: 200,
    latency_ms: 100,
    channel_id: 0,
    created_at: "2026-10-05T00:00:00Z",
  } as ProxyLog;
  const slowRow = { ...fastRow, id: 2, request_id: "slow-id", model: "slow-model" };
  let resolveFiltered: ((rows: ProxyLog[]) => void) | undefined;
  const logs = vi.fn().mockImplementation((filters: LogFilters) =>
    filters.model === "slow-model"
      ? new Promise<ProxyLog[]>((resolve) => {
          resolveFiltered = resolve;
        })
      : Promise.resolve([fastRow]),
  );
  const source: LogsSource = { logs, keys: vi.fn().mockResolvedValue([]) };
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <MemoryRouter>
          <LogsView source={source} caps={MEMBER_LOG_CAPS} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );
  await screen.findByText("fast-model");

  const modelInput = screen.getByRole("textbox", { name: "Model" });
  fireEvent.change(modelInput, { target: { value: "slow-model" } });
  fireEvent.submit(modelInput.closest("form")!);
  await waitFor(() =>
    expect(logs.mock.calls.some(([filters]) => filters.model === "slow-model")).toBe(true),
  );

  const exportButton = screen.getByRole("button", { name: "Export CSV" });
  expect(exportButton).toBeDisabled();
  expect(screen.getByText("Working…")).toHaveAttribute("role", "status");

  await act(async () => resolveFiltered?.([slowRow]));
  expect(await screen.findByText("slow-model")).toBeInTheDocument();
  expect(exportButton).toBeEnabled();
});

// 成员与管理端共用明细展示，成员数据经账户接口提供。
it("shows member effort, token names, split usage and first-byte seconds", async () => {
  localStorage.setItem("balbo.locale", "en");
  const row: ProxyLog = {
    id: 1,
    request_id: "team-private-request-id",
    downstream_key_id: 7,
    model: "member-model",
    status: 200,
    latency_ms: 6000,
    first_byte_ms: 250,
    stream: true,
    tokens_per_second: 15.2,
    path: "/v1/responses/compact",
    client_ip: "203.0.113.7",
    reasoning_effort: "high",
    prompt_tokens: 69131,
    completion_tokens: 146,
    total_tokens: 69277,
    cache_read_tokens: 67857,
    cache_creation_tokens: 1000,
    cost: 0.000344,
    attempt: 1,
    channel_id: 0,
    created_at: "2026-10-05T00:00:00Z",
  };
  const source: LogsSource = {
    logs: vi.fn().mockResolvedValue([row]),
    keys: vi.fn().mockResolvedValue([{ id: 7, name: "My token" }]),
  };
  const { container } = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <MemoryRouter>
          <LogsView source={source} caps={MEMBER_LOG_CAPS} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );
  await screen.findByText("member-model");
  expect(await screen.findByText("My token")).toBeInTheDocument();
  expect(screen.queryByText(row.request_id)).not.toBeInTheDocument();
  expect(screen.getByText("High (high)")).toBeInTheDocument();
  expect(screen.getByText("0.250 s")).toBeInTheDocument();
  expect(screen.getByText("15.2 tok/s")).toBeInTheDocument();
  expect(screen.getByText("203.0.113.7")).toBeInTheDocument();
  expect(screen.getByText("Stream")).toBeInTheDocument();
  expect(screen.getByText("Compaction")).toBeInTheDocument();
  expect(screen.getByTitle("Input / output")).toHaveTextContent("69,131 / 146");
  expect(screen.getByText("Cache ↓ 67,857")).toBeInTheDocument();
  expect(screen.getByText("6.0s").closest(".log-duration")).toHaveClass("is-warn");
  const headers = Array.from(container.querySelectorAll("thead th"), (cell) => cell.textContent);
  expect(headers.indexOf("Request IP")).toBe(headers.indexOf("Reasoning effort") + 1);
  expect(headers).not.toContain("Type");
  expect(container.querySelector(".log-status-cell .log-kind-badges")).toHaveTextContent("Stream");
  expect(container.querySelector(".log-status-cell .log-kind-badges")).toHaveTextContent(
    "Compaction",
  );
  fireEvent.click(screen.getByRole("button", { name: "Token details" }));
  expect(await screen.findByText("Input tokens")).toBeInTheDocument();
  expect(screen.getByText("Cache read tokens")).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Token details" }));
  fireEvent.click(screen.getByRole("button", { name: "Cost details" }));
  expect(await screen.findByText("User charge")).toBeInTheDocument();
  const columnCount = container.querySelectorAll("th").length;
  expect(container.querySelector(".log-row-clickable")?.children).toHaveLength(columnCount);
  fireEvent.click(screen.getByText("member-model"));
  expect(container.querySelector(".log-decision-row > td")).toHaveAttribute(
    "colspan",
    String(columnCount),
  );
});
