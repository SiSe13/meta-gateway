import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { ChannelKeysDialog } from "./ChannelKeys";

const CHANNEL = {
  id: 5,
  site_id: 2,
  credential_id: 143,
  name: "随时跑路公益站",
  base_url: "https://up.example",
  models_csv: "",
  group_name: "default",
  priority: 0,
  weight: 100,
  status: "enabled",
  model_sync_mode: "auto",
  type_hint: "gemini",
};

// The channel listed three models; the gemini key only synced two of them.
const CHANNEL_MODELS = ["gemini-2.5-pro", "gemini-3.1-flash-lite", "deepseek-v4-flash"].map(
  (model_name, index) => ({
    id: index + 1,
    channel_id: 5,
    model_name,
    available: true,
    source: "probe",
    latency_ms: 0,
    checked_at: "2026-09-21T00:00:00Z",
  }),
);

const GEMINI_KEY = {
  id: 143,
  site_id: 2,
  kind: "api_key",
  has_secret: true,
  status: "enabled",
  checkin_enabled: false,
  models_csv: "",
  model_count: 2,
  models: ["gemini-2.5-pro", "gemini-3.1-flash-lite"],
  priority: 10,
};

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function stubEndpoints(keys: unknown[], routes: unknown[] = []) {
  const puts: { path: string; body: unknown }[] = [];
  const posts: { path: string; body: unknown }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") {
        puts.push({
          path,
          body: init?.body ? JSON.parse(String(init.body)) : null,
        });
        return jsonResponse({ ok: true });
      }
      if (method === "POST") {
        posts.push({
          path,
          body: init?.body ? JSON.parse(String(init.body)) : null,
        });
        if (path.includes("/keys/") && path.endsWith("/refresh")) {
          return jsonResponse({ channel_id: 5, models: ["gemini-2.5-pro"] });
        }
        if (path.endsWith("/model-alias")) return jsonResponse({ route_id: 9 });
      }
      if (path.includes("/admin/routes/overview")) return jsonResponse(routes);
      if (path.includes("/admin/discovery/models")) return jsonResponse(CHANNEL_MODELS);
      if (path.includes("/credentials")) return jsonResponse(keys);
      return jsonResponse({ error: "unexpected" }, 500);
    }),
  );
  return { puts, posts };
}

/** Records the tier the drawer reports. The drawer only emits the intent --
 *  Channels.tsx owns the credential PUT -- so the component test pins the
 *  callback contract and the wire body is covered in api/client.test.ts. */
function renderDrawer(
  keys: unknown[] = [GEMINI_KEY],
  onAddApiKey: (secret: string, name?: string) => void = () => {},
  syncModelsError?: unknown,
  syncModelsModelCount?: number,
) {
  const requests = stubEndpoints(keys);
  const priorityWrites: { id: number; priority: number }[] = [];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <ChannelKeysDialog
              channel={CHANNEL as never}
              apiKeys={keys as never}
              pending={false}
              accountSyncSupported
              onToggleKey={() => {}}
              onUpdateKeyModels={() => {}}
              onUpdateKeyPriority={(id, priority) => {
                priorityWrites.push({ id, priority });
              }}
              onDeleteKey={() => {}}
              onAddApiKey={onAddApiKey}
              onSyncKeys={() => {}}
              onSyncModels={() => {}}
              syncModelsError={syncModelsError}
              syncModelsModelCount={syncModelsModelCount}
              onClose={() => {}}
            />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { ...requests, priorityWrites };
}

/** Candidate model names currently offered by the (single) open picker. */
function candidateModels(): string[] {
  return Array.from(document.querySelectorAll(".model-picker-name")).map(
    (row) => row.textContent?.trim() ?? "",
  );
}

async function expandAllowlist() {
  const toggle = await screen.findByRole("button", {
    name: "展开模型白名单",
  });
  fireEvent.click(toggle);
  await waitFor(() => expect(candidateModels().length).toBeGreaterThan(0));
}

describe("ChannelKeysDialog model allowlist", () => {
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

  it("shows the upstream default group in Chinese", async () => {
    renderDrawer([
      { ...GEMINI_KEY, meta_json: JSON.stringify({ name: "upstream-key", group: "default" }) },
    ]);
    expect(await screen.findByText(/^默认(?: ·|$)/)).toBeInTheDocument();
    expect(screen.queryByText(/#143/)).not.toBeInTheDocument();
    expect(screen.queryByText(/default/)).not.toBeInTheDocument();
  });

  it("renames one key without dropping the rest of its metadata", async () => {
    const { puts } = renderDrawer([
      {
        ...GEMINI_KEY,
        meta_json: JSON.stringify({
          name: "upstream-key",
          group: "default",
          upstream_token_id: 42,
        }),
      },
    ]);

    fireEvent.click(await screen.findByRole("button", { name: "修改密钥名称" }));
    const input = await screen.findByRole("textbox", { name: "密钥名称" });
    fireEvent.change(input, { target: { value: "  主力 Key  " } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]!.path).toContain("/admin/credentials/143");
    const body = puts[0]!.body as { kind: string; meta_json: string };
    expect(body.kind).toBe("api_key");
    expect(JSON.parse(body.meta_json)).toEqual({
      name: "主力 Key",
      group: "default",
      upstream_token_id: 42,
    });
  });

  it("clears one key name without dropping the rest of its metadata", async () => {
    const { puts } = renderDrawer([
      {
        ...GEMINI_KEY,
        meta_json: JSON.stringify({
          name: "upstream-key",
          group: "default",
          upstream_token_id: 42,
        }),
      },
    ]);

    fireEvent.click(await screen.findByRole("button", { name: "修改密钥名称" }));
    const input = await screen.findByRole("textbox", { name: "密钥名称" });
    fireEvent.change(input, { target: { value: "   " } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(puts).toHaveLength(1));
    const body = puts[0]!.body as { meta_json: string };
    expect(JSON.parse(body.meta_json)).toEqual({
      group: "default",
      upstream_token_id: 42,
    });
  });

  it("hides account key import for platforms without token-list APIs", async () => {
    render(
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
          })
        }
      >
        <I18nProvider>
          <ToastProvider>
            <SessionProvider>
              <ChannelKeysDialog
                channel={CHANNEL as never}
                apiKeys={[GEMINI_KEY] as never}
                pending={false}
                accountSyncSupported={false}
                onToggleKey={() => {}}
                onUpdateKeyModels={() => {}}
                onUpdateKeyPriority={() => {}}
                onDeleteKey={() => {}}
                onAddApiKey={() => {}}
                onSyncKeys={() => {}}
                onSyncModels={() => {}}
                onClose={() => {}}
              />
            </SessionProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    expect(screen.queryByRole("button", { name: "同步 API Key" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "同步模型" })).toBeInTheDocument();
  });

  it("shows the model sync failure inside the key drawer", async () => {
    renderDrawer([GEMINI_KEY], () => {}, "credential_unavailable");

    expect(await screen.findByText(/没有可用的 API Key/)).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("没有可用的 API Key");
  });

  it("explains a successful sync that returned no models", async () => {
    renderDrawer([GEMINI_KEY], () => {}, undefined, 0);

    expect(await screen.findByText(/上游返回 0 个模型/)).toBeInTheDocument();
    expect(screen.getByText(/渠道原有模型与路由会保留/)).toBeInTheDocument();
  });

  it("keeps all-key sync and adds an independent per-key sync action", async () => {
    const { posts } = renderDrawer();
    expect(screen.getByRole("button", { name: "同步模型" })).toBeInTheDocument();
    fireEvent.click(await screen.findByRole("button", { name: "同步此 Key" }));
    await waitFor(() =>
      expect(posts).toContainEqual({
        path: expect.stringContaining("/admin/discovery/channels/5/keys/143/refresh"),
        body: null,
      }),
    );
    expect(await screen.findByText("此 Key 已同步 1 个模型。")).toBeInTheDocument();
  });

  it("sets an alias for a concrete model and explains its channel scope", async () => {
    const routes = [
      {
        route: { id: 9, model_pattern: "public-gemini", mapping_json: "" },
        members: [
          {
            upstream_model: "gemini-2.5-pro",
            member: { channel_id: 5, mapping_json: '{"real":"gemini-2.5-pro"}' },
            channel: { id: 5 },
          },
        ],
      },
    ];
    const requests = stubEndpoints([GEMINI_KEY], routes);
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <I18nProvider>
          <ToastProvider>
            <SessionProvider>
              <ChannelKeysDialog
                channel={CHANNEL as never}
                apiKeys={[GEMINI_KEY] as never}
                pending={false}
                accountSyncSupported
                onToggleKey={() => {}}
                onUpdateKeyModels={() => {}}
                onUpdateKeyPriority={() => {}}
                onDeleteKey={() => {}}
                onAddApiKey={() => {}}
                onSyncKeys={() => {}}
                onSyncModels={() => {}}
                onClose={() => {}}
              />
            </SessionProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "展开模型白名单" }));
    expect(
      await screen.findByRole("img", {
        name: "为此 Key 的具体上游模型设置对外名称。别名按渠道和上游模型生效，同一渠道其他 Key 中的同名模型也会共用。",
      }),
    ).toBeInTheDocument();
    fireEvent.change(await screen.findByRole("textbox", { name: "模型对外别名" }), {
      target: { value: "public-gemini-v2" },
    });
    fireEvent.click(screen.getByRole("button", { name: "保存别名" }));
    await waitFor(() =>
      expect(requests.posts).toContainEqual({
        path: expect.stringContaining("/admin/channels/5/model-alias"),
        body: { model: "gemini-2.5-pro", alias: "public-gemini-v2" },
      }),
    );
  });

  it("offers the key's own synced models, not the channel-wide union", async () => {
    renderDrawer();
    await expandAllowlist();
    const candidates = candidateModels();
    expect(candidates).toContain("gemini-2.5-pro");
    expect(candidates).toContain("gemini-3.1-flash-lite");
    expect(candidates).not.toContain("deepseek-v4-flash");
  });

  it("does not substitute the channel list when a key has no model record", async () => {
    renderDrawer([
      { ...GEMINI_KEY, model_count: -1, models: undefined, models_csv: "gemini-2.5-pro" },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "展开模型白名单" }));
    expect(await screen.findByText(/^暂无该 Key 的模型记录/)).toBeInTheDocument();
    expect(candidateModels()).toEqual([]);
    // 已保存的规则仍可查看和调整，不会因缺少同步记录而丢失。
    expect(screen.getAllByText("gemini-2.5-pro").length).toBeGreaterThan(0);
  });

  it("warns about selections the key never synced", async () => {
    renderDrawer([{ ...GEMINI_KEY, models_csv: "deepseek-v4-flash" }]);
    await expandAllowlist();
    expect(
      screen.getByText("有 1 个已选模型不在该 Key 的同步列表里，上游很可能直接 404。"),
    ).toBeTruthy();
  });

  it("shows the pool tier and reports a changed one upward", async () => {
    const { priorityWrites } = renderDrawer();
    const balanced = await screen.findByRole("button", { name: "均衡" });
    expect(balanced.getAttribute("aria-pressed")).toBe("false");
    expect((await screen.findByRole("button", { name: "优先" })).getAttribute("aria-pressed")).toBe(
      "true",
    );

    fireEvent.click(balanced);
    // The drawer reports the tier on its own; it must not reach for the
    // allowlist or the status while doing so.
    await waitFor(() => expect(priorityWrites).toEqual([{ id: 143, priority: 0 }]));
  });

  it("leaves the tier alone when the active segment is clicked again", async () => {
    const { priorityWrites } = renderDrawer();
    fireEvent.click(await screen.findByRole("button", { name: "优先" }));
    // Nothing to change: the drawer stays quiet instead of echoing a no-op.
    expect(priorityWrites).toEqual([]);
  });

  // A key panel is pasted from, not typed into: three keys with one repeat must
  // become two submissions, and the drawer has to say so instead of quietly
  // keeping the first line.
  it("adds every key of a multi-line paste exactly once", async () => {
    const added: string[] = [];
    renderDrawer([GEMINI_KEY], (secret) => added.push(secret));
    const input = await screen.findByPlaceholderText("可选，填写用于同步模型的 API Key");
    expect(input.tagName).toBe("INPUT");
    fireEvent.paste(input, {
      clipboardData: { getData: () => "sk-a\nsk-b\nsk-a" },
    });
    expect(await screen.findByText(/待添加 2 个密钥/)).toBeTruthy();
    expect(await screen.findByText(/已去掉 1 个重复/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(added).toEqual(["sk-a", "sk-b"]));
    expect(await screen.findByText(/本次已提交 2 个/)).toBeTruthy();
  });

  it("notes the type's key shape but never blocks a submit", async () => {
    const added: string[] = [];
    renderDrawer([{ ...GEMINI_KEY }], (secret) => added.push(secret));
    const input = await screen.findByPlaceholderText("可选，填写用于同步模型的 API Key");
    expect(await screen.findByText(/该类型的密钥格式：AIza…/)).toBeTruthy();
    fireEvent.change(input, { target: { value: "unrelated-token" } });
    expect(await screen.findByText(/看起来不像 gemini 的密钥/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "添加" }));
    await waitFor(() => expect(added).toEqual(["unrelated-token"]));
  });
});

// —— 批量测活 / 批量删除 ——
// The operator's loop: test every key, look at which ones are dead, delete
// exactly those. The three steps share one selection, so the middle one has to
// keep its promise about the first, and the last one must hit the server only
// for the key it claims to delete.
const DEAD_KEY = { ...GEMINI_KEY, id: 144, models_csv: "", models: [], model_count: -1 };

const TEST_REPORT = {
  tested: 2,
  ok: 1,
  failed: 1,
  results: [
    {
      credential_id: 143,
      ok: true,
      model_count: 12,
      sample: ["gemini-2.5-pro", "gemini-3.1-flash-lite"],
      latency_ms: 348,
    },
    {
      credential_id: 144,
      ok: false,
      category: "upstream_unauthorized",
      error: "model discovery failed: upstream_status (401)",
      model_count: 0,
      latency_ms: 121,
    },
  ],
};

describe("ChannelKeysDialog batch keys", () => {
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

  function renderBatchDrawer() {
    const deletes: string[] = [];
    const testBodies: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        if (method === "DELETE") {
          deletes.push(path);
          return jsonResponse({ status: "deleted" });
        }
        if (method === "POST" && path.includes("/keys/test")) {
          testBodies.push(init?.body ? JSON.parse(String(init.body)) : null);
          return jsonResponse(TEST_REPORT);
        }
        if (path.includes("/admin/discovery/models")) return jsonResponse(CHANNEL_MODELS);
        if (path.includes("/credentials")) return jsonResponse([GEMINI_KEY, DEAD_KEY]);
        return jsonResponse({ error: "unexpected" }, 500);
      }),
    );
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <I18nProvider>
          <ToastProvider>
            <SessionProvider>
              <ChannelKeysDialog
                channel={CHANNEL as never}
                apiKeys={[GEMINI_KEY, DEAD_KEY] as never}
                pending={false}
                accountSyncSupported
                onToggleKey={() => {}}
                onUpdateKeyModels={() => {}}
                onUpdateKeyPriority={() => {}}
                onDeleteKey={() => {}}
                onAddApiKey={() => {}}
                onSyncKeys={() => {}}
                onSyncModels={() => {}}
                onClose={() => {}}
              />
            </SessionProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );
    return { deletes, testBodies };
  }

  it("tests every key and reports each one separately", async () => {
    const { testBodies } = renderBatchDrawer();
    expect(await screen.findByText("已选 0 个")).toBeTruthy();

    // Nothing selected: the button means "every key in this list".
    fireEvent.click(screen.getByRole("button", { name: "测活全部" }));
    await waitFor(() => expect(testBodies).toEqual([{ credential_ids: [143, 144] }]));

    expect(await screen.findByText(/正常 · 12 个模型 · 348 ms/)).toBeTruthy();
    expect(await screen.findByText(/密钥不可用：API Key 失效（401\/403）/)).toBeTruthy();
    expect(await screen.findByText(/测活完成：1 个正常 · 1 个失效（共 2 个）/)).toBeTruthy();
  });

  it("selects the dead keys and deletes exactly those", async () => {
    const { deletes } = renderBatchDrawer();
    fireEvent.click(await screen.findByRole("button", { name: "测活全部" }));

    fireEvent.click(await screen.findByRole("button", { name: "选中 1 个失效的" }));
    expect(await screen.findByText("已选 1 个")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "删除选中（1）" }));
    expect(await screen.findByText(/将永久删除 1 个 API 密钥，且无法恢复/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "删除" }));

    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(deletes[0]).toContain("/admin/credentials/144");
    expect(await screen.findByText("已删除 1 个")).toBeTruthy();
  });
});
