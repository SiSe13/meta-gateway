import { expect, it } from "vitest";
import type { LiveTraceRequest } from "../api/types";
import { consumeLiveTraceChunk, mergeLiveFrames } from "./LiveTracePanel";

function makeFrame(requestId: string, status: LiveTraceRequest["status"]): LiveTraceRequest {
  return {
    request_id: requestId,
    status,
    started_at: new Date(1000).toISOString(),
    duration_ms: status === "running" ? 1 : 10,
    round: 1,
    model: "m",
    protocol: "chat",
  };
}

it("retains the latest completion and ongoing requests when the history is full", () => {
  const make = (id: number, status: LiveTraceRequest["status"]): LiveTraceRequest => ({
    request_id: String(id),
    status,
    started_at: new Date(1000 + id).toISOString(),
    duration_ms: 1,
    round: 1,
    model: "m",
    protocol: "chat",
  });
  const previous = Array.from({ length: 40 }, (_, i) => make(i, "success"));
  previous.push(make(-1, "running"));
  const next = mergeLiveFrames(previous, [make(40, "running"), make(40, "failed")]);
  expect(next).toHaveLength(41);
  expect(next[0]).toMatchObject({ request_id: "40", status: "failed" });
  expect(next.some((r) => r.request_id === "0")).toBe(false);
  expect(next.some((r) => r.request_id === "-1")).toBe(true);
});

it("does not let a late running update reopen a settled request", () => {
  const settled = makeFrame("request-1", "success");
  const next = mergeLiveFrames([settled], [makeFrame("request-1", "running")]);
  expect(next).toEqual([settled]);
});

it("parses CRLF events split across chunks without retaining completed data", () => {
  const frame = makeFrame("request-1", "running");
  const event = `event: request\r\ndata: ${JSON.stringify(frame)}\r\n\r\n`;
  const splitAt = event.length - 2;
  const first = consumeLiveTraceChunk("", event.slice(0, splitAt));
  expect(first.frames).toEqual([]);
  expect(first.pending).toBe(event.slice(0, splitAt));

  const second = consumeLiveTraceChunk(first.pending, event.slice(splitAt));
  expect(second.frames).toEqual([frame]);
  expect(second.pending).toBe("");
  expect(second.droppingOversizedEvent).toBe(false);
});

it("drops oversized incomplete events and resumes at the next SSE boundary", () => {
  const oversized = `event: request\ndata: ${"x".repeat(65 * 1024)}\r\n\r`;
  const first = consumeLiveTraceChunk("", oversized);
  expect(first.pending.length).toBeLessThanOrEqual(3);
  expect(first.droppingOversizedEvent).toBe(true);

  const frame = makeFrame("request-2", "running");
  const next = consumeLiveTraceChunk(
    first.pending,
    `\n\n event: ignored\ndata: {}\n\nevent: request\ndata: ${JSON.stringify(frame)}\n\n`,
    first.droppingOversizedEvent,
  );
  expect(next.frames).toEqual([frame]);
  expect(next.pending).toBe("");
  expect(next.droppingOversizedEvent).toBe(false);
});
