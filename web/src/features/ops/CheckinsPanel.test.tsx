import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../../i18n";
import { SessionProvider } from "../../session";
import { ToastProvider } from "../../toast";
import { CheckinsPanel } from "./CheckinsPanel";

const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

/** Only the fields the panel reads; the rest of the document is irrelevant here. */
const settings = (overrides: Record<string, unknown>) => ({
  source: "environment",
  has_override: false,
  note: "",
  editable: {
    retry_times: 2,
    cross_channel_failover_enabled: true,
    cooldown_seconds: 30,
    fault_protection_enabled: true,
    checkin_enabled: false,
    checkin_cron: "0 8 * * *",
  },
  env_bootstrap: {},
  server_http_addr: ":4100",
  data_dir: "/data",
  backup_dir: "/data/backups",
  plugins_dir: "/data/plugins",
  metrics_token_masked: "",
  ...overrides,
});

function setup(payload: Record<string, unknown>, logRows: unknown[] = []) {
  const calls: { path: string; body: Record<string, unknown> }[] = [];
  const logQueries: string[] = [];
  let serverSettings = payload;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const path = url.pathname;
      if (path === "/admin/runtime-settings") {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          calls.push({ path, body });
          serverSettings = settings({
            source: "admin_override",
            has_override: true,
            editable: { ...(serverSettings.editable as object), ...body },
          });
          return response(serverSettings);
        }
        return response(serverSettings);
      }
      if (path === "/admin/checkin/logs") {
        logQueries.push(url.search);
        return response(logRows);
      }
      if (path === "/admin/checkin/credentials") {
        return response([]);
      }
      if (path === "/admin/sites") {
        return response([
          { id: 7, name: "示例站点", base_url: "https://example.com", platform: "new-api" },
          {
            id: 8,
            name: "回退汇率站点",
            base_url: "https://fallback.example",
            platform: "new-api",
          },
          { id: 9, name: "自定义站点", base_url: "https://custom.example", platform: "custom" },
        ]);
      }
      if (path === "/admin/channels/account/finance") {
        return response({
          items: [
            { site_id: 7, quota_per_unit: 500000, quota_per_unit_source: "site" },
            { site_id: 8, quota_per_unit: 500000, quota_per_unit_source: "default" },
          ],
        });
      }
      if (path === "/admin/checkin/run") {
        return response({ items: [], success_count: 2, failure_count: 1, skipped_count: 0 });
      }
      return response({ error: `unexpected ${path}` }, 500);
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
            <CheckinsPanel />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return {
    calls,
    logQueries,
    setServerSettings: (next: Record<string, unknown>) => (serverSettings = next),
  };
}

function setupWithCredentials(
  credentials: unknown[],
  payload: Record<string, unknown> = settings({}),
  siteRows: unknown[] = [
    {
      id: 7,
      name: "示例站点",
      base_url: "https://example.com",
      platform: "new-api",
      status: "enabled",
    },
  ],
  siteCredentialRows: unknown[] = [],
) {
  const calls: { path: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const path = url.pathname;
      if (path === "/admin/runtime-settings") return response(payload);
      if (path === "/admin/checkin/logs") return response([]);
      if (path === "/admin/checkin/credentials") return response(credentials);
      if (path === "/admin/sites") {
        return response(siteRows);
      }
      if (
        /^\/admin\/sites\/\d+\/credentials$/.test(path) &&
        (!init?.method || init.method === "GET")
      ) {
        return response(siteCredentialRows);
      }
      if (/^\/admin\/sites\/\d+\/credentials$/.test(path) && init?.method === "POST") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        calls.push({ path, body });
        return response({ id: 50, site_id: 7, has_secret: true, has_cookie: false });
      }
      if (/^\/admin\/credentials\/\d+$/.test(path) && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        calls.push({ path, body });
        return response({ id: 42 });
      }
      if (/^\/admin\/credentials\/\d+\/checkin$/.test(path) && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        calls.push({ path, body });
        return response({ credential_id: 42, checkin_enabled: Boolean(body.enabled) });
      }
      if (path === "/admin/checkin/credentials/42/run" && init?.method === "POST") {
        calls.push({ path, body: {} });
        return response({
          status: "success",
          site_id: 7,
          credential_id: 42,
          source: "manual",
          category: "checked_in",
          message: "",
          ran_at: "2026-12-25T00:00:00Z",
        });
      }
      return response({ error: `unexpected ${path}` }, 500);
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
            <CheckinsPanel />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { calls };
}

function expandCredentialPanel() {
  const panelToggle = screen.getByRole("button", { name: "签到凭证" });
  if (panelToggle.getAttribute("aria-expanded") === "false") {
    fireEvent.click(panelToggle);
  }
}

describe("scheduled check-in panel", () => {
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

  // The schedule is only durable when the console owns it: an environment-fed
  // schedule reverts to the compose default the moment the container is
  // recreated, which reads as "the update deleted my setting".
  it("says when the schedule still comes from the environment", async () => {
    setup(settings({}));
    const settingsButton = await screen.findByRole("button", { name: "设置" });
    await waitFor(() => expect(settingsButton).toBeEnabled());
    fireEvent.click(settingsButton);
    expect(await screen.findByText(/定时设置来源：环境变量/)).toBeInTheDocument();
    // One short line, not a paragraph: the mechanics behind it (which env vars,
    // what a compose rebuild re-reads) live in the panel's (i).
    expect(screen.getByText(/重建容器会读回 .env/)).toBeInTheDocument();
  });

  it("drops the environment warning once the console saved an override", async () => {
    setup(
      settings({
        source: "admin_override",
        has_override: true,
        editable: {
          retry_times: 2,
          cross_channel_failover_enabled: true,
          cooldown_seconds: 30,
          fault_protection_enabled: true,
          checkin_enabled: true,
          checkin_cron: "0 9 * * *",
        },
      }),
    );
    const settingsButton = await screen.findByRole("button", { name: "设置" });
    await waitFor(() => expect(settingsButton).toBeEnabled());
    fireEvent.click(settingsButton);
    expect(await screen.findByText("定时设置来源：管理端覆盖")).toBeInTheDocument();
    expect(screen.queryByText(/重建容器会读回 .env/)).not.toBeInTheDocument();
  });

  it("saves the schedule as a console override", async () => {
    const { calls } = setup(settings({}));
    const settingsButton = await screen.findByRole("button", { name: "设置" });
    await waitFor(() => expect(settingsButton).toBeEnabled());
    fireEvent.click(settingsButton);
    // Wait for the settings document: the checkbox stays disabled until it arrives.
    await screen.findByText(/定时设置来源：环境变量/);
    // Turning the schedule on is what pins it: the save carries the flag and
    // the cron in one document, so a rebuild keeps running at that time.
    fireEvent.click(screen.getByLabelText("启用定时签到"));
    fireEvent.click(screen.getByRole("button", { name: "保存计划" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]?.body).toMatchObject({ checkin_enabled: true, checkin_cron: "0 8 * * *" });
  });

  it("lists an account credential as one explicit check-in task", async () => {
    const { calls } = setupWithCredentials([
      {
        credential_id: 42,
        site_id: 7,
        site_name: "示例站点",
        site_base_url: "https://example.com",
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: true,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      },
    ]);
    expect(await screen.findByText("签到凭证")).toBeInTheDocument();
    expandCredentialPanel();
    expect(await screen.findByRole("cell", { name: /示例站点/ })).toBeInTheDocument();
    expect(screen.getByText("已启用")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "新增签到凭据: 示例站点" }),
    ).not.toBeInTheDocument();
    const runButton = screen.getByRole("button", { name: "立即运行: 示例站点" });
    expect(runButton.textContent).toBe("");
    fireEvent.click(runButton);
    const titles = await screen.findAllByText("立即运行这个凭证的签到？");
    expect(titles).toHaveLength(1);
    const confirmButtons = screen.getAllByRole("button", { name: /立即运行/ });
    fireEvent.click(confirmButtons[confirmButtons.length - 1]!);
    await waitFor(() => expect(calls).toHaveLength(1));
  });

  it("keeps unsupported and disabled credentials from manual execution", async () => {
    setupWithCredentials([
      {
        credential_id: 43,
        site_id: 7,
        site_name: "不支持站点",
        site_base_url: "https://unsupported.example",
        site_platform: "unknown",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: true,
        checkin_supported: false,
        needs_platform_user_id: false,
        has_platform_user_id: false,
        has_credential: true,
        credential_ready: true,
      },
      {
        credential_id: 44,
        site_id: 7,
        site_name: "已禁用站点",
        site_base_url: "https://disabled.example",
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "disabled",
        checkin_enabled: true,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      },
    ]);
    expandCredentialPanel();
    const runButtons = await screen.findAllByRole("button", { name: /立即运行/ });
    expect(runButtons).toHaveLength(2);
    for (const button of runButtons) {
      expect(button).toBeDisabled();
    }
  });

  it("edits one credential without clearing its metadata or task switch", async () => {
    const { calls } = setupWithCredentials(
      [
        {
          credential_id: 42,
          site_id: 7,
          site_name: "示例站点",
          site_base_url: "https://example.com",
          site_platform: "new-api",
          kind: "access_token",
          auth_mode: "access_token",
          status: "enabled",
          checkin_enabled: false,
          checkin_supported: true,
          needs_platform_user_id: true,
          has_platform_user_id: true,
          has_credential: true,
          credential_ready: true,
        },
      ],
      settings({}),
      [
        {
          id: 7,
          name: "示例站点",
          base_url: "https://example.com",
          platform: "new-api",
          status: "enabled",
        },
        {
          id: 8,
          name: "不支持签到的站点",
          base_url: "https://unsupported.example",
          platform: "openai-compatible",
          status: "enabled",
        },
      ],
      [
        {
          id: 42,
          site_id: 7,
          kind: "access_token",
          auth_mode: "access_token",
          has_secret: true,
          has_cookie: false,
          status: "enabled",
          checkin_enabled: false,
          meta_json: JSON.stringify({ platform_user_id: 1544 }),
        },
      ],
    );
    expandCredentialPanel();
    fireEvent.click(await screen.findByRole("button", { name: /配置: 示例站点/ }));
    expect(await screen.findByRole("dialog", { name: "签到" })).toBeInTheDocument();
    const pathInput = await screen.findByPlaceholderText("/api/user/checkin");
    fireEvent.change(pathInput, { target: { value: "/api/custom/checkin" } });
    const taskToggle = screen.getByLabelText("启用该凭据的定时签到");
    fireEvent.click(taskToggle);
    await waitFor(() => expect(taskToggle).toBeChecked());
    const methodSelect = screen.getByLabelText("请求方式");
    fireEvent.click(methodSelect);
    fireEvent.click(await screen.findByRole("option", { name: "POST" }));

    const editButton = screen.getByRole("button", { name: "开启定时签到" });
    await waitFor(() => expect(editButton).toBeEnabled());
    fireEvent.click(editButton);
    await waitFor(() =>
      expect(calls.some((call) => call.path === "/admin/credentials/42")).toBe(true),
    );
    const update = calls.find((call) => call.path === "/admin/credentials/42");
    expect(JSON.parse(String(update?.body.meta_json))).toMatchObject({
      checkin_path: "/api/custom/checkin",
      checkin_method: "POST",
    });
    await waitFor(() =>
      expect(calls.some((call) => call.path === "/admin/credentials/42/checkin")).toBe(true),
    );
  });

  it("adds a credential for an eligible site with no existing login", async () => {
    const { calls } = setupWithCredentials([], settings({}), [
      {
        id: 7,
        name: "示例站点",
        base_url: "https://example.com",
        platform: "new-api",
        status: "enabled",
      },
      {
        id: 8,
        name: "不支持签到的站点",
        base_url: "https://unsupported.example",
        platform: "openai-compatible",
        status: "enabled",
      },
    ]);
    expandCredentialPanel();
    const siteSelect = await screen.findByLabelText("选择站点");
    fireEvent.click(siteSelect);
    const siteOption = await screen.findByRole("option", { name: "示例站点" });
    expect(screen.queryByRole("option", { name: "不支持签到的站点" })).not.toBeInTheDocument();
    fireEvent.click(siteOption);
    const addButton = await screen.findByRole("button", {
      name: "新增签到凭据: 示例站点",
    });
    await waitFor(() => expect(addButton).toBeEnabled());
    fireEvent.click(addButton);
    expect(await screen.findByRole("dialog", { name: "新增签到凭据" })).toBeInTheDocument();
    await screen.findByLabelText("用户 Access Token");

    const newTaskToggle = screen.getByLabelText("启用该凭据的定时签到");
    fireEvent.click(newTaskToggle);
    await waitFor(() => expect(newTaskToggle).toBeChecked());
    const userIDInput = screen.getByPlaceholderText("例如 1544");
    expect(userIDInput).toBeRequired();
    fireEvent.change(screen.getByPlaceholderText("粘贴用于查询账号信息和余额的 access_token"), {
      target: { value: "fresh-token" },
    });
    fireEvent.change(userIDInput, { target: { value: "1544" } });
    fireEvent.click(screen.getByRole("button", { name: "开启定时签到" }));

    await waitFor(() =>
      expect(calls.some((call) => call.path === "/admin/sites/7/credentials")).toBe(true),
    );
    const create = calls.find((call) => call.path === "/admin/sites/7/credentials");
    expect(create?.body).toMatchObject({
      kind: "access_token",
      secret: "fresh-token",
      auth_mode: "access_token",
      status: "enabled",
    });
    expect(JSON.parse(String(create?.body.meta_json))).toMatchObject({
      platform_user_id: 1544,
    });
    await waitFor(() =>
      expect(calls.some((call) => call.path === "/admin/credentials/50/checkin")).toBe(true),
    );
  });

  it("folds the credential panel and opens configuration for the selected row", async () => {
    setupWithCredentials([
      {
        credential_id: 42,
        site_id: 7,
        site_name: "示例站点",
        site_base_url: "https://example.com",
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: false,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      },
    ]);
    const toggle = await screen.findByRole("button", { name: "签到凭证" });
    const summary = await screen.findByText("1 个凭据 · 0 个已启用");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(summary).toBeInTheDocument();
    expandCredentialPanel();
    fireEvent.click(await screen.findByRole("button", { name: /配置: 示例站点/ }));
    expect(await screen.findByRole("dialog", { name: "签到" })).toBeInTheDocument();
    expect(screen.getByLabelText("选择站点")).toBeInTheDocument();
  });

  it("uses one site selector for filtering and adding credentials", async () => {
    setupWithCredentials(
      [
        {
          credential_id: 42,
          site_id: 7,
          site_name: "已有凭据站点",
          site_base_url: "https://existing.example",
          site_platform: "new-api",
          kind: "access_token",
          auth_mode: "access_token",
          status: "enabled",
          checkin_enabled: true,
          checkin_supported: true,
          needs_platform_user_id: true,
          has_platform_user_id: true,
          has_credential: true,
          credential_ready: true,
        },
      ],
      settings({}),
      [
        {
          id: 7,
          name: "已有凭据站点",
          base_url: "https://existing.example",
          platform: "new-api",
          status: "enabled",
        },
        {
          id: 9,
          name: "待新增凭据站点",
          base_url: "https://new.example",
          platform: "new-api",
          status: "enabled",
        },
        {
          id: 10,
          name: "不支持签到的站点",
          base_url: "https://unsupported.example",
          platform: "openai-compatible",
          status: "enabled",
        },
      ],
    );
    expandCredentialPanel();
    const siteSelect = await screen.findByLabelText("选择站点");
    fireEvent.click(siteSelect);
    expect(screen.queryByRole("option", { name: "不支持签到的站点" })).not.toBeInTheDocument();
    fireEvent.click(await screen.findByRole("option", { name: "待新增凭据站点" }));
    expect(screen.queryByRole("cell", { name: /已有凭据站点/ })).not.toBeInTheDocument();
    expect(
      await screen.findByRole("button", { name: "新增签到凭据: 待新增凭据站点" }),
    ).toBeEnabled();
  });

  it("lists eligible sites without credentials and opens add from the row", async () => {
    setupWithCredentials([], settings({}), [
      {
        id: 7,
        name: "待配置站点",
        base_url: "https://empty.example",
        platform: "new-api",
        status: "enabled",
      },
      {
        id: 8,
        name: "不支持签到的站点",
        base_url: "https://unsupported.example",
        platform: "openai-compatible",
        status: "enabled",
      },
    ]);
    expandCredentialPanel();
    expect(await screen.findByRole("cell", { name: /待配置站点/ })).toBeInTheDocument();
    expect(screen.getByText("暂无凭据")).toBeInTheDocument();
    expect(screen.queryByText("不支持签到的站点")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "新增签到凭据: 不支持签到的站点" }),
    ).not.toBeInTheDocument();
    fireEvent.click(await screen.findByRole("button", { name: "新增签到凭据: 待配置站点" }));
    expect(await screen.findByRole("dialog", { name: "新增签到凭据" })).toBeInTheDocument();
  });

  it("keeps one row and one set of actions per account on the same site", async () => {
    setupWithCredentials([
      {
        credential_id: 41,
        site_id: 7,
        site_name: "示例站点",
        site_base_url: "https://example.com",
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: true,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      },
      {
        credential_id: 42,
        site_id: 7,
        site_name: "示例站点",
        site_base_url: "https://example.com",
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: false,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      },
    ]);
    expandCredentialPanel();
    expect(await screen.findByText("#41")).toBeInTheDocument();
    expect(screen.getByText("#42")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "配置: 示例站点" })).toHaveLength(2);
    expect(screen.getAllByRole("button", { name: /立即运行/ })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: /新增签到凭据/ })).not.toBeInTheDocument();
    for (const button of screen.getAllByRole("button", { name: /配置:|立即运行:/ })) {
      expect(button.textContent).toBe("");
    }
  });

  it("keeps the initial credential page size selectable", async () => {
    setupWithCredentials(
      Array.from({ length: 12 }, (_, index) => ({
        credential_id: 100 + index,
        site_id: 7,
        site_name: `站点 ${index + 1}`,
        site_base_url: `https://site-${index + 1}.example`,
        site_platform: "new-api",
        kind: "access_token",
        auth_mode: "access_token",
        status: "enabled",
        checkin_enabled: false,
        checkin_supported: true,
        needs_platform_user_id: true,
        has_platform_user_id: true,
        has_credential: true,
        credential_ready: true,
      })),
    );
    expandCredentialPanel();
    expect(await screen.findByText("站点 1")).toBeInTheDocument();
    expect(screen.queryByText("站点 11")).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("每页行数"));
    expect(await screen.findByRole("option", { name: "10 条/页" })).toBeInTheDocument();
  });

  it("hides unsupported sites even when they still carry a historical credential", async () => {
    setupWithCredentials(
      [
        {
          credential_id: 90,
          site_id: 10,
          site_name: "不支持签到的历史站点",
          site_base_url: "https://legacy.example",
          site_platform: "openai-compatible",
          kind: "access_token",
          auth_mode: "access_token",
          status: "enabled",
          checkin_enabled: false,
          checkin_supported: false,
          needs_platform_user_id: false,
          has_platform_user_id: false,
          has_credential: true,
          credential_ready: true,
        },
      ],
      settings({}),
      [
        {
          id: 10,
          name: "不支持签到的历史站点",
          base_url: "https://legacy.example",
          platform: "openai-compatible",
          status: "enabled",
        },
      ],
    );
    expandCredentialPanel();
    expect(await screen.findByText("还没有支持签到的站点。")).toBeInTheDocument();
    expect(screen.queryByText("不支持签到的历史站点")).not.toBeInTheDocument();
  });

  it("merges a schedule save into the latest runtime settings", async () => {
    const initial = settings({});
    const { calls, setServerSettings } = setup(initial);
    const settingsButton = await screen.findByRole("button", { name: "设置" });
    await waitFor(() => expect(settingsButton).toBeEnabled());
    fireEvent.click(settingsButton);
    await screen.findByText(/定时设置来源：环境变量/);
    fireEvent.click(screen.getByLabelText("启用定时签到"));

    setServerSettings(
      settings({
        editable: { ...(initial.editable as object), retry_times: 9 },
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "保存计划" }));

    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0]?.body).toMatchObject({
      retry_times: 9,
      checkin_enabled: true,
      checkin_cron: "0 8 * * *",
    });
  });

  // A manual run's outcome must not be visible only in the result strip below
  // the history table: the toast is what makes a failed count noticeable.
  it("shows a failed manual run as an explicit error toast", async () => {
    setup(settings({}));
    await screen.findByRole("button", { name: "设置" });
    fireEvent.click(screen.getByRole("button", { name: "运行已启用项" }));
    const confirmButtons = await screen.findAllByRole("button", { name: "运行已启用项" });
    fireEvent.click(confirmButtons[confirmButtons.length - 1]!);
    expect(await screen.findByText("签到完成：2 成功 · 1 失败 · 0 跳过")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("签到完成：2 成功 · 1 失败 · 0 跳过");
  });

  it("filters logs by site, local date, and translated status", async () => {
    const { logQueries } = setup(settings({}));
    const siteFilter = await screen.findByLabelText("站点筛选");
    const dateGroup = screen.getByRole("group", { name: "签到日期" });
    const statusFilter = screen.getByLabelText("状态筛选");

    for (const [segmentType, value] of [
      ["month", "10"],
      ["day", "15"],
      ["year", "2026"],
    ] as [string, string][]) {
      const segment = dateGroup.querySelector<HTMLElement>(`[data-type="${segmentType}"]`);
      expect(segment).not.toBeNull();
      segment!.focus();
      for (const digit of value) {
        fireEvent(
          segment!,
          new InputEvent("beforeinput", {
            bubbles: true,
            cancelable: true,
            inputType: "insertText",
            data: digit,
          }),
        );
      }
    }
    fireEvent.click(statusFilter);
    expect(await screen.findByRole("option", { name: "成功" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "失败" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "已跳过" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("option", { name: "失败" }));
    fireEvent.click(siteFilter);
    fireEvent.click(await screen.findByRole("option", { name: "示例站点" }));

    await waitFor(() => {
      const query = logQueries
        .map((value) => new URLSearchParams(value))
        .find(
          (params) =>
            params.get("site_id") === "7" &&
            params.get("status") === "failed" &&
            params.get("since") === new Date("2026-10-15T00:00:00").toISOString() &&
            params.get("until") === new Date("2026-10-16T00:00:00").toISOString(),
        );
      expect(query).toBeDefined();
    });
  });

  it("shows the site, localized source, and returned reward without credential id", async () => {
    setup(settings({}), [
      {
        id: 1,
        site_id: 7,
        credential_id: 9,
        source: "manual",
        status: "success",
        category: "checked_in",
        message: "",
        reward: "3.5",
        latency_ms: 10,
        ran_at: "2026-11-24T00:00:00Z",
      },
    ]);
    expect(await screen.findByRole("cell", { name: "示例站点" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "手动" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "3.50" })).toBeInTheDocument();
    expect(screen.queryByRole("columnheader", { name: "凭证 ID" })).not.toBeInTheDocument();
    expect(screen.queryByRole("cell", { name: "9" })).not.toBeInTheDocument();
    expect(screen.queryByText(/#7|example\.com|凭证 #9/)).not.toBeInTheDocument();

    const panel = document.querySelector(".checkin-history-panel");
    const tableWrap = screen.getByRole("table").closest(".table-wrap");
    expect(tableWrap?.parentElement).toBe(panel);
    expect(tableWrap).toHaveClass("is-fill");
    expect(panel?.querySelector(":scope > .pagination-bar")).not.toBeNull();
  });

  it("converts quota with the site's rate and preserves explicit rewards", async () => {
    const base = {
      site_id: 7,
      credential_id: 9,
      source: "scheduled",
      status: "success",
      category: "checked_in",
      reward: "2500000",
      latency_ms: 12,
      ran_at: "2026-12-01T00:00:00Z",
    };
    setup(settings({}), [
      { ...base, id: 1, reward_kind: "quota" },
      { ...base, id: 2, reward_kind: "reward" },
      { ...base, id: 3 },
      { ...base, id: 4, site_id: 8, reward_kind: "quota", reward: "2500000" },
      { ...base, id: 5, site_id: 9, reward_kind: "quota" },
      { ...base, id: 6, reward_kind: "quota", reward: "4315812" },
      { ...base, id: 7, site_id: 8, reward_kind: "quota", reward: "732673" },
      { ...base, id: 8, reward_kind: "reward", reward: "积分券" },
    ]);
    expect(await screen.findByText("5 余额")).toBeInTheDocument();
    expect(screen.getAllByText("2500000")).toHaveLength(2);
    expect(screen.getAllByText("约 5 余额")).toHaveLength(2);
    expect(screen.getByText("8.63 余额")).toBeVisible();
    expect(screen.getByText("约 1.47 余额")).toBeVisible();
    expect(screen.getByText("积分券")).toBeVisible();
  });
});
