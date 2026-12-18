import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider, translate } from "../../i18n";
import { SessionProvider } from "../../session";
import { ToastProvider } from "../../toast";
import { AddChannelDialog } from "./AddChannelDialog";
import type { CreateConnectionInput } from "./helpers";

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

/** Answers the preview the way the backend does: one endpoint per channel type. */
function stubPreview(detectedFamily = "") {
  const calls: Array<{ url: string; type: string }> = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const raw = String(input);
      const path = raw.split("?")[0] ?? "";
      if (path === "/admin/endpoint-preview") {
        const type = new URL(raw, "http://localhost").searchParams.get("type") ?? "";
        calls.push({ url: raw, type });
        const anthropic = type === "anthropic";
        return jsonResponse({
          base_url: "https://api.deepseek.com/anthropic",
          protocol: anthropic ? "anthropic" : "openai",
          chat_url: anthropic
            ? "https://api.deepseek.com/anthropic/v1/messages"
            : "https://api.deepseek.com/anthropic/v1/chat/completions",
          models_url: "https://api.deepseek.com/anthropic/v1/models",
          surfaces: anthropic
            ? [{ downstream: ["chat", "responses"], mode: "translated" }]
            : [
                { downstream: ["responses"], mode: "native_fallback" },
                { downstream: ["messages"], mode: "translated" },
              ],
        });
      }
      if (path === "/admin/sites") return jsonResponse([]);
      if (path === "/admin/site-type") {
        return jsonResponse(detectedFamily ? { family: detectedFamily } : {});
      }
      if (path === "/admin/runtime-settings") {
        return jsonResponse({ editable: { default_model_sync_mode: "auto" } });
      }
      return jsonResponse({ error: `unexpected ${path}` }, 500);
    }),
  );
  return calls;
}

function renderDialog(props?: {
  existingGroups?: string[];
  onSave?: (value: CreateConnectionInput, options: { verify: boolean }) => void;
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider>
        <ToastProvider>
          <SessionProvider>
            <AddChannelDialog
              pending={false}
              error={null}
              existingGroups={props?.existingGroups}
              onClose={() => {}}
              onSave={props?.onSave ?? (() => {})}
            />
          </SessionProvider>
        </ToastProvider>
      </I18nProvider>
    </QueryClientProvider>,
  );
}

describe("AddChannelDialog endpoint preview", () => {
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

  it.each([
    [undefined, 5],
    ["", 5],
    ["0", 0],
    ["12", 12],
  ] as const)("saves the new site concurrency limit for input %s", async (input, limit) => {
    stubPreview();
    const onSave = vi.fn();
    renderDialog({ onSave });
    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: "Secret" }), {
      target: { value: "sk-test" },
    });
    if (input !== undefined) {
      fireEvent.click(screen.getByRole("button", { name: /^Show advanced/ }));
      const field = screen.getByRole("spinbutton", { name: /Max concurrent/ });
      expect(field).toHaveValue(5);
      fireEvent.change(field, { target: { value: input } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledOnce());
    expect(onSave.mock.calls[0]?.[0].advanced.max_concurrent).toBe(limit);
  });

  it("detects a provider from the base URL and keeps the type directly below it", async () => {
    stubPreview("deepseek");
    renderDialog();

    expect(screen.getByRole("button", { name: "Pick on demand" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    expect(screen.getByRole("button", { name: "Auto sync" })).toHaveAttribute(
      "aria-pressed",
      "false",
    );

    const baseUrl = screen.getByPlaceholderText("https://api.example.com");
    const baseUrlField = baseUrl.closest(".field");
    const typeButton = screen.getByRole("button", { name: "Type" });
    expect(baseUrlField?.compareDocumentPosition(typeButton) ?? 0).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );

    fireEvent.change(baseUrl, { target: { value: "https://api.deepseek.com/v1" } });
    fireEvent.blur(baseUrl);

    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Type" })).toHaveTextContent("DeepSeek"),
    );
  });

  it("does not let a delayed URL detection overwrite a manual type selection", async () => {
    let resolveDetection: (response: Response) => void = () => {};
    const delayedDetection = new Promise<Response>((resolve) => {
      resolveDetection = resolve;
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const raw = String(input);
        const path = raw.split("?")[0] ?? "";
        if (path === "/admin/site-type") return delayedDetection;
        if (path === "/admin/sites") return jsonResponse([]);
        if (path === "/admin/runtime-settings") {
          return jsonResponse({ editable: { default_model_sync_mode: "auto" } });
        }
        if (path === "/admin/endpoint-preview") {
          return jsonResponse({
            base_url: "https://api.example.com",
            protocol: "anthropic",
            chat_url: "https://api.example.com/v1/messages",
            models_url: "https://api.example.com/v1/models",
          });
        }
        return jsonResponse({ error: `unexpected ${path}` }, 500);
      }),
    );
    renderDialog();

    const baseUrl = screen.getByPlaceholderText("https://api.example.com");
    fireEvent.change(baseUrl, { target: { value: "https://api.example.com" } });
    fireEvent.blur(baseUrl);

    fireEvent.click(screen.getByRole("button", { name: "Type" }));
    fireEvent.click(await screen.findByRole("option", { name: "Anthropic (Claude Official)" }));
    act(() => resolveDetection(jsonResponse({ family: "deepseek" })));

    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Type" })).toHaveTextContent("Anthropic"),
    );
  });

  it("lets the operator choose an existing channel group", async () => {
    stubPreview();
    renderDialog({ existingGroups: ["paid", "internal", "paid"] });

    fireEvent.click(screen.getByRole("button", { name: "Channel group" }));
    fireEvent.click(await screen.findByRole("option", { name: "paid" }));

    expect(screen.getByRole("button", { name: "Channel group" })).toHaveTextContent("paid");
  });

  it("moves channels from a selected group to Default when deleting it", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const raw = String(input);
      const path = raw.split("?")[0] ?? "";
      if (path === "/admin/channel-groups") {
        return jsonResponse({ status: "deleted", group_name: "paid", channels_moved: 2 });
      }
      if (path === "/admin/sites") return jsonResponse([]);
      if (path === "/admin/runtime-settings") {
        return jsonResponse({ editable: { default_model_sync_mode: "auto" } });
      }
      if (path === "/admin/endpoint-preview") {
        return jsonResponse({
          base_url: "https://api.example.com",
          protocol: "openai",
          chat_url: "https://api.example.com/v1/chat/completions",
        });
      }
      return jsonResponse({ error: `unexpected ${path} ${init?.method ?? "GET"}` }, 500);
    });
    vi.stubGlobal("fetch", fetchMock);
    renderDialog({ existingGroups: ["paid"] });

    fireEvent.click(screen.getByRole("button", { name: "Channel group" }));
    fireEvent.click(await screen.findByRole("option", { name: "paid" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete “paid” group" }));

    const confirmation = screen.getByRole("dialog", { name: "Delete channel group" });
    expect(within(confirmation).getByText(/moves every channel in it to “Default”/)).toBeVisible();
    fireEvent.click(within(confirmation).getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(fetchMock).toHaveBeenCalledWith(
        "/admin/channel-groups?name=paid",
        expect.objectContaining({ method: "DELETE" }),
      ),
    );
    expect(screen.getByRole("button", { name: "Channel group" })).toHaveTextContent("default");
    expect(screen.queryByRole("button", { name: "Delete “paid” group" })).not.toBeInTheDocument();
  });

  it("keeps the group when the delete confirmation is canceled", async () => {
    stubPreview();
    renderDialog({ existingGroups: ["paid"] });

    fireEvent.click(screen.getByRole("button", { name: "Channel group" }));
    fireEvent.click(await screen.findByRole("option", { name: "paid" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete “paid” group" }));

    const confirmation = screen.getByRole("dialog", { name: "Delete channel group" });
    fireEvent.click(within(confirmation).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog", { name: "Delete channel group" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Channel group" })).toHaveTextContent("paid");
  });

  it("shows the default group in Chinese and submits its original identifier", async () => {
    localStorage.setItem("balbo.locale", "zh-CN");
    stubPreview();
    const onSave = vi.fn();
    renderDialog({ existingGroups: ["paid"], onSave });
    const group = screen.getByRole("button", { name: translate("zh-CN", "channels.group") });
    expect(group).toHaveTextContent("默认");
    fireEvent.click(group);
    expect(await screen.findByRole("option", { name: "paid" })).toBeInTheDocument();
    fireEvent.click(await screen.findByRole("option", { name: "默认" }));
    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    fireEvent.change(document.querySelector("textarea")!, {
      target: { value: "sk-test" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: translate("zh-CN", "channels.saveAndVerify") }),
    );
    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave.mock.calls[0]?.[0].group_name).toBe("default");
  });

  it("groups and localizes the site type options in Chinese", async () => {
    localStorage.setItem("balbo.locale", "zh-CN");
    stubPreview();
    renderDialog();

    fireEvent.click(screen.getByRole("button", { name: translate("zh-CN", "common.type") }));

    const groupLabels = Array.from(
      document.querySelectorAll(".searchable-select-group-label"),
      (element) => element.textContent,
    );
    expect(groupLabels).toEqual(["核心协议", "国内模型服务", "国际模型服务", "中转站", "其他"]);
    expect(await screen.findByRole("option", { name: "Anthropic（Claude 官方）" })).toBeVisible();
    expect(screen.getByRole("option", { name: "DeepSeek" })).toBeVisible();
    expect(screen.getByRole("option", { name: "自定义（端点映射）" })).toBeVisible();
  });

  it("lets the operator type a new channel group", async () => {
    stubPreview();
    const onSave = vi.fn();
    renderDialog({ existingGroups: ["paid"], onSave });

    fireEvent.click(screen.getByRole("button", { name: "Channel group" }));
    fireEvent.click(await screen.findByRole("option", { name: "Enter a new group…" }));
    fireEvent.change(screen.getByPlaceholderText("Enter group name"), {
      target: { value: "internal-team" },
    });
    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    fireEvent.change(document.querySelector("textarea")!, {
      target: { value: "sk-test" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));

    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave.mock.calls[0]?.[0].group_name).toBe("internal-team");
  });

  it("saves multiple keys as a primary key and additional pool keys without a sync action", async () => {
    stubPreview();
    const onSave = vi.fn();
    renderDialog({ onSave });

    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    fireEvent.change(document.querySelector("textarea")!, {
      target: { value: "sk-primary\nsk-secondary\nsk-tertiary" },
    });
    expect(screen.queryByRole("button", { name: /sync keys/i })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));

    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave.mock.calls[0]?.[0].secret).toBe("sk-primary");
    expect(onSave.mock.calls[0]?.[0].additionalSecrets).toEqual(["sk-secondary", "sk-tertiary"]);
    expect(onSave.mock.calls[0]?.[1]).toEqual({ verify: true });
  });

  it("fetches models with every key and merges duplicate model names", async () => {
    const previewSecrets: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const raw = String(input);
        const path = raw.split("?")[0] ?? "";
        if (path === "/admin/discovery/models-preview") {
          const body = JSON.parse(String(init?.body)) as { secret: string };
          previewSecrets.push(body.secret);
          return jsonResponse({
            adapter: "openai",
            models: body.secret === "sk-one" ? ["shared", "model-one"] : ["shared", "model-two"],
          });
        }
        if (path === "/admin/sites") return jsonResponse([]);
        if (path === "/admin/runtime-settings") {
          return jsonResponse({ editable: { default_model_sync_mode: "auto" } });
        }
        return jsonResponse({ error: `unexpected ${path}` }, 500);
      }),
    );
    renderDialog();

    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://api.example.com" },
    });
    fireEvent.change(document.querySelector("textarea")!, {
      target: { value: "sk-one\nsk-two" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Fetch models" }));

    expect(await screen.findByText("3 models upstream")).toBeVisible();
    expect(previewSecrets).toEqual(["sk-one", "sk-two"]);
    expect(screen.getAllByText("shared")).toHaveLength(1);
  });

  it.each(["URL", "key", "type"])(
    "drops the old selection after changing the %s",
    async (field) => {
      vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
        String(input) === "/admin/discovery/models-preview"
          ? jsonResponse({ models: ["first-site-only"] })
          : jsonResponse([]),
      );
      const onSave = vi.fn();
      renderDialog({ onSave });
      const url = screen.getByPlaceholderText("https://api.example.com");
      const secret = document.querySelector("textarea")!;
      fireEvent.change(url, { target: { value: "https://a.example.com" } });
      fireEvent.change(secret, { target: { value: "test-only" } });
      fireEvent.click(screen.getByRole("button", { name: "Fetch models" }));
      fireEvent.click(await screen.findByText("first-site-only"));
      if (field === "URL") fireEvent.change(url, { target: { value: "https://b.example.com" } });
      if (field === "key") fireEvent.change(secret, { target: { value: "another-key" } });
      if (field === "type") {
        fireEvent.click(screen.getByRole("button", { name: "Type" }));
        fireEvent.click(await screen.findByRole("option", { name: "Anthropic (Claude Official)" }));
      }
      expect(screen.queryByText("first-site-only")).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));
      await waitFor(() => expect(onSave).toHaveBeenCalledOnce());
      expect(onSave.mock.calls[0]?.[0]).not.toHaveProperty("models_csv");
    },
  );

  it("ignores a late preview and stops processing the previous key pool", async () => {
    const seen: string[] = [];
    let complete!: (response: Response) => void;
    const late = new Promise<Response>((resolve) => {
      complete = resolve;
    });
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) !== "/admin/discovery/models-preview") return jsonResponse([]);
      const { secret } = JSON.parse(String(init?.body));
      seen.push(secret);
      return secret === "old" ? late : jsonResponse({ models: ["new-model"] });
    });
    const onSave = vi.fn();
    renderDialog({ onSave });
    fireEvent.change(screen.getByPlaceholderText("https://api.example.com"), {
      target: { value: "https://a.example.com" },
    });
    const secret = document.querySelector("textarea")!;
    fireEvent.change(secret, { target: { value: "old\nunused" } });
    fireEvent.click(screen.getByRole("button", { name: "Fetch models" }));
    await waitFor(() => expect(seen).toEqual(["old"]));
    fireEvent.change(secret, { target: { value: "new" } });
    fireEvent.click(screen.getByRole("button", { name: "Fetch models" }));
    fireEvent.click(await screen.findByText("new-model"));
    await act(async () => complete(jsonResponse({ models: ["old-model"] })));
    expect(seen).toEqual(["old", "new"]);
    expect(screen.queryByText("old-model")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save & verify" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledOnce());
    expect(onSave.mock.calls[0]?.[0]).toMatchObject({ secret: "new", models_csv: "new-model" });
  });

  // The upstream can speak one of three wire shapes, and the dialog has to answer
  // for the one the operator picked: an Anthropic channel posts to `/v1/messages`,
  // not to the OpenAI chat endpoint a type-blind preview would print. The type is
  // part of the question, so changing it must re-resolve the answer.
  it("re-resolves the endpoint when the channel type changes", async () => {
    const calls = stubPreview();
    renderDialog();

    const baseUrl = screen.getByPlaceholderText("https://api.example.com");
    fireEvent.change(baseUrl, { target: { value: "https://api.deepseek.com/anthropic" } });
    fireEvent.blur(baseUrl);

    await waitFor(() =>
      expect(
        screen.getByText(
          "Requests will go to: https://api.deepseek.com/anthropic/v1/chat/completions",
        ),
      ).toBeInTheDocument(),
    );
    expect(
      screen.getByText("Upstream protocol: OpenAI compatible (Bearer, chat completions)"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Model list: https://api.deepseek.com/anthropic/v1/models"),
    ).toBeInTheDocument();
    // "This upstream is OpenAI-shaped" does not answer for a Responses or Claude
    // client; those two rows are the difference between the three protocols.
    expect(
      screen.getByText(
        "Responses clients → sent in the native Responses shape first, rewritten to chat completions on 404/405",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Anthropic clients → rewritten to chat completions"),
    ).toBeInTheDocument();

    // The field's own label names the trigger ("Type"), not its current value.
    fireEvent.click(screen.getByRole("button", { name: "Type" }));
    fireEvent.click(screen.getByRole("option", { name: "Anthropic (Claude Official)" }));

    await waitFor(() =>
      expect(
        screen.getByText("Requests will go to: https://api.deepseek.com/anthropic/v1/messages"),
      ).toBeInTheDocument(),
    );
    expect(
      screen.getByText("Upstream protocol: Anthropic Messages (x-api-key)"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Chat / Responses clients → rewritten to Anthropic Messages"),
    ).toBeInTheDocument();
    expect(calls.at(-1)?.type).toBe("anthropic");
  });
});
