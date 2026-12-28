import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { I18nProvider } from "../i18n";
import { SessionProvider } from "../session";
import { ToastProvider } from "../toast";
import { Channels, capabilityFlags, channelReadiness } from "./Channels";
import { isCustomChannelType } from "./channels/helpers";
import type { ChannelOverview } from "../api/types";

function renderChannels() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <MemoryRouter initialEntries={["/"]}>
              <Routes>
                <Route path="/" element={<Channels />} />
              </Routes>
            </MemoryRouter>
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** Same page, mounted on a URL that already carries a deep-link query. */
function renderChannelsAt(path: string) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <MemoryRouter initialEntries={[path]}>
              <Routes>
                <Route
                  path="/"
                  element={
                    <>
                      <Channels />
                      <CurrentSearch />
                    </>
                  }
                />
              </Routes>
            </MemoryRouter>
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

function CurrentSearch() {
  return <output data-testid="current-search">{useLocation().search}</output>;
}

describe("Channels two-phase create", () => {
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

  it("saves the connection before verify and retries without re-creating", async () => {
    const createConnection = vi.fn(async () =>
      jsonResponse({
        channel: {
          id: 21,
          name: "api.example.com",
          site_id: 1,
          credential_id: 11,
          base_url: "",
          models_csv: "",
          group_name: "default",
          priority: 0,
          weight: 100,
          status: "enabled",
          type_hint: "openai-compatible",
          created_at: "",
          updated_at: "",
        },
        credential_id: 11,
      }),
    );
    let refreshAttempts = 0;
    const refreshChannel = vi.fn(async () => {
      refreshAttempts += 1;
      if (refreshAttempts === 1) {
        return jsonResponse({ error: "upstream unauthorized" }, 502);
      }
      return jsonResponse({
        channel_id: 21,
        models: [{ id: "gpt-test" }],
        created_routes: 1,
        latency_ms: 12,
      });
    });

    const overviews: unknown[] = [
      {
        channel: {
          id: 20,
          name: "existing-channel",
          site_id: null,
          credential_id: null,
          base_url: "https://existing.example.com",
          models_csv: "",
          group_name: "default",
          priority: 0,
          weight: 100,
          status: "enabled",
          type_hint: "openai-compatible",
          created_at: "",
          updated_at: "",
        },
        credential_kind: "api_key",
        checkin_enabled: false,
        has_user_credential: false,
        has_platform_user_id: false,
        has_api_key: true,
        site_usable: true,
        credential_usable: true,
        model_count: 0,
        discovered_model_count: 0,
        cooling_member_count: 0,
        failure_count: 0,
        checkin_supported: true,
        account_supported: true,
        last_error: "",
        last_checked_at: null,
        last_latency_ms: 0,
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0];
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse(overviews);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/connections" && method === "POST") {
          const response = await createConnection();
          const payload = await response.clone().json();
          const channel = payload.channel;
          overviews.push({
            channel,
            credential_kind: "api_key",
            checkin_enabled: false,
            has_user_credential: false,
            has_platform_user_id: false,
            has_api_key: true,
            site_usable: true,
            credential_usable: true,
            model_count: 0,
            discovered_model_count: 0,
            cooling_member_count: 0,
            failure_count: 0,
            checkin_supported: true,
            account_supported: true,
            last_error: "",
            last_checked_at: null,
            last_latency_ms: 0,
          });
          return response;
        }
        if (path === "/admin/discovery/channels/21/refresh" && method === "POST") {
          const response = await refreshChannel();
          if (response.ok) {
            const current = overviews.find((item) => {
              const overview = item as { channel: { id: number } };
              return overview.channel.id === 21;
            }) as {
              model_count: number;
              channel: { id: number };
            };
            current.model_count = 1;
          }
          return response;
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    expect(await screen.findByText("Sites")).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Site management" })).not.toBeInTheDocument();

    const readyStat = screen.getByRole("button", { name: /Ready/ });
    fireEvent.click(readyStat);
    expect(readyStat).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(readyStat);

    fireEvent.click(screen.getAllByRole("button", { name: "Add site" })[0]!);
    fireEvent.click(screen.getByRole("button", { name: "Type" }));
    const anthropicOption = await screen.findByRole("option", {
      name: "Anthropic (Claude Official)",
    });
    fireEvent.pointerDown(anthropicOption);
    fireEvent.click(anthropicOption);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    const secretInput = screen.getByRole("textbox", { name: "Secret" });
    fireEvent.change(secretInput, { target: { value: "sk-test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));

    await waitFor(() => expect(createConnection).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(refreshChannel).toHaveBeenCalledTimes(1));
    expect(await screen.findByText(/was saved, but model sync failed/i)).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await waitFor(() => {
      const rows = Array.from(document.querySelectorAll(".channels-directory tbody tr"));
      expect(rows[0]).toHaveTextContent("api.example.com");
      expect(rows[1]).toHaveTextContent("existing-channel");
      expect(rows[0]).toHaveClass("is-selected");
    });

    fireEvent.click(screen.getByRole("button", { name: "Retry verify" }));
    await waitFor(() => expect(refreshChannel).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.getByText(/saved and fetched 1 models/i)).toBeInTheDocument(),
    );
    expect(createConnection).toHaveBeenCalledTimes(1);
  });
});

describe("site observations console entry", () => {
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

  it("shows only the observations workspace without the connection directory", async () => {
    const overview = {
      channel: {
        id: 5,
        name: "observation-directory-channel",
        base_url: "https://api.example.com",
        models_csv: "gpt-test",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        type_hint: "openai-compatible",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: false,
      has_platform_user_id: false,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 1,
      discovered_model_count: 1,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0] ?? "";
        switch (path) {
          case "/admin/channels/overview":
            return jsonResponse([overview]);
          case "/admin/sites":
          case "/admin/channels":
          case "/admin/routes/overview":
          case "/admin/plugins/status":
            return jsonResponse([]);
          case "/admin/site-probe/observations":
            return jsonResponse({ sites: [], samples: [], hours: 24 });
          default:
            return jsonResponse({ error: `unexpected ${path}` }, 500);
        }
      }),
    );

    renderChannelsAt("/?view=observations");

    expect(screen.queryByRole("heading", { name: "Site observations" })).not.toBeInTheDocument();
    expect(
      await screen.findByRole("searchbox", { name: "Search sites or models" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Connection views" })).not.toBeInTheDocument();
    expect(screen.queryByText("observation-directory-channel")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Sites/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add site" })).not.toBeInTheDocument();
  });
});

describe("Channels model sync payload", () => {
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

  it("enables a disabled channel without resubmitting stale configuration", async () => {
    const channel = {
      id: 19,
      name: "disabled-channel",
      status: "disabled",
      model_sync_mode: "",
      base_url: "https://api.example.com",
      models_csv: "old-model",
      group_name: "default",
      priority: 0,
      weight: 100,
      created_at: "",
      updated_at: "",
    };
    const update = vi.fn();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0];
        if (path === "/admin/channels/19" && init?.method === "PUT") {
          const body = JSON.parse(String(init.body));
          update(body);
          Object.assign(channel, body);
          return jsonResponse(channel);
        }
        if (path === "/admin/channels/overview") {
          return jsonResponse([
            {
              channel,
              has_api_key: true,
              site_usable: true,
              credential_usable: true,
              model_count: 0,
              discovered_model_count: 0,
            },
          ]);
        }
        return jsonResponse([]);
      }),
    );
    renderChannels();
    fireEvent.click(await screen.findByRole("button", { name: "Enable: disabled-channel" }));
    await waitFor(() => expect(update).toHaveBeenCalledWith({ status: "enabled" }));
    expect(await screen.findByRole("button", { name: "Disable: disabled-channel" })).toBeEnabled();
  });

  // Regression: refreshChannel answers through a bare post<RefreshResult>, so a
  // `"models": null` payload (an upstream that lists nothing) reached
  // `.models.length` during render and took the whole page down to a blank
  // screen. The array now always comes back, and the read is defensive too.
  it("survives a refresh result that carries no models array", async () => {
    const overviews = [
      {
        channel: {
          id: 21,
          name: "empty-upstream",
          site_id: 1,
          credential_id: 11,
          base_url: "",
          models_csv: "",
          group_name: "default",
          priority: 0,
          weight: 100,
          status: "enabled",
          type_hint: "openai-compatible",
          created_at: "",
          updated_at: "",
        },
        credential_kind: "api_key",
        checkin_enabled: false,
        has_user_credential: false,
        has_platform_user_id: false,
        has_api_key: true,
        site_usable: true,
        credential_usable: true,
        model_count: 0,
        discovered_model_count: 0,
        cooling_member_count: 0,
        failure_count: 0,
        checkin_supported: true,
        account_supported: true,
        last_error: "",
        last_checked_at: null,
        last_latency_ms: 0,
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0];
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse(overviews);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/discovery/channels/21/refresh" && method === "POST") {
          return jsonResponse({
            channel_id: 21,
            adapter: "openai-compatible",
            models: null,
            latency_ms: 4,
            checked_at: "2026-09-25T00:00:00Z",
            created_routes: 0,
            created_members: 0,
            deleted_members: 0,
            deleted_routes: 0,
          });
        }
        return jsonResponse([]);
      }),
    );

    renderChannels();
    await screen.findByText("Sites");
    await screen.findByText("empty-upstream");
    fireEvent.click(screen.getAllByRole("button", { name: "More actions" })[0]!);
    fireEvent.click(await screen.findByRole("menuitem", { name: "Sync models" }));
    expect(await screen.findByText(/empty-upstream: fetched 0 models/i)).toBeInTheDocument();
  });
});

describe("capabilityFlags", () => {
  it("separates read-only finance from upstream key management", () => {
    const flags = capabilityFlags({
      channel: {
        id: 30,
        name: "modelscope",
        base_url: "https://api-inference.modelscope.cn/v1",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: true,
      has_user_credential: true,
      has_platform_user_id: false,
      has_api_key: false,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_latency_ms: 0,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: false,
      finance_supported: true,
    });
    expect(flags.financeSupported).toBe(true);
    expect(flags.accountSupported).toBe(false);
  });

  it("marks access-token-only connections as check-in ready and missing API key", () => {
    const flags = capabilityFlags({
      channel: {
        id: 1,
        name: "demo",
        base_url: "",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: true,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: false,
      last_probe_ok: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_latency_ms: 0,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    });
    expect(flags.checkinCapable).toBe(true);
    expect(flags.checkinOff).toBe(false);
    expect(flags.checkinScheduled).toBe(true);
    expect(flags.missingAPIKey).toBe(true);
    expect(flags.modelsReady).toBe(false);
    expect(
      channelReadiness({
        channel: {
          id: 1,
          name: "demo",
          base_url: "",
          models_csv: "",
          group_name: "default",
          priority: 0,
          weight: 100,
          status: "enabled",
          created_at: "",
          updated_at: "",
        },
        checkin_enabled: false,
        has_user_credential: true,
        has_platform_user_id: false,
        has_api_key: false,
        site_usable: true,
        credential_usable: true,
        model_count: 0,
        discovered_model_count: 0,
        last_latency_ms: 0,
        route_count: 0,
        enabled_member_count: 0,
        cooling_member_count: 0,
        failure_count: 0,
        checkin_supported: true,
        account_supported: true,
      }),
    ).toBe("missing_key");
  });

  it("flags missing API key regardless of access token state", () => {
    const base: ChannelOverview = {
      channel: {
        id: 9,
        name: "demo",
        base_url: "",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: true,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: false,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_latency_ms: 0,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    // Missing API key is independent of token probe state.
    expect(capabilityFlags({ ...base }).missingAPIKey).toBe(true);
    expect(capabilityFlags({ ...base, last_probe_ok: false }).missingAPIKey).toBe(true);
    expect(capabilityFlags({ ...base, last_probe_ok: true }).missingAPIKey).toBe(true);
    // Without a user credential there is no token state at all.
    expect(capabilityFlags({ ...base, has_user_credential: false }).missingAPIKey).toBe(true);
  });

  it("flags access token problems only when a token exists and its probe failed", () => {
    const base: ChannelOverview = {
      channel: {
        id: 10,
        name: "demo",
        base_url: "",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: true,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 3,
      discovered_model_count: 5,
      last_latency_ms: 0,
      route_count: 1,
      enabled_member_count: 1,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    // Never probed → no verdict.
    expect(capabilityFlags({ ...base }).tokenProblem).toBe(false);
    // Account probe passed → token fine.
    expect(capabilityFlags({ ...base, last_account_probe_ok: true }).tokenProblem).toBe(false);
    // Account probe failed → token is the problem.
    expect(
      capabilityFlags({
        ...base,
        last_account_probe_at: "2026-08-02T00:00:00Z",
        last_account_probe_ok: false,
      }).tokenProblem,
    ).toBe(true);
    // Account probe failure without a timestamp is "never checked", not "failed".
    expect(capabilityFlags({ ...base, last_account_probe_ok: false }).tokenProblem).toBe(false);
    // A failed business probe (api_key chain) is not a token problem.
    expect(
      capabilityFlags({
        ...base,
        last_probe_at: "2026-08-02T00:00:00Z",
        last_probe_ok: false,
      }).tokenProblem,
    ).toBe(false);
    // No token stored → nothing to flag, even with a failed account probe.
    expect(
      capabilityFlags({
        ...base,
        has_user_credential: false,
        last_account_probe_at: "2026-08-02T00:00:00Z",
        last_account_probe_ok: false,
      }).tokenProblem,
    ).toBe(false);
  });

  it("marks check-in as needing user id when token exists without platform_user_id", () => {
    const flags = capabilityFlags({
      channel: {
        id: 3,
        name: "demo",
        base_url: "",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: true,
      has_user_credential: true,
      has_platform_user_id: false,
      has_api_key: false,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_latency_ms: 0,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    });
    expect(flags.checkinCapable).toBe(false);
    expect(flags.checkinNeedsUserID).toBe(true);
    expect(flags.checkinScheduled).toBe(false);
  });

  it("shows check-in schedule off when user token exists but checkin_enabled is false", () => {
    const flags = capabilityFlags({
      channel: {
        id: 2,
        name: "demo",
        base_url: "",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 3,
      discovered_model_count: 5,
      last_latency_ms: 10,
      route_count: 1,
      enabled_member_count: 1,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    });
    expect(flags.checkinCapable).toBe(true);
    expect(flags.checkinScheduled).toBe(false);
    expect(flags.checkinOff).toBe(true);
    expect(flags.missingAPIKey).toBe(false);
    expect(flags.noUserToken).toBe(false);
  });
});

describe("Channels create-key double-submit guard", () => {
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

  it("creates exactly one upstream key despite rapid repeated clicks", async () => {
    const overview = {
      channel: {
        id: 7,
        name: "newapi-demo",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: false,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: false,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    let createKeyCalls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse([overview]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/plugins/status" && method === "GET") {
          return jsonResponse([]);
        }
        if (/\/admin\/channels\/7\/account\/token-groups$/.test(path) && method === "GET") {
          return jsonResponse({ groups: ["default"] });
        }
        if (/\/admin\/channels\/7\/account\/create-key$/.test(path) && method === "POST") {
          createKeyCalls += 1;
          return jsonResponse({
            credential_id: 100 + createKeyCalls,
            name: "gateway-default",
            group: "default",
            category: "created",
            message: "ok",
          });
        }
        if (path === "/admin/channels" && method === "GET") {
          return jsonResponse([]);
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    await waitFor(async () => {
      const trigger = screen.getByRole("button", {
        name: /more actions/i,
      });
      trigger.click();
      await new Promise((resolve) => setTimeout(resolve, 0));
      const createItem = screen.getByRole("menuitem", {
        name: /create api key/i,
      });
      createItem.click();
    });

    const dialog = await screen.findByRole("dialog");
    const confirm = await within(dialog).findByRole("button", {
      name: /^create$/i,
    });
    // Rapid-fire the confirm button before React can re-render the disabled state.
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    fireEvent.click(confirm);

    await waitFor(() => expect(createKeyCalls).toBe(1));
    expect(createKeyCalls).toBe(1);
  });

  it("keeps upstream key creation available when the site already has keys", async () => {
    // A group-scoped upstream (New API) typically needs one key per
    // group; existing keys must not hide the create entry.
    const overview = {
      channel: {
        id: 7,
        name: "newapi-demo",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: false,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse([overview]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/plugins/status" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/channels" && method === "GET") {
          return jsonResponse([]);
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    await waitFor(async () => {
      const trigger = screen.getByRole("button", {
        name: /more actions/i,
      });
      trigger.click();
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(screen.getByRole("menuitem", { name: /create api key/i })).toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: /^edit/i })).not.toBeInTheDocument();
      expect(screen.queryByRole("menuitem", { name: /^disable/i })).not.toBeInTheDocument();
    });
    expect(screen.getByRole("button", { name: /^details:/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^edit:/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /^disable:/i })).toBeInTheDocument();
  });
});

describe("Channels edit dialog sync mode", () => {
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

  it("seeds the picker from the channel's saved sync mode", async () => {
    // Regression: the edit drawer once opened on the default mode instead of
    // the stored per-channel override.
    const overview = {
      channel: {
        id: 7,
        name: "manual-channel",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        model_sync_mode: "manual",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: false,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse([overview]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/plugins/status" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/channels" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/routes/overview" && method === "GET") {
          return jsonResponse([]);
        }
        if (path.startsWith("/admin/discovery/models")) {
          return jsonResponse([]);
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    expect(await screen.findByText("Sites")).toBeInTheDocument();

    await waitFor(async () => {
      screen.getByRole("button", { name: /^edit:/i }).click();
    });

    const dialog = await screen.findByRole("dialog");
    const manual = await within(dialog).findByRole("button", {
      name: "Pick on demand",
    });
    expect(manual).toHaveAttribute("aria-pressed", "true");
    expect(within(dialog).getByRole("button", { name: "Auto sync" })).toHaveAttribute(
      "aria-pressed",
      "false",
    );
  });

  it("sends model_sync_mode only when the operator changed it in the dialog", async () => {
    // Regression: the model-management drawer persists the sync mode with
    // an immediate PATCH; saving the still-open edit dialog used to stomp
    // that choice with the dialog's stale seeded value.
    const overview = {
      channel: {
        id: 7,
        name: "manual-channel",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        model_sync_mode: "manual",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: false,
      has_user_credential: true,
      has_platform_user_id: true,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
    };
    const putBodies: Record<string, unknown>[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/7" && method === "PUT") {
          putBodies.push(JSON.parse(String(init?.body ?? "{}")));
          // Fail the PUT so the dialog stays open for the second save.
          return jsonResponse({ error: "keep open" }, 500);
        }
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse([overview]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/plugins/status" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/channels" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/routes/overview" && method === "GET") {
          return jsonResponse([]);
        }
        if (path.startsWith("/admin/discovery/models")) {
          return jsonResponse([]);
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    expect(await screen.findByText("Sites")).toBeInTheDocument();

    await waitFor(async () => {
      screen.getByRole("button", { name: /^edit:/i }).click();
    });

    const dialog = await screen.findByRole("dialog");

    // Save untouched: the drawer's value must survive (field omitted).
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(putBodies.length).toBe(1));
    expect(putBodies[0]).not.toHaveProperty("model_sync_mode");

    // Change the picker explicitly: now the save carries it.
    fireEvent.click(within(dialog).getByRole("button", { name: "Auto sync" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(putBodies.length).toBe(2));
    expect(putBodies[1]).toHaveProperty("model_sync_mode", "auto");
  });
});

describe("Channels edit dialog user id", () => {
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

  /** Boots the connections page with one New-API channel and returns fetchers. */
  async function openEditDialog(options: {
    /** platform_user_id already stored on the user credential, if any. */
    storedUserID?: number;
    /** Whether a user credential row exists at all. */
    withUserCredential?: boolean;
    checkinEnabled?: boolean;
    storedMeta?: Record<string, unknown>;
    checkinSupported?: boolean;
    modelCount?: number;
  }) {
    const withUserCredential = options.withUserCredential ?? true;
    const overview = {
      channel: {
        id: 7,
        name: "new-api-channel",
        site_id: 3,
        type_hint: "new-api",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        model_sync_mode: "manual",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "access_token",
      checkin_enabled: options.checkinEnabled ?? false,
      has_user_credential: withUserCredential,
      has_platform_user_id: options.storedUserID != null,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: options.modelCount ?? 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: options.checkinSupported ?? true,
      account_supported: true,
    };
    const credentialBodies: Record<string, unknown>[] = [];
    const credentialPuts: { path: string; body: Record<string, unknown> }[] = [];
    const channelPuts: Record<string, unknown>[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          return jsonResponse([overview]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([
            {
              id: 3,
              name: "new-api-channel",
              base_url: "https://api.example.com",
              platform: "new-api",
              status: "enabled",
              created_at: "",
              updated_at: "",
            },
          ]);
        }
        if (path === "/admin/runtime-settings" && method === "GET") {
          return jsonResponse({ editable: { checkin_enabled: true, checkin_cron: "0 8 * * *" } });
        }
        if (path === "/admin/sites/3/credentials" && method === "GET") {
          return jsonResponse(
            withUserCredential
              ? [
                  {
                    id: 42,
                    site_id: 3,
                    kind: "access_token",
                    auth_mode: "access_token",
                    has_secret: true,
                    has_cookie: false,
                    status: "enabled",
                    checkin_enabled: options.checkinEnabled ?? false,
                    meta_json:
                      options.storedUserID != null || options.storedMeta
                        ? JSON.stringify({
                            ...options.storedMeta,
                            ...(options.storedUserID != null
                              ? { platform_user_id: options.storedUserID }
                              : {}),
                          })
                        : undefined,
                  },
                ]
              : [],
          );
        }
        if (path === "/admin/plugins/status" && method === "GET") {
          return jsonResponse([
            {
              id: "checkin",
              name: "Check-in",
              version: "1",
              kind: "addon",
              installed: true,
              enabled: true,
              can_toggle: true,
            },
          ]);
        }
        if (path === "/admin/channels" && method === "GET") {
          return jsonResponse([]);
        }
        if (path === "/admin/routes/overview" && method === "GET") {
          return jsonResponse([]);
        }
        if (path.startsWith("/admin/discovery/models")) {
          return jsonResponse([]);
        }
        if (path === "/admin/sites/3/credentials" && method === "POST") {
          credentialBodies.push(JSON.parse(String(init?.body ?? "{}")));
          return jsonResponse({ id: 43 }, 201);
        }
        if (path.startsWith("/admin/credentials/") && method === "PUT") {
          credentialPuts.push({
            path,
            body: JSON.parse(String(init?.body ?? "{}")),
          });
          return jsonResponse({ id: 42 });
        }
        if (path === "/admin/channels/7" && method === "PUT") {
          channelPuts.push(JSON.parse(String(init?.body ?? "{}")));
          return jsonResponse({ id: 7 });
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );

    renderChannels();
    expect(await screen.findByText("Sites")).toBeInTheDocument();

    await waitFor(async () => {
      screen.getByRole("button", { name: /^edit:/i }).click();
    });
    return {
      dialog: await screen.findByRole("dialog"),
      credentialBodies,
      credentialPuts,
      channelPuts,
    };
  }

  it("keeps check-in parameters out of the edit form", async () => {
    const { dialog } = await openEditDialog({ storedUserID: 1544 });
    expect(within(dialog).queryByLabelText("User ID")).toBeNull();
    expect(within(dialog).queryByText(/user id/i)).toBeNull();
    expect(within(dialog).queryByRole("heading", { name: "Check-in" })).toBeNull();
  });

  it("lets account-supported sites save a user token without check-in support", async () => {
    const { dialog, credentialPuts } = await openEditDialog({
      withUserCredential: true,
      checkinSupported: false,
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Account credential" }));
    const credentialDialog = await screen.findByRole("dialog", { name: "Account credential" });
    fireEvent.change(within(credentialDialog).getByLabelText("User access token"), {
      target: { value: "updated-account-token" },
    });
    fireEvent.click(within(credentialDialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(credentialPuts).toHaveLength(1));
    expect(credentialPuts[0]).toMatchObject({
      path: "/admin/credentials/42",
      body: { secret: "updated-account-token" },
    });
    expect(credentialPuts.some((request) => request.path.endsWith("/checkin"))).toBe(false);
  });

  it("keeps the account credential entry in the action menu with check-in support", async () => {
    const { dialog } = await openEditDialog({ checkinSupported: true, modelCount: 1 });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    expect(await screen.findByRole("menuitem", { name: "Account credential" })).toBeInTheDocument();
    expect(
      screen
        .getAllByRole("menuitem")
        .slice(0, 3)
        .map((item) => item.getAttribute("aria-label")),
    ).toEqual(["Open models", "Open logs", "Test connection"]);
    const menuNames = screen
      .getAllByRole("menuitem")
      .map((item) => item.getAttribute("aria-label"));
    expect(
      menuNames.filter((name) =>
        [
          "Account credential",
          "Check-in settings",
          "Check access token",
          "Create API key",
          "Duplicate channel",
        ].includes(name ?? ""),
      ),
    ).toEqual([
      "Account credential",
      "Check-in settings",
      "Check access token",
      "Create API key",
      "Duplicate channel",
    ]);
  });

  it("opens check-in settings from the action menu and preserves the enabled state", async () => {
    const { dialog, credentialPuts } = await openEditDialog({
      storedUserID: 1544,
      checkinEnabled: true,
      storedMeta: { checkin_path: "/api/user/checkin" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Check-in settings" }));

    const settingsDialog = await screen.findByRole("dialog", { name: "Check-in" });
    expect(within(settingsDialog).getByRole("button", { name: "Save" })).toBeInTheDocument();
    fireEvent.change(within(settingsDialog).getByLabelText("Check-in endpoint path"), {
      target: { value: "/api/user/sign_in" },
    });
    fireEvent.click(within(settingsDialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(credentialPuts).toHaveLength(1));
    expect(credentialPuts[0]?.path).toBe("/admin/credentials/42");
    expect(JSON.parse(String(credentialPuts[0]?.body.meta_json))).toMatchObject({
      platform_user_id: 1544,
      checkin_path: "/api/user/sign_in",
    });
    expect(credentialPuts.some((request) => request.path.endsWith("/checkin"))).toBe(false);
  });

  it("opens a separate parameter dialog and enables check-in after saving the missing id", async () => {
    const { dialog, credentialPuts } = await openEditDialog({ withUserCredential: true });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    const checkinToggle = screen.getByRole("button", {
      name: "Enable scheduled check-in: new-api-channel",
    });
    fireEvent.click(checkinToggle);
    const checkinDialog = await screen.findByRole("dialog", { name: "Check-in" });
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    expect(document.querySelector(".channel-inspector")).toBeNull();
    const field = within(checkinDialog).getByPlaceholderText("e.g. 1544");
    fireEvent.change(field, { target: { value: "2001" } });
    fireEvent.click(
      within(checkinDialog).getByRole("button", { name: "Enable scheduled check-in" }),
    );

    await waitFor(() => expect(credentialPuts).toHaveLength(2));
    expect(credentialPuts[0]?.path).toBe("/admin/credentials/42");
    expect(credentialPuts[0]?.body).toMatchObject({
      meta_json: JSON.stringify({ platform_user_id: 2001 }),
    });
    expect(credentialPuts[1]?.path).toBe("/admin/credentials/42/checkin");
    expect(credentialPuts[1]?.body).toMatchObject({ enabled: true });
  });

  it("closes the setup dialog without reopening or changing the schedule", async () => {
    const { dialog, credentialPuts } = await openEditDialog({ withUserCredential: true });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(
      screen.getByRole("button", { name: "Enable scheduled check-in: new-api-channel" }),
    );
    const checkinDialog = await screen.findByRole("dialog", { name: "Check-in" });
    fireEvent.click(within(checkinDialog).getByRole("button", { name: "Close" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(credentialPuts).toHaveLength(0);
  });

  it("saves a custom check-in path and method with the existing credential metadata", async () => {
    const { dialog, credentialPuts } = await openEditDialog({
      withUserCredential: true,
      storedMeta: { headers: { "new-api-user": "1544" } },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(
      screen.getByRole("button", { name: "Enable scheduled check-in: new-api-channel" }),
    );
    const checkinDialog = await screen.findByRole("dialog", { name: "Check-in" });
    fireEvent.change(within(checkinDialog).getByLabelText("Check-in endpoint path"), {
      target: { value: "/api/user/sign_in" },
    });
    fireEvent.click(within(checkinDialog).getByRole("button", { name: "Request method" }));
    fireEvent.click(await within(checkinDialog).findByRole("option", { name: "GET" }));
    fireEvent.change(within(checkinDialog).getByPlaceholderText("e.g. 1544"), {
      target: { value: "1544" },
    });
    fireEvent.click(
      within(checkinDialog).getByRole("button", { name: "Enable scheduled check-in" }),
    );

    await waitFor(() => expect(credentialPuts).toHaveLength(2));
    expect(JSON.parse(String(credentialPuts[0]?.body.meta_json))).toEqual({
      headers: { "new-api-user": "1544" },
      platform_user_id: 1544,
      checkin_path: "/api/user/sign_in",
      checkin_method: "GET",
    });
  });

  it("toggles scheduled check-in directly without opening the row details", async () => {
    const { dialog, credentialPuts } = await openEditDialog({ storedUserID: 1544 });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(
      screen.getByRole("button", { name: "Enable scheduled check-in: new-api-channel" }),
    );

    await waitFor(() =>
      expect(
        credentialPuts.some((request) => request.path === "/admin/credentials/42/checkin"),
      ).toBe(true),
    );
    expect(document.querySelector(".channel-inspector")).toBeNull();
  });

  it("disables configured check-in directly without opening the setup dialog", async () => {
    const { dialog, credentialPuts } = await openEditDialog({
      storedUserID: 1544,
      checkinEnabled: true,
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(
      screen.getByRole("button", { name: "Disable scheduled check-in: new-api-channel" }),
    );

    await waitFor(() =>
      expect(
        credentialPuts.some((request) => request.path === "/admin/credentials/42/checkin"),
      ).toBe(true),
    );
    expect(credentialPuts.at(-1)?.body).toMatchObject({ enabled: false });
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

describe("Channels cooldown freshness", () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.locale", "en");
    localStorage.setItem("balbo.admin-token", "test-token");
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("clears a cooling verdict without a page switch", async () => {
    // Regression: the page carried no refetch interval of its own, so a channel
    // leaving cooldown kept rendering "Degraded" (with the "route members are
    // cooling down" tooltip) until the operator navigated away and back, which
    // remounted the query observer and forced the refetch.
    vi.useFakeTimers();
    let cooling = true;
    const overview = () => ({
      channel: {
        id: 5,
        name: "cooling-channel",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: false,
      has_platform_user_id: false,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 1,
      discovered_model_count: 1,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 1,
      enabled_member_count: 1,
      cooling_member_count: cooling ? 1 : 0,
      failure_count: 0,
      checkin_supported: true,
      account_supported: true,
      health_state: cooling ? "degraded" : "healthy",
      health_reason: cooling ? "route_cooling" : "probe_ok",
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0] ?? "";
        switch (path) {
          case "/admin/channels/overview":
            return jsonResponse([overview()]);
          case "/admin/sites":
          case "/admin/channels":
          case "/admin/routes/overview":
          case "/admin/plugins/status":
            return jsonResponse([]);
          default:
            return jsonResponse({ error: `unexpected ${path}` }, 500);
        }
      }),
    );

    renderChannels();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.getByTestId("channel-health-badge")).toHaveTextContent("Degraded");

    // The backend now reports the cooldown as over; the page has to notice on
    // its own poll rather than on the next mount.
    cooling = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_100);
    });
    expect(screen.getByTestId("channel-health-badge")).toHaveTextContent("Healthy");
  });
});

describe("isCustomChannelType", () => {
  it("treats the Custom type and hand-typed ids as custom, named providers as not", () => {
    expect(isCustomChannelType("custom")).toBe(true);
    expect(isCustomChannelType("  Custom ")).toBe(true);
    expect(isCustomChannelType("my-bespoke-relay")).toBe(true);
    expect(isCustomChannelType("openai-compatible")).toBe(false);
    expect(isCustomChannelType("typesafe")).toBe(false);
    // An unset type is not an assertion of bespoke wiring.
    expect(isCustomChannelType("")).toBe(false);
  });
});

describe("Channels edit dialog endpoint mapping visibility", () => {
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

  function overviewFor(channel: Record<string, unknown>) {
    return {
      channel: {
        id: 11,
        name: "probe-channel",
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
        ...channel,
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: false,
      has_platform_user_id: false,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_probe_at: "2026-08-02T00:00:00Z",
      last_probe_ok: true,
      last_latency_ms: 5,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: false,
      account_supported: false,
    };
  }

  async function openEditAdvanced(
    channel: Record<string, unknown>,
    overviewPatch: Record<string, unknown> = {},
  ) {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0] ?? "";
        switch (path) {
          case "/admin/channels/overview":
            return jsonResponse([{ ...overviewFor(channel), ...overviewPatch }]);
          case "/admin/sites":
          case "/admin/channels":
          case "/admin/routes/overview":
          case "/admin/plugins/status":
            return jsonResponse([]);
          default:
            return jsonResponse({ error: `unexpected ${path}` }, 500);
        }
      }),
    );

    renderChannels();
    await screen.findByText("Sites");

    await waitFor(async () => {
      screen.getByRole("button", { name: /^edit:/i }).click();
    });

    const dialog = await screen.findByRole("dialog");
    // A channel that already carries advanced values opens the section on view,
    // so the toggle only exists in the collapsed state. Either way the helper's
    // contract is "the advanced block is open when this returns".
    const toggle = within(dialog).queryByRole("button", { name: /^Show advanced/ });
    if (toggle) fireEvent.click(toggle);
    return dialog;
  }

  it("does not expose the retired channel-level Responses-to-Chat setting", async () => {
    const dialog = await openEditAdvanced({
      type_hint: "new-api",
      models_csv: "model-a,model-b",
    });
    expect(
      within(dialog).queryByRole("textbox", { name: /Direct Chat models for Responses/i }),
    ).not.toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      const update = vi
        .mocked(fetch)
        .mock.calls.find(
          ([path, init]) => String(path) === "/admin/channels/11" && init?.method === "PUT",
        );
      expect(update).toBeDefined();
      expect(JSON.parse(String(update?.[1]?.body ?? "{}"))).not.toHaveProperty(
        "responses_to_chat_models",
      );
    });
  });

  it("stays out of the way for an ordinary provider with nothing mapped", async () => {
    // Regression: the panel used to render for every channel, so a plain
    // OpenAI-compatible row opened onto four JSON editors.
    const dialog = await openEditAdvanced({ type_hint: "openai-compatible" });
    // Proves the advanced block did open — the absence below is the gate, not a
    // missing click.
    expect(within(dialog).getByText("Payload rules (body rewrite)")).toBeInTheDocument();
    expect(
      within(dialog).queryByRole("heading", {
        name: "Custom endpoint and field mapping",
      }),
    ).toBeNull();
  });

  it("opens for a hand-wired Custom type", async () => {
    const dialog = await openEditAdvanced({ type_hint: "custom" });
    expect(
      within(dialog).getByRole("heading", {
        name: "Custom endpoint and field mapping",
      }),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("Not configured (plain passthrough)")).toBeInTheDocument();
  });

  it("keeps a mapping that already exists on the row visible and inspectable", async () => {
    // A provider profile applied at save (TypeSafe) or an endpoint split out of
    // a pasted URL leaves a mapping on a non-custom type. Hiding it would leave
    // the operator unable to read or clear it.
    const dialog = await openEditAdvanced({
      type_hint: "typesafe",
      upstream_request_map: '[{"from":"messages.0.content","to":"state"}]',
    });
    expect(
      within(dialog).getByRole("heading", {
        name: "Custom endpoint and field mapping",
      }),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("Configured: Request field map")).toBeInTheDocument();
  });

  it("hides the check-in block entirely for a provider with no check-in API", async () => {
    // It used to render for every channel — including site families that have no
    // check-in endpoint — where it showed a permanent "does not expose a check-in
    // API" note plus a Logs link in the middle of the form.
    const dialog = await openEditAdvanced({ type_hint: "openai-compatible" });
    // Proves the advanced block really did open, so the absence below is the
    // gate and not a missed click.
    expect(within(dialog).getByText("Payload rules (body rewrite)")).toBeInTheDocument();
    expect(within(dialog).queryByRole("heading", { name: "Check-in" })).toBeNull();
  });

  it("keeps scheduled check-in out of the edit form for a supported provider", async () => {
    const dialog = await openEditAdvanced({ type_hint: "new-api" }, { checkin_supported: true });
    const advanced = dialog.querySelector(".advanced-fields");
    expect(advanced).not.toBeNull();
    expect(within(advanced as HTMLElement).queryByRole("heading", { name: "Check-in" })).toBeNull();
  });
});

describe("Channels key-pool deep-link", () => {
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

  function overview(id: number, name: string, siteId: number) {
    return {
      channel: {
        id,
        name,
        site_id: siteId,
        credential_id: id * 10,
        base_url: `https://${name.toLowerCase()}.example.com`,
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        type_hint: "new-api",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: false,
      has_platform_user_id: false,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 23,
      discovered_model_count: 23,
      total_model_count: 39,
      enabled_model_count: 12,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: false,
      account_supported: true,
      last_error: "",
      last_checked_at: null,
      last_latency_ms: 0,
    };
  }

  function site(id: number, name: string) {
    return {
      id,
      name,
      base_url: `https://${name.toLowerCase()}.example.com`,
      platform: "new-api",
      status: "enabled",
      created_at: "",
      updated_at: "",
    };
  }

  function apiKey(id: number, siteId: number, name: string) {
    return {
      id,
      site_id: siteId,
      kind: "api_key",
      auth_mode: "access_token",
      has_secret: true,
      has_cookie: false,
      status: "enabled",
      checkin_enabled: false,
      meta_json: JSON.stringify({ name, group: "default" }),
      model_count: 3,
    };
  }

  function stubTwoSites(withModelSync = false) {
    const credentialFetches: string[] = [];
    const modelSyncCalls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0] ?? "";
        const method = (init?.method ?? "GET").toUpperCase();
        if (path === "/admin/channels/overview" && method === "GET") {
          // WONG sorts first: without ?id= the list opens on its row.
          return jsonResponse([overview(22, "WONG", 2), overview(21, "WorkBuddy", 1)]);
        }
        if (path === "/admin/sites" && method === "GET") {
          return jsonResponse([site(1, "WorkBuddy"), site(2, "WONG")]);
        }
        if (path === "/admin/sites/1/credentials" && method === "GET") {
          credentialFetches.push(path);
          if (withModelSync) {
            return jsonResponse([
              { ...apiKey(187, 1, "wb-key"), models: ["gpt-key-only"], model_count: 1 },
              {
                ...apiKey(188, 1, "gemini-key"),
                ...(modelSyncCalls.length
                  ? { models: ["gemini-key-only"], model_count: 1 }
                  : { model_count: -1 }),
              },
            ]);
          }
          return jsonResponse([apiKey(187, 1, "wb-key")]);
        }
        if (path === "/admin/sites/2/credentials" && method === "GET") {
          credentialFetches.push(path);
          return jsonResponse([apiKey(140, 2, "metapi")]);
        }
        if (path === "/admin/routes/overview" && method === "GET") {
          return jsonResponse([]);
        }
        if (withModelSync && path === "/admin/discovery/channels/21/refresh" && method === "POST") {
          modelSyncCalls.push(path);
          return jsonResponse({ channel_id: 21, models: ["gpt-key-only", "gemini-key-only"] });
        }
        if (path.startsWith("/admin/discovery/models")) {
          if (withModelSync)
            return jsonResponse([
              { id: 1, model_name: "gpt-key-only" },
              ...(modelSyncCalls.length ? [{ id: 2, model_name: "gemini-key-only" }] : []),
            ]);
          return jsonResponse([]);
        }
        return jsonResponse({ error: `unexpected ${method} ${path}` }, 500);
      }),
    );
    return { credentialFetches, modelSyncCalls };
  }

  it("opens model management from the row count and syncs just that site in place", async () => {
    const { modelSyncCalls } = stubTwoSites(true);
    renderChannelsAt("/");
    fireEvent.click(await screen.findByRole("button", { name: /Manage models for WorkBuddy/ }));

    const dialog = await screen.findByRole("dialog", { name: "Manage models for WorkBuddy" });
    const search = within(dialog).getByRole("searchbox");
    fireEvent.change(search, { target: { value: "key-only" } });
    const modelList = within(dialog.querySelector(".channel-model-list")!);
    expect(await modelList.findByText("gpt-key-only")).toBeInTheDocument();
    expect(modelList.queryByText("gemini-key-only")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Sync models" }));
    await waitFor(() =>
      expect(dialog.querySelector(".channel-model-list")?.textContent).toContain("gemini-key-only"),
    );
    expect(
      within(dialog.querySelector(".channel-model-list")!).getByText("gemini-key-only"),
    ).toBeInTheDocument();
    expect(within(dialog).getByText("WorkBuddy: fetched 2 models.")).toBeVisible();
    expect(modelSyncCalls).toEqual(["/admin/discovery/channels/21/refresh"]);

    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText("WorkBuddy: fetched 2 models.")).not.toBeInTheDocument();
  });

  it("shows enabled models instead of the adopted count in the site row", async () => {
    stubTwoSites();
    renderChannelsAt("/");
    const row = (await screen.findByText("WorkBuddy")).closest("tr");
    expect(row).not.toBeNull();
    expect(
      within(row as HTMLElement).getByRole("button", { name: /Manage models for WorkBuddy/ }),
    ).toHaveTextContent("12/39");
    expect(screen.getByText("Enabled / total models")).toHaveAttribute(
      "title",
      "The left number is currently enabled; the right is the channel model total. Click to manage models.",
    );
  });

  it("refreshes only the clicked balance, including zero, and keeps it after a failed retry", async () => {
    let finishProbe!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => {
      finishProbe = resolve;
    });
    const probes: string[] = [];
    const accounts = [
      { ...overview(21, "WorkBuddy", 1), has_user_credential: false, has_api_key: true },
      { ...overview(22, "Other", 2), has_api_key: false },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = String(input).split("?")[0];
        if (path === "/admin/channels/overview") return jsonResponse(accounts);
        if (path === "/admin/channels/account/finance")
          return jsonResponse({
            items: [
              {
                channel_id: 21,
                balance_known: false,
                api_key_quota: true,
                unlimited_quota: true,
                api_key_used_known: true,
                balance: 0,
                quota_used: 12424,
                quota_per_unit: 100,
                unit: { kind: "site_credit" },
                observed_at: "2026-11-29T00:00:00Z",
              },
            ],
          });
        if (init?.method === "POST") {
          probes.push(String(path));
          if (probes.length === 1) return pending;
          return jsonResponse({ error: "upstream_failure" }, 502);
        }
        return jsonResponse([]);
      }),
    );
    renderChannels();
    const button = await screen.findByRole("button", {
      name: /Refresh balance for WorkBuddy.*Unlimited/,
    });
    expect(button).toHaveTextContent("API key quota");
    expect(screen.queryByRole("button", { name: /Refresh balance for Other/ })).toBeNull();
    fireEvent.click(button);
    await waitFor(() => expect(button).toBeDisabled());
    expect(button).toHaveTextContent("Used 124.24");
    expect(screen.queryByRole("dialog")).toBeNull();
    finishProbe(
      jsonResponse({
        channel_id: 21,
        api_key_quota: true,
        quota: 0,
        used_quota: 25649,
        checked_at: "2026-11-30T00:00:00Z",
      }),
    );
    await within(button).findByText("0.00");
    expect(button).toHaveTextContent("Used 256.49");
    fireEvent.click(button);
    await waitFor(() => expect(probes).toEqual(Array(2).fill("/admin/channels/21/account/probe")));
    await waitFor(() => expect(button).toBeEnabled());
    expect(within(button).getByText("0.00")).toBeInTheDocument();
  });

  it("orders healthy sites first, newest first within each health state", async () => {
    const entries = [
      { ...overview(21, "New healthy", 1), health_state: "healthy" as const },
      { ...overview(22, "Old healthy", 2), health_state: "healthy" as const },
      { ...overview(23, "New unhealthy", 3), health_state: "unhealthy" as const },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0];
        if (path === "/admin/channels/overview")
          return jsonResponse([entries[1], entries[2], entries[0]]);
        if (path === "/admin/sites")
          return jsonResponse([
            { id: 1, created_at: "2026-12-01T00:00:00Z" },
            { id: 2, created_at: "2026-12-02T00:00:00Z" },
            { id: 3, created_at: "2026-12-03T00:00:00Z" },
          ]);
        return jsonResponse([]);
      }),
    );
    renderChannels();
    await waitFor(() => {
      const rows = document.querySelectorAll(".channels-directory tbody tr");
      expect(rows[0]).toHaveTextContent("Old healthy");
      expect(rows[1]).toHaveTextContent("New healthy");
      expect(rows[2]).toHaveTextContent("New unhealthy");
    });
  });

  it("opens details only from the details button, not a regular table cell", async () => {
    stubTwoSites();
    renderChannels();

    const row = await screen.findByText("WorkBuddy").then((name) => name.closest("tr")!);
    fireEvent.click(within(row).getByText("WorkBuddy"));
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(within(row).getByRole("button", { name: "Details: WorkBuddy" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  // The log chain's key hop links to /channels?keys=<channel>, and that channel
  // owns the pool it names. The drawer used to render whatever pool the LIST
  // selection pointed at, so a deep-link (which carries no ?id=) showed the
  // first row's keys under the linked channel's title.
  it("lists the deep-linked channel's pool, not the row the list happens to select", async () => {
    const { credentialFetches } = stubTwoSites();

    renderChannelsAt("/?keys=21");

    const drawer = await screen.findByRole("dialog");
    expect(
      within(drawer).getByRole("heading", { name: "API keys · WorkBuddy" }),
    ).toBeInTheDocument();
    expect(await within(drawer).findByText("wb-key")).toBeInTheDocument();
    expect(within(drawer).queryByText("metapi")).toBeNull();
    expect(credentialFetches).toEqual(["/admin/sites/1/credentials"]);
    // And the list behind the drawer names the same channel: the row the
    // drawer belongs to is the selected one, not the row auto-select landed on.
    const workBuddyRow = () =>
      Array.from(document.querySelectorAll(".channels-directory tr")).find((row) =>
        row.textContent?.includes("WorkBuddy"),
      );
    await waitFor(() => expect(workBuddyRow()).toHaveClass("is-selected"));
    expect(workBuddyRow()?.querySelector(".channel-model-count-pair")).toHaveTextContent("12/39");
  });

  it("keeps the second key separate before and after syncing models", async () => {
    const { credentialFetches, modelSyncCalls } = stubTwoSites(true);
    renderChannelsAt("/?keys=21");

    const drawer = within(await screen.findByRole("dialog"));
    const first = within((await drawer.findByText("wb-key")).closest("li")!);
    const second = within((await drawer.findByText("gemini-key")).closest("li")!);
    fireEvent.click(first.getByRole("button", { name: "Expand model allowlist" }));
    fireEvent.click(second.getByRole("button", { name: "Expand model allowlist" }));
    expect((await first.findAllByText("gpt-key-only")).length).toBeGreaterThan(0);
    expect(second.getByText(/No model record for this key/)).toBeInTheDocument();
    expect(second.queryByText("gpt-key-only")).toBeNull();

    fireEvent.click(drawer.getByRole("button", { name: "Sync models" }));

    expect((await second.findAllByText("gemini-key-only")).length).toBeGreaterThan(0);
    expect(second.queryByText("gpt-key-only")).toBeNull();
    expect(first.queryByText("gemini-key-only")).toBeNull();
    expect(modelSyncCalls).toEqual(["/admin/discovery/channels/21/refresh"]);
    expect(credentialFetches).toEqual(Array(2).fill("/admin/sites/1/credentials"));
  });

  // Selection lives in the tab (sessionStorage), so returning to the page must
  // land on the connection the operator was working on — not on the first row.
  it("restores the stored selection instead of always landing on the first row", async () => {
    stubTwoSites();
    sessionStorage.setItem("channels.selected", "21");

    renderChannelsAt("/");

    await screen.findByText("WorkBuddy");
    const workBuddyRow = () =>
      Array.from(document.querySelectorAll(".channels-directory tr")).find((row) =>
        row.textContent?.includes("WorkBuddy"),
      );
    await waitFor(() => expect(workBuddyRow()).toHaveClass("is-selected"));
  });

  it("remembers the selected row after refresh without reopening its details", async () => {
    stubTwoSites();

    const firstRender = renderChannelsAt("/");
    await screen.findByText("WorkBuddy");
    const workBuddyRow = () =>
      Array.from(document.querySelectorAll(".channels-directory tbody tr")).find((row) =>
        row.textContent?.includes("WorkBuddy"),
      );
    await waitFor(() =>
      expect(
        document.querySelector(".channels-directory tbody tr.is-selected"),
      ).toBeInTheDocument(),
    );
    expect(screen.getByTestId("current-search")).toBeEmptyDOMElement();

    fireEvent.click(screen.getByRole("button", { name: "Details: WorkBuddy" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(screen.getByTestId("current-search")).toBeEmptyDOMElement();
    firstRender.unmount();

    renderChannelsAt("/");
    await screen.findByText("WorkBuddy");
    await waitFor(() => expect(workBuddyRow()).toHaveClass("is-selected"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});

describe("Channels search reaches models", () => {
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

  function overviewNamed(id: number, name: string): Record<string, unknown> {
    return {
      channel: {
        id,
        name,
        base_url: "https://api.example.com",
        models_csv: "",
        group_name: "default",
        priority: 0,
        weight: 100,
        status: "enabled",
        created_at: "",
        updated_at: "",
      },
      credential_kind: "api_key",
      checkin_enabled: false,
      has_user_credential: false,
      has_platform_user_id: false,
      has_api_key: true,
      site_usable: true,
      credential_usable: true,
      model_count: 0,
      discovered_model_count: 0,
      last_latency_ms: 0,
      route_count: 0,
      enabled_member_count: 0,
      cooling_member_count: 0,
      failure_count: 0,
      checkin_supported: false,
      account_supported: false,
    };
  }

  it("lists name matches first, then the channels the term reached through a model", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0] ?? "";
        switch (path) {
          case "/admin/channels/overview":
            return jsonResponse([
              overviewNamed(1, "deepseek-official"),
              overviewNamed(2, "wong"),
              overviewNamed(3, "unrelated"),
            ]);
          case "/admin/discovery/model-channels":
            // The server answers the same way for the page and for a dialog:
            // here it is the model search's answer.
            return jsonResponse({
              items: [
                {
                  channel_id: 2,
                  channel_name: "wong",
                  source: "models_csv",
                  model: "deepseek-ai/deepseek-v4-flash",
                },
              ],
            });
          case "/admin/sites":
          case "/admin/channels":
          case "/admin/routes/overview":
          case "/admin/plugins/status":
            return jsonResponse([]);
          default:
            return jsonResponse({ error: `unexpected ${path}` }, 500);
        }
      }),
    );

    renderChannels();
    await screen.findByText("deepseek-official");

    fireEvent.change(screen.getByLabelText("Search names, addresses or models"), {
      target: { value: "deepseek" },
    });

    // The name match is the table's answer...
    await waitFor(() => expect(screen.queryByText("unrelated")).not.toBeInTheDocument());
    expect(screen.getByText("deepseek-official")).toBeInTheDocument();

    // ...and the model match is the section under it, naming the entry that
    // matched so the operator can see WHY that channel is there.
    expect(await screen.findByText(/1 more channels serve a model containing/)).toBeInTheDocument();
    expect(screen.getByText("matched deepseek-ai/deepseek-v4-flash")).toBeInTheDocument();
    expect(screen.getByText("wong")).toBeInTheDocument();
  });

  // The common case is that NOTHING is named after the model: the operator
  // searched a model family, not a connection. Showing "no connections yet"
  // over a list of channels that do serve it would be a lie.
  it("still answers when no channel name matches the term", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input).split("?")[0] ?? "";
        switch (path) {
          case "/admin/channels/overview":
            return jsonResponse([overviewNamed(1, "wong"), overviewNamed(2, "nl-relay")]);
          case "/admin/discovery/model-channels":
            return jsonResponse({
              items: [
                {
                  channel_id: 1,
                  channel_name: "wong",
                  source: "models_csv",
                  model: "deepseek-ai/deepseek-v4-flash",
                },
              ],
            });
          case "/admin/sites":
          case "/admin/channels":
          case "/admin/routes/overview":
          case "/admin/plugins/status":
            return jsonResponse([]);
          default:
            return jsonResponse({ error: `unexpected ${path}` }, 500);
        }
      }),
    );

    renderChannels();
    await screen.findByText("wong");
    fireEvent.change(screen.getByLabelText("Search names, addresses or models"), {
      target: { value: "deepseek" },
    });

    expect(await screen.findByText(/1 more channels serve a model containing/)).toBeInTheDocument();
    expect(screen.getByText("matched deepseek-ai/deepseek-v4-flash")).toBeInTheDocument();
    // Neither the empty-state hero nor a header row with nothing under it.
    expect(screen.queryByText("Add your first upstream connection")).not.toBeInTheDocument();
    expect(document.querySelector(".channels-directory thead")).toBeNull();
  });
});
