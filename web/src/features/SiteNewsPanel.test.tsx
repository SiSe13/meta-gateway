import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { SiteNewsPanel } from "./SiteNewsPanel";

const SEEN_KEY = "balbo.site-news-seen";

const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const item = (overrides: Record<string, unknown> = {}) => ({
  id: 1,
  site_id: 3,
  site_name: "WONG",
  upstream_id: "95",
  content: "codex分组模型仅允许codex客户端使用",
  extra: "",
  kind: "default",
  published_at: "2026-10-08T14:22:58.312Z",
  first_seen_at: "2026-10-09T17:00:00.000Z",
  fetched_at: "2026-10-09T17:00:00.000Z",
  ...overrides,
});

function setup(feed: Record<string, unknown>) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      if (path === "/admin/site-news") return response(feed);
      if (path === "/admin/site-news/refresh") {
        return response({
          sites: 22,
          fetched: 18,
          failed: 4,
          added: 0,
          at: "2026-10-09T17:00:00Z",
        });
      }
      if (path.startsWith("/admin/site-news/sites/")) {
        const siteId = Number(path.split("/").pop());
        const body = JSON.parse(String(init?.body ?? "{}")) as { enabled?: boolean };
        return response({ site_id: siteId, enabled: body.enabled });
      }
      return response({ error: `unexpected ${path}` }, 500);
    }),
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <I18nProvider>
        <SessionProvider>
          <SiteNewsPanel />
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("upstream notices panel", () => {
  beforeEach(() => {
    // A signed-in console: the panel reads the admin API, so the session has to
    // hand it a client. The fetch itself is stubbed above.
    localStorage.setItem("balbo.admin-token", "test-token");
    // The assertions below read the console's Chinese copy.
    localStorage.setItem("balbo.locale", "zh-CN");
    // `shouldAdvanceTime` keeps testing-library's waitFor alive: with a hard fake
    // clock its own polling never fires.
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it("marks notices first seen since the last visit as new", async () => {
    // Read yesterday: everything the gateway first saw today is new to a reader.
    localStorage.setItem(SEEN_KEY, "2026-10-08T00:00:00.000Z");
    setup({
      items: [
        item(),
        item({ id: 2, site_name: "CoeeApi", first_seen_at: "2026-10-07T00:00:00.000Z" }),
      ],
      sites: { readable: 22, reported: 12 },
      last_fetched: "2026-10-09T17:00:00Z",
    });

    await waitFor(() => expect(screen.getByText("WONG")).toBeTruthy());
    // Exactly one badge: the row the gateway read after the stored stamp.
    await waitFor(() => expect(screen.getAllByText("新")).toHaveLength(1));
    expect(screen.getByText("上游站点消息")).toBeTruthy();
    expect(screen.getByText("22 个站点可读 · 12 个有公告")).toBeTruthy();
  });

  it("moves the read stamp a few seconds later, so the badge lasts one visit", async () => {
    localStorage.setItem(SEEN_KEY, "2026-10-08T00:00:00.000Z");
    setup({ items: [item()], sites: { readable: 22, reported: 1 } });

    await waitFor(() => expect(screen.getByText("WONG")).toBeTruthy());
    expect(screen.getAllByText("新")).toHaveLength(1);
    expect(localStorage.getItem(SEEN_KEY)).toBe("2026-10-08T00:00:00.000Z");

    await act(async () => {
      vi.advanceTimersByTime(6_000);
    });
    expect(localStorage.getItem(SEEN_KEY)).not.toBe("2026-10-08T00:00:00.000Z");
  });

  it("says what the boards cover when nothing has been published", async () => {
    setup({ items: [], sites: { readable: 22, reported: 0 } });
    await waitFor(() => expect(screen.getByText("还没有抓到站点公告。")).toBeTruthy());
    expect(screen.getByText("22 个站点可读 · 0 个有公告")).toBeTruthy();
  });

  it("uses only the upstream URL supplied for the original notice", async () => {
    setup({
      items: [
        item({ extra: "https://upstream.example/notice/95" }),
        item({ id: 2, extra: "又加了两台小鸡，主域名做了随机负载均衡" }),
      ],
      sites: { readable: 22, reported: 1 },
    });

    const links = await screen.findAllByRole("link", { name: "查看原文" });
    const original = links[0];
    expect(original).toHaveAttribute("href", "https://upstream.example/notice/95");
    expect(original).toHaveAttribute("target", "_blank");
    expect(links).toHaveLength(1);
  });

  it("mutes a site from its notice row and resumes it from the muted list", async () => {
    setup({ items: [item()], sites: { readable: 1, reported: 1 } });
    await waitFor(() => expect(screen.getByText("WONG")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "屏蔽此站点" }));
    await waitFor(() => {
      const call = vi.mocked(fetch).mock.calls.find(([input, init]) => {
        const path = new URL(String(input), "http://localhost").pathname;
        return path === "/admin/site-news/sites/3" && init?.method === "PUT";
      });
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ enabled: false });
    });
    await waitFor(() => expect(screen.getByText("已屏蔽 WONG 的公告采集")).toBeTruthy());
  });

  it("offers to resume collection for a muted site", async () => {
    setup({
      items: [],
      sites: { readable: 0, reported: 0 },
      disabled_sites: [{ id: 3, name: "WONG" }],
    });
    await waitFor(() => expect(screen.getByText("已屏蔽站点：")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "恢复采集" }));
    await waitFor(() => {
      const call = vi.mocked(fetch).mock.calls.find(([input, init]) => {
        const path = new URL(String(input), "http://localhost").pathname;
        return path === "/admin/site-news/sites/3" && init?.method === "PUT";
      });
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ enabled: true });
    });
    await waitFor(() => expect(screen.getByText("已恢复 WONG 的公告采集")).toBeTruthy());
  });
});
