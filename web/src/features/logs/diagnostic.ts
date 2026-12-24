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
  const hops = log.attempts?.length ? log.attempts : [log];
  return hops.reduce((total, hop) => total + Math.max(0, hop.latency_ms || 0), 0);
}

/** A shareable incident summary. Deliberately excludes request bodies and identities. */
export function buildRequestDiagnostic(log: ProxyLog, noAlternativeCandidate = false): string {
  const hops = log.attempts?.length ? log.attempts : [log];
  const totalLatency = logTotalLatencyMs(log);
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
