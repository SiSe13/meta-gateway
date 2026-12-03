import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { StrictMode } from "react";
import { Route, Routes, RouterProvider, createMemoryRouter } from "react-router-dom";
import type { WebDAVSettings, WebDAVStatus } from "../api/types";
import { I18nProvider } from "../i18n";
import { ConfirmProvider } from "../components/ConfirmProvider";
import { UnsavedChangesBoundary } from "../lib/RouterBoundary";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { Exchange } from "./Exchange";

const CHANNELS = [
  {
    id: 1,
    name: "Alpha site",
    base_url: "https://alpha.example",
    group_name: "default",
    status: "enabled",
  },
  {
    id: 2,
    name: "Beta site",
    base_url: "https://beta.example",
    group_name: "default",
    status: "enabled",
  },
];

function settings(overrides: Partial<WebDAVSettings> = {}): WebDAVSettings {
  return {
    enabled: false,
    upload_enabled: false,
    url: "https://aah-stored.example/dav/",
    username: "aah-user",
    has_password: true,
    has_backup_password: true,
    upload_url: "https://cloud-stored.example/dav/",
    upload_username: "cloud-user",
    has_upload_password: true,
    has_upload_backup_password: true,
    cron: "off",
    download_cron: "off",
    upload_cron: "off",
    download_scheduler_armed: false,
    upload_scheduler_armed: false,
    download_configured: false,
    upload_configured: false,
    configured: false,
    scheduler_armed: false,
    source: "store",
    ...overrides,
  };
}

function webdavStatus(): WebDAVStatus {
  return { configured: false, scheduler_armed: false, in_progress: false };
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

/** What the fake server answers on the next settings GET / PUT. */
let settingsReply: () => WebDAVSettings = () => settings();
let putReply: () => Response | Promise<Response> = () => json(settings());
let putBodies: unknown[] = [];
let exportBodies: unknown[] = [];
let syncBodies: unknown[] = [];

function installFetch() {
  settingsReply = () => settings();
  putReply = () => json(settings());
  putBodies = [];
  exportBodies = [];
  syncBodies = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      if (path === "/admin/channels") return json(CHANNELS);
      if (path === "/admin/exchange/export" && method === "POST") {
        exportBodies.push(JSON.parse(String(init?.body ?? "{}")));
        return json({ format: "meta-gateway-exchange", version: 1, items: [], skipped: [] });
      }
      if (path === "/admin/webdav/status") return json(webdavStatus());
      if (path === "/admin/webdav/test" && method === "POST") {
        return json({ status: "success", source: "manual", fetched_at: "2026-12-02T00:00:00Z" });
      }
      if (path === "/admin/webdav/sync" && method === "POST") {
        syncBodies.push(JSON.parse(String(init?.body ?? "{}")));
        return json({
          status: "success",
          source: "manual",
          direction: "backup_import",
          fetched_at: "2026-12-02T00:00:00Z",
        });
      }
      if (path === "/admin/webdav/settings" && method === "GET") return json(settingsReply());
      if (path === "/admin/webdav/settings" && method === "PUT") {
        putBodies.push(JSON.parse(String(init?.body ?? "{}")));
        return putReply();
      }
      return json({ error: `unexpected ${method} ${path}` }, 500);
    }),
  );
}

/**
 * The production shape: the exchange page under one data router whose single
 * splat route carries the unsaved-changes guard, with App's own <Routes>
 * underneath. StrictMode matches main.tsx.
 */
function mount(options: { initialEntries?: string[] } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const router = createMemoryRouter(
    [
      {
        path: "*",
        element: (
          <UnsavedChangesBoundary>
            <Routes>
              <Route path="/exchange" element={<Exchange />} />
              <Route path="/other" element={<span data-testid="other">other</span>} />
            </Routes>
          </UnsavedChangesBoundary>
        ),
      },
    ],
    { initialEntries: options.initialEntries ?? ["/exchange"] },
  );
  render(
    <StrictMode>
      <QueryClientProvider client={client}>
        <I18nProvider>
          <ToastProvider>
            <ConfirmProvider>
              <SessionProvider>
                <RouterProvider router={router} />
              </SessionProvider>
            </ConfirmProvider>
          </ToastProvider>
        </I18nProvider>
      </QueryClientProvider>
    </StrictMode>,
  );
  return { router, client };
}

function webdavPanel(): HTMLElement {
  const panel = document.querySelector(".webdav-panel");
  if (!panel) throw new Error("No WebDAV cloud backup panel");
  return panel as HTMLElement;
}

function downloadUrlField(): HTMLElement {
  return within(webdavPanel()).getByLabelText("Cloud folder link");
}

function aahImportPanel(): HTMLElement {
  const panel = document.querySelector(".aah-import-panel");
  if (!panel) throw new Error("No AAH import panel");
  return panel as HTMLElement;
}

function aahUrlField(): HTMLElement {
  return within(aahImportPanel()).getByLabelText("AAH drive folder or backup URL");
}

describe("exchange task workspace", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("meta-gateway.locale", "en");
    localStorage.setItem("meta-gateway.admin-token", "test-token");
    installFetch();
  });

  afterEach(() => {
    cleanup();
    localStorage.clear();
    sessionStorage.clear();
    vi.unstubAllGlobals();
  });

  it("puts every task on one page, with the format legend folded", async () => {
    mount();
    // Import is where the file picker lives, so it is reachable without tabs.
    expect(await screen.findByRole("heading", { name: "Import from file" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Export channels" })).toBeVisible();
    expect(screen.getByText("Cloud backup sync")).toBeVisible();
    expect(screen.getByRole("button", { name: "Import cloud backup" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Import now" })).toBeVisible();
    expect(screen.getAllByLabelText("Cloud folder link")).toHaveLength(1);
    await waitFor(() => expect(aahUrlField()).toHaveValue("https://aah-stored.example/dav/"));
    expect(within(aahImportPanel()).getByLabelText("Account")).toHaveValue("aah-user");
    expect(within(aahImportPanel()).getByLabelText("AAH backup unlock password")).toBeVisible();
    expect(downloadUrlField()).toHaveValue("https://cloud-stored.example/dav/");
    // The format legend is reference material: mounted, folded and closed.
    expect(screen.getByRole("button", { name: "What can I import?" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("keeps the WebDAV draft without persisting on the way", async () => {
    mount();
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
    fireEvent.change(field, { target: { value: "https://typed.example/dav/" } });

    // Scrolling past the other panels is not a save: nothing is persisted.
    expect(putBodies).toHaveLength(0);
    // The form never unmounts, so the typed value is still there.
    expect(downloadUrlField()).toHaveValue("https://typed.example/dav/");
  });

  it("shows the resolved WebDAV target URL for diagnosis", async () => {
    installFetch();
    const original = fetch;
    const targetURL = "https://dav.example.com/dav/all-api-hub-backup/all-api-hub-1-0.json";
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
        String(input).includes("/admin/webdav/test")
          ? Promise.resolve(
              json({
                status: "success",
                source: "manual",
                fetched_at: "2026-12-02T00:00:00Z",
                target_url: targetURL,
                message: "webdav backup reachable",
              }),
            )
          : original(input, init),
      ),
    );
    mount();

    await waitFor(() =>
      expect(downloadUrlField()).toHaveValue("https://cloud-stored.example/dav/"),
    );
    fireEvent.click(await within(webdavPanel()).findByRole("button", { name: "Test connection" }));

    const result = await within(webdavPanel()).findByText("Last result");
    expect(screen.queryByText(targetURL)).not.toBeInTheDocument();
    fireEvent.mouseEnter(result);
    expect(screen.getByRole("tooltip")).toHaveTextContent(targetURL);
    fireEvent.mouseLeave(result);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("localizes the previous WebDAV result, status and latency", async () => {
    localStorage.setItem("meta-gateway.locale", "zh-CN");
    const original = fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
        new URL(String(input), "http://localhost").pathname === "/admin/webdav/status"
          ? Promise.resolve(
              json({
                ...webdavStatus(),
                last_backup_import: {
                  status: "success",
                  source: "manual",
                  fetched_at: "2026-12-02T00:00:00Z",
                  message: "webdav backup imported (incremental)",
                  encrypted: true,
                  latency_ms: 12,
                },
              }),
            )
          : original(input, init),
      ),
    );
    mount();

    const result = await screen.findByText("上次结果");
    expect(screen.queryByText("成功")).not.toBeInTheDocument();
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    fireEvent.focus(result);
    const tooltip = screen.getByRole("tooltip");
    expect(tooltip).toHaveTextContent("成功");
    expect(tooltip).toHaveTextContent("云端备份已增量导入。");
    expect(tooltip).toHaveTextContent("加密备份");
    expect(tooltip).toHaveTextContent("12 毫秒");
    expect(result).toHaveAttribute("aria-describedby", tooltip.id);
    fireEvent.blur(result);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("hides last-result entries when neither connection has a result", async () => {
    mount();
    await waitFor(() =>
      expect(downloadUrlField()).toHaveValue("https://cloud-stored.example/dav/"),
    );
    expect(screen.queryByText("Last result")).not.toBeInTheDocument();
  });

  it("refreshes the hovered result when a newer scheduled backup arrives", async () => {
    const { client } = mount();
    await waitFor(() =>
      expect(downloadUrlField()).toHaveValue("https://cloud-stored.example/dav/"),
    );
    fireEvent.click(within(webdavPanel()).getByRole("button", { name: "Test connection" }));
    const result = await within(webdavPanel()).findByText("Last result");
    fireEvent.mouseEnter(result);
    expect(screen.getByRole("tooltip")).toHaveTextContent("Success");

    act(() => {
      client.setQueryData<WebDAVStatus>(["webdav-status"], {
        ...webdavStatus(),
        last_upload: {
          status: "failed",
          source: "scheduled",
          fetched_at: "2026-12-03T00:00:00Z",
          target_url: "https://cloud.example/latest.json",
        },
      });
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Failed"));
    expect(screen.getByRole("tooltip")).toHaveTextContent("https://cloud.example/latest.json");
  });

  it.each(["upload", "backup_import"] as const)(
    "shows only the latest cloud result beside the configured badge when %s is newer",
    async (latest) => {
      settingsReply = () => settings({ upload_configured: true, download_configured: true });
      const original = fetch;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
          new URL(String(input), "http://localhost").pathname === "/admin/webdav/status"
            ? Promise.resolve(
                json({
                  ...webdavStatus(),
                  last_upload: {
                    status: "success",
                    source: "manual",
                    fetched_at:
                      latest === "upload" ? "2026-12-03T02:00:00Z" : "2026-12-03T01:00:00Z",
                    target_url: "https://cloud.example/upload.json",
                  },
                  last_backup_import: {
                    status: "failed",
                    source: "manual",
                    fetched_at:
                      latest === "backup_import" ? "2026-12-03T02:00:00Z" : "2026-12-03T01:00:00Z",
                    target_url: "https://cloud.example/import.json",
                  },
                  last_download: {
                    status: "skipped",
                    source: "manual",
                    fetched_at: "2026-12-03T03:00:00Z",
                    target_url: "https://aah.example/download.json",
                  },
                }),
              )
            : original(input, init),
        ),
      );
      mount();

      const result = await within(webdavPanel()).findByText("Last result");
      expect(within(webdavPanel()).getAllByText("Last result")).toHaveLength(1);
      await waitFor(() => expect(result.previousElementSibling).toHaveTextContent("Ready to sync"));
      fireEvent.mouseEnter(result);
      expect(screen.getByRole("tooltip")).toHaveTextContent(
        latest === "upload"
          ? "https://cloud.example/upload.json"
          : "https://cloud.example/import.json",
      );
      expect(screen.getByRole("tooltip")).toHaveTextContent(
        latest === "upload" ? "Success" : "Failed",
      );
      fireEvent.mouseLeave(result);
      fireEvent.mouseEnter(within(aahImportPanel()).getByText("Last result"));
      expect(screen.getByRole("tooltip")).toHaveTextContent("https://aah.example/download.json");
      expect(screen.getByRole("tooltip")).toHaveTextContent("Skipped");
    },
  );

  it("imports the cloud backup using its own WebDAV connection", async () => {
    mount();
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));

    fireEvent.click(within(webdavPanel()).getByRole("button", { name: "Import cloud backup" }));

    await waitFor(() => expect(syncBodies).toHaveLength(1));
    expect(syncBodies[0]).toEqual({ direction: "backup_import", mode: "incremental" });
    expect(putBodies).toHaveLength(1);
    expect(putBodies[0]).toMatchObject({
      shared_connection: false,
      url: "https://aah-stored.example/dav/",
      upload_url: "https://cloud-stored.example/dav/",
      upload_cron: "off",
      download_cron: "off",
      upload_enabled: false,
    });
  });

  it("imports an AAH backup using its separate WebDAV connection", async () => {
    mount();
    await waitFor(() => expect(aahUrlField()).toHaveValue("https://aah-stored.example/dav/"));

    fireEvent.click(await screen.findByRole("button", { name: "Import now" }));

    await waitFor(() => expect(syncBodies).toHaveLength(1));
    expect(syncBodies[0]).toEqual({ direction: "download", mode: "incremental" });
    expect(putBodies).toHaveLength(1);
    expect(putBodies[0]).toMatchObject({
      shared_connection: false,
      url: "https://aah-stored.example/dav/",
      username: "aah-user",
      upload_url: "https://cloud-stored.example/dav/",
      upload_username: "cloud-user",
      upload_cron: "off",
      download_cron: "off",
      upload_enabled: false,
    });
  });

  it("keeps AAH import mode independent and confirms a full replace", async () => {
    mount();
    const aahPanel = within(aahImportPanel());
    const cloudPanel = within(webdavPanel());
    await waitFor(() => expect(aahUrlField()).toHaveValue("https://aah-stored.example/dav/"));

    fireEvent.click(aahPanel.getByRole("radio", { name: /Full replace/ }));

    expect(aahPanel.getByRole("radio", { name: /Full replace/ })).toBeChecked();
    expect(cloudPanel.getByRole("radio", { name: /Incremental merge/ })).toBeChecked();
    fireEvent.click(aahPanel.getByRole("button", { name: "Import now" }));

    const confirm = await screen.findByRole("dialog", { name: "Replace all current connections?" });
    expect(within(confirm).getByText(/importing the AAH backup/)).toBeVisible();
    fireEvent.click(within(confirm).getByRole("button", { name: "Replace and import" }));

    await waitFor(() => expect(syncBodies).toHaveLength(1));
    expect(syncBodies[0]).toEqual({ direction: "download", mode: "replace" });
  });

  it("saves AAH connection changes without replacing the cloud backup connection", async () => {
    mount();
    await waitFor(() => expect(aahUrlField()).toHaveValue("https://aah-stored.example/dav/"));
    fireEvent.change(aahUrlField(), { target: { value: "https://aah-new.example/dav/" } });
    fireEvent.click(within(aahImportPanel()).getByRole("button", { name: "Save" }));

    await screen.findByRole("dialog", { name: "Settings saved" });
    expect(putBodies).toHaveLength(1);
    expect(putBodies[0]).toMatchObject({
      shared_connection: false,
      url: "https://aah-new.example/dav/",
      upload_url: "https://cloud-stored.example/dav/",
      upload_username: "cloud-user",
    });
  });

  it("keeps the export channel selection while the rest of the page is in view", async () => {
    mount();
    const alpha = await screen.findByRole("checkbox", { name: /Alpha site/ });
    fireEvent.click(alpha);
    expect(alpha).toBeChecked();
    // Touching another panel does not remount the export selection.
    fireEvent.change(downloadUrlField(), { target: { value: "https://typed.example/dav/" } });
    expect(screen.getByRole("checkbox", { name: /Alpha site/ })).toBeChecked();
  });

  it("marks every channel selected in all mode and sends explicit ids for secret export", async () => {
    mount();
    expect(await screen.findByRole("checkbox", { name: "Alpha site" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Beta site" })).toBeChecked();

    fireEvent.click(screen.getByRole("button", { name: "Export with secrets" }));
    fireEvent.click(await screen.findByRole("button", { name: "Download sensitive export" }));

    await waitFor(() => expect(exportBodies).toHaveLength(1));
    expect(exportBodies[0]).toEqual({ include_secrets: true, channel_ids: [1, 2] });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("does not let a background settings refresh overwrite a dirty draft", async () => {
    const { client } = mount({ initialEntries: ["/exchange?task=cloud"] });
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
    fireEvent.change(field, { target: { value: "https://typed.example/dav/" } });

    settingsReply = () => settings({ upload_url: "https://server.example/dav/" });
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["webdav-settings"] });
    });

    expect(downloadUrlField()).toHaveValue("https://typed.example/dav/");
  });

  it("keeps the draft when a real save fails", async () => {
    mount({ initialEntries: ["/exchange?task=cloud"] });
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
    fireEvent.change(field, { target: { value: "https://typed.example/dav/" } });

    putReply = () => json({ error: "webdav_unreachable" }, 502);
    fireEvent.click(
      within(webdavPanel()).getByRole("button", {
        name: "Save",
      }),
    );

    await screen.findByRole("alert");
    expect(putBodies).toHaveLength(1);
    expect(downloadUrlField()).toHaveValue("https://typed.example/dav/");
  });

  it("treats a successful save as clean, so leaving needs no prompt", async () => {
    const { router } = mount({ initialEntries: ["/exchange?task=cloud"] });
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
    fireEvent.change(field, { target: { value: "https://typed.example/dav/" } });

    // The server confirms the save; a stale cached document must not immediately
    // overwrite it while the refresh is still pending.
    const saved = settings({
      upload_url: "https://typed.example/dav/",
      has_upload_password: true,
    });
    settingsReply = () => saved;
    putReply = () => json(saved);
    fireEvent.click(
      within(webdavPanel()).getByRole("button", {
        name: "Save",
      }),
    );
    const savedDialog = await screen.findByRole("dialog", { name: "Settings saved" });
    expect(within(savedDialog).getByText("Settings have been saved.")).toBeVisible();
    fireEvent.click(within(savedDialog).getByRole("button", { name: "Got it" }));
    expect(downloadUrlField()).toHaveValue("https://typed.example/dav/");

    await act(async () => {
      await router.navigate("/other");
    });
    expect(screen.queryByRole("dialog", { name: "Unsaved changes" })).not.toBeInTheDocument();
    expect(await screen.findByTestId("other")).toBeInTheDocument();
  });

  it("holds a dirty page and its draft when the operator declines to leave", async () => {
    const { router } = mount({ initialEntries: ["/exchange?task=cloud"] });
    const field = downloadUrlField();
    await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
    fireEvent.change(field, { target: { value: "https://typed.example/dav/" } });

    await act(async () => {
      await router.navigate("/other");
    });

    const dialog = await screen.findByRole("dialog", { name: "Unsaved changes" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByTestId("other")).not.toBeInTheDocument();
    expect(downloadUrlField()).toHaveValue("https://typed.example/dav/");
  });
});

it("preserves newer input while testing a connection persists an earlier draft", async () => {
  localStorage.setItem("meta-gateway.locale", "en");
  localStorage.setItem("meta-gateway.admin-token", "test-token");
  installFetch();
  const original = fetch;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes("/admin/webdav/test")
        ? Promise.resolve(json({ ok: true }))
        : original(input, init),
    ),
  );
  mount({ initialEntries: ["/exchange?task=cloud"] });
  const field = downloadUrlField();
  await waitFor(() => expect(field).toHaveValue("https://cloud-stored.example/dav/"));
  fireEvent.change(field, { target: { value: "https://first.example/dav/" } });
  let finish!: (r: Response) => void;
  putReply = () =>
    new Promise<Response>((resolve) => {
      finish = resolve;
    });
  fireEvent.click(within(webdavPanel()).getByRole("button", { name: /Test connection/ }));
  await waitFor(() => expect(putBodies).toHaveLength(1));
  fireEvent.change(field, { target: { value: "https://newer.example/dav/" } });
  await act(async () => finish(json(settings({ upload_url: "https://first.example/dav/" }))));
  expect(field).toHaveValue("https://newer.example/dav/");
});
