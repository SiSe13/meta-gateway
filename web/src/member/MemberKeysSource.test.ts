import { afterEach, expect, it, vi } from "vitest";
import { memberKeysSource } from "./MemberKeysSource";
import type { UsageSummary } from "../api/types";

afterEach(() => vi.unstubAllGlobals());

it("uses the account aggregate, preserving totals beyond 500 requests and ledger cost", async () => {
  const summary: UsageSummary = {
    request_count: 1200,
    prompt_tokens: 6000,
    completion_tokens: 4000,
    total_tokens: 10000,
    cost: 25,
  };
  const fetcher = vi.fn(
    async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(JSON.stringify(summary)),
  );
  vi.stubGlobal("fetch", fetcher);
  const signal = new AbortController().signal;
  expect(await memberKeysSource.usageSummary(signal)).toEqual(summary);
  expect(fetcher).toHaveBeenCalledTimes(1);
  expect(fetcher.mock.calls[0]?.[0]).toBe("/me/usage/summary");
  expect(fetcher.mock.calls[0]?.[1]?.signal).toBe(signal);
});

it("does not turn aggregate failures into zero usage", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response('{"error":"unavailable"}', { status: 503 })),
  );
  await expect(memberKeysSource.usageSummary()).rejects.toMatchObject({ status: 503 });
});

it("preserves cancellation instead of reporting a zero summary", async () => {
  const controller = new AbortController();
  controller.abort();
  const aborted = new DOMException("Cancelled", "AbortError");
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      throw aborted;
    }),
  );
  await expect(memberKeysSource.usageSummary(controller.signal)).rejects.toBe(aborted);
});

it("round-trips personal key plans without dropping an explicit unbind", async () => {
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input);
    const method = (init?.method ?? "GET").toUpperCase();
    if (path === "/me/keys" && method === "GET") {
      return new Response(
        JSON.stringify([
          {
            id: 8,
            name: "pinned",
            enabled: true,
            hint: "abcd",
            models: "",
            expires_at: "",
            allowed_ips: "",
            plan_id: 23,
            created_at: "2026-12-01",
          },
        ]),
      );
    }
    if (path === "/me/plans") {
      return new Response(
        JSON.stringify([{ id: 23, name: "Research", default: false, routes: {} }]),
      );
    }
    if (path === "/me/keys" && method === "POST") {
      return new Response(JSON.stringify({ id: 9, token: "secret-token" }));
    }
    if (path === "/me/keys/8" && method === "PATCH") {
      return new Response(JSON.stringify({ ok: true }));
    }
    return new Response('{"error":"unexpected request"}', { status: 500 });
  });
  vi.stubGlobal("fetch", fetcher);

  expect((await memberKeysSource.keys())[0]?.plan_id).toBe(23);
  expect(await memberKeysSource.routePlans?.()).toEqual([
    { id: 23, name: "Research", default: false, routes: {} },
  ]);
  await memberKeysSource.createKey?.({ name: "new", plan_id: 23 });
  await memberKeysSource.updateKey?.(8, { plan_id: 0 });

  const writes = fetcher.mock.calls.filter(([, init]) => init?.method);
  expect(JSON.parse(String(writes[0]?.[1]?.body))).toEqual({ name: "new", plan_id: 23 });
  expect(JSON.parse(String(writes[1]?.[1]?.body))).toEqual({ plan_id: 0 });
});
