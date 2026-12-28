import type { ProxyLog } from "../../api/types";

export function safeUpstreamUrl(value: string | undefined): string {
  if (!value) return "";
  try {
    const url = new URL(value);
    url.username = "";
    url.password = "";
    url.search = "";
    url.hash = "";
    return url.toString();
  } catch {
    return value.split(/[?#]/, 1)[0] ?? "";
  }
}

function valueOrDash(value: string | number | undefined): string | number {
  return value === undefined || value === "" ? "—" : value;
}

export function logTotalLatencyMs(log: ProxyLog): number {
  if (typeof log.elapsed_ms === "number" && log.elapsed_ms > 0) {
    return Math.max(0, log.elapsed_ms);
  }
  // Each hop is one serial upstream attempt. The final hop's latency is
  // completed after body delivery and includes its queue. Earlier hops retain
  // only their upstream time, so add their separately recorded queue time.
  if (typeof log.attempts_total_latency_ms === "number") {
    return Math.max(0, log.attempts_total_latency_ms);
  }
  if (!log.attempts?.length) return Math.max(0, log.latency_ms || 0);
  const hops = log.attempts;
  return hops.reduce(
    (total, hop) =>
      total +
      Math.max(0, hop.latency_ms || 0) +
      ("final" in hop && hop.final ? 0 : Math.max(0, hop.queue_ms || 0)),
    0,
  );
}

/** Returns queue time across all serial attempts in this request. */
export function logQueueMs(log: ProxyLog): number {
  if (typeof log.attempts_total_queue_ms === "number") {
    return Math.max(0, log.attempts_total_queue_ms);
  }
  const hops = log.attempts?.length ? log.attempts : [log];
  return hops.reduce((total, hop) => total + Math.max(0, hop.queue_ms || 0), 0);
}

/** A shareable incident summary. Deliberately excludes request bodies and identities. */
export function buildRequestDiagnostic(log: ProxyLog, noAlternativeCandidate = false): string {
  const hops = log.attempts?.length ? log.attempts : [log];
  const totalLatency = logTotalLatencyMs(log);
  const queueMs = logQueueMs(log);
  const lines = [
    "# Balbo request diagnostics",
    `- Request ID: ${valueOrDash(log.request_id)}`,
    `- Time (UTC): ${valueOrDash(log.created_at)}`,
    `- Result: HTTP ${log.status}`,
    ...(log.stream && log.completion_outcome
      ? [`- Stream completion: ${log.completion_outcome}`]
      : []),
    `- Model: ${valueOrDash(log.model)}`,
    `- Client API: ${valueOrDash(log.path)}`,
    `- Stream: ${log.stream ? "yes" : "no"}`,
    ...(noAlternativeCandidate ? [`- Routing: no other eligible candidate channel`] : []),
    `- Total latency: ${totalLatency} ms`,
    ...(queueMs ? [`- Local concurrency queue: ${queueMs} ms`] : []),
    "",
    "## Upstream attempts",
  ];

  for (const [index, hop] of hops.entries()) {
    const url = safeUpstreamUrl(hop.upstream_url);
    const final = "final" in hop && hop.final;
    lines.push(
      `- ${index + 1}. channel ${hop.channel_id} · ${valueOrDash(hop.upstream_protocol)} · HTTP ${hop.status} · ${hop.latency_ms} ms${final ? " · final" : ""}`,
    );
    if (hop.upstream_model && hop.upstream_model !== hop.model) {
      lines.push(`  - Upstream model: ${hop.upstream_model}`);
    }
    if (url) lines.push(`  - Upstream URL: ${url}`);
    if (hop.error_brief) lines.push(`  - Error type: ${hop.error_brief}`);
    if (hop.error_detail) lines.push(`  - Error: ${hop.error_detail}`);
  }

  if (log.upstream_request_id) {
    lines.push("", `- Upstream request ID: ${log.upstream_request_id}`);
  }
  lines.push(
    "",
    "> Request/response bodies, credentials, client IP, User-Agent, session IDs, and key identifiers are omitted.",
  );
  return lines.join("\n");
}
