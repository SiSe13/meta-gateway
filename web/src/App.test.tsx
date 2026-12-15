import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  configure,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter, RouterProvider, createMemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { I18nProvider } from "./i18n";
import { UnsavedChangesBoundary } from "./lib/RouterBoundary";
import { SessionProvider } from "./session";
import { ToastProvider } from "./toast";

function renderApp(initialEntries: string[] = ["/"]) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            {/* basename is production's (main.tsx). A test router mounted at "/"
						    cannot see the difference between a route-relative target
						    ("/plugins/x") and a mistaken full-path one ("{BASENAME}/plugins/x"),
						    which is exactly how a link can pass here and bounce off the
						    catch-all in production. */}
            <MemoryRouter
              basename={BASENAME}
              initialEntries={initialEntries.map((entry) => `${BASENAME}${entry}`)}
            >
              <App />
              <LocationProbe />
            </MemoryRouter>
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

/** Mirrors `basename` in main.tsx — the console is served under /console. */
const BASENAME = "/console";

/**
 * The console under the shape main.tsx ships: one data router whose splat route
 * carries the unsaved-changes guard, with App's own <Routes> underneath.
 * `renderApp` keeps the declarative router the rest of this file was written
 * against, so one test still exercises the real production router.
 */
function renderDataRouterApp(initialEntries: string[] = ["/"]) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const router = createMemoryRouter(
    [
      {
        path: "*",
        element: (
          <UnsavedChangesBoundary>
            <App />
            <LocationProbe />
          </UnsavedChangesBoundary>
        ),
      },
    ],
    {
      basename: BASENAME,
      initialEntries: initialEntries.map((entry) => `${BASENAME}${entry}`),
    },
  );
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <RouterProvider router={router} />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

// The shell mounts every page through a dynamic import, so the first assertion
// after a render waits on a chunk rather than on the app. Testing Library's 1s
// default is enough on an idle machine and not enough when 88 files run in
// parallel: this file failed with "Unable to find role=heading" while the same
// test passed alone. The wait is raised here, per file, instead of globally —
// a global timeout would also hide a genuine hang everywhere else.
configure({ asyncUtilTimeout: 5000 });

function LocationProbe() {
  const location = useLocation();
  return <span data-testid="location">{location.pathname}</span>;
}

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

async function flushAsyncWork() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

function stubAdminFetch(
  overrides: {
    modules?: unknown[];
    hooks?: unknown[];
    routes?: unknown[];
    mode?: { mode: string; has_owner: boolean; role: string };
    oauth?: { id: string; label: string }[];
    setupRequired?: boolean;
  } = {},
) {
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    const method = init?.method ?? "GET";
    if (path === "/admin/plugins/jev-router/embed-token" && method === "POST")
      return jsonResponse({ token: "mg-embed.fixture" });
    if (path === "/admin/setup/status")
      return jsonResponse({ required: overrides.setupRequired ?? false });
    // The public options document: the CSRF cookie the invitation and
    // recovery POSTs post against, plus the configured providers.
    if (path === "/auth/options") {
      return jsonResponse({ csrf: "csrf-from-options", oauth: overrides.oauth ?? [] });
    }
    if (method === "POST" && path === "/admin/session") {
      return jsonResponse({ session_token: "mg-sess.test" });
    }
    if (path === "/admin/mode") {
      return jsonResponse(overrides.mode ?? { mode: "personal", has_owner: false, role: "owner" });
    }
    if (path === "/admin/login-support") {
      return jsonResponse({ wechat_id: "sun_960203", qr_image: "/console/contact-wechat.jpg" });
    }
    if (path === "/readyz") return new Response(null, { status: 200 });
    if (path === "/admin/plugins/status") {
      return jsonResponse(
        overrides.modules ?? [
          {
            id: "exchange",
            name: "Exchange",
            version: "0.0.0",
            kind: "addon",
            installed: true,
            enabled: true,
            can_toggle: true,
          },
        ],
      );
    }
    if (path === "/admin/channels/health-counts") return jsonResponse({ total: 0, healthy: 0 });
    if (path === "/admin/plugins/hooks") {
      return jsonResponse({ hooks: overrides.hooks ?? [] });
    }
    if (
      path === "/admin/sites" ||
      path === "/admin/channels" ||
      path === "/admin/channels/overview" ||
      path === "/admin/discovery/models" ||
      path === "/admin/downstream-keys" ||
      path === "/admin/proxy-logs" ||
      path === "/admin/model-capabilities"
    ) {
      return jsonResponse([]);
    }
    if (path === "/admin/routes/overview") {
      return jsonResponse(overrides.routes ?? []);
    }
    return jsonResponse({ error: `unexpected GET ${path}` }, 500);
  });
}

describe("channel-first shell", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    vi.stubGlobal(
      "matchMedia",
      vi.fn().mockImplementation(() => ({
        matches: false,
        media: "(prefers-reduced-motion: reduce)",
        onchange: null,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    );
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("waits for a remembered team session before rendering the sign-in page", async () => {
    sessionStorage.setItem("balbo.team-console", "1");
    let resolveMe!: (response: Response) => void;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0];
        if (path === "/me")
          return await new Promise<Response>((resolve) => {
            resolveMe = resolve;
          });
        if (path === "/healthz") return jsonResponse({ version: "test" });
        if (path === "/me/display-settings") return jsonResponse({ symbol: "$", rate: 1 });
        return jsonResponse([]);
      }),
    );

    renderApp(["/"]);
    expect(screen.queryByLabelText("Username")).not.toBeInTheDocument();

    await act(async () => {
      resolveMe(jsonResponse({ user: { role: "member" }, csrf: "restored-csrf" }));
    });

    await waitFor(() => expect(document.querySelector(".console-shell")).toBeInTheDocument());
    expect(screen.queryByLabelText("Username")).not.toBeInTheDocument();
  });

  it("shows setup as a blurred global dialog over the console with personal mode selected", async () => {
    localStorage.setItem("balbo.admin-token", "test-session");
    vi.stubGlobal("fetch", stubAdminFetch());

    renderApp(["/setup"]);

    expect(
      await screen.findByRole("heading", { name: "Start with the basics" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Getting started" })).toBeInTheDocument();
    expect(document.querySelector(".dialog-backdrop")).toBeInTheDocument();
    expect(document.querySelector(".console-shell")).toBeInTheDocument();
    expect(await screen.findByLabelText("Operating mode")).toHaveTextContent("Personal");
  });

  it("uses one account form and immediately adopts a member session", async () => {
    const requests: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        requests.push(path);
        if (path === "/admin/setup/status") return jsonResponse({ required: false });
        if (path === "/admin/session")
          return jsonResponse({ user: { role: "member" }, csrf: "test-csrf" });
        if (path.includes("display-settings")) return jsonResponse({ symbol: "$", rate: 1 });
        return jsonResponse([]);
      }),
    );
    renderApp(["/logs"]);
    expect(screen.queryByRole("tab", { name: "Administrator" })).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Admin token")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "member" } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "member-password" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await flushAsyncWork();
    expect(document.querySelector(".gateway-transition")).toBeNull();
    expect(
      requests.filter(
        (path) =>
          path.startsWith("/admin/") && path !== "/admin/session" && path !== "/admin/setup/status",
      ),
    ).toEqual([]);
    expect(localStorage.getItem("balbo.admin-token")).toBeNull();
    expect(document.querySelector(".deck-telemetry, .console-health")).toBeNull();
  });

  it("leaves the username blank and opens configured login support", async () => {
    vi.stubGlobal(
      "matchMedia",
      vi.fn().mockImplementation((query: string) => ({
        matches: query === "(hover: hover)",
        media: query,
        onchange: null,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    );
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0];
        if (path === "/admin/setup/status") return jsonResponse({ required: false });
        if (path === "/auth/options") return jsonResponse({ csrf: "test-csrf", oauth: [] });
        if (path === "/auth/login-support")
          return jsonResponse({
            wechat_id: "sun_960203",
            qr_image: "/console/contact-wechat.jpg",
          });
        return jsonResponse([]);
      }),
    );
    renderApp(["/"]);

    expect(await screen.findByLabelText("Username")).toHaveValue("");
    const support = await screen.findByRole("button", { name: "Contact support" });
    expect(support).toHaveAttribute("aria-expanded", "false");
    const supportControl = support.parentElement!;
    fireEvent.mouseEnter(supportControl);
    expect(support).toHaveAttribute("aria-expanded", "true");
    fireEvent.mouseLeave(supportControl);
    expect(support).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(support);
    expect(support).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("sun_960203")).toBeInTheDocument();
  });

  it("opens login-page support configuration from Settings", async () => {
    localStorage.setItem("balbo.admin-token", "test-session");
    vi.stubGlobal("fetch", stubAdminFetch());
    renderApp(["/settings?tab=login-support"]);

    expect(await screen.findByRole("heading", { name: "Login page support" })).toBeInTheDocument();
    expect(await screen.findByLabelText("Support WeChat ID")).toHaveValue("sun_960203");
    expect(screen.getByRole("link", { name: "Login page support" })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });

  it("opens login support on the first touch after focus and closes on the next tap", async () => {
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
      String(input) === "/auth/login-support"
        ? jsonResponse({ wechat_id: "example", qr_image: "" })
        : jsonResponse({ required: false, oauth: [] }),
    );
    renderApp();
    const support = await screen.findByRole("button", { name: "Contact support" });
    fireEvent.focus(support);
    fireEvent.click(support, { detail: 1 });
    expect(support).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(support, { detail: 1 });
    expect(support).toHaveAttribute("aria-expanded", "false");
  });

  it("asks for a one-time setup code and creates the administrator on first launch", async () => {
    vi.stubGlobal("fetch", stubAdminFetch({ setupRequired: true }));
    renderApp(["/"]);

    expect(await screen.findByLabelText("One-time setup code")).toBeInTheDocument();
    expect(screen.getByLabelText("Username")).toHaveValue("");
    expect(screen.getByLabelText("New password")).toBeInTheDocument();
    expect(screen.getByLabelText("Confirm new password")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Set up administrator and open console" }),
    ).toBeDisabled();
  });

  it("hides account navigation for deployment admins and redirects account bookmarks", async () => {
    localStorage.setItem("balbo.admin-token", "deployment-token");
    const fetcher = stubAdminFetch();
    vi.stubGlobal("fetch", fetcher);
    renderApp(["/account"]);
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/settings"));
    expect(document.querySelector('a[href="/console/account"]')).toBeNull();
    expect(fetcher.mock.calls.some(([path]) => String(path) === "/me")).toBe(false);
  });

  it("shows registration and configured providers directly below the sign-in form", async () => {
    vi.stubGlobal("fetch", stubAdminFetch({ oauth: [{ id: "github", label: "GitHub" }] }));
    renderApp();

    const register = await screen.findByRole("button", { name: "Register" });
    const card = register.closest(".login-card");

    expect(card).not.toBeNull();
    expect(card?.querySelector(".login-card-mark img")).toHaveAttribute("alt", "Balbo AI");
    expect(screen.getByRole("heading", { name: /One place to connect/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(card?.querySelector(".login-alternatives")).not.toHaveStyle({
      borderTop: "1px solid var(--line)",
    });
    expect(document.querySelector(".login-footer")?.textContent).toBe("Balbo AI");
    expect(screen.queryByText("Account-based access. Your data stays isolated.")).toBeNull();
    expect(register.parentElement).toHaveTextContent("Register");
    expect(screen.getByRole("link", { name: "Continue with GitHub" })).toHaveAttribute(
      "href",
      "/auth/oauth/github/start",
    );
  });

  it("keeps the language switcher and ignores a saved custom login background", () => {
    localStorage.setItem("mg.login.bg", "https://example.test/old-background.jpg");
    vi.stubGlobal("fetch", stubAdminFetch());
    renderApp();

    expect(screen.getByRole("button", { name: "Language" })).toBeInTheDocument();
    expect(document.querySelector(".login-atmosphere")?.getAttribute("style")).toBeNull();
    expect(document.querySelector(".login-tools input[type=file]")).toBeNull();
    expect(document.querySelectorAll(".login-tools button")).toHaveLength(2);
    expect(localStorage.getItem("mg.login.bg")).toBeNull();
  });

  it("lists configured third-party providers directly on the sign-in page", async () => {
    const fetcher = stubAdminFetch({ oauth: [{ id: "linuxdo", label: "Linux.do" }] });
    vi.stubGlobal("fetch", fetcher);
    renderApp();
    // The backend has always exposed the configured providers; nothing used to
    // render them, so a member had no button to sign in with one.
    expect(await screen.findByRole("link", { name: /Continue with Linux\.do/ })).toHaveAttribute(
      "href",
      "/auth/oauth/linuxdo/start",
    );
    // And asking for that document is what mints the CSRF cookie the invitation
    // and recovery POSTs depend on — without it every one of them answered 403.
    expect(fetcher.mock.calls.some(([p]) => String(p).split("?")[0] === "/auth/options")).toBe(
      true,
    );
  });

  it("restores a limited administrator inside the existing router without requesting gateway-only APIs", async () => {
    localStorage.setItem("balbo.team-console", "1");
    const requests: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0]!;
        requests.push(path);
        if (path === "/me")
          return jsonResponse({ user: { id: 2, role: "admin" }, csrf: "limited-csrf" });
        if (path === "/me/display-settings") return jsonResponse({ symbol: "$", rate: 1 });
        if (path === "/admin/mode")
          return jsonResponse({ mode: "team", has_owner: true, role: "admin" });
        if (path === "/admin/team/settings")
          return jsonResponse({
            settings: { mode: "team", branding: { name: "QA Team" } },
            has_owner: true,
            role: "admin",
          });
        return jsonResponse([]);
      }),
    );
    renderApp(["/users/members"]);
    expect(await screen.findByRole("searchbox", { name: "Search members" })).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/users/members"));
    expect(document.querySelector(".console-shell")).toBeInTheDocument();
    expect(document.querySelector('a[href="/console/users/policies"]')).toBeNull();
    expect(document.querySelector('a[href="/console/channels"]')).toBeNull();
    expect(
      requests.filter(
        (path) =>
          path.startsWith("/admin/") && !path.startsWith("/admin/team/") && path !== "/admin/mode",
      ),
    ).toEqual([]);
  });

  it("omits the legacy upgrade entry from the sign-in page", async () => {
    const fetcher = stubAdminFetch();
    vi.stubGlobal("fetch", fetcher);
    renderApp();
    await screen.findByRole("button", { name: "Sign in" });
    await flushAsyncWork();
    expect(screen.queryByText("Upgrading from an older version")).not.toBeInTheDocument();
    expect(fetcher.mock.calls.some(([path]) => String(path) === "/auth/upgrade")).toBe(false);
  });

  it("mounts the workspace immediately after authentication without a blocking entrance", async () => {
    const fetcher = stubAdminFetch();
    vi.stubGlobal("fetch", fetcher);
    renderApp();
    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "admin" } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "transition-token" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await flushAsyncWork();
    expect(localStorage.getItem("balbo.admin-token")).toBe("mg-sess.test");
    expect(document.querySelector(".gateway-transition")).toBeNull();
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(document.querySelector(".console-navigation")).toBeInTheDocument();
    expect(document.querySelector(".authenticated-stage.is-revealing")).toBeNull();
    expect(document.querySelector(".gateway-transition")).toBeNull();
    expect(fetcher.mock.calls.filter(([input]) => String(input) === "/admin/session")).toHaveLength(
      1,
    );
  });

  it("does not play the transition when authorization fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => jsonResponse({ error: "invalid token" }, 401)),
    );

    renderApp();
    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "admin" } });
    fireEvent.change(screen.getByLabelText("Password"), {
      target: { value: "bad-token" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByText("invalid token")).toBeInTheDocument();
    expect(document.querySelector(".gateway-transition")).not.toBeInTheDocument();
    expect(sessionStorage.getItem("balbo.admin-token")).toBeNull();
    expect(localStorage.getItem("balbo.admin-token")).toBeNull();
  });

  it("logs in only once without an entrance animation", async () => {
    const fetch = stubAdminFetch();
    vi.stubGlobal("fetch", fetch);
    renderApp();
    fireEvent.change(screen.getByLabelText("Username"), { target: { value: "admin" } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "skip-token" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await flushAsyncWork();
    expect(localStorage.getItem("balbo.admin-token")).toBe("mg-sess.test");
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(fetch.mock.calls.filter(([input]) => String(input) === "/admin/session")).toHaveLength(
      1,
    );
    expect(localStorage.getItem("balbo.admin-token")).toBe("mg-sess.test");
  });

  it("lands legacy routes on the channel workspace", async () => {
    localStorage.setItem("balbo.admin-token", "redirect-token");
    vi.stubGlobal("fetch", stubAdminFetch());

    renderApp(["/assets"]);

    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
  });

  it("opens the model workbench from the product nav", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal("fetch", stubAdminFetch());

    renderApp(["/workbench"]);
    expect(await screen.findByRole("heading", { name: "Model workbench" })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Images" })).toBeInTheDocument();
    // The capability registry is no longer a workbench tab — it is a popup
    // on the Models page, where the model list it describes lives.
    expect(screen.getByRole("tab", { name: "Playground" })).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Capabilities" })).not.toBeInTheDocument();
  });

  it("hides a navigation entry on request without losing the page", async () => {
    // Entries are switched in Settings → Appearance. Hiding is a display
    // choice: the route keeps mounting and the palette keeps listing it, which
    // is what makes the panel safe to experiment with.
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal("fetch", stubAdminFetch());

    // The nav label is read off the navigation itself rather than by role,
    // because the shared console shell renders its own navigation.
    const navLabels = () =>
      [
        ...document.querySelectorAll(
          ".console-navigation .console-nav-link, .deck-sector .deck-sector-label",
        ),
      ].map((element) => element.textContent?.trim());

    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    expect(navLabels()).toContain("Site check-in");
    expect(navLabels()).not.toContain("Workbench");

    cleanup();
    localStorage.setItem(
      "balbo.topbar-items",
      JSON.stringify({ controls: {}, hiddenNav: ["/checkins"] }),
    );
    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    expect(navLabels()).not.toContain("Site check-in");
    expect(navLabels()).not.toContain("Workbench");

    // Hiding an entry is a display choice: the page itself still mounts, and
    // the command palette still offers it.
    cleanup();
    renderApp(["/checkins"]);
    expect(await screen.findByRole("button", { name: "Run enabled" })).toBeInTheDocument();
    // Three full app mounts in one case: 1s on an idle machine, but the 5s default
    // is not enough when the whole suite runs in parallel (measured 4059ms and
    // 5016ms on 2026-10-08, the latter a timeout). The assertions are about
    // navigation, not speed.
  }, 20000);

  it("keeps a workspace tab available when all of its pages are hidden", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    localStorage.setItem(
      "balbo.topbar-items",
      JSON.stringify({
        controls: {},
        hiddenNav: ["/", "/channels", "/models", "/keys", "/logs", "/checkins"],
      }),
    );
    vi.stubGlobal(
      "fetch",
      stubAdminFetch({ mode: { mode: "team", has_owner: true, role: "owner" } }),
    );

    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "Console" })).toBeInTheDocument();
  });

  // The top bar used to carry a check-in shortcut next to the navigation entry
  // pointing at the same page, and needed a switch of its own just to get out
  // of the way. There is one entry per page now.
  // The mode switch is a server-side capability change and now lives in the
  // multi-user area itself; that area's navigation entry appears and
  // disappears with the mode (see lib/topBar.ts for the pinning override).
  it("shows the user-management workspace only in team mode", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    const topNavLabels = () =>
      [...document.querySelectorAll(".metapi-top-navigation a")].map((element) =>
        element.textContent?.trim(),
      );

    vi.stubGlobal(
      "fetch",
      stubAdminFetch({ mode: { mode: "team", has_owner: true, role: "owner" } }),
    );
    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    await waitFor(() => expect(topNavLabels()).toContain("User management"));

    cleanup();
    vi.stubGlobal("fetch", stubAdminFetch());
    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    await waitFor(() => expect(topNavLabels()).not.toContain("User management"));
    expect(topNavLabels()).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Open navigation" }));
    const mobileNav = document.querySelector(".console-mobile-top-nav");
    expect(mobileNav).toHaveTextContent("Settings");
    expect(mobileNav).not.toHaveTextContent("User management");
  });

  it("has no check-in shortcut in the chrome", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal("fetch", stubAdminFetch());
    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();
    expect(document.querySelector(".console-checkin, .deck-checkin-btn")).toBeNull();
  });

  it("opens models, logs, settings, and backups from the console", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal("fetch", stubAdminFetch());

    renderApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();

    cleanup();
    renderApp(["/logs"]);
    expect(await screen.findByRole("heading", { name: "Logs" })).toBeInTheDocument();

    cleanup();
    renderApp(["/settings"]);
    expect(screen.queryByRole("heading", { level: 1, name: "Settings" })).not.toBeInTheDocument();
    await waitFor(() =>
      expect(
        document.querySelector(
          '.console-navigation a[href^="/console/settings?tab=runtime&section="]',
        ),
      ).toBeInTheDocument(),
    );

    cleanup();
    renderApp(["/backups"]);
    expect(await screen.findByRole("heading", { name: "Database backups" })).toBeInTheDocument();
  });

  it("routes the console on the data-router shape main.tsx ships", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal("fetch", stubAdminFetch());

    renderDataRouterApp(["/models"]);
    expect(await screen.findByRole("searchbox", { name: "Search models" })).toBeInTheDocument();

    // A push through the shell's own nav.
    fireEvent.click(screen.getByRole("link", { name: "Request history" }));
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/logs"));
    expect(await screen.findByRole("heading", { name: "Logs" })).toBeInTheDocument();

    // A redirect App's own <Routes> performs, under the data router's splat.
    cleanup();
    renderDataRouterApp(["/account"]);
    await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("/settings"));
  });

  // A plugin-answered model ("auto-jev" is answered by jev-router's route hook)
  // has no route and no members, so its row in the catalog is the only way to
  // reach the plugin from there. The console router mounts under /console
  // (main.tsx), so that target has to stay route-relative: a
  // "/console/plugins/…" href resolves to /console/console/plugins/…, matches
  // no route, and quietly lands in the catch-all redirect back to the overview
  // — reported from production as "查看插件 jumps to the home page".
  it("keeps administrator route details free of capability and price display panels", async () => {
    localStorage.setItem("balbo.admin-token", "admin-layout-token");
    const fetcher = stubAdminFetch({
      routes: [
        {
          route: {
            id: 1,
            model_pattern: "admin-route",
            enabled: true,
            routing_mode: "auto",
            model_group: "default",
          },
          members: [],
        },
      ],
    });
    vi.stubGlobal("fetch", fetcher);
    renderApp(["/models?route=1"]);
    await screen.findByRole("heading", { level: 2, name: "admin-route" });
    expect(document.querySelector(".models-split .ops-detail-card")).toBeInTheDocument();
    expect(document.querySelector(".model-facts")).toBeNull();
    expect(document.querySelector(".model-price-summary")).toBeNull();
    expect(fetcher.mock.calls.some(([path]) => String(path).includes("/model-pricing"))).toBe(
      false,
    );
  });

  it("restores the model named in the URL before the tab's older selection", async () => {
    localStorage.setItem("balbo.admin-token", "admin-layout-token");
    sessionStorage.setItem("models.selected", JSON.stringify(1));
    vi.stubGlobal(
      "fetch",
      stubAdminFetch({
        routes: Array.from({ length: 5 }, (_, index) => {
          const id = index + 1;
          return {
            route: {
              id,
              model_pattern: `model-${id}`,
              enabled: true,
              routing_mode: "auto",
              model_group: "default",
            },
            members: [],
          };
        }),
      }),
    );

    renderApp(["/models?route=5"]);
    await screen.findByRole("heading", { level: 2, name: "model-5" });
    await waitFor(() => {
      expect(
        document.querySelector(".model-directory-table tr.is-selected strong")?.textContent,
      ).toBe("model-5");
    });
  });

  it("opens the plugin page from a plugin-answered model row", async () => {
    localStorage.setItem("balbo.admin-token", "nav-token");
    vi.stubGlobal(
      "fetch",
      stubAdminFetch({
        // One real route, because the catalog renders its plugin rows inside the
        // table: with nothing routable the page shows the empty state instead.
        routes: [
          {
            route: {
              id: 1,
              model_pattern: "gpt-5.2",
              enabled: true,
              routing_mode: "priority",
              model_group: "default",
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            members: [],
          },
        ],
        modules: [
          {
            id: "jev-router",
            name: "Jev auto routing",
            version: "1.0.0",
            kind: "addon",
            source: "sidecar",
            installed: true,
            enabled: true,
            can_toggle: true,
            open_path: "/plugins/jev-router",
          },
        ],
        hooks: [
          {
            plugin_id: "jev-router",
            plugin_name: "Jev auto routing",
            point: "route",
            path: "/route",
            match_models: ["auto-jev", "auto-*"],
          },
        ],
      }),
    );

    renderApp(["/models"]);
    await screen.findByRole("searchbox", { name: "Search models" });

    // The plugin's model is a row of its own, owned by the plugin — and only the
    // literal name: a wildcard is a matcher, not something a client can call.
    const pluginModel = await screen.findByText("auto-jev");
    expect(pluginModel.closest("tr")).toHaveTextContent("Jev auto routing");
    expect(screen.queryByText("auto-*")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Open plugin" }));

    // Destination is the plugin's own page: the router resolves it after the
    // /console basename, not into a doubled prefix that matches nothing.
    // (Router navigation is a transition in v7, so it lands a tick later.)
    await waitFor(() =>
      expect(screen.getByTestId("location")).toHaveTextContent(/^\/plugins\/jev-router$/),
    );
    await waitFor(() =>
      expect(document.querySelector("iframe.plugin-host-frame")?.getAttribute("src")).toBe(
        "/admin/plugins/jev-router/proxy/?t=mg-embed.fixture",
      ),
    );
  });
});
