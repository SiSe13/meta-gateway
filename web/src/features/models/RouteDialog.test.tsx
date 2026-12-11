import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Route } from "../../api/types";
import { I18nProvider } from "../../i18n";
import { SessionProvider } from "../../session";
import { RouteDialog } from "./RouteDialog";
import { selectOption } from "../../test/selectOption";

function renderDialog(
  value: Partial<Route>,
  options: { stickyGlobalDefault?: boolean | null } = {},
) {
  const saved: Array<Record<string, unknown>> = [];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <SessionProvider>
          <RouteDialog
            value={value}
            members={[]}
            pending={false}
            error={null}
            stickyGlobalDefault={options.stickyGlobalDefault}
            onClose={() => {}}
            onSave={(next) => saved.push(next as Record<string, unknown>)}
          />
        </SessionProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
  showModelLevelSettings();
  return { saved };
}

// The affinity control lives behind the "model-level settings" fold, like every
// other override this dialog exposes, so every case has to open it first.
function showModelLevelSettings() {
  fireEvent.click(screen.getByRole("button", { name: "Show model-level settings" }));
}

// Several selects in this dialog offer an "Inherit" option, so the option text
// alone cannot identify the affinity field — walk down from its own label.
function stickySelect(): HTMLButtonElement {
  const label = screen.getByText("Sticky session").closest("label");
  const select = label?.querySelector<HTMLButtonElement>(".searchable-select-trigger");
  if (!select) throw new Error("sticky session field not rendered");
  return select;
}

// 直接读取当前字段的选中标签，避免与其他字段的“继承”选项混淆。
function inheritLabel(): string {
  return stickySelect().textContent ?? "";
}

function save() {
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
}

describe("route-level session affinity", () => {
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

  // Affinity is a per-model trade-off, so the dialog has to expose the
  // three-state override rather than only a global switch.
  it("maps on, off and inherit onto the tri-state field", async () => {
    const { saved } = renderDialog({ id: 1, model_pattern: "unified" });
    const select = stickySelect();

    await selectOption(select, "Enabled");
    save();
    expect(saved[0]?.sticky_session).toBe(true);

    await selectOption(select, "Disabled");
    save();
    expect(saved[1]?.sticky_session).toBe(false);

    // Back to inherit: null is what the backend reads as "follow the global
    // setting", and omitting the key would be a different statement on a
    // full-replacement PUT.
    await selectOption(select, "Inherit");
    save();
    expect(saved[2]?.sticky_session).toBeNull();
  });

  it("starts on inherit when the route carries no override", async () => {
    renderDialog({ id: 1, model_pattern: "unified" });
    expect(stickySelect()).toHaveTextContent("Inherit");
  });

  // "Inherit" is only useful if the operator can see what is being inherited;
  // the global switch may well be off, in which case inheriting means off.
  it("names the state the inherited option resolves to", async () => {
    renderDialog({ id: 1, model_pattern: "unified" }, { stickyGlobalDefault: false });
    expect(inheritLabel()).toBe("Inherit (Disabled)");
  });

  it("names the enabled default too", async () => {
    renderDialog({ id: 1, model_pattern: "unified" }, { stickyGlobalDefault: true });
    expect(inheritLabel()).toBe("Inherit (Enabled)");
  });

  it("falls back to a bare inherit while the global setting loads", async () => {
    renderDialog({ id: 1, model_pattern: "unified" }, { stickyGlobalDefault: null });
    expect(inheritLabel()).toBe("Inherit");
  });

  it("waits for current matches and prevents an accidental empty auto-match", async () => {
    let resolveMatches!: (response: Response) => void;
    const pendingMatches = new Promise<Response>((resolve) => {
      resolveMatches = resolve;
    });
    const fetchMock = vi.fn((_input: RequestInfo | URL) => pendingMatches);
    vi.stubGlobal("fetch", fetchMock);

    const { saved } = renderDialog({ model_pattern: "  model-x  " });
    const saveButton = screen.getByRole("button", { name: "Save" });
    expect(saveButton).toBeDisabled();

    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));
    expect(String(fetchMock.mock.calls[0]?.[0])).toContain("model=model-x");
    resolveMatches(
      new Response(
        JSON.stringify({
          items: [
            {
              channel_id: 5,
              channel_name: "channel-a",
              model: "model-x",
              source: "models_csv",
            },
          ],
        }),
        { headers: { "Content-Type": "application/json" } },
      ),
    );

    await screen.findByText("channel-a");
    expect(saveButton).toBeEnabled();
    fireEvent.click(screen.getByText("channel-a").closest("label")!);
    expect(saveButton).toBeDisabled();
    expect(
      screen.getByText(
        "Select at least one channel; to create an empty route, turn off auto-match.",
      ),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByText("Auto-match channels serving this model").closest("label")!);
    expect(saveButton).toBeEnabled();
    save();
    expect(saved[0]?.model_pattern).toBe("model-x");
    expect(saved[0]?.auto_match_channel_ids).toBeUndefined();
  });
});
