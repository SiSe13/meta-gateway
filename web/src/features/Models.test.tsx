import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { Models } from "./Models";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
  sessionStorage.clear();
});

it("sets the upstream protocol per member and in bulk only for the visible group", async () => {
  localStorage.setItem("balbo.locale", "en");
  localStorage.setItem("balbo.admin-token", "test-token");
  const changes: { member_ids: number[]; protocol: string; group_name: string }[] = [];
  const members = [1, 2, 3].map((id) => ({
    member: {
      id,
      route_id: 7,
      channel_id: id,
      priority: 4 - id,
      weight: 100,
      enabled: true,
      group_name: id === 3 ? "other" : "default",
    },
    channel: { id, name: `site-${id}`, status: "enabled", models_csv: "model-a" },
    credential_usable: true,
    upstream_protocol: "auto",
  }));
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), window.location.href).pathname;
    if (path.endsWith("/admin/routes/overview")) {
      return Response.json([
        { route: { id: 7, model_pattern: "model-a", enabled: true }, members },
      ]);
    }
    if (path.endsWith("/admin/routes/7/members/upstream-protocol") && init?.method === "POST") {
      const change = JSON.parse(String(init.body));
      changes.push(change);
      for (const item of members) {
        if (change.member_ids.includes(item.member.id)) item.upstream_protocol = change.protocol;
      }
      return Response.json({ protocol: change.protocol });
    }
    if (path.endsWith("/runtime-settings")) return Response.json({ editable: {} });
    if (path.endsWith("/sticky")) return Response.json({ stats: { bound_sessions: 0 } });
    if (path.endsWith("/availability")) return Response.json({ members: [], routes: [] });
    if (path.endsWith("/explain")) return Response.json({ candidates: [] });
    return Response.json([]);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container } = render(
    <QueryClientProvider client={client}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <MemoryRouter initialEntries={["/models?model=model-a"]}>
              <Models />
            </MemoryRouter>
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  const rows = () => container.querySelectorAll<HTMLElement>(".member-row");
  await waitFor(() => expect(rows()).toHaveLength(2));
  fireEvent.click(within(rows().item(0)).getByRole("button", { name: "More actions" }));
  const protocolGroup = await screen.findByRole("group", { name: "Choose upstream protocol" });
  expect(within(protocolGroup).getByRole("button", { name: "Automatic" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  fireEvent.click(within(protocolGroup).getByRole("button", { name: "Chat" }));
  await waitFor(() =>
    expect(changes).toEqual([{ member_ids: [1], protocol: "chat", group_name: "default" }]),
  );

  fireEvent.click(await screen.findByText("Bulk select"));
  const bar = within(container.querySelector<HTMLElement>(".routing-bulk-bar")!);
  fireEvent.click(bar.getByText("Select all"));
  fireEvent.change(bar.getByRole("combobox", { name: "Upstream protocol" }), {
    target: { value: "messages" },
  });
  await waitFor(() =>
    expect(changes.at(-1)).toEqual({
      member_ids: [1, 2],
      protocol: "messages",
      group_name: "default",
    }),
  );
});
