import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { Dialog } from "../components/ui";
import { ChannelModelsPanel } from "./ChannelModels";

// One manual-sync channel: gpt-4o adopted and enabled, deepseek-chat adopted
// but parked, grok-2 never adopted. Covers every filter bucket.
const CHANNEL = {
  id: 5,
  name: "WONG",
  base_url: "https://upstream.example",
  models_csv: "",
  group_name: "default",
  priority: 0,
  weight: 100,
  status: "enabled",
  model_sync_mode: "manual",
};

const AUTO_CHANNEL = {
  id: 9,
  name: "auto-chan",
  base_url: "https://auto.example",
  models_csv: "",
  group_name: "default",
  priority: 0,
  weight: 100,
  status: "enabled",
  model_sync_mode: "auto",
};

const MODELS = [
  {
    id: 1,
    channel_id: 5,
    model_name: "gpt-4o",
    available: true,
    source: "probe",
    latency_ms: 0,
    checked_at: "2026-09-11T00:00:00Z",
  },
  {
    id: 2,
    channel_id: 5,
    model_name: "deepseek-chat",
    available: true,
    source: "probe",
    latency_ms: 0,
    checked_at: "2026-09-11T00:00:00Z",
  },
  {
    id: 3,
    channel_id: 5,
    model_name: "grok-2",
    available: true,
    source: "probe",
    latency_ms: 0,
    checked_at: "2026-09-11T00:00:00Z",
  },
];

const ROUTE_OVERVIEWS = [
  {
    route: { id: 11, model_pattern: "gpt-4o", enabled: true },
    members: [
      {
        member: {
          id: 21,
          route_id: 11,
          channel_id: 5,
          enabled: true,
          auto: true,
          manual_override: false,
        },
      },
    ],
  },
  {
    route: { id: 12, model_pattern: "deepseek-chat", enabled: true },
    members: [
      {
        member: {
          id: 22,
          route_id: 12,
          channel_id: 5,
          enabled: false,
          auto: true,
          manual_override: false,
        },
      },
    ],
  },
  {
    // Shared route: channel 5's parked member cleans up, channel 9's live
    // member keeps the route alive.
    route: { id: 13, model_pattern: "shared-model", enabled: true },
    members: [
      {
        member: {
          id: 23,
          route_id: 13,
          channel_id: 5,
          enabled: true,
          auto: true,
          manual_override: true,
        },
      },
      {
        member: {
          id: 24,
          route_id: 13,
          channel_id: 9,
          enabled: true,
          auto: true,
          manual_override: false,
        },
      },
    ],
  },
];

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function stubPanelEndpoints(deletions: string[] = [], puts: string[] = []) {
  return vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") {
        puts.push(path);
        return jsonResponse({ ok: true });
      }
      if (method === "DELETE") {
        deletions.push(path);
        return jsonResponse({ ok: true });
      }
      if (method === "POST" && path.includes("/empty-route")) {
        deletions.push(path);
        return jsonResponse({ status: "deleted", route_deleted: !path.includes("/23/") });
      }
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      if (path.includes("/admin/routes/overview")) return jsonResponse(ROUTE_OVERVIEWS);
      return jsonResponse({ error: "unexpected" }, 500);
    }),
  );
}

function renderPanel(channelId = 5, inDialog = false) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            {inDialog ? (
              <Dialog title="管理模型" onClose={() => {}}>
                <ChannelModelsPanel channelId={channelId} inDialog />
              </Dialog>
            ) : (
              <ChannelModelsPanel channelId={channelId} />
            )}
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

// Vendor groups start collapsed; model rows only render once their group is
// expanded, so open everything before asserting on row visibility.
async function expandAllGroups() {
  await waitFor(() => {
    expect(document.querySelectorAll(".channel-model-group-head").length).toBeGreaterThan(0);
  });
  for (const head of Array.from(document.querySelectorAll(".channel-model-group-head"))) {
    if (head.classList.contains("is-collapsed")) fireEvent.click(head);
  }
}

function modelList(root: ParentNode = document) {
  const list = root.querySelector(".channel-model-list");
  if (!list) throw new Error("Model list is not rendered");
  return within(list as HTMLElement);
}

function queryModelName(name: string, root: ParentNode = document) {
  const list = root.querySelector(".channel-model-list");
  return list ? within(list as HTMLElement).queryByText(name) : null;
}

describe("ChannelModelsPanel", () => {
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

  it("在站点管理弹窗切换同步模式，只保存当前渠道的模式并回显", async () => {
    stubPanelEndpoints();
    const original = globalThis.fetch;
    let channel = CHANNEL;
    const writes: unknown[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/admin/channels/5" && init?.method === "PUT") {
        const patch = JSON.parse(String(init.body));
        writes.push(patch);
        channel = { ...channel, ...patch };
        return jsonResponse(channel);
      }
      if (String(input) === "/admin/channels") return jsonResponse([channel]);
      return original(input, init);
    });
    renderPanel(5, true);

    const group = within(await screen.findByRole("radiogroup", { name: "模型同步" }));
    expect(group.getAllByRole("button")).toHaveLength(2);
    const manual = group.getByRole("button", { name: "按需勾选" });
    const auto = group.getByRole("button", { name: "自动同步" });
    await waitFor(() => expect(auto).toBeEnabled());
    expect(manual).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(auto);
    await waitFor(() => expect(auto).toHaveAttribute("aria-pressed", "true"));
    await waitFor(() => expect(manual).toBeEnabled());
    fireEvent.click(manual);
    await waitFor(() => expect(manual).toHaveAttribute("aria-pressed", "true"));
    expect(writes).toEqual([{ model_sync_mode: "auto" }, { model_sync_mode: "manual" }]);
  });

  it.each([{ syncedModels: ["gpt-4o"] }, { syncedModels: [] }])(
    "replaces the dialog snapshot with $syncedModels and keeps explicit custom bindings",
    async ({ syncedModels }) => {
      stubPanelEndpoints();
      const original = globalThis.fetch;
      let snapshot = MODELS;
      let routeSnapshot = ROUTE_OVERVIEWS;
      let finishSync!: () => void;
      const syncResponse = new Promise<Response>((resolve) => {
        finishSync = () => {
          snapshot = MODELS.filter((model) => syncedModels.includes(model.model_name));
          routeSnapshot = ROUTE_OVERVIEWS.filter(
            (overview) =>
              overview.route.id === 13 || syncedModels.includes(overview.route.model_pattern),
          );
          resolve(jsonResponse({ channel_id: 5, models: syncedModels }));
        };
      });
      const writes: string[] = [];
      vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input);
        if (init?.method && init.method !== "GET") writes.push(path);
        if (path === "/admin/discovery/channels/5/refresh") return syncResponse;
        if (path.includes("/admin/discovery/models")) return jsonResponse(snapshot);
        if (path === "/admin/routes/overview") return jsonResponse(routeSnapshot);
        return original(input, init);
      });
      renderPanel(5, true);
      await expandAllGroups();
      const dialogElement = await screen.findByRole("dialog", { name: "管理模型" });
      const dialog = within(dialogElement);
      expect(modelList(dialogElement).getByText("deepseek-chat")).toBeVisible();
      fireEvent.click(dialog.getByRole("button", { name: "同步模型" }));
      expect(await dialog.findByText("加载中")).toBeVisible();
      expect(queryModelName("deepseek-chat", dialogElement)).not.toBeInTheDocument();
      expect(dialog.getByRole("button", { name: "同步模型" })).toBeDisabled();
      finishSync();
      expect(await dialog.findByText(`WONG：拉取了 ${syncedModels.length} 个模型。`)).toBeVisible();
      expect(dialog.getByTitle("关闭")).toHaveClass("result-strip-dismiss");
      await expandAllGroups();
      expect(queryModelName("deepseek-chat", dialogElement)).not.toBeInTheDocument();
      expect(queryModelName("grok-2", dialogElement)).not.toBeInTheDocument();
      if (syncedModels.length) expect(modelList(dialogElement).getByText("gpt-4o")).toBeVisible();
      else expect(queryModelName("gpt-4o", dialogElement)).not.toBeInTheDocument();
      expect(modelList(dialogElement).getByText("shared-model")).toBeVisible();
      expect(
        within(dialog.getByRole("radiogroup", { name: "按启用状态筛选" })).getAllByRole(
          "button",
        )[0],
      ).toHaveTextContent(String(syncedModels.length + 1));
      expect(writes).toEqual(["/admin/discovery/channels/5/refresh"]);
    },
  );

  it("shows a failed sync inside the dialog and restores the previous model list", async () => {
    stubPanelEndpoints();
    const original = globalThis.fetch;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
      String(input) === "/admin/discovery/channels/5/refresh"
        ? Promise.resolve(jsonResponse({ error: "channel_disabled" }, 422))
        : original(input, init),
    );
    renderPanel(5, true);
    await expandAllGroups();
    const dialogElement = await screen.findByRole("dialog", { name: "管理模型" });
    const dialog = within(dialogElement);
    fireEvent.click(dialog.getByRole("button", { name: "同步模型" }));
    expect(await dialog.findByText(/已禁用.*同步/)).toBeVisible();
    await expandAllGroups();
    expect(modelList(dialogElement).getByText("gpt-4o")).toBeVisible();
    expect(modelList(dialogElement).getByText("deepseek-chat")).toBeVisible();
    expect(dialog.getByRole("button", { name: "同步模型" })).toBeEnabled();
  });

  it("narrows the model list by enabled state", async () => {
    stubPanelEndpoints();
    renderPanel();
    await expandAllGroups();
    expect(modelList().getByText("gpt-4o")).toBeInTheDocument();
    expect(modelList().getByText("deepseek-chat")).toBeInTheDocument();

    const filter = screen.getByRole("radiogroup", { name: "按启用状态筛选" });
    const [allButton, enabledButton, disabledButton] = within(filter).getAllByRole("button");
    // Counts: 4 total (3 discovered + shared-model as a custom binding),
    // 2 enabled (gpt-4o + shared-model), 2 disabled.
    expect(allButton).toHaveTextContent("4");
    expect(enabledButton).toHaveTextContent("2");
    expect(disabledButton).toHaveTextContent("2");
    expect(enabledButton).toHaveAttribute("aria-pressed", "false");

    fireEvent.click(enabledButton!);
    expect(enabledButton).toHaveAttribute("aria-pressed", "true");
    expect(modelList().getByText("gpt-4o")).toBeInTheDocument();
    expect(modelList().getByText("shared-model")).toBeInTheDocument();
    expect(queryModelName("deepseek-chat")).not.toBeInTheDocument();
    expect(queryModelName("grok-2")).not.toBeInTheDocument();

    fireEvent.click(disabledButton!);
    expect(queryModelName("gpt-4o")).not.toBeInTheDocument();
    expect(queryModelName("shared-model")).not.toBeInTheDocument();
    expect(modelList().getByText("deepseek-chat")).toBeInTheDocument();
    expect(modelList().getByText("grok-2")).toBeInTheDocument();

    fireEvent.click(allButton!);
    expect(modelList().getByText("gpt-4o")).toBeInTheDocument();
    expect(modelList().getByText("deepseek-chat")).toBeInTheDocument();
    expect(modelList().getByText("grok-2")).toBeInTheDocument();
    expect(modelList().getByText("shared-model")).toBeInTheDocument();
  });

  it("cleans up parked bindings and drops emptied routes", async () => {
    const deletions: string[] = [];
    stubPanelEndpoints(deletions);
    renderPanel();

    // One parked binding on this channel: deepseek-chat. gpt-4o and the
    // shared binding are enabled, grok-2 was never adopted.
    fireEvent.click(await screen.findByRole("button", { name: "清理已停用（1）" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "删除" }));
    await waitFor(() => {
      expect(
        deletions.filter((d) => /\/admin\/route-members\/\d+\/empty-route$/.test(d)).length,
      ).toBe(1);
    });
    // The backend decides in the same transaction whether the route is still
    // empty; the UI must not delete routes from a stale overview snapshot.
    expect(deletions.some((d) => /\/admin\/route-members\/22\/empty-route$/.test(d))).toBe(true);
    expect(deletions.some((d) => /\/admin\/routes\/\d+$/.test(d))).toBe(false);
    expect(await screen.findByText(/已清理 1 个绑定，删除 1 条空路由/)).toBeInTheDocument();
  });

  it("unchecking on a manual channel deletes the binding and emptied routes", async () => {
    const deletions: string[] = [];
    const puts: string[] = [];
    stubPanelEndpoints(deletions, puts);
    renderPanel();
    await expandAllGroups();

    // gpt-4o is the route's only member: unchecking removes the binding
    // AND the emptied route.
    const gptRow = modelList().getByText("gpt-4o").closest("li")!;
    fireEvent.click(within(gptRow).getByRole("checkbox"));
    await waitFor(() => {
      expect(deletions.some((d) => /\/admin\/route-members\/21\/empty-route$/.test(d))).toBe(true);
    });

    // shared-model has another channel's live member: binding removed,
    // route stays.
    const sharedRow = screen.getByText("shared-model").closest("li")!;
    fireEvent.click(within(sharedRow).getByRole("checkbox"));
    await waitFor(() => {
      expect(deletions.some((d) => /\/admin\/route-members\/23\/empty-route$/.test(d))).toBe(true);
    });
    expect(deletions.filter((d) => d.includes("/admin/route-members/")).length).toBe(2);
  });

  it("按需勾选下取消命中规则的模型会保留停用记录", async () => {
    const deletions: string[] = [];
    const puts: string[] = [];
    stubPanelEndpoints(deletions, puts);
    const original = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).includes("/admin/discovery/models")) {
        return jsonResponse(MODELS.map((model) => ({ ...model, matches_rules: model.id === 1 })));
      }
      return original(input, init);
    });
    renderPanel();
    await expandAllGroups();
    const row = modelList().getByText("gpt-4o").closest("li")!;
    fireEvent.click(within(row).getByRole("checkbox"));
    await waitFor(() => expect(puts).toContain("/admin/route-members/21"));
    expect(deletions).toHaveLength(0);
  });

  it("auto-sync channels keep the park semantic on uncheck", async () => {
    const deletions: string[] = [];
    const puts: string[] = [];
    stubPanelEndpoints(deletions, puts);
    renderPanel(9);
    await expandAllGroups();

    // Auto channels: reconcile respects parked members, so unchecking
    // disables instead of deleting (a deleted member would be re-adopted
    // on the next sync).
    const sharedRow = screen.getByText("shared-model").closest("li")!;
    fireEvent.click(within(sharedRow).getByRole("checkbox"));
    await waitFor(() => {
      expect(puts.some((p) => /\/admin\/route-members\/24$/.test(p))).toBe(true);
    });
    expect(deletions.length).toBe(0);
  });

  it("updates the model switch immediately while the server request is pending", async () => {
    let gptEnabled = true;
    let completeUpdate!: () => void;
    let routeOverviewReads = 0;
    const updateGate = new Promise<void>((resolve) => {
      completeUpdate = resolve;
    });
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (path.includes("/admin/route-members/21/empty-route") && init?.method === "POST") {
        await updateGate;
        gptEnabled = false;
        return jsonResponse({ status: "deleted", route_deleted: true });
      }
      if (path.includes("/admin/routes/overview")) {
        routeOverviewReads += 1;
        const snapshot = structuredClone(ROUTE_OVERVIEWS);
        snapshot[0]!.members[0]!.member.enabled = gptEnabled;
        return jsonResponse(snapshot);
      }
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      return jsonResponse({ error: "unexpected" }, 500);
    });
    renderPanel();
    await expandAllGroups();

    const row = modelList().getByText("gpt-4o").closest("li")!;
    const toggle = within(row).getByRole("checkbox");
    expect(toggle).toBeChecked();
    fireEvent.click(toggle);

    expect(toggle).not.toBeChecked();
    expect(toggle).toBeDisabled();

    completeUpdate();
    await waitFor(() => {
      expect(within(row).getByRole("checkbox")).not.toBeDisabled();
      expect(within(row).getByRole("checkbox")).not.toBeChecked();
    });
    expect(routeOverviewReads).toBe(1);
    const filter = screen.getByRole("radiogroup", { name: "按启用状态筛选" });
    expect(within(filter).getAllByRole("button")[1]).toHaveTextContent("1");
  });

  it("refreshes credential availability after adopting a model", async () => {
    let routeOverviewReads = 0;
    let createdRouteId = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (path === "/admin/routes/overview") {
        routeOverviewReads += 1;
        const snapshot = structuredClone(ROUTE_OVERVIEWS);
        if (createdRouteId) {
          snapshot.push({
            route: { id: createdRouteId, model_pattern: "grok-2", enabled: true },
            members: [
              {
                member: {
                  id: 42,
                  route_id: createdRouteId,
                  channel_id: 5,
                  enabled: true,
                  auto: true,
                  manual_override: false,
                },
                channel: CHANNEL,
                credential_usable: true,
              },
            ],
          } as unknown as (typeof snapshot)[number]);
        }
        return jsonResponse(snapshot);
      }
      if (path === "/admin/routes" && method === "POST") {
        createdRouteId = 41;
        return jsonResponse({
          id: createdRouteId,
          model_pattern: "grok-2",
          enabled: true,
          routing_mode: "auto",
          created_at: "2026-09-11T00:00:00Z",
          updated_at: "2026-09-11T00:00:00Z",
        });
      }
      if (path === `/admin/routes/${createdRouteId}/members` && method === "POST") {
        return jsonResponse({
          id: 42,
          route_id: createdRouteId,
          channel_id: 5,
          enabled: true,
          auto: true,
          manual_override: false,
          priority: 0,
          weight: 100,
          fail_count: 0,
          created_at: "2026-09-11T00:00:00Z",
          updated_at: "2026-09-11T00:00:00Z",
        });
      }
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      return jsonResponse({ error: "unexpected" }, 500);
    });
    renderPanel();
    await expandAllGroups();

    const row = modelList().getByText("grok-2").closest("li")!;
    const toggle = within(row).getByRole("checkbox");
    expect(toggle).not.toBeChecked();
    fireEvent.click(toggle);

    await waitFor(() => {
      expect(within(row).getByRole("checkbox")).not.toBeDisabled();
      expect(within(row).getByRole("checkbox")).toBeChecked();
    });
    expect(routeOverviewReads).toBe(2);
  });

  it("shows alias-mapped upstream models that are missing from discovery", async () => {
    const aliasRoute = {
      route: {
        id: 14,
        model_pattern: "outward-alias",
        enabled: true,
        mapping_json: JSON.stringify({ real: "hidden-real" }),
      },
      members: [
        {
          member: {
            id: 25,
            route_id: 14,
            channel_id: 5,
            enabled: true,
            auto: true,
            manual_override: false,
          },
        },
      ],
    };
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      if (path.includes("/admin/routes/overview"))
        return jsonResponse([...structuredClone(ROUTE_OVERVIEWS), aliasRoute]);
      return jsonResponse({ error: "unexpected" }, 500);
    });
    renderPanel();
    await expandAllGroups();

    expect(screen.getByText("hidden-real")).toBeInTheDocument();
    expect(
      within(screen.getByText("hidden-real").closest("li")!).getByRole("checkbox"),
    ).toBeChecked();
    expect(within(screen.getByText("hidden-real").closest("li")!).getByRole("textbox")).toHaveValue(
      "outward-alias",
    );
    expect(
      screen.getByText(
        "当前上游清单有 3 个模型；另有 2 个已接入的真实模型未出现在清单中，可能是历史绑定或手动添加。已发现过的模型首次缺失后，还需连续 3 次完整同步仍未发现，才会自动清理；手动添加和无法安全拆分的通配绑定需人工处理。",
      ),
    ).toBeInTheDocument();
    const filter = screen.getByRole("radiogroup", { name: "按启用状态筛选" });
    expect(within(filter).getAllByRole("button")[0]).toHaveTextContent("5");
  });

  it.each([false, true])(
    "上游清单默认折叠，展开显示全部上游模型，独立于下方筛选 (弹窗 %s)",
    async (inDialog) => {
      stubPanelEndpoints();
      renderPanel(5, inDialog);
      const title = await screen.findByText("最近成功同步的上游清单");
      const details = title.closest("details")!;
      if (!inDialog) expect(screen.queryByText("模型同步")).not.toBeInTheDocument();
      expect(details).not.toHaveAttribute("open");
      expect(title.closest("summary")).toHaveTextContent("3");
      const search = screen.getByRole("searchbox");
      fireEvent.change(search, { target: { value: "gpt" } });
      expect(queryModelName("grok-2")).not.toBeInTheDocument();
      fireEvent.click(title);
      expect(details).toHaveAttribute("open");
      expect(
        within(details)
          .getAllByRole("listitem")
          .map((item) => item.textContent),
      ).toEqual(MODELS.map((model) => model.model_name));
      fireEvent.click(title);
      expect(details).not.toHaveAttribute("open");
      expect(search).toHaveValue("gpt");
    },
  );

  it("allows setting an alias on an attached model that is missing from discovery", async () => {
    const customRoute = {
      route: { id: 15, model_pattern: "legacy-real", enabled: true },
      members: [
        {
          member: {
            id: 26,
            route_id: 15,
            channel_id: 5,
            enabled: true,
            auto: false,
            manual_override: true,
          },
        },
      ],
    };
    const requests: { path: string; method: string; body?: BodyInit | null }[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      requests.push({ path, method: init?.method ?? "GET", body: init?.body });
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      if (path.includes("/admin/routes/overview"))
        return jsonResponse([...ROUTE_OVERVIEWS, customRoute]);
      if (path.endsWith("/model-alias")) return jsonResponse({ route_id: 16 });
      return jsonResponse({ error: "unexpected" }, 500);
    });
    renderPanel();
    await expandAllGroups();

    const row = screen.getByText("legacy-real").closest("li")!;
    fireEvent.change(within(row).getByRole("textbox"), {
      target: { value: "legacy-public" },
    });
    fireEvent.click(within(row).getByRole("button", { name: "保存别名" }));
    await waitFor(() => {
      expect(requests.some((request) => request.path.endsWith("/model-alias"))).toBe(true);
    });
    const write = requests.find(
      (request) => request.method !== "GET" && request.path.endsWith("/model-alias"),
    );
    expect(write?.path).toBe("/admin/channels/5/model-alias");
    expect(JSON.parse(String(write?.body))).toEqual({
      model: "legacy-real",
      alias: "legacy-public",
    });
  });

  it("shows the empty-state line when nothing matches", async () => {
    stubPanelEndpoints();
    renderPanel();
    await expandAllGroups();

    fireEvent.change(screen.getByPlaceholderText("搜索模型"), {
      target: { value: "no-such-model" },
    });
    expect(screen.getByText("没有符合筛选条件的模型。")).toBeInTheDocument();
    expect(queryModelName("gpt-4o")).not.toBeInTheDocument();
  });

  it("renames through one transactional request without deleting bindings in the browser", async () => {
    stubPanelEndpoints();
    const original = globalThis.fetch;
    const requests: { path: string; method: string; body?: BodyInit | null }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        requests.push({ path: String(input), method: init?.method ?? "GET", body: init?.body });
        if (String(input).endsWith("/model-alias")) return jsonResponse({ route_id: 11 });
        return original(input, init);
      }),
    );
    renderPanel();
    await expandAllGroups();
    const row = modelList().getByText("gpt-4o").closest("li")!;
    fireEvent.change(within(row).getByRole("textbox"), { target: { value: "shared-alias" } });
    fireEvent.click(within(row).getByRole("button", { name: "保存别名" }));
    await waitFor(() => expect(requests.some((r) => r.path.endsWith("/model-alias"))).toBe(true));
    const writes = requests.filter((r) => r.method !== "GET");
    expect(writes).toHaveLength(1);
    expect(writes[0]?.path).toBe("/admin/channels/5/model-alias");
    expect(JSON.parse(String(writes[0]?.body))).toEqual({ model: "gpt-4o", alias: "shared-alias" });
  });

  it("enabling selected models does not disable or delete unselected models", async () => {
    const deletes: string[] = [],
      puts: string[] = [];
    stubPanelEndpoints(deletes, puts);
    renderPanel();
    await expandAllGroups();
    fireEvent.click(screen.getByRole("button", { name: "批量选择" }));
    const row = modelList().getByText("deepseek-chat").closest("li")!;
    fireEvent.click(within(row).getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: "启用选中" }));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toBe("/admin/route-members/22");
    expect(deletes).toEqual([]);
  });

  it("updates a batch selection locally without refetching route overviews", async () => {
    let routeOverviewReads = 0;
    const puts: string[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (path.includes("/admin/route-members/22") && method === "PUT") {
        puts.push(path);
        return jsonResponse({ ok: true });
      }
      if (path.includes("/admin/channels")) return jsonResponse([CHANNEL, AUTO_CHANNEL]);
      if (path.includes("/admin/discovery/models")) return jsonResponse(MODELS);
      if (path.includes("/admin/routes/overview")) {
        routeOverviewReads += 1;
        return jsonResponse(ROUTE_OVERVIEWS);
      }
      return jsonResponse({ error: "unexpected" }, 500);
    });
    renderPanel();
    await expandAllGroups();
    fireEvent.click(screen.getByRole("button", { name: "批量选择" }));
    const row = modelList().getByText("deepseek-chat").closest("li")!;
    fireEvent.click(within(row).getByRole("checkbox"));
    fireEvent.click(screen.getByRole("button", { name: "启用选中" }));

    await waitFor(() => {
      expect(puts).toEqual(["/admin/route-members/22"]);
      expect(within(row).getByRole("checkbox")).toBeChecked();
    });
    expect(routeOverviewReads).toBe(1);
  });
});
