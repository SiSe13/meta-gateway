import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../../i18n";
import { SessionProvider } from "../../session";
import { AuditPanel } from "./AuditPanel";

describe("system log filters", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "zh-CN");
    localStorage.setItem("balbo.admin-token", "test-token");
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("sends outcome and object filters to the audit endpoint", async () => {
    const queries: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const [path, query = ""] = String(input).split("?");
        if (path === "/admin/audit-events") {
          queries.push(query);
          const events = Array.from({ length: 40 }, (_, index) => ({
            id: 40 - index,
            actor_kind: "admin",
            action: "admin.site.create",
            resource_kind: "site",
            outcome: "failure",
            status_code: 400,
            created_at: "2026-12-10T00:00:00Z",
          }));
          return new Response(JSON.stringify(events), {
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ error: `unexpected ${path}` }), { status: 500 });
      }),
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <I18nProvider>
          <SessionProvider>
            <AuditPanel />
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("1 / 2");
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("2 / 2")).toBeInTheDocument();

    fireEvent.click(await screen.findByLabelText("结果筛选"));
    fireEvent.click(await screen.findByRole("option", { name: "失败" }));
    expect(await screen.findByText("1 / 2")).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("对象筛选"));
    fireEvent.click(await screen.findByRole("option", { name: "通道" }));

    await waitFor(() => {
      const params = queries.map((value) => new URLSearchParams(value));
      expect(
        params.some(
          (item) => item.get("outcome") === "failure" && item.get("resource_kind") === "channel",
        ),
      ).toBe(true);
    });
  });

  it("starts each server cursor batch at its first local page", async () => {
    const queries: URLSearchParams[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const [path, query = ""] = String(input).split("?");
        if (path === "/admin/audit-events") {
          const params = new URLSearchParams(query);
          queries.push(params);
          const before = Number(params.get("before_id") || 301);
          const events = Array.from({ length: 101 }, (_, index) => ({
            id: before - index - 1,
            actor_kind: "admin",
            action: "admin.site.create",
            resource_kind: "site",
            resource_name: before === 301 ? "latest-batch" : "older-batch",
            outcome: "success",
            status_code: 201,
            created_at: "2026-12-10T00:00:00Z",
          }));
          return new Response(JSON.stringify(events), {
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ error: `unexpected ${path}` }), { status: 500 });
      }),
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <I18nProvider>
          <SessionProvider>
            <AuditPanel />
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("1 / 5");
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    fireEvent.click(screen.getByRole("button", { name: "下一页" }));
    expect(await screen.findByText("3 / 5")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "更早事件" }));
    await waitFor(() => expect(queries.length).toBeGreaterThan(1));
    expect(queries.at(-1)?.get("before_id")).toBe("201");
    expect(await screen.findAllByText("older-batch")).toHaveLength(20);
    expect(await screen.findByText("1 / 5")).toBeInTheDocument();
  });

  it("hides the older-events action when the result ends at exactly one batch", async () => {
    const queries: URLSearchParams[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const [path, query = ""] = String(input).split("?");
        if (path === "/admin/audit-events") {
          queries.push(new URLSearchParams(query));
          const events = Array.from({ length: 100 }, (_, index) => ({
            id: 100 - index,
            actor_kind: "admin",
            action: "admin.site.create",
            resource_kind: "site",
            outcome: "success",
            status_code: 201,
            created_at: "2026-12-10T00:00:00Z",
          }));
          return new Response(JSON.stringify(events), {
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ error: `unexpected ${path}` }), { status: 500 });
      }),
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <I18nProvider>
          <SessionProvider>
            <AuditPanel />
          </SessionProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    await screen.findByText("1 / 5");
    expect(screen.queryByRole("button", { name: "更早事件" })).not.toBeInTheDocument();
    expect(queries[0]?.get("limit")).toBe("101");
  });
});
