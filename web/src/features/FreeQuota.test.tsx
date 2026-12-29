import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { FreeQuota } from "./FreeQuota";

const inventory = {
  source: "https://aihot.news/free-tokens.md",
  source_bytes: 10,
  count: 2,
  coverage_counts: { existing_repo: 1, manual: 1 },
  items: [
    {
      index: 1,
      section: "每日福利",
      title: "每日领取 API 额度",
      provider: "示例提供方",
      amount: "10 元额度",
      how: "登录后自动领取",
      usable_for: "指定模型",
      threshold: "",
      expiry: "",
      deadline: "",
      verified_at: "2026-12-25",
      url: "https://example.test/offer",
      coverage: "existing_repo",
      coverage_target: "Example-Daily",
    },
    {
      index: 2,
      section: "其他福利",
      title: "需要实名认证的额度",
      provider: "另一提供方",
      amount: "5 元额度",
      how: "完成实名后领取",
      usable_for: "",
      threshold: "需要实名",
      expiry: "",
      deadline: "",
      verified_at: "2026-12-24",
      url: "https://manual.example.org/offer",
      coverage: "manual",
      coverage_target: "人工领取",
    },
  ],
};

const connectedSite = {
  id: 1,
  name: "Example API",
  base_url: "https://api.example.test/v1",
  platform: "openai-compatible",
  status: "enabled",
  created_at: "2026-12-25T00:00:00Z",
  updated_at: "2026-12-25T00:00:00Z",
  probe_source_enabled: false,
};

const channelOverview = {
  channel: {
    id: 1,
    site_id: 1,
    name: "Example primary",
    base_url: "https://api.example.test/v1",
    models_csv: "",
    group_name: "default",
    priority: 0,
    weight: 1,
    status: "enabled",
    created_at: "2026-12-25T00:00:00Z",
    updated_at: "2026-12-25T00:00:00Z",
  },
  checkin_enabled: false,
  checkin_supported: false,
  account_supported: false,
  has_user_credential: false,
  has_platform_user_id: false,
  has_api_key: false,
  site_usable: true,
  credential_usable: true,
  model_count: 0,
  discovered_model_count: 0,
  last_latency_ms: 0,
  route_count: 0,
  enabled_member_count: 0,
  cooling_member_count: 0,
  failure_count: 0,
};

function renderPage(overrides?: { failChannels?: boolean }) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      calls.push(path);
      if (path === "/admin/free-quota") {
        return new Response(JSON.stringify({ inventory, fetched_at: "2026-12-25T00:00:00Z" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (path === "/admin/free-quota/refresh" && init?.method === "POST") {
        return new Response(JSON.stringify({ inventory, fetched_at: "2026-12-25T01:00:00Z" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (path === "/admin/sites") {
        return new Response(JSON.stringify([connectedSite]), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (path === "/admin/channels/overview") {
        if (overrides?.failChannels) {
          return new Response(JSON.stringify({ error: "unavailable" }), { status: 500 });
        }
        return new Response(JSON.stringify([channelOverview]), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ error: path }), { status: 500 });
    }),
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <FreeQuota />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return calls;
}

describe("free quota inventory", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "zh-CN");
    localStorage.setItem("balbo.admin-token", "test-token");
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it("searches the public inventory without changing gateway state", async () => {
    const calls = renderPage();
    expect(await screen.findByText("每日领取 API 额度")).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "免费额度情报" })).not.toBeInTheDocument();
    expect(screen.queryByText(/来自 FreeTokens-Daily/)).not.toBeInTheDocument();
    expect(screen.getByText("需要实名认证的额度")).toBeInTheDocument();
    expect(await screen.findByText("已接入：Example API")).toBeInTheDocument();
    expect(screen.getByText("1 个渠道")).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("只看已接入"));
    expect(screen.queryByText("需要实名认证的额度")).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("只看已接入"));
    fireEvent.change(screen.getByLabelText("搜索额度、提供方、来源或已接入站点"), {
      target: { value: "Example API" },
    });
    expect(screen.getByText("每日领取 API 额度")).toBeInTheDocument();
    expect(screen.queryByText("需要实名认证的额度")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("搜索额度、提供方、来源或已接入站点"), {
      target: { value: "实名" },
    });
    expect(screen.queryByText("每日领取 API 额度")).not.toBeInTheDocument();
    expect(screen.getByText("需要实名认证的额度")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "刷新清单" }));
    await vi.waitFor(() =>
      expect(calls.filter((path) => path === "/admin/free-quota/refresh")).toHaveLength(1),
    );
    expect(calls).toContain("/admin/sites");
    expect(calls).toContain("/admin/channels/overview");
  });

  it("keeps connected-only disabled when one association source is incomplete", async () => {
    renderPage({ failChannels: true });
    expect(await screen.findByText("每日领取 API 额度")).toBeInTheDocument();
    const filter = screen.getByLabelText("只看已接入");
    expect(filter).toBeDisabled();
    expect(await screen.findByText("部分已接入信息暂不可用")).toBeInTheDocument();
  });
});
