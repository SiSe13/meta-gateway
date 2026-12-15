import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { I18nProvider } from "../../i18n";
import { SessionProvider } from "../../session";
import { ToastProvider } from "../../toast";
import { ModelChangesPanel } from "./ModelChangesPanel";
import { selectOption } from "../../test/selectOption";

function LocationProbe() {
  const location = useLocation();
  return (
    <div data-testid="location">
      {location.pathname}
      {location.search}
    </div>
  );
}

const member = {
  member_id: 11,
  route_id: 7,
  route_name: "Public route",
  model_pattern: "public-model",
  channel_id: 1,
  upstream_model: "old-model",
  group_name: "default",
  deletable: true,
};
const removed = {
  id: 1,
  channel_id: 1,
  channel_name: "Channel A",
  model_name: "old-model",
  kind: "removed",
  status: "pending",
  detected_at: "2026-08-20T00:00:00Z",
  candidates: ["new-model"],
  members: [member, { ...member, member_id: 12, group_name: "vip" }],
};
const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
function setup(
  options: { applyError?: boolean; empty?: boolean; confirmedIds?: number[]; many?: number } = {},
) {
  const calls: { path: string; body: Record<string, unknown> }[] = [];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (init?.method === "POST") {
      const body = JSON.parse(String(init.body));
      calls.push({ path, body });
      if (path.endsWith("/preview"))
        return response({
          preview_token: "server-preview",
          items: [
            {
              ...member,
              source_channel_id: 1,
              source_model: "old-model",
              target_channel_id: body.target_channel_id,
              target_model: body.target_model,
            },
          ],
        });
      if (path.endsWith("/apply"))
        return options.applyError
          ? response({ error: "snapshot changed" }, 409)
          : response({ updated: 1 });
      if (path.endsWith("/discard-preview"))
        return response({
          preview_token: "discard-preview",
          // Both members sit on the same route, so the route goes with them.
          routes: 1,
          items: (body.member_ids as number[]).map((memberId) => ({
            member_id: memberId,
            route_id: 7,
            route_name: "Public route",
            model_pattern: "public-model",
            group_name: "default",
            channel_id: 1,
            upstream_model: "old-model",
            route_members: body.member_ids.length,
            route_deleted: true,
          })),
        });
      if (path.endsWith("/discard-apply"))
        return response({ removed: (body.member_ids as number[]).length, routes: 1 });
      if (path.endsWith("/ignore")) return response({ updated: 1 });
    }
    if (path.endsWith("/models/changes"))
      return response({
        items: options.empty
          ? []
          : options.many
            ? Array.from({ length: options.many }, (_, index) => ({
                ...removed,
                id: index + 1,
                model_name: `old-model-${index + 1}`,
              }))
            : [
                {
                  ...removed,
                  confirmed: options.confirmedIds?.includes(1),
                  members: options.confirmedIds?.includes(1)
                    ? [...removed.members, { ...member, member_id: 13, deletable: false }]
                    : removed.members,
                },
                {
                  ...removed,
                  id: 2,
                  channel_id: 2,
                  channel_name: "Channel B",
                  confirmed: options.confirmedIds?.includes(2),
                  members: [{ ...member, member_id: 21, channel_id: 2 }],
                },
              ],
        summary: options.empty
          ? { added: 0, removed: 0, affected_routes: 0 }
          : options.many
            ? { added: 0, removed: options.many, affected_routes: 1 }
            : { added: 0, removed: 2, affected_routes: 1 },
      });
    if (path.endsWith("/admin/channels"))
      return response([
        { id: 1, name: "Channel A", status: "enabled" },
        { id: 2, name: "Channel B", status: "enabled" },
      ]);
    if (path.includes("/discovery/models?channel_id="))
      return response([
        { model_name: path.endsWith("=2") ? "other-model" : "new-model", available: true },
      ]);
    return response({ error: `unexpected ${path}` }, 500);
  });
  vi.stubGlobal("fetch", fetch);
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <MemoryRouter initialEntries={["/models"]}>
              <ModelChangesPanel />
            </MemoryRouter>
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  return { ...view, calls, queryClient };
}
async function openReplacement() {
  fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
  fireEvent.click(screen.getAllByRole("button", { name: "Choose replacement" })[0]!);
  await selectOption(await screen.findByLabelText("Target model"), "new-model — Added");
}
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
describe("upstream model maintenance", () => {
  it("stays compact with no changes and preserves history filters across navigation", async () => {
    const first = setup({ empty: true });
    fireEvent.click(await screen.findByRole("button", { name: "Change history" }));
    fireEvent.change(screen.getByLabelText("Search model, channel or route"), {
      target: { value: "deepseek" },
    });
    expect(await screen.findByText("No matching changes")).toBeInTheDocument();
    first.unmount();
    setup({ empty: true });
    expect(screen.getByLabelText("Search model, channel or route")).toHaveValue("deepseek");
  });
  it("paginates long change histories so they do not need a nested scroll", async () => {
    setup({ many: 25 });
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    expect(await screen.findByText("old-model-20")).toBeInTheDocument();
    expect(screen.queryByText("old-model-21")).not.toBeInTheDocument();
    expect(
      screen.getByRole("checkbox", { name: "Select all filtered changes (25)" }),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Next page" }));
    expect(await screen.findByText("old-model-21")).toBeInTheDocument();
    expect(screen.queryByText("old-model-1")).not.toBeInTheDocument();
  });
  it("requires preview before apply and sends only selected members with its server token", async () => {
    const { calls } = setup();
    await openReplacement();
    fireEvent.click(screen.getByLabelText(/vip/));
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Preview replacement" }));
    await screen.findByRole("button", { name: "Apply (1 members)" });
    expect(screen.getByRole("heading", { name: "Confirm these mapping changes" })).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "Apply (1 members)" }));
    expect(await screen.findByRole("status")).toHaveTextContent(
      "Updated upstream mappings for 1 members.",
    );
    expect(calls[0]?.body).toEqual({
      change_ids: [1],
      member_ids: [11],
      target_channel_id: 1,
      target_model: "new-model",
    });
    expect(calls[1]?.body).toEqual({ ...calls[0]!.body, preview_token: "server-preview" });
  });
  it("makes cross-channel selection explicit and clears the previous target", async () => {
    const { calls } = setup();
    await openReplacement();
    expect(screen.getByLabelText("Target channel")).toBeDisabled();
    fireEvent.click(screen.getByLabelText("Choose a model from another channel"));
    await selectOption(screen.getByLabelText("Target channel"), "Channel B");
    expect(screen.getByLabelText("Target model")).not.toHaveTextContent("new-model");
    await selectOption(screen.getByLabelText("Target model"), "other-model");
    fireEvent.click(screen.getByRole("button", { name: "Preview replacement" }));
    await waitFor(() => expect(calls[0]?.body.target_channel_id).toBe(2));
  });
  it("rejects mixed-channel bulk selection in the UI", async () => {
    setup();
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    fireEvent.click(screen.getByLabelText("Select change old-model / Channel A"));
    fireEvent.click(screen.getByLabelText("Select change old-model / Channel B"));
    expect(screen.getByRole("button", { name: "Replace selected changes (2)" })).toBeDisabled();
  });
  it("does not allow resubmitting a failed stale preview", async () => {
    setup({ applyError: true });
    await openReplacement();
    fireEvent.click(screen.getByRole("button", { name: "Preview replacement" }));
    fireEvent.click(await screen.findByRole("button", { name: "Apply (1 members)" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("preview expired");
    expect(screen.getByRole("button", { name: "Apply (1 members)" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Back to selection" }));
    expect(screen.getByRole("button", { name: "Preview replacement" })).toBeEnabled();
    expect(screen.getByLabelText("Target model")).toHaveFocus();
  });
  it("ignores only after confirmation, without invoking replacement", async () => {
    const { calls } = setup();
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Ignore" })[0]!);
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getAllByRole("button", { name: "Ignore" }).at(-1)!);
    await waitFor(() =>
      expect(calls).toEqual([{ path: "/admin/models/changes/ignore", body: { ids: [1] } }]),
    );
  });
  it("deletes the dead bindings through the preview token instead of repointing them", async () => {
    const { calls } = setup();
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Delete binding" })[0]!);
    // Nothing reaches the server before the operator previews the deletion.
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Preview deletion" }));
    expect(
      await screen.findByText("Deletes 2 bindings; 1 routes go with them."),
    ).toBeInTheDocument();
    expect(screen.getAllByText(/Last member of this route/)).toHaveLength(2);
    // Each row is one value and its consequence, so the note must not land in the
    // mapping grid: that grid reserves an 18px column for the arrow between a
    // source and a target, and the note rendered one character per line there.
    const note = screen.getAllByText(/Last member of this route/)[0]!;
    expect(note.closest(".model-change-mapping")).toBeNull();
    expect(note.parentElement).toHaveClass("model-change-note");
    expect(note.parentElement?.textContent).toContain("old-model");
    fireEvent.click(screen.getByRole("button", { name: "Delete (2 bindings)" }));
    expect(await screen.findByRole("status")).toHaveTextContent(
      "Deleted 2 bindings; 1 routes went with them.",
    );
    expect(calls.map((call) => call.path)).toEqual([
      "/admin/models/changes/discard-preview",
      "/admin/models/changes/discard-apply",
    ]);
    expect(calls[0]?.body).toEqual({ change_ids: [1], member_ids: [11, 12] });
    expect(calls[1]?.body).toEqual({ ...calls[0]!.body, preview_token: "discard-preview" });
  });
  it.each(["single", "bulk"])("deletes confirmed bindings with one %s action", async (mode) => {
    const { calls } = setup({ confirmedIds: [1, 2] });
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    if (mode === "bulk") {
      fireEvent.click(screen.getByRole("checkbox", { name: "Select all filtered changes (2)" }));
      fireEvent.click(screen.getByRole("button", { name: "Delete selected bindings (2)" }));
    } else {
      fireEvent.click(screen.getAllByRole("button", { name: "Remove confirmed binding" })[0]!);
    }
    const request =
      mode === "bulk"
        ? { change_ids: [1, 2], member_ids: [11, 12, 21] }
        : { change_ids: [1], member_ids: [11, 12] };
    await screen.findByRole("status");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(calls).toEqual([
      { path: "/admin/models/changes/discard-preview", body: request },
      {
        path: "/admin/models/changes/discard-apply",
        body: { ...request, preview_token: "discard-preview" },
      },
    ]);
  });
  it("selects only filtered pending changes and keeps preview for mixed confidence", async () => {
    const { calls } = setup({ confirmedIds: [1] });
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    const search = screen.getByLabelText("Search model, channel or route");
    fireEvent.change(search, { target: { value: "Channel B" } });
    const filtered = screen.getByRole("checkbox", {
      name: "Select all filtered changes (1)",
    });
    fireEvent.click(filtered);
    expect(screen.getByLabelText("Select change old-model / Channel B")).toBeChecked();
    fireEvent.click(filtered);
    expect(screen.getByLabelText("Select change old-model / Channel B")).not.toBeChecked();
    fireEvent.change(search, { target: { value: "" } });
    const all = screen.getByRole("checkbox", { name: "Select all filtered changes (2)" });
    fireEvent.click(screen.getByLabelText("Select change old-model / Channel A"));
    expect(all).toBePartiallyChecked();
    fireEvent.click(all);
    fireEvent.click(screen.getByRole("button", { name: "Delete selected bindings (2)" }));
    expect(await screen.findByRole("button", { name: "Preview deletion" })).toBeEnabled();
    expect(calls).toHaveLength(0);
  });
  it("refuses to delete a wildcard binding that serves other models too", async () => {
    // A pattern is a matcher, not a model: deleting its member would take
    // every other model it answers for down with it.
    const wildcard = {
      ...removed,
      members: [{ ...member, model_pattern: "*", upstream_model: "", deletable: false }],
    };
    const fetch = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path.endsWith("/models/changes"))
        return response({
          items: [wildcard],
          summary: { added: 0, removed: 1, affected_routes: 1 },
        });
      return response({ error: `unexpected ${path}` }, 500);
    });
    vi.stubGlobal("fetch", fetch);
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <I18nProvider>
          <ToastProvider>
            <SessionProvider>
              <MemoryRouter initialEntries={["/models"]}>
                <ModelChangesPanel />
              </MemoryRouter>
            </SessionProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(await screen.findByRole("button", { name: "View changes" }));
    const button = screen.getByRole("button", { name: "Delete binding" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", expect.stringContaining("wildcard"));
    expect(screen.getByText("Pin the wildcard binding first")).toBeInTheDocument();
  });
  it("按路由名搜索时保留快捷筛选，重置后恢复全部待处理记录并清空勾选", async () => {
    setup({ confirmedIds: [1] });
    fireEvent.click(await screen.findByRole("button", { name: /confirmed missing/i }));
    const search = screen.getByRole("searchbox");
    fireEvent.change(search, { target: { value: " PUBLIC ROUTE " } });
    expect(screen.getByText("old-model")).toBeInTheDocument();
    expect(screen.queryByText("Channel B")).not.toBeInTheDocument();
    const change = screen.getByLabelText("Select change old-model / Channel A");
    fireEvent.click(change);
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(search).toHaveValue("");
    expect(change).not.toBeChecked();
    expect(screen.getAllByText("old-model")).toHaveLength(2);
    expect(screen.getByRole("button", { name: "Reset" })).toBeDisabled();
  });
});

// Confidence signals, bulk-ignore of harmless removals, and the adopt
// deep-link — zh locale, with a router so the deep link can be observed.
describe("upstream model maintenance signals", () => {
  it("uses compact custom dropdowns for the change filters", async () => {
    setup();
    fireEvent.click(await screen.findByRole("button", { name: /View changes|查看变更/ }));

    expect(document.querySelectorAll(".model-change-filters select")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: /All channels|全部渠道/ }));
    fireEvent.click(await screen.findByRole("option", { name: "Channel A" }));

    expect(screen.getAllByText("old-model")).toHaveLength(1);
    expect(screen.queryByText("Channel B")).not.toBeInTheDocument();
  });

  beforeEach(() => {
    localStorage.setItem("balbo.locale", "zh-CN");
  });

  const signalMember = {
    member_id: 31,
    route_id: 9,
    route_name: "impacted-model",
    model_pattern: "impacted-model",
    channel_id: 7,
    upstream_model: "impacted-model",
    group_name: "default",
    deletable: true,
  };
  const signalItems = [
    {
      id: 21,
      channel_id: 7,
      channel_name: "WONG",
      model_name: "gone-model",
      kind: "removed",
      status: "pending",
      detected_at: new Date(Date.now() - 3 * 86_400_000).toISOString(),
      candidates: [],
      members: [],
      confirmed: true,
      miss_count: 3,
      partial_keys: true,
      flap_count: 2,
      runtime_blocked: true,
      blocked_at: "2026-09-10T08:00:00Z",
    },
    {
      id: 22,
      channel_id: 7,
      channel_name: "WONG",
      model_name: "brand-new",
      matches_rules: true,
      site_count: 4,
      kind: "added",
      status: "pending",
      detected_at: new Date().toISOString(),
      candidates: [],
      members: [],
    },
    {
      id: 23,
      channel_id: 7,
      channel_name: "WONG",
      model_name: "impacted-model",
      kind: "removed",
      status: "pending",
      detected_at: new Date().toISOString(),
      candidates: [],
      members: [signalMember],
    },
  ];
  const signalSummary = { added: 1, removed: 2, affected_routes: 1, confirmed: 1 };

  function setupWithRouter() {
    const ignoreCalls: number[][] = [];
    const postCalls: { path: string; body: Record<string, unknown> }[] = [];
    const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (init?.method === "POST") {
        const body = JSON.parse(String(init.body ?? "{}"));
        postCalls.push({ path, body });
        if (path === "/admin/models/changes/adopt") return response({ adopted: 1, skipped: [] });
      }
      if (path.endsWith("/models/changes/ignore")) {
        const body = JSON.parse(String(init?.body ?? "{}")) as { ids?: number[] };
        ignoreCalls.push(body.ids ?? []);
        return response({ updated: (body.ids ?? []).length });
      }
      if (path.endsWith("/models/changes"))
        return response({ items: signalItems, summary: signalSummary });
      return response({ error: `unexpected ${path}` }, 500);
    });
    vi.stubGlobal("fetch", fetch);
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <I18nProvider>
          <ToastProvider>
            <SessionProvider>
              <MemoryRouter initialEntries={["/models"]}>
                <Routes>
                  <Route
                    path="/models"
                    element={
                      <>
                        <ModelChangesPanel />
                        <div data-testid="location" />
                      </>
                    }
                  />
                  <Route path="/models/channel/:channelId" element={<LocationProbe />} />
                </Routes>
              </MemoryRouter>
            </SessionProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>,
    );
    return { ignoreCalls, postCalls };
  }

  it("surfaces the confirmed count, badges, and missing duration", async () => {
    setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    expect(await screen.findByRole("button", { name: "已确认缺失 1" })).toBeInTheDocument();
    const row = screen.getByText("gone-model").closest("article")!;
    expect(within(row).getByText("已确认缺失")).toBeInTheDocument();
    expect(within(row).getByText("部分 Key 未响应")).toBeInTheDocument();
    expect(within(row).getByText("反复上下线 ×2")).toBeInTheDocument();
    expect(within(row).getByText("运行时观测到不可用")).toBeInTheDocument();
    expect(within(row).getByText("已持续缺失 3 天")).toBeInTheDocument();
    // The heading span renders before the member list, so the first match
    // is the row title.
    const impacted = screen.getAllByText("impacted-model")[0]!.closest("article")!;
    expect(within(impacted).queryByText("已确认缺失")).not.toBeInTheDocument();
  });

  it("turns the change summary into actionable filters and keeps key risks visible", async () => {
    setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));

    expect(screen.getByRole("button", { name: "新增待接入 1" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "待处理移除 2" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "影响路由 1" })).toBeInTheDocument();
    const partial = screen.getByRole("button", { name: "部分 Key 未响应 1" });
    expect(partial).toHaveAttribute("title", expect.stringContaining("核对凭据"));

    fireEvent.click(partial);
    expect(partial).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByText("gone-model")).toBeInTheDocument();
    expect(screen.queryByText("brand-new")).not.toBeInTheDocument();
    expect(screen.queryByText("impacted-model")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "新增待接入 1" }));
    expect(screen.getByText("brand-new")).toBeInTheDocument();
    expect(screen.queryByText("gone-model")).not.toBeInTheDocument();
  });

  it("按发现时间和渠道细分未响应记录，切换快捷筛选保留查询条件", async () => {
    setupWithRouter();
    const partial = await screen.findByRole("button", { name: "部分 Key 未响应 1" });
    fireEvent.click(partial);
    await selectOption(screen.getByLabelText("全部渠道"), "WONG");
    expect(partial).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByLabelText("变化类型")).toHaveTextContent("疑似移除");
    await selectOption(screen.getByLabelText("发现时间"), "近 24 小时");
    expect(screen.getByText("没有符合条件的变更")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "待处理移除 2" }));
    expect(screen.getByLabelText("全部渠道")).toHaveTextContent("WONG");
    expect(screen.queryByText("gone-model")).not.toBeInTheDocument();
    expect(screen.getByRole("checkbox", { name: "全选筛选结果（1）" })).toBeInTheDocument();
    await selectOption(screen.getByLabelText("发现时间"), "近 7 天");
    expect(screen.getByText("gone-model")).toBeInTheDocument();
  });

  // The delete action has to explain itself in both directions: a removal with
  // nothing bound has nothing to delete, and one with a binding gets the
  // preview-token flow it deserves.
  it("tells a removal with no binding apart from one with a deletable binding", async () => {
    setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    const empty = (await screen.findByText("gone-model")).closest("article")!;
    const disabled = within(empty).getByRole("button", { name: "清理已确认绑定" });
    expect(disabled).toBeDisabled();
    expect(disabled).toHaveAttribute(
      "title",
      "该移除当前没有绑定的路由成员，也就没有可删除的绑定。",
    );
    const impacted = screen.getAllByText("impacted-model")[0]!.closest("article")!;
    const bindings = within(impacted).getByRole("list");
    expect(bindings).toHaveTextContent(/^impacted-model\s*默认$/);
    expect(within(impacted).getByRole("button", { name: "删除绑定" })).toBeEnabled();
  });

  it("explains why bulk actions are disabled when the selected removal has no affected members", async () => {
    setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    const empty = (await screen.findByText("gone-model")).closest("article")!;
    fireEvent.click(within(empty).getByRole("checkbox", { name: "选择变更 gone-model / WONG" }));

    expect(screen.getByRole("button", { name: "替换选中变更（1）" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "删除选中绑定（1）" })).toBeDisabled();
    expect(
      screen.getByText("所选记录没有受影响的路由成员，因此无需替换或删除；可以忽略提醒。"),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("批量替换请只选择同一渠道的待处理移除记录。"),
    ).not.toBeInTheDocument();
  });

  it("deep-links a pending addition to the channel models page", async () => {
    setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    const row = (await screen.findByText("brand-new")).closest("article")!;
    fireEvent.click(within(row).getByRole("button", { name: "去接入" }));
    await waitFor(() => {
      expect(screen.getByTestId("location")).toHaveTextContent("/models/channel/7?model=brand-new");
    });
  });

  it("batch adopts selected additions after confirming the downstream impact", async () => {
    const { postCalls } = setupWithRouter();
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    fireEvent.click(screen.getByRole("button", { name: "新增待接入 1" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "全选筛选结果（1）" }));
    fireEvent.click(screen.getByRole("button", { name: "批量接入新增（1）" }));

    expect(
      screen.getByText(/新建路由默认启用，完成后会立即向下游提供这些模型。/),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "接入 1 个模型" }));

    expect(await screen.findByRole("status")).toHaveTextContent("已接入 1 条，跳过 0 条。");
    expect(postCalls).toEqual([
      { path: "/admin/models/changes/adopt", body: { ids: [22], matches_only: false } },
    ]);
  });

  it("将旧版规则筛选恢复为新增列表，提示自动接入且不提交操作", async () => {
    sessionStorage.setItem("models.changes", JSON.stringify({ open: true, preset: "matches" }));
    const { postCalls } = setupWithRouter();
    expect(await screen.findByRole("button", { name: "新增待接入 1" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(
      screen.queryByRole("button", { name: /符合规则|接入当前匹配项/ }),
    ).not.toBeInTheDocument();
    expect(screen.getByText("待自动接入")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "自动接入规则" })).toHaveAttribute(
      "href",
      "/settings?tab=runtime&section=sync",
    );
    expect(screen.getByText("4 个站点提供")).toBeInTheDocument();
    expect(screen.queryByText("gone-model")).not.toBeInTheDocument();
    expect(postCalls).toEqual([]);
  });

  it("bulk-ignores pending removals without route impact", async () => {
    const { ignoreCalls } = setupWithRouter();
    // Only the member-free removal counts as harmless.
    fireEvent.click(await screen.findByRole("button", { name: "查看变更" }));
    fireEvent.click(await screen.findByRole("button", { name: "忽略无影响移除（1）" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "忽略" }));
    await waitFor(() => expect(ignoreCalls).toEqual([[21]]));
  });
});
