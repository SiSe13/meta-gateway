import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { AnnouncementsPage } from "./AnnouncementsPage";

const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

describe("platform announcements", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("meta-gateway.admin-token", "test-token");
    localStorage.setItem("meta-gateway.locale", "zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    localStorage.clear();
    sessionStorage.clear();
  });

  it("opens the publish form in a dialog from the single management card", async () => {
    const saveRequest = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = new URL(String(input), "http://localhost").pathname;
        if (path === "/admin/announcements" && init?.method === "POST") {
          saveRequest(JSON.parse(String(init.body)));
          return response({ id: 1, title: "维护通知", body: "", tone: "info", enabled: true });
        }
        if (path === "/admin/announcements") return response([]);
        return response({ error: `unexpected ${path}` }, 500);
      }),
    );
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <I18nProvider>
          <SessionProvider>
            <AnnouncementsPage />
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    const managementCard = await screen.findByRole("region", { name: "公告管理" });
    expect(await within(managementCard).findByText("还没有网站公告。")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "平台公告" })).toBeNull();
    expect(screen.queryByText(/发布 Meta Gateway 自己的网站公告/)).toBeNull();

    fireEvent.click(within(managementCard).getByRole("button", { name: "发布公告" }));
    const dialog = await screen.findByRole("dialog", { name: "发布公告" });
    fireEvent.change(within(dialog).getByRole("textbox", { name: "标题" }), {
      target: { value: "维护通知" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存并发布" }));

    await waitFor(() =>
      expect(saveRequest).toHaveBeenCalledWith(expect.objectContaining({ title: "维护通知" })),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("confirms deletion with the shared application dialog", async () => {
    const deleteRequest = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = new URL(String(input), "http://localhost").pathname;
        if (path === "/admin/announcements/7" && init?.method === "DELETE") {
          deleteRequest();
          return response({});
        }
        if (path === "/admin/announcements")
          return response([
            { id: 7, title: "维护通知", body: "今晚维护", tone: "info", enabled: true },
          ]);
        return response({ error: `unexpected ${path}` }, 500);
      }),
    );
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <I18nProvider>
          <SessionProvider>
            <AnnouncementsPage />
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    const managementCard = await screen.findByRole("region", { name: "公告管理" });
    await within(managementCard).findByText("维护通知");
    fireEvent.click(within(managementCard).getByRole("button", { name: "删除公告" }));

    const dialog = await screen.findByRole("dialog", { name: "删除公告" });
    expect(within(dialog).getByText("确定删除这条公告吗？")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "删除" }));

    await waitFor(() => expect(deleteRequest).toHaveBeenCalledOnce());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});
