import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { ApiClient } from "../api/client";
import { I18nProvider } from "../i18n";
import { OwnAnnouncements } from "./OwnAnnouncements";

beforeEach(() => {
  localStorage.setItem("meta-gateway.locale", "en");
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(
          JSON.stringify([
            {
              id: 1,
              title: "Scheduled maintenance",
              body: "The service will be unavailable tonight.",
              tone: "warn",
              pinned: true,
              enabled: true,
              created_at: "2026-11-30T00:00:00Z",
              updated_at: "2026-11-30T00:00:00Z",
            },
          ]),
          { headers: { "Content-Type": "application/json" } },
        ),
    ),
  );
});

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.unstubAllGlobals();
});

it("opens the shared announcement list from a bell and shows an announcement detail", async () => {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <I18nProvider>
        <MemoryRouter>
          <OwnAnnouncements client={new ApiClient("test-token")} />
        </MemoryRouter>
      </I18nProvider>
    </QueryClientProvider>,
  );

  fireEvent.click(await screen.findByRole("button", { name: "View site announcements" }));
  await screen.findByRole("dialog", { name: "Site announcements" });
  fireEvent.click(screen.getByRole("button", { name: /Scheduled maintenance/ }));

  expect(await screen.findByText("The service will be unavailable tonight.")).toBeInTheDocument();
  expect(screen.getByText("You have read this announcement")).toBeInTheDocument();
  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[0]!);
  expect(screen.getByRole("button", { name: /Scheduled maintenance/ })).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: /Scheduled maintenance/ }));
  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[1]!);
  expect(screen.getByRole("button", { name: /Scheduled maintenance/ })).toBeInTheDocument();
});
