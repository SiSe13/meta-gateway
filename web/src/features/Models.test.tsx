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

it("sets Chat for one member and applies bulk changes only to the visible group", async () => {
  localStorage.setItem("balbo.locale", "en");
  localStorage.setItem("balbo.admin-token", "test-token");
  const changes: { member_ids: number[]; mode: string; group_name: string }[] = [];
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
    responses_mode: "auto",
  }));
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), window.location.href).pathname;
    if (path.endsWith("/admin/routes/overview")) {
      return Response.json([
        { route: { id: 7, model_pattern: "model-a", enabled: true }, members },
      ]);
    }
    if (path.endsWith("/admin/routes/7/members/responses-mode") && init?.method === "POST") {
      const change = JSON.parse(String(init.body));
      changes.push(change);
      for (const item of members) {
        if (change.member_ids.includes(item.member.id)) item.responses_mode = change.mode;
      }
      return Response.json({ mode: change.mode });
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
  fireEvent.click(await screen.findByText("Send Responses as Chat"));
  await screen.findByText("Direct Chat");
  expect(changes).toEqual([{ member_ids: [1], mode: "chat", group_name: "default" }]);

  for (const mode of ["chat", "auto"]) {
    fireEvent.click(await screen.findByText("Bulk select"));
    const bar = within(container.querySelector<HTMLElement>(".routing-bulk-bar")!);
    const action = bar.getByRole("button", {
      name: mode === "chat" ? "Send Responses as Chat" : "Restore automatic Responses",
    });
    expect(action.hasAttribute("disabled")).toBe(true);
    fireEvent.click(bar.getByText("Select all"));
    fireEvent.click(action);
    await waitFor(() =>
      expect(screen.queryAllByText("Direct Chat")).toHaveLength(mode === "chat" ? 2 : 0),
    );
    expect(changes.at(-1)).toEqual({ member_ids: [1, 2], mode, group_name: "default" });
  }
});
