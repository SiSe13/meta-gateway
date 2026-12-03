import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { I18nProvider } from "../../i18n";
import { SessionProvider } from "../../session";
import { UncoveredModelsDialog } from "./UncoveredModelsDialog";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});

it("同名模型合并计数，搜索保留来源渠道及准确的跳转地址", async () => {
  localStorage.setItem("meta-gateway.locale", "zh-CN");
  localStorage.setItem("meta-gateway.admin-token", "test-token");
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            items: [
              { model: "a/b+1", channel_id: 1, channel_name: "甲" },
              { model: "a/b+1", channel_id: 2, channel_name: "" },
              { model: "third", channel_id: 3, channel_name: "丙" },
            ],
          }),
          { headers: { "Content-Type": "application/json" } },
        ),
    ),
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <I18nProvider>
        <SessionProvider>
          <MemoryRouter>
            <UncoveredModelsDialog channels={[{ id: 2, name: "乙" }]} onClose={() => {}} />
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/2 个模型.*3 条渠道记录/)).toBeInTheDocument();
  expect(screen.getAllByText("a/b+1")).toHaveLength(1);
  expect(screen.getByRole("link", { name: "乙" })).toHaveAttribute(
    "href",
    "/models/channel/2?model=a%2Fb%2B1",
  );
  const search = screen.getByRole("textbox");
  fireEvent.change(search, { target: { value: "乙" } });
  expect(screen.queryByText("third")).not.toBeInTheDocument();
  expect(screen.getByText("a/b+1")).toBeInTheDocument();
  fireEvent.change(search, { target: { value: "missing" } });
  expect(screen.getByText("没有匹配的模型或渠道。")).toBeInTheDocument();
});
