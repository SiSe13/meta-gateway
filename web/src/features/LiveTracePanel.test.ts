import { expect, it } from "vitest";
import type { LiveTraceRequest } from "../api/types";
import { mergeLiveFrames } from "./LiveTracePanel";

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
