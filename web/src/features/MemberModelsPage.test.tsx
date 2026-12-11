import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { I18nProvider } from "../i18n";
import { ToastProvider } from "../toast";
import { MemberModelsPage } from "./MemberModelsPage";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});

it("keeps the selected personal plan scoped to its account", async () => {
  localStorage.setItem("balbo.team.plan", "11");
  localStorage.setItem("balbo.team.plan.7", "22");
  const paths: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      paths.push(path);
      if (path === "/me") {
        return new Response(
          JSON.stringify({
            user: { id: 7, allow_routing: true },
            branding: { show_routing: true },
          }),
        );
      }
      if (path === "/me/plans") {
        return new Response(
          JSON.stringify([{ id: 22, name: "Research", default: false, routes: {} }]),
        );
      }
      if (path === "/me/model-catalog") return new Response("[]");
      if (path === "/me/model-stats") return new Response('{"models":[]}');
      if (path === "/me/model-availability") return new Response("[]");
      if (path.startsWith("/me/routes")) {
        return new Response(JSON.stringify({ plan_id: 22, models: [] }));
      }
      return new Response('{"error":"unexpected request"}', { status: 500 });
    }),
  );

  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <ToastProvider>
          <MemberModelsPage />
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );

  await waitFor(() => expect(paths).toContain("/me/routes?plan_id=22"));
  expect(paths).not.toContain("/me/routes?plan_id=11");
});
