import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetConsoleStore } from "../../lib/consoleStore";
import {
  loadImageForm,
  loadPlayground,
  loadRuns,
  saveImageForm,
  savePlayground,
  saveRuns,
  type WorkbenchRun,
} from "./workbenchState";

const legacyKeys = [
  "meta-gateway.state.workbench.runs",
  "meta-gateway.state.workbench.image-form",
  "meta-gateway.state.workbench.playground",
];

function run(id: string, prompt: string): WorkbenchRun {
  return {
    id,
    at: "2026-01-01T00:00:00.000Z",
    model: "gpt-image-2",
    status: 200,
    latencyMs: 10,
    endpoint: "images/generations",
    format: "json",
    prompt,
    mode: "generate",
    images: [{ data_url: `data:image/png;base64,${id}` }],
  };
}

function playground(content: string) {
  return {
    model: "gpt-5.1",
    memberId: 0,
    system: content,
    maxTokens: 4096,
    temperature: 0.7,
    temperatureOn: true,
    topP: 1,
    topPOn: false,
    stream: true,
    turns: [
      {
        key: content,
        role: "assistant" as const,
        content,
        reasoning: "",
        status: "complete" as const,
        at: "2026-01-01T00:00:00.000Z",
      },
    ],
  };
}

describe("workbench state identity scope", () => {
  beforeEach(() => {
    localStorage.clear();
    resetConsoleStore();
    vi.stubGlobal("indexedDB", undefined);
  });

  afterEach(() => {
    resetConsoleStore();
    vi.unstubAllGlobals();
  });

  it("discards ownerless legacy history instead of assigning it to the first account", async () => {
    for (const key of legacyKeys) localStorage.setItem(key, '{"private":"old account"}');

    expect(await loadPlayground("team-user:8")).toBeNull();
    for (const key of legacyKeys) expect(localStorage.getItem(key)).toBeNull();
    expect(await loadRuns("team-user:8")).toEqual([]);
    expect(await loadImageForm("team-user:8")).toBeNull();
  });

  it("keeps image history, image form, and playground transcripts separate per account", async () => {
    await saveRuns("team-user:7", [run("a-run", "account A image")]);
    await saveRuns("team-user:8", [run("b-run", "account B image")]);
    await saveImageForm("team-user:7", {
      model: "gpt-image-2",
      mode: "generate",
      size: "1024x1024",
      prompt: "account A prompt",
    });
    await saveImageForm("team-user:8", {
      model: "gpt-image-2",
      mode: "edit",
      size: "512x512",
      prompt: "account B prompt",
    });
    await savePlayground("team-user:7", playground("account A transcript"));
    await savePlayground("team-user:8", playground("account B transcript"));

    expect((await loadRuns("team-user:7")).map((item) => item.prompt)).toEqual(["account A image"]);
    expect((await loadRuns("team-user:8")).map((item) => item.prompt)).toEqual(["account B image"]);
    expect(await loadImageForm("team-user:7")).toMatchObject({ prompt: "account A prompt" });
    expect(await loadImageForm("team-user:8")).toMatchObject({ prompt: "account B prompt" });
    expect((await loadPlayground("team-user:7"))?.turns[0]?.content).toBe("account A transcript");
    expect((await loadPlayground("team-user:8"))?.turns[0]?.content).toBe("account B transcript");
  });
});
