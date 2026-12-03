import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ApiClient } from "../../api/client";
import { I18nProvider } from "../../i18n";
import { ToastProvider } from "../../toast";
import { PromptGuardPanel } from "./PromptGuardPanel";

const client = new ApiClient("test");
vi.mock("../../session", () => ({ useSession: () => ({ client }) }));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});

// 名称选择不改变后端的渠道关联，也不静默丢弃失效关联。
it("shows excluded channel names and saves selected ids", async () => {
  localStorage.setItem("meta-gateway.locale", "en");
  const saved: Record<string, unknown>[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (init?.method === "PUT") {
        saved.push(JSON.parse(String(init.body)));
        return Response.json({});
      }
      if (path === "/admin/channels")
        return Response.json([
          { id: 7, name: "渠道甲" },
          { id: 9, name: "渠道乙" },
        ]);
      return Response.json({
        items: [
          {
            id: 1,
            name: "Guard",
            pattern: "secret",
            action: "exclude",
            exclude_channels: "7,99",
            enabled: true,
          },
        ],
      });
    }),
  );
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <ToastProvider>
          <PromptGuardPanel />
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  await screen.findByText("渠道甲、Unnamed channel");
  fireEvent.click(screen.getByRole("button", { name: "Edit" }));
  const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
  expect(within(dialog).getByRole("checkbox", { name: "渠道甲" })).toBeChecked();
  expect(within(dialog).getByRole("checkbox", { name: "Unnamed channel" })).toBeChecked();
  fireEvent.click(within(dialog).getByRole("checkbox", { name: "渠道甲" }));
  fireEvent.click(within(dialog).getByRole("checkbox", { name: "渠道乙" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
  await waitFor(() => expect(saved).toHaveLength(1));
  expect(saved[0]!.exclude_channels).toBe("99,9");
});
