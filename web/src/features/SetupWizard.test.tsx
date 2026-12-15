import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { SetupWizard } from "./SetupWizard";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});
it("offers personal/team setup and advances without a global sync default", async () => {
  localStorage.setItem("balbo.locale", "en");
  localStorage.setItem("balbo.admin-token", "test");
  const fetcher = vi.fn(async (input: RequestInfo | URL) => {
    const path = String(input);
    if (path === "/admin/mode")
      return new Response(
        JSON.stringify({
          mode: "personal",
          has_owner: false,
          role: "owner",
          owner_bootstrap_available: true,
        }),
      );
    return new Response(JSON.stringify({ error: "unexpected request" }), { status: 500 });
  });
  vi.stubGlobal("fetch", fetcher);
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <I18nProvider>
        <SessionProvider>
          <MemoryRouter>
            <SetupWizard />
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByLabelText("Operating mode")).toHaveTextContent("Personal");
  expect(screen.queryByRole("heading", { name: "Create owner account" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  await waitFor(() =>
    expect(
      screen.getByRole("heading", { name: "Add your first upstream site" }),
    ).toBeInTheDocument(),
  );
  expect(fetcher.mock.calls.some(([path]) => String(path).includes("runtime"))).toBe(false);
});

async function addFirstSite(overview: () => Response) {
  localStorage.setItem("balbo.locale", "en");
  localStorage.setItem("balbo.admin-token", "test");
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    if (path === "/admin/mode")
      return new Response(
        JSON.stringify({
          mode: "personal",
          has_owner: true,
          role: "owner",
          owner_bootstrap_available: true,
        }),
      );
    if (path === "/admin/connections" && init?.method === "POST")
      return new Response(JSON.stringify({ channel: { id: 42 } }));
    if (path === "/admin/discovery/channels/42/refresh" && init?.method === "POST")
      return Response.json({ models: ["model-a", "model-b"], created_members: 0 });
    if (path === "/admin/downstream-keys" && init?.method === "POST")
      return Response.json({ token: "test-downstream-key" });
    if (path === "/admin/routes/overview") return overview();
    return new Response(JSON.stringify({ error: "unexpected request" }), { status: 500 });
  });
  vi.stubGlobal("fetch", fetcher);
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <I18nProvider>
        <SessionProvider>
          <MemoryRouter>
            <Routes>
              <Route path="/" element={<SetupWizard />} />
              <Route path="/models/channel/42" element={<p>Channel 42 models</p>} />
            </Routes>
          </MemoryRouter>
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );

  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  const siteType = await screen.findByLabelText("Site type");
  expect(siteType).toHaveTextContent("OpenAI Compatible");
  fireEvent.click(siteType);
  fireEvent.click(await screen.findByRole("option", { name: "Anthropic (Claude Official)" }));
  fireEvent.change(screen.getByLabelText("Site Base URL"), {
    target: { value: "https://api.anthropic.com" },
  });
  fireEvent.change(screen.getByLabelText("Upstream API key"), {
    target: { value: "test-upstream-key" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Add site" }));
  await screen.findByRole("button", { name: "Try syncing models" });
  return fetcher;
}

it("adds the selected site type when creating the first upstream site", async () => {
  const fetcher = await addFirstSite(() => Response.json([]));
  const request = fetcher.mock.calls.find(
    ([path, init]) => String(path) === "/admin/connections" && init?.method === "POST",
  );
  expect(JSON.parse(String(request?.[1]?.body))).toMatchObject({ type_hint: "anthropic" });
});

function modelRoute(channelId: number, enabled = true) {
  return {
    route: { enabled },
    members: [
      {
        member: { enabled: true },
        channel: { id: channelId, status: "enabled" },
        credential_usable: true,
      },
    ],
  };
}

async function syncAndFinish() {
  fireEvent.click(screen.getByRole("button", { name: "Try syncing models" }));
  expect(await screen.findByText("Discovered 2 models. New bindings: 0.")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  fireEvent.click(screen.getByRole("button", { name: "Create token" }));
  await screen.findByText("test-downstream-key");
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
}

it("offers model selection when only other sites or disabled routes have bindings", async () => {
  await addFirstSite(() => Response.json([modelRoute(12), modelRoute(42, false)]));
  await syncAndFinish();
  const select = await screen.findByRole("button", { name: "Select models" });
  expect(screen.queryByText("All set")).toBeNull();
  expect(screen.queryByText("curl")).toBeNull();
  fireEvent.click(select);
  expect(await screen.findByText("Channel 42 models")).toBeVisible();
});

it("recognizes an existing binding after retrying a failed readiness check", async () => {
  const overview = vi.fn(() => Response.json([modelRoute(42)]));
  overview.mockReturnValueOnce(Response.json({ error: "unavailable" }, { status: 503 }));
  await addFirstSite(overview);
  await syncAndFinish();
  fireEvent.click(await screen.findByRole("button", { name: "Retry" }));
  expect(await screen.findByText("All set")).toBeVisible();
  expect(screen.getByText("curl")).toBeVisible();
});

it("returns to token creation instead of showing a ready example after skipping the token", async () => {
  await addFirstSite(() => Response.json([modelRoute(42)]));
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  fireEvent.click(screen.getByRole("button", { name: "Do it later" }));
  const create = await screen.findByRole("button", { name: "Create token" });
  expect(screen.queryByText("All set")).toBeNull();
  fireEvent.click(create);
  expect(screen.getByRole("heading", { name: "Create a downstream token" })).toBeVisible();
});
