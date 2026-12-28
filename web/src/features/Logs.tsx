import { Timer, Download, Info, ChevronRight, Copy, ShieldAlert } from "lucide-react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Input as HeroInput, Switch as HeroSwitch } from "@heroui/react";
import { Fragment, useMemo, useEffect, useState, type ReactNode } from "react";
import { Link, Navigate, useSearchParams } from "react-router-dom";
import { DiscoveryPanel } from "./ops";
import { api } from "../api/client";
import type {
  BillingEvidence,
  BillingExplanation,
  DecisionSnapshot,
  ProxyLog,
  ProxyLogAttempt,
} from "../api/types";
import { EmptyHero } from "../components/EmptyHero";
import { Drawer } from "../components/Drawer";
import { SearchableSelect, type SelectOption } from "../components/SearchableSelect";
import { ListShell } from "../components/ListShell";
import { PaginationBar } from "../components/PaginationBar";
import { EntityState } from "../components/EntityState";
import { TimeRangePicker, useUrlTimeRange } from "../components/TimeRangePicker";
import { categorizeError } from "../errorCatalog";
import { isTransportType } from "../lib/transportErrors";
import {
  Button,
  DataTable,
  ErrorState,
  InfoTip,
  Loading,
  Page,
  Panel,
  StatusBadge,
  formatDate,
} from "../components/ui";
import { useClientPagination } from "../hooks/useClientPagination";
import { useI18n } from "../i18n";
import { useSession } from "../session";
import {
  ADMIN_LOG_CAPS,
  MEMBER_LOG_CAPS,
  type LogsCapabilities,
  type LogsSource,
} from "./logs/LogsSource";
import { memberLogsSource } from "../member/MemberLogsSource";
import { accountRequest } from "../team/transport";
import type { Account } from "../team/types";
import { formatCost, formatSeconds, formatUnitPrice } from "../lib/format";
import { positiveId } from "../lib/positiveId";
import { downloadText, timestampedName, toCSV } from "../lib/csv";
import { LiveTracePanel } from "./LiveTracePanel";
import {
  buildRequestDiagnostic,
  logQueueMs,
  logTotalLatencyMs,
  safeUpstreamUrl,
} from "./logs/diagnostic";

/** Latency bucket labels mirror store.LatencyBucketBounds (ms upper bounds). */
const HISTOGRAM_LABELS = [
  "<0.25s",
  "0.5s",
  "1s",
  "2s",
  "3s",
  "5s",
  "8s",
  "13s",
  "21s",
  "34s",
  "34s+",
];

const REASONING_EFFORT_KEYS: Record<string, string> = {
  disabled: "logsPage.reasoning.disabled",
  none: "logsPage.reasoning.none",
  minimal: "logsPage.reasoning.minimal",
  low: "logsPage.reasoning.low",
  medium: "logsPage.reasoning.medium",
  high: "logsPage.reasoning.high",
  xhigh: "logsPage.reasoning.xhigh",
  max: "logsPage.reasoning.max",
};

function reasoningEffortLabel(value: string, t: (key: string) => string): string {
  const normalized = value.trim().toLowerCase();
  const key = REASONING_EFFORT_KEYS[normalized];
  return key ? `${t(key)} (${normalized})` : value;
}

function reasoningSummary(log: ProxyLog, t: (key: string) => string): string {
  const effort = log.reasoning_effort?.trim();
  const labels: string[] = [];
  if (effort) labels.push(reasoningEffortLabel(effort, t));
  if (log.reasoning_persistent) labels.push(`${t("logsPage.reasoning.persistent")} (persistent)`);
  return labels.join(" · ");
}

/** Buckets from index 6 up are >= 5s (the slow threshold). */
const HISTOGRAM_SLOW_FROM = 6;

/**
 * How many rows one query may pull. The list paginates in the browser, so this
 * is the window the operator can page through; 100 used to be the whole window,
 * which is not enough when one incident spans a few hundred requests.
 */
const LOG_LIMITS = [100, 200, 500] as const;

/**
 * Rows pulled for the distribution. An explicit window asks for a large sample
 * so a busy hour is not judged by its newest thousand requests; "all time"
 * stays small because it has no upper bound to narrow the scan.
 */
function histogramSample(bounded: boolean): number {
  return bounded ? 20000 : 1000;
}

// Routing decision audit view: fetched on demand when a log row expands.
// Each attempt row shows the snapshot of ITS OWN selection (matched by
// attempt number); requests whose snapshots predate per-attempt storage fall
// back to the latest one.
function DecisionSnapshotView({ requestId, attempt }: { requestId: string; attempt: number }) {
  const { client } = useSession();
  const service = api(client!);
  // 路由原因以原始码存储；这里按状态字典翻译，未知码保留原文。
  const { t, status } = useI18n();
  const snap = useQuery({
    queryKey: ["decision-snapshot", requestId, attempt],
    queryFn: ({ signal }) => service.decisionSnapshot(requestId, attempt, signal),
    retry: false,
  });
  if (snap.isLoading) {
    return <p className="log-decision-loading">{t("common.working")}</p>;
  }
  const payload = snap.data?.payload;
  if (!payload) {
    return <p className="log-decision-empty">{t("logsPage.decisionEmpty")}</p>;
  }
  const candidates = payload.candidates ?? [];
  const replayDecisions = payload.replay_decisions ?? [];
  const selectedID = snap.data?.selected_channel_id;
  // "Served by" must name the channel this attempt actually picked, not the
  // highest-priority eligible candidate.
  const selected = candidates.find((c) => c.candidate?.channel?.id === selectedID)?.candidate
    ?.channel?.name;
  return (
    <div className="log-decision">
      <div className="log-decision-head">
        <strong>{t("logsPage.decisionTitle")}</strong>
        {selected ? (
          <span>{t("logsPage.decisionSelected", { channel: selected })}</span>
        ) : (
          // The attempt's own record is the only authority here. Naming the
          // highest-priority eligible candidate instead would attribute the
          // request to a channel that never served it — and saying nothing
          // leaves the operator unable to tell "not recorded" from "the
          // panel failed to load".
          <span className="muted">{t("logsPage.decisionUnavailable")}</span>
        )}
        {payload.routing_mode ? <code>{status(payload.routing_mode)}</code> : null}
        {payload.sticky_hit ? (
          <span className="log-decision-sticky">{t("logsPage.decisionStickyHit")}</span>
        ) : null}
        {payload.sticky_reason ? (
          <span className="log-decision-sticky">
            {t("logsPage.decisionStickyMiss", {
              reason: payload.sticky_reason
                .split(",")
                .map((reason) => status(reason))
                .join(", "),
            })}
          </span>
        ) : null}
      </div>
      {replayDecisions.length > 0 ? (
        <ul className="log-decision-replay">
          {replayDecisions.map((decision, index) => {
            const reason = decision.reason_code || decision.error_class || decision.stage || "";
            const reasonKey = `logsPage.replayReason.${reason}`;
            const translatedReason = t(reasonKey);
            const canFailover = decision.allow_cross_channel_failover === true;
            const noAlternative = reason === "no_alternative_candidate";
            // 记录里只有一份选择和失败原因：即使策略允许重试，也不能显示
            // “会切换”，否则会掩盖当前路由没有第二个渠道的事实。
            const willFailover = canFailover && !noAlternative;
            return (
              <li key={index}>
                <strong>
                  {willFailover ? t("logsPage.replayWillFailover") : t("logsPage.replayStopped")}
                </strong>
                {reason ? (
                  <span>{translatedReason === reasonKey ? reason : translatedReason}</span>
                ) : null}
              </li>
            );
          })}
        </ul>
      ) : null}
      <ul className="log-decision-candidates">
        {candidates.map((candidate, index) => {
          const isPicked =
            candidate.candidate?.channel?.id != null &&
            candidate.candidate.channel.id === selectedID;
          const cooling = (candidate.reasons ?? []).includes("cooling_down");
          return (
            <li
              key={index}
              className={`${candidate.eligible ? "is-eligible" : "is-skipped"}${isPicked ? " is-picked" : ""}`}
            >
              <span className="log-decision-channel">
                {candidate.candidate?.channel?.name || t("common.unnamedChannel")}
              </span>
              {candidate.score != null && candidate.score > 0 ? (
                <code>{Math.round(candidate.score)}</code>
              ) : null}
              {candidate.eligible ? (
                <span className="log-decision-tag is-ok">{t("status.enabled")}</span>
              ) : (
                <span className={`log-decision-tag is-skip${cooling ? " is-cooling" : ""}`}>
                  {(candidate.reasons ?? []).map((reason) => status(reason)).join(", ") ||
                    t("logsPage.decisionSkipped")}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/** One hop of the chain; `to` turns the value into a link to its owner. */
function ChainStep({
  label,
  value,
  note,
  to,
}: {
  label: string;
  value: ReactNode;
  note?: ReactNode;
  to?: string;
}) {
  return (
    <div className="log-chain-step">
      <span className="log-chain-label">{label}</span>
      {to ? (
        <Link className="log-chain-value" to={to}>
          {value}
        </Link>
      ) : (
        <span className="log-chain-value">{value}</span>
      )}
      {note ? <span className="log-chain-note">{note}</span> : null}
    </div>
  );
}

/**
 * The client column names the caller. The family is used when the classifier
 * knows it — one scannable word per client — and the raw User-Agent when it does
 * not: "unknown" is the same answer for every caller nobody has taught the
 * list, while the string still says who called. The full string is the cell's
 * tooltip either way, so a versioned name is always one hover away. Rows written
 * before `client_ua` existed carry only the bucket.
 */
function clientLabel(log: ProxyLog): string {
  const family = log.client_family ?? "";
  if (family && family !== "unknown") return family;
  return log.client_ua || family || "";
}

function isCompactionRequest(path: string | undefined): boolean {
  const normalized = (path ?? "").split(/[?#]/, 1)[0]!.replace(/\/+$/, "").toLowerCase();
  return normalized === "responses/compact" || normalized.endsWith("/responses/compact");
}

function formatLatency(ms: number): string {
  const seconds = Math.max(0, ms) / 1000;
  if (seconds < 60) return `${seconds.toFixed(1)}s`;
  const minutes = Math.floor(seconds / 60);
  const remainder = Math.floor(seconds % 60);
  if (minutes < 60) return `${minutes}m ${remainder}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

function latencyTone(ms: number): "" | "is-warn" | "is-slow" {
  if (ms >= 9000) return "is-slow";
  if (ms >= 5000) return "is-warn";
  return "";
}

function LatencyStack({ log }: { log: ProxyLog }) {
  const { t } = useI18n();
  const firstByte = log.stream && log.first_byte_ms ? log.first_byte_ms : 0;
  const total = logTotalLatencyMs(log);
  const firstByteTone = firstByte ? latencyTone(firstByte) : "";
  const totalTone = latencyTone(total);
  const stackClass = [
    "log-latency-stack",
    totalTone,
    firstByte ? "has-first-byte" : "no-first-byte",
    firstByteTone ? `first-byte-${firstByteTone}` : "",
  ]
    .filter(Boolean)
    .join(" ");
  const firstByteLineClass = ["log-latency-line", "is-first-byte", firstByteTone]
    .filter(Boolean)
    .join(" ");
  const totalLineClass = ["log-latency-line", "log-duration", totalTone].filter(Boolean).join(" ");
  return (
    <div className={stackClass} title={t("logsPage.durationHint")}>
      <span className={firstByteLineClass}>
        <span>{t("common.firstByte")}</span>
        <strong>{firstByte ? t("logsPage.seconds", { n: formatSeconds(firstByte) }) : "—"}</strong>
      </span>
      <span className={totalLineClass}>
        <span>{t("logsPage.durationTotal")}</span>
        <strong>{formatLatency(total)}</strong>
      </span>
      {logQueueMs(log) ? (
        <span className="log-latency-line is-queue">
          <span>{t("logsPage.durationQueue")}</span>
          <strong>{formatLatency(logQueueMs(log))}</strong>
        </span>
      ) : null}
      <span className="log-latency-line is-throughput">
        <span>{t("logsPage.outputTps")}</span>
        <strong>{log.tokens_per_second ? `${log.tokens_per_second.toFixed(1)} tok/s` : "—"}</strong>
      </span>
    </div>
  );
}

/**
 * The request chain, reconstructed after the fact: client token → ingress path
 * → route → channel → upstream URL. Navigable hops link to their owning pages,
 * while the channel stays descriptive so reading a log does not unexpectedly
 * open connection management.
 */
function LogChain({
  log,
  channelName,
  keyName,
}: {
  log: ProxyLog;
  channelName: Map<number, string>;
  keyName: Map<number, string>;
}) {
  const { t } = useI18n();
  const knownTokenName = log.downstream_key_id ? keyName.get(log.downstream_key_id) : undefined;
  const tokenLabel =
    knownTokenName || (log.downstream_key_id ? t("logsPage.filterMissingToken") : null);
  /**
   * The ingress note names the client. The raw User-Agent is preferred over the
   * family bucket: the bucket only names clients the classifier was taught
   * (everything else used to read "browser"), while the string always says who
   * called. Rows written before client_ua existed keep the bucket.
   */
  const ingressNote = [
    log.client_ua || log.client_family,
    log.stream ? t("logsPage.chainStream") : null,
  ]
    .filter(Boolean)
    .join(" · ");
  // proxy_logs.path stores the endpoint relative to the API root (the relay's
  // own name for it, e.g. "chat/completions"); the client's ingress path has
  // the /v1 prefix the relay is mounted under.
  const ingressPath = log.path ? (log.path.startsWith("/") ? log.path : `/v1/${log.path}`) : "—";
  // The upstream key is stored as an id (the secret itself never is), so the
  // display name comes from the server-side join. Rows written before that
  // column existed carry only the fingerprint — say so rather than show a
  // blank hop, which would read as "no key was used".
  const keyID = log.upstream_key_id ?? 0;
  const keyLabel = keyID
    ? log.upstream_key_name || t("channels.apiKeyUnnamed")
    : log.key_fingerprint || "—";
  const keyNote = !keyID && log.key_fingerprint ? t("logsPage.chainKeyFingerprintOnly") : undefined;
  const steps: Array<{
    label: string;
    value: ReactNode;
    note?: ReactNode;
    to?: string;
  }> = [
    {
      label: t("logsPage.token"),
      value: tokenLabel ?? t("logsPage.chainNoToken"),
      // The Keys page has no per-row detail view; its search box is the
      // only way to land on one token, so the hop links there by name.
      to: knownTokenName ? `/keys?search=${encodeURIComponent(knownTokenName)}` : undefined,
    },
    {
      label: t("logsPage.chainIngress"),
      value: <code>{ingressPath}</code>,
      note: ingressNote || undefined,
    },
    {
      label: t("common.route"),
      value: log.route_pattern || (log.route_id ? t("common.unnamedRoute") : "—"),
      to: log.route_id ? `/models?model=${encodeURIComponent(log.route_pattern ?? "")}` : undefined,
    },
    {
      label: t("common.channel"),
      value: channelName.get(log.channel_id) || t("common.unnamedChannel"),
    },
    {
      label: t("logsPage.chainKey"),
      value: keyLabel,
      note: keyNote,
      // Straight to the key list this name came from (?keys= opens that
      // channel's key drawer on the connections page).
      to: keyID ? `/channels?keys=${log.channel_id}` : undefined,
    },
    {
      label: t("logsPage.chainUpstream"),
      value: <code title={log.upstream_url || undefined}>{log.upstream_url || "—"}</code>,
      note:
        log.key_retries && log.key_retries > 0
          ? `${t("logsPage.chainAttempt", { n: log.attempt })} · ${t("logsPage.chainKeyRetry", {
              n: log.key_retries,
            })}`
          : t("logsPage.chainAttempt", { n: log.attempt }),
    },
  ];
  return (
    <div className="log-chain">
      <strong className="log-chain-head">{t("logsPage.chainTitle")}</strong>
      <div className="log-chain-steps">
        {steps.map((step, index) => (
          <Fragment key={step.label}>
            {index > 0 ? (
              <span className="log-chain-arrow" aria-hidden="true">
                →
              </span>
            ) : null}
            <ChainStep {...step} />
          </Fragment>
        ))}
      </div>
    </div>
  );
}

/**
 * Compact per-hop trail for a row that was retried: rendered under the channel
 * so the list answers "which channel/model did we try, in what order, and did
 * each one fail" without expanding the row. The row's channel cell keeps the
 * final hop; the trail covers the walk that got there.
 */
function FailoverTrail({
  attempts,
  channelName,
}: {
  attempts: ProxyLogAttempt[];
  channelName: Map<number, string>;
}) {
  const { t } = useI18n();
  const summary = attempts
    .map((hop) => {
      const label = channelName.get(hop.channel_id) || t("common.unnamedChannel");
      return hop.status >= 400 ? `${label} ${hop.status}` : label;
    })
    .join(" → ");
  return (
    <span className="log-failover" title={summary}>
      <span className="log-failover-count">
        {t("logsPage.failoverHops", { n: attempts.length })}
      </span>
      {attempts.map((hop, index) => {
        const label = channelName.get(hop.channel_id) || t("common.unnamedChannel");
        return (
          <Fragment key={hop.log_id}>
            {index > 0 ? (
              <span className="log-failover-arrow" aria-hidden="true">
                →
              </span>
            ) : null}
            <span
              className={`log-failover-hop${hop.status >= 400 ? " is-bad" : " is-ok"}`}
              title={
                isTransportType(hop.error_detail)
                  ? t(`ops.errorRules.type.${hop.error_detail}`)
                  : hop.error_detail || hop.error_brief || undefined
              }
            >
              <span className="log-failover-channel">{label}</span>
              {hop.status >= 400 ? <span className="log-failover-code">{hop.status}</span> : null}
            </span>
          </Fragment>
        );
      })}
    </span>
  );
}

/**
 * The expanded version of the trail: every hop in walk order with the error it
 * actually returned. This is the "one log record" requirement's substance — the
 * row above only names the stops, and debugging needs what each stop said.
 */
function FailoverDetail({
  attempts,
  truncated,
  channelName,
}: {
  attempts: ProxyLogAttempt[];
  truncated?: boolean;
  channelName: Map<number, string>;
}) {
  const { t } = useI18n();
  return (
    <div className="log-failover-detail">
      <div className="log-error-detail-head">
        <strong>{t("logsPage.failoverTitle")}</strong>
        <code>{t("logsPage.failoverCount", { n: attempts.length })}</code>
      </div>
      <ol className="log-failover-list">
        {attempts.map((hop, index) => {
          const label = channelName.get(hop.channel_id) || t("common.unnamedChannel");
          const failed = hop.status >= 400;
          return (
            <li key={hop.log_id} className={failed ? "is-bad" : "is-ok"}>
              <div className="log-failover-hop-head">
                <span className="log-failover-index">
                  {t("logsPage.failoverHop", { n: index + 1 })}
                </span>
                <span>{label}</span>
                {hop.upstream_model && hop.upstream_model !== hop.model ? (
                  <code className="log-failover-model">{hop.upstream_model}</code>
                ) : null}
                <StatusBadge value={failed ? "failed" : String(hop.status)} />
                {hop.final ? (
                  <span className="log-failover-final">
                    {t(failed ? "logsPage.failoverLastAttempt" : "logsPage.failoverFinal")}
                  </span>
                ) : null}
                <span className="log-failover-latency">
                  {t("logsPage.seconds", { n: formatSeconds(hop.latency_ms) })}
                </span>
              </div>
              {hop.error_detail ? (
                <pre className="log-failover-error">
                  {isTransportType(hop.error_detail)
                    ? t(`ops.errorRules.type.${hop.error_detail}`)
                    : hop.error_detail}
                </pre>
              ) : hop.error_brief ? (
                <code className="log-failover-error-brief">
                  {t(`logsPage.errorClass.${categorizeError(hop.error_brief).class}`)}
                </code>
              ) : null}
            </li>
          );
        })}
      </ol>
      {truncated ? (
        <small className="log-failover-truncated">{t("logsPage.failoverTruncated")}</small>
      ) : null}
    </div>
  );
}

/**
 * The billing snapshot behind a request's cost, decoded defensively. The stored
 * evidence is opaque JSON written by whatever relay version metered the call,
 * so only the known fields are read and an unrecognised snapshot is simply not
 * shown. The amount itself is the row's `cost`; this block answers "why".
 */
function billingEvidence(value: unknown): BillingEvidence | null {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return null;
  return value as BillingEvidence;
}

const BILLING_STATUS_KEYS: Record<string, string> = {
  settled: "logsPage.billing.status.settled",
  explicitly_free: "logsPage.billing.status.explicitlyFree",
  unpriced: "logsPage.billing.status.unpriced",
  price_missing: "logsPage.billing.status.priceMissing",
  usage_missing: "logsPage.billing.status.usageMissing",
  estimated: "logsPage.billing.status.estimated",
  legacy: "logsPage.billing.status.legacy",
  calculation_error: "logsPage.billing.status.calculationError",
};

const USAGE_SOURCE_KEYS: Record<string, string> = {
  upstream: "logsPage.billing.usage.upstream",
  estimated: "logsPage.billing.usage.estimated",
  missing: "logsPage.billing.usage.missing",
};

/**
 * A rate renders only when it is a real number: a missing or malformed rate is
 * left out, never shown as a zero price. The USD/1k dimensions are scaled to
 * /1M to match how providers quote; per_request is already per call.
 */
function pushRate(
  items: Array<{ label: string; value: ReactNode }>,
  label: string,
  value: number | undefined,
  scale: number,
) {
  if (typeof value !== "number" || !Number.isFinite(value)) return;
  items.push({ label, value: formatUnitPrice(value * scale) });
}

function BillingEntry({ explanation }: { explanation: BillingExplanation }) {
  const { t } = useI18n();
  const statusKey = BILLING_STATUS_KEYS[explanation.status];
  const items: Array<{ label: string; value: ReactNode }> = [
    {
      label: t("logsPage.billing.status"),
      value: statusKey ? t(statusKey) : explanation.status,
    },
  ];
  const evidence = billingEvidence(explanation.evidence);
  if (!evidence) {
    // A legacy row (predating rules) or one whose snapshot was unreadable. Say
    // so rather than printing nothing or the raw stored text.
    items.push({ label: t("logsPage.billing.snapshot"), value: t("logsPage.billing.noSnapshot") });
  } else {
    if (typeof evidence.owner === "string") {
      const owner = evidence.owner.startsWith("member:")
        ? t("billing.memberScope")
        : evidence.owner.startsWith("model:")
          ? evidence.owner.slice("model:".length)
          : evidence.owner;
      items.push({ label: t("logsPage.billing.owner"), value: <code>{owner}</code> });
    }
    if (typeof evidence.revision === "number") {
      items.push({ label: t("logsPage.billing.revision"), value: String(evidence.revision) });
    }
    if (typeof evidence.source === "string") {
      items.push({ label: t("logsPage.billing.source"), value: <code>{evidence.source}</code> });
    }
    if (typeof evidence.usage_source === "string") {
      const usageKey = USAGE_SOURCE_KEYS[evidence.usage_source];
      items.push({
        label: t("logsPage.billing.usageSource"),
        value: usageKey ? t(usageKey) : evidence.usage_source,
      });
    }
    if (
      typeof evidence.rates === "object" &&
      evidence.rates !== null &&
      !Array.isArray(evidence.rates)
    ) {
      pushRate(items, t("logsPage.billing.rate.input"), evidence.rates.input_per_1k, 1000);
      pushRate(items, t("logsPage.billing.rate.output"), evidence.rates.output_per_1k, 1000);
      pushRate(items, t("logsPage.billing.rate.cacheRead"), evidence.rates.cache_per_1k, 1000);
      pushRate(
        items,
        t("logsPage.billing.rate.cacheWrite"),
        evidence.rates.cache_write_per_1k,
        1000,
      );
      pushRate(items, t("logsPage.billing.rate.perRequest"), evidence.rates.per_request, 1);
      if (
        typeof evidence.rates.multiplier === "number" &&
        Number.isFinite(evidence.rates.multiplier)
      )
        items.push({
          label: t("logsPage.billing.timeMultiplier"),
          value: String(evidence.rates.multiplier),
        });
      if (typeof evidence.rates.timezone === "string")
        items.push({ label: t("logsPage.billing.timezone"), value: evidence.rates.timezone });
    }
    if (typeof evidence.ordinary_input_tokens === "number")
      items.push({
        label: t("logsPage.billing.ordinaryInput"),
        value: String(evidence.ordinary_input_tokens),
      });
    if (typeof evidence.ratio === "number") {
      items.push({ label: t("logsPage.billing.ratio"), value: String(evidence.ratio) });
    }
    if (
      typeof evidence.cache_read_tokens === "number" ||
      typeof evidence.cache_write_tokens === "number"
    ) {
      items.push({
        label: t("logsPage.billing.cacheTokens"),
        value: `${evidence.cache_read_tokens ?? 0} / ${evidence.cache_write_tokens ?? 0}`,
      });
    }
    if (typeof evidence.evaluated_at === "string") {
      items.push({
        label: t("logsPage.billing.evaluatedAt"),
        value: formatDate(evidence.evaluated_at),
      });
    }
  }
  return (
    <dl className="log-details-grid">
      {items.map((item) => (
        <Fragment key={item.label}>
          <dt>{item.label}</dt>
          <dd>{item.value}</dd>
        </Fragment>
      ))}
    </dl>
  );
}

/**
 * The request's billing evidence, collapsed behind a summary: one entry per
 * metered attempt. It is the REQUEST's settlement, not this attempt's — a
 * failed attempt meters nothing, and showing the rule here must not read as if
 * the failed attempt was charged.
 */
function BillingDetails({ billing }: { billing: BillingExplanation[] }) {
  const { t } = useI18n();
  return (
    <details className="log-billing">
      <summary>{t("logsPage.billing.explanation")}</summary>
      {billing.map((explanation, index) => (
        <BillingEntry key={index} explanation={explanation} />
      ))}
    </details>
  );
}

type BreakdownItem = {
  label: string;
  value: number | string | undefined;
  tone?: "input" | "output" | "cache" | "calculated" | "total" | "success" | "warning" | "danger";
};

function DetailLine({ label, value, tone }: BreakdownItem) {
  const renderedValue = typeof value === "number" ? value.toLocaleString("en-US") : (value ?? "—");
  return (
    <>
      <dt data-tone={tone}>{label}</dt>
      <dd data-tone={tone}>{renderedValue}</dd>
    </>
  );
}

function TokenBreakdown({ log }: { log: ProxyLog }) {
  const { t } = useI18n();
  const ordinaryInput =
    log.prompt_includes_cache_read && typeof log.prompt_tokens === "number"
      ? Math.max(log.prompt_tokens - (log.cache_read_tokens ?? 0), 0)
      : log.prompt_tokens;
  const items: BreakdownItem[] = [
    { label: t("logsPage.billing.token.input"), value: ordinaryInput, tone: "input" },
    { label: t("logsPage.billing.token.output"), value: log.completion_tokens, tone: "output" },
    { label: t("logsPage.billing.token.cacheRead"), value: log.cache_read_tokens, tone: "cache" },
    { label: t("logsPage.billing.token.total"), value: log.total_tokens, tone: "total" },
  ];
  if (typeof log.cache_creation_tokens === "number" && log.cache_creation_tokens > 0) {
    items.splice(3, 0, {
      label: t("logsPage.billing.token.cacheWrite"),
      value: log.cache_creation_tokens,
      tone: "cache",
    });
  }
  return (
    <InfoTip
      label={t("logsPage.billing.tokenDetails")}
      triggerLabel={t("logsPage.billing.tokenDetails")}
      className="log-breakdown-trigger"
      bubbleClassName="log-breakdown-tip"
      interactive
      content={
        <div className="log-breakdown-panel">
          <strong>{t("logsPage.billing.tokenDetails")}</strong>
          <dl>
            {items.map(({ label, value, tone }) => (
              <DetailLine
                key={label}
                label={label}
                tone={value == null ? undefined : tone}
                value={value}
              />
            ))}
          </dl>
        </div>
      }
    >
      <Info size={13} aria-hidden="true" />
    </InfoTip>
  );
}

function amountForTokens(tokens: number | undefined, rate: number | undefined) {
  if (
    typeof tokens !== "number" ||
    !Number.isFinite(tokens) ||
    typeof rate !== "number" ||
    !Number.isFinite(rate)
  ) {
    return null;
  }
  return (tokens * rate) / 1000;
}

const billingStatusTones: Record<string, BreakdownItem["tone"]> = {
  settled: "success",
  explicitly_free: "success",
  unpriced: "warning",
  price_missing: "warning",
  usage_missing: "warning",
  estimated: "warning",
  calculation_error: "danger",
};

function BillingBreakdownEntry({
  explanation,
  index,
}: {
  explanation: BillingExplanation;
  index: number;
}) {
  const { t } = useI18n();
  const evidence = billingEvidence(explanation.evidence);
  const rates = evidence?.rates;
  const inputAmount = amountForTokens(evidence?.ordinary_input_tokens, rates?.input_per_1k);
  const outputAmount = amountForTokens(explanation.completion_tokens, rates?.output_per_1k);
  const cacheReadAmount = amountForTokens(
    explanation.cache_read_tokens ?? evidence?.cache_read_tokens,
    rates?.cache_per_1k,
  );
  const cacheWriteAmount = amountForTokens(
    explanation.cache_creation_tokens ?? evidence?.cache_write_tokens,
    rates?.cache_write_per_1k,
  );
  const perRequestAmount =
    typeof rates?.per_request === "number" && Number.isFinite(rates.per_request)
      ? rates.per_request
      : null;
  const multiplier =
    typeof rates?.multiplier === "number" && Number.isFinite(rates.multiplier)
      ? rates.multiplier
      : null;
  const ratio =
    typeof evidence?.ratio === "number" && Number.isFinite(evidence.ratio) ? evidence.ratio : null;
  const components = [inputAmount, outputAmount, cacheReadAmount, cacheWriteAmount];
  const rawAmount =
    components.every((value) => value != null) && perRequestAmount != null
      ? components.reduce<number>((sum, value) => sum + (value ?? 0), perRequestAmount)
      : null;
  const statusKey = BILLING_STATUS_KEYS[explanation.status];
  const items: BreakdownItem[] = [
    {
      label: t("logsPage.billing.status"),
      value: statusKey ? t(statusKey) : explanation.status,
      tone: billingStatusTones[explanation.status],
    },
  ];
  if (inputAmount != null)
    items.push({
      label: t("logsPage.billing.amount.input"),
      value: formatCost(inputAmount),
      tone: "input",
    });
  if (outputAmount != null)
    items.push({
      label: t("logsPage.billing.amount.output"),
      value: formatCost(outputAmount),
      tone: "output",
    });
  if (cacheReadAmount != null)
    items.push({
      label: t("logsPage.billing.amount.cacheRead"),
      value: formatCost(cacheReadAmount),
      tone: "cache",
    });
  if (cacheWriteAmount != null)
    items.push({
      label: t("logsPage.billing.amount.cacheWrite"),
      value: formatCost(cacheWriteAmount),
      tone: "cache",
    });
  if (rates) {
    pushRate(items, t("logsPage.billing.rate.input"), rates.input_per_1k, 1000);
    pushRate(items, t("logsPage.billing.rate.output"), rates.output_per_1k, 1000);
    pushRate(items, t("logsPage.billing.rate.cacheRead"), rates.cache_per_1k, 1000);
    pushRate(items, t("logsPage.billing.rate.cacheWrite"), rates.cache_write_per_1k, 1000);
    pushRate(items, t("logsPage.billing.rate.perRequest"), rates.per_request, 1);
  }
  if (evidence?.source) {
    items.push({ label: t("logsPage.billing.source"), value: evidence.source });
  }
  if (evidence?.rates?.timezone) {
    items.push({ label: t("logsPage.billing.timezone"), value: evidence.rates.timezone });
  }
  if (multiplier != null) {
    items.push({ label: t("logsPage.billing.timeMultiplier"), value: String(multiplier) });
  }
  if (ratio != null) {
    items.push({ label: t("logsPage.billing.ratio"), value: String(ratio) });
  }
  if (rawAmount != null) {
    items.push({
      label: t("logsPage.billing.rawAmount"),
      value: formatCost(rawAmount),
      tone: "cache",
    });
  }
  if (rawAmount != null && multiplier != null && ratio != null) {
    items.push({
      label: t("logsPage.billing.calculatedAmount"),
      value: formatCost(rawAmount * multiplier * ratio),
      tone: "calculated",
    });
  }
  items.push({
    label: t("logsPage.billing.userCharge"),
    value: formatCost(explanation.cost ?? 0),
    tone: "total",
  });
  return (
    <section className="log-breakdown-entry">
      {explanation && index > 0 ? (
        <strong>{t("logsPage.billing.attempt", { n: index + 1 })}</strong>
      ) : null}
      <dl>
        {items.map((item) => (
          <DetailLine key={item.label} {...item} />
        ))}
      </dl>
    </section>
  );
}

function CostBreakdown({ log, caps }: { log: ProxyLog; caps: LogsCapabilities }) {
  const { t } = useI18n();
  if (log.cost == null) return null;
  const billing = caps.upstream ? (log.billing ?? []) : [];
  return (
    <InfoTip
      label={t("logsPage.billing.costDetails")}
      triggerLabel={t("logsPage.billing.costDetails")}
      className="log-breakdown-trigger"
      bubbleClassName="log-breakdown-tip"
      interactive
      content={
        <div className="log-breakdown-panel">
          <strong>{t("logsPage.billing.costDetails")}</strong>
          {billing.length ? (
            billing.map((entry, index) => (
              <BillingBreakdownEntry
                key={`${entry.status}-${index}`}
                explanation={entry}
                index={index}
              />
            ))
          ) : (
            <dl>
              <DetailLine
                label={t("logsPage.billing.userCharge")}
                value={formatCost(log.cost)}
                tone="total"
              />
            </dl>
          )}
        </div>
      }
    >
      <Info size={13} aria-hidden="true" />
    </InfoTip>
  );
}

/**
 * The rest of the row's forensics, in the order they get asked about: what the
 * upstream called this (ids), what was sent (effort, session), and what it cost
 * (token split, cache, speed, price, the credential that served it). Nothing
 * already visible in the collapsed row is repeated.
 */
function LogDetails({ log }: { log: ProxyLog }) {
  const { t } = useI18n();
  const items: Array<{ label: string; value: ReactNode }> = [];
  if (log.upstream_request_id) {
    items.push({
      label: t("logsPage.upstreamRequestId"),
      value: <code>{log.upstream_request_id}</code>,
    });
  }
  const effort = log.reasoning_effort?.trim();
  if (effort) {
    items.push({
      label: t("logsPage.reasoningEffort"),
      value: (
        <code>
          {reasoningEffortLabel(effort, t)}
          {log.mapped_reasoning_effort
            ? ` → ${reasoningEffortLabel(log.mapped_reasoning_effort, t)}`
            : ""}
        </code>
      ),
    });
  }
  if (log.reasoning_persistent) {
    items.push({
      label: t("logsPage.persistentMode"),
      value: <code>{t("logsPage.reasoning.persistent")} (persistent)</code>,
    });
  }
  if (log.session_id) {
    items.push({
      label: t("logsPage.detail.session"),
      value: <code>{log.session_id}</code>,
    });
  }
  // A failed attempt meters nothing; "0 / 0" would read like a model that
  // answered with no tokens, so the split only appears when it means something.
  if (log.prompt_tokens || log.completion_tokens) {
    items.push({
      label: t("logsPage.detail.tokenSplit"),
      value: `${log.prompt_tokens ?? 0} / ${log.completion_tokens ?? 0}`,
    });
  }
  if (log.cache_read_tokens || log.cache_creation_tokens) {
    items.push({
      label: t("common.cacheTokens"),
      value: `${log.cache_read_tokens ?? 0} / ${log.cache_creation_tokens ?? 0}`,
    });
  }
  if (log.stream && log.first_byte_ms) {
    items.push({
      label: t("common.firstByte"),
      value: t("logsPage.seconds", { n: formatSeconds(log.first_byte_ms) }),
    });
  }
  if (log.tokens_per_second) {
    items.push({
      label: t("logsPage.throughput"),
      value: `${log.tokens_per_second.toFixed(1)} tok/s`,
    });
  }
  if (log.cost != null) {
    items.push({ label: t("common.cost"), value: formatCost(log.cost) });
  }
  if (log.key_fingerprint) {
    items.push({
      label: t("logsPage.detail.keyFingerprint"),
      value: <code title={t("logsPage.detail.keyFingerprintHint")}>{log.key_fingerprint}</code>,
    });
  }
  return (
    <div className="log-details">
      <strong className="log-details-head">{t("logsPage.detailTitle")}</strong>
      <dl className="log-details-grid">
        {items.map((item) => (
          <Fragment key={item.label}>
            <dt>{item.label}</dt>
            <dd>{item.value}</dd>
          </Fragment>
        ))}
      </dl>
      {log.billing?.length ? <BillingDetails billing={log.billing} /> : null}
    </div>
  );
}

type DiagnosticFact = {
  label: string;
  value: ReactNode;
  wide?: boolean;
};

function DiagnosticFacts({
  title,
  description,
  items,
}: {
  title: string;
  description?: string;
  items: DiagnosticFact[];
}) {
  return (
    <section className="request-diagnostic-section">
      <div className="request-diagnostic-section-heading">
        <h3>{title}</h3>
        {description ? <p>{description}</p> : null}
      </div>
      <dl className={`request-diagnostic-facts${items.length % 2 ? " has-odd" : ""}`}>
        {items.map((item) => (
          <div className={item.wide ? "is-wide" : undefined} key={item.label}>
            <dt>{item.label}</dt>
            <dd>{item.value}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

function diagnosticCode(value: string | number | undefined): ReactNode {
  return value === undefined || value === "" ? "—" : <code>{value}</code>;
}

function httpStatusClass(status: number): string {
  if (status >= 500) return "is-server-error";
  if (status >= 400) return "is-client-error";
  if (status >= 300) return "is-redirect";
  if (status >= 200) return "is-success";
  return "is-neutral";
}

function HttpStatus({ status }: { status: number }) {
  return <code className={`request-diagnostic-http ${httpStatusClass(status)}`}>{status}</code>;
}

function DiagnosticCodeBlock({
  title,
  value,
  tone,
}: {
  title?: string;
  value: string | undefined;
  tone?: "danger";
}) {
  return value ? (
    <div className={`request-diagnostic-code${tone ? ` is-${tone}` : ""}`}>
      {title ? <strong>{title}</strong> : null}
      <pre>{value}</pre>
    </div>
  ) : null;
}

/**
 * The drawer only renders fields the relay already persisted. Request and
 * response bodies are not currently stored by the gateway.
 */
function RequestDiagnosticView({
  log,
  channelName,
  keyName,
  decisionSnapshot,
}: {
  log: ProxyLog;
  channelName: Map<number, string>;
  keyName: Map<number, string>;
  decisionSnapshot?: DecisionSnapshot;
}) {
  const { t } = useI18n();
  const hops: Array<ProxyLogAttempt | ProxyLog> = log.attempts?.length ? log.attempts : [log];
  const ingressPath = log.path ? (log.path.startsWith("/") ? log.path : `/v1/${log.path}`) : "—";
  const localTime = formatDate(log.created_at);
  const streamFailed =
    log.stream && log.status >= 200 && log.status < 300 && log.completion_outcome === "failed";
  const clientFamily = log.client_family
    ? t(`logsPage.clientFamily.${log.client_family.toLowerCase()}`)
    : "";
  const tokenName = log.downstream_key_id ? keyName.get(log.downstream_key_id) : undefined;
  const providerKey = log.upstream_key_name || t("channels.apiKeyUnnamed");
  const effort = log.reasoning_effort?.trim();
  const logChannel = `${channelName.get(log.channel_id) || t("common.unnamedChannel")} (${log.channel_id})`;
  const rowChannel = `${channelName.get(log.channel_id) || t("common.unnamedChannel")} · #${log.channel_id}`;
  const mappedEffort =
    log.mapped_reasoning_effort?.trim() && log.mapped_reasoning_effort.trim() !== effort
      ? log.mapped_reasoning_effort.trim()
      : "";
  const replayDecisions = decisionSnapshot?.payload?.replay_decisions ?? [];
  const hasNoAlternativeCandidate = replayDecisions.some(
    (decision) => decision.reason_code === "no_alternative_candidate",
  );
  const clientItems: DiagnosticFact[] = [
    { label: t("logsPage.requestIp"), value: diagnosticCode(log.client_ip) },
    { label: t("common.clientFamily"), value: diagnosticCode(clientFamily) },
    ...(log.session_id
      ? [{ label: t("requestDiagnostics.session"), value: diagnosticCode(log.session_id) }]
      : []),
    ...(log.client_ua
      ? [
          {
            label: t("requestDiagnostics.userAgent"),
            value: <code className="request-diagnostic-long-value">{log.client_ua}</code>,
            wide: true,
          },
        ]
      : []),
  ];
  const routingItems: DiagnosticFact[] = [
    {
      label: t("common.channel"),
      value: rowChannel,
    },
    ...(log.route_pattern ? [{ label: t("common.route"), value: log.route_pattern }] : []),
    ...(log.downstream_key_id
      ? [
          {
            label: t("requestDiagnostics.downstreamKey"),
            value: tokenName ? (
              <span className="request-diagnostic-key-id">
                <span>{tokenName}</span>
                <code>· #{log.downstream_key_id}</code>
              </span>
            ) : (
              diagnosticCode(log.downstream_key_id)
            ),
          },
        ]
      : []),
    ...(log.upstream_key_id
      ? [
          {
            label: t("requestDiagnostics.upstreamKey"),
            value: (
              <span className="request-diagnostic-key-id">
                <span>{providerKey}</span>
                <code>· #{log.upstream_key_id}</code>
              </span>
            ),
          },
        ]
      : []),
    ...(log.key_fingerprint
      ? [
          {
            label: t("logsPage.detail.keyFingerprint"),
            value: diagnosticCode(log.key_fingerprint),
          },
        ]
      : []),
    ...(log.upstream_request_id
      ? [
          {
            label: t("logsPage.upstreamRequestId"),
            value: diagnosticCode(log.upstream_request_id),
          },
        ]
      : []),
  ];

  return (
    <div className="request-diagnostic-view">
      <div className="request-diagnostic-safety" role="note">
        <ShieldAlert size={18} aria-hidden="true" />
        <div>
          <strong>{t("requestDiagnostics.safetyTitle")}</strong>
          <p>{t("requestDiagnostics.safetyHint")}</p>
        </div>
      </div>

      <DiagnosticFacts
        title={t("requestDiagnostics.overview")}
        items={[
          {
            label: t("requestDiagnostics.requestId"),
            value: diagnosticCode(log.request_id),
            wide: true,
          },
          {
            label: t("requestDiagnostics.time"),
            value:
              localTime === log.created_at ? (
                localTime
              ) : (
                <span title={log.created_at || undefined}>{localTime}</span>
              ),
          },
          { label: t("requestDiagnostics.utc"), value: diagnosticCode(log.created_at) },
          { label: t("requestDiagnostics.model"), value: diagnosticCode(log.model) },
          {
            label: t("requestDiagnostics.result"),
            value: <HttpStatus status={log.status} />,
          },
          ...(streamFailed
            ? [
                {
                  label: t("requestDiagnostics.streamCompletion"),
                  value: t("logsPage.streamCompletionFailed"),
                },
              ]
            : []),
          { label: t("requestDiagnostics.ingressPath"), value: diagnosticCode(ingressPath) },
          {
            label: t("requestDiagnostics.latency"),
            value: `${logTotalLatencyMs(log)} ms`,
          },
          {
            label: t("common.firstByte"),
            value: log.first_byte_ms == null ? "—" : `${log.first_byte_ms} ms`,
          },
          {
            label: t("requestDiagnostics.stream"),
            value: t(log.stream ? "requestDiagnostics.yes" : "requestDiagnostics.no"),
          },
        ]}
      />

      <DiagnosticFacts title={t("requestDiagnostics.client")} items={clientItems} />

      <DiagnosticFacts title={t("requestDiagnostics.routing")} items={routingItems} />

      {hasNoAlternativeCandidate ? (
        <DiagnosticFacts
          title={t("requestDiagnostics.routing")}
          items={[
            {
              label: t("logsPage.decisionTitle"),
              value: <span>{t("logsPage.replayReason.no_alternative_candidate")}</span>,
              wide: true,
            },
          ]}
        />
      ) : null}

      <DiagnosticFacts
        title={t("requestDiagnostics.usage")}
        items={[
          {
            label: t("requestDiagnostics.tokenSplit"),
            value: `${log.prompt_tokens ?? 0} / ${log.completion_tokens ?? 0}`,
          },
          { label: t("common.tokens"), value: log.total_tokens ?? 0 },
          {
            label: t("common.cacheTokens"),
            value: `${log.cache_read_tokens ?? 0} / ${log.cache_creation_tokens ?? 0}`,
          },
          { label: t("common.cost"), value: log.cost == null ? "—" : formatCost(log.cost) },
          {
            label: t("logsPage.reasoningEffort"),
            value: effort
              ? `${reasoningEffortLabel(effort, t)}${
                  mappedEffort ? ` → ${reasoningEffortLabel(mappedEffort, t)}` : ""
                }`
              : mappedEffort
                ? reasoningEffortLabel(mappedEffort, t)
                : "—",
          },
          { label: t("logsPage.requestType"), value: log.request_kind || "—" },
        ]}
      />

      <section className="request-diagnostic-section">
        <div className="request-diagnostic-section-heading">
          <h3>{t("requestDiagnostics.attempts")}</h3>
        </div>
        {log.attempts?.length ? (
          <ol className="request-diagnostic-attempts">
            {hops.map((hop, index) => {
              const final = "final" in hop && hop.final;
              const channel = channelName.get(hop.channel_id) || t("common.unnamedChannel");
              const reason =
                hop.error_brief && hop.error_detail
                  ? `${hop.error_brief}: ${hop.error_detail}`
                  : hop.error_brief || hop.error_detail || "—";
              return (
                <li key={`${hop.channel_id}-${index}-${hop.upstream_url ?? ""}`}>
                  <div className="request-diagnostic-attempt-heading">
                    <strong>{t("logsPage.failoverHop", { n: index + 1 })}</strong>
                    <span>
                      {channel === logChannel ? channel : `${channel} (${hop.channel_id})`}
                    </span>
                    {final ? (
                      <span className="request-diagnostic-final">
                        {t("logsPage.failoverFinal")}
                      </span>
                    ) : null}
                  </div>
                  <dl className="request-diagnostic-hop-facts">
                    <div>
                      <dt>{t("requestDiagnostics.result")}</dt>
                      <dd>
                        <HttpStatus status={hop.status} />
                      </dd>
                    </div>
                    <div>
                      <dt>{t("requestDiagnostics.latency")}</dt>
                      <dd>{hop.latency_ms} ms</dd>
                    </div>
                    {hop.upstream_protocol ? (
                      <div className={hop.upstream_url ? undefined : "is-wide"}>
                        <dt>{t("requestDiagnostics.protocol")}</dt>
                        <dd>{hop.upstream_protocol}</dd>
                      </div>
                    ) : null}
                    {hop.upstream_url ? (
                      <div className="is-wide">
                        <dt>{t("requestDiagnostics.upstreamUrl")}</dt>
                        <dd>
                          <code>{safeUpstreamUrl(hop.upstream_url)}</code>
                        </dd>
                      </div>
                    ) : null}
                    {reason !== "—" ? (
                      <div className="is-wide">
                        <dt>{t("common.errorBrief")}</dt>
                        <dd>{reason}</dd>
                      </div>
                    ) : null}
                  </dl>
                </li>
              );
            })}
          </ol>
        ) : (
          <p className="request-diagnostic-empty">{t("logsPage.diagnosticEmpty")}</p>
        )}
      </section>

      {log.error_brief || log.error_detail ? (
        <section className="request-diagnostic-section">
          <div className="request-diagnostic-section-heading">
            <h3>{t("requestDiagnostics.error")}</h3>
          </div>
          <DiagnosticCodeBlock value={log.error_detail || log.error_brief} tone="danger" />
        </section>
      ) : null}
    </div>
  );
}

export function LogsView({ source, caps }: { source: LogsSource; caps: LogsCapabilities }) {
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const channelId = caps.upstream ? positiveId(params.get("channel_id")) : undefined;
  const modelParam = params.get("model")?.trim() || "";
  const rawStatus = params.get("status");
  const statusFilter: "success" | "failed" | "" =
    rawStatus === "success" || rawStatus === "failed" ? rawStatus : "";
  const rawRequestType = params.get("request_type");
  const requestType: "stream" | "compaction" | "other" | "" =
    rawRequestType === "stream" || rawRequestType === "compaction" || rawRequestType === "other"
      ? rawRequestType
      : "";
  const clientIPParam = params.get("client_ip")?.trim() || "";
  const slowOnly = params.get("slow_only") === "true";
  const keyIdParam = positiveId(params.get("downstream_key_id"));
  const [modelDraft, setModelDraft] = useState(modelParam);
  const [clientIPDraft, setClientIPDraft] = useState(clientIPParam);
  const queryParam = params.get("q")?.trim() || "";
  const [queryDraft, setQueryDraft] = useState(queryParam);
  // How many rows one query pulls. The list paginates in the browser, so this is
  // the window an operator can page through; 100 used to be the whole window,
  // which is not enough when one incident spans a few hundred requests. It lives
  // in the URL, so a shared link opens the same window.
  const limitParam = Number(params.get("limit"));
  const limit = (LOG_LIMITS as readonly number[]).includes(limitParam) ? limitParam : LOG_LIMITS[0];
  const [expandedRequest, setExpandedRequest] = useState<string | null>(null);
  const [diagnosticLog, setDiagnosticLog] = useState<ProxyLog | null>(null);
  const [diagnosticCopyStatus, setDiagnosticCopyStatus] = useState<"copied" | "failed" | "">("");
  const diagnosticSnapshot = useQuery({
    queryKey: ["diagnostic-decision-snapshot", diagnosticLog?.request_id, diagnosticLog?.attempt],
    queryFn: ({ signal }) =>
      source.decisionSnapshot!(diagnosticLog!.request_id, diagnosticLog!.attempt, signal),
    enabled: Boolean(diagnosticLog && source.decisionSnapshot),
    retry: false,
  });
  const diagnosticHasNoAlternative =
    diagnosticSnapshot.data?.payload.replay_decisions?.some(
      (decision) => decision.reason_code === "no_alternative_candidate",
    ) ?? false;
  const diagnosticText = diagnosticLog
    ? buildRequestDiagnostic(diagnosticLog, diagnosticHasNoAlternative)
    : "";
  const copyDiagnostic = async () => {
    try {
      await navigator.clipboard.writeText(diagnosticText);
      setDiagnosticCopyStatus("copied");
    } catch {
      setDiagnosticCopyStatus("failed");
    }
  };
  useEffect(() => setModelDraft(modelParam), [modelParam]);
  useEffect(() => setClientIPDraft(clientIPParam), [clientIPParam]);
  useEffect(() => setQueryDraft(queryParam), [queryParam]);
  useEffect(() => {
    if (!params.has("upstream_request_id")) return;
    const next = new URLSearchParams(params);
    next.delete("upstream_request_id");
    setParams(next, { replace: true });
  }, [params, setParams]);
  const range = useUrlTimeRange(params, setParams);
  const [histogramExpanded, setHistogramExpanded] = useState(false);
  const hasFilters = Boolean(
    channelId ||
    keyIdParam ||
    modelParam ||
    clientIPParam ||
    queryParam ||
    modelDraft ||
    clientIPDraft ||
    queryDraft ||
    statusFilter ||
    requestType ||
    slowOnly ||
    range.preset !== "24h",
  );
  const sample = histogramSample(Boolean(range.since || range.until));

  const filters = useMemo(
    () => ({
      channel_id: channelId,
      downstream_key_id: keyIdParam,
      model: modelParam || undefined,
      status: statusFilter || undefined,
      request_type: requestType || undefined,
      client_ip: clientIPParam || undefined,
      slow_only: slowOnly || undefined,
      q: queryParam || undefined,
      since: range.since,
      until: range.until,
      limit,
    }),
    [
      channelId,
      keyIdParam,
      statusFilter,
      requestType,
      clientIPParam,
      slowOnly,
      modelParam,
      queryParam,
      range.since,
      range.until,
      limit,
    ],
  );

  const logs = useQuery({
    queryKey: ["proxy-logs", filters, caps.upstream ? "admin" : "member"],
    queryFn: ({ signal }) => source.logs(filters, signal),
    placeholderData: keepPreviousData,
  });
  // The distribution follows the same window as the list, so "what happened
  // just now" and "what is slow" can never disagree about the time span.
  const histogram = useQuery({
    queryKey: [
      "proxy-log-histogram",
      { since: range.since, until: range.until, sample, scope: caps.upstream ? "admin" : "member" },
    ],
    // Sources provide the same histogram contract. A source without it
    // retains time filters, but must not fabricate a distribution.
    enabled: Boolean(source.latencyHistogram),
    placeholderData: keepPreviousData,
    queryFn: ({ signal }) =>
      source.latencyHistogram!(sample, signal, {
        since: range.since,
        until: range.until,
      }),
  });
  const channels = useQuery({
    queryKey: ["channels", caps.upstream ? "admin" : "member"],
    queryFn: ({ signal }) => (source.channels ? source.channels(signal) : Promise.resolve([])),
  });
  const channelName = useMemo(() => {
    const map = new Map<number, string>();
    for (const channel of channels.data ?? []) {
      map.set(channel.id, channel.name);
    }
    return map;
  }, [channels.data]);
  // Client tokens: a log row stores the id, so both the filter label and the
  // expanded "which token was this" line need the name from the token list.
  const keys = useQuery({
    queryKey: ["keys", caps.upstream ? "admin" : "member"],
    queryFn: ({ signal }) => source.keys(signal),
  });
  const keyName = useMemo(() => {
    const map = new Map<number, string>();
    for (const key of keys.data ?? []) {
      map.set(key.id, key.name);
    }
    return map;
  }, [keys.data]);
  const limitOptions: SelectOption[] = LOG_LIMITS.map((value) => ({
    value: String(value),
    label: t("logsPage.loadLimitOption", { count: value }),
  }));
  const channelOptions: SelectOption[] = [
    { value: "0", label: t("ops.allChannels") },
    ...(channels.data ?? []).map((channel) => ({
      value: String(channel.id),
      label: channel.name,
    })),
  ];
  const tokenOptions: SelectOption[] = [
    { value: "0", label: t("logsPage.filterAllTokens") },
    ...(keyIdParam && !keyName.has(keyIdParam)
      ? [
          {
            value: String(keyIdParam),
            label: t("logsPage.filterMissingToken", { id: keyIdParam }),
          },
        ]
      : []),
    ...(keys.data ?? []).map((key) => ({ value: String(key.id), label: key.name })),
  ];

  const rows = logs.data ?? [];
  const pagination = useClientPagination(rows, 20);
  const pageRows = pagination.pageItems;

  // Friendly, translatable label for a raw backend error category.
  const errorLabel = (raw?: string): string => {
    if (!raw) return "—";
    const cls = categorizeError(raw).class;
    return t(`logsPage.errorClass.${cls}`);
  };

  const setFilter = (patch: Record<string, string | null>, resetPage = true): boolean => {
    const next = new URLSearchParams(params);
    for (const [key, value] of Object.entries(patch)) {
      if (value == null || value === "") next.delete(key);
      else next.set(key, value);
    }
    if (next.toString() === params.toString()) return false;
    if (resetPage) pagination.setPage(1);
    setParams(next, { replace: true });
    return true;
  };

  const refreshLogs = () => {
    void logs.refetch();
    if (source.latencyHistogram) void histogram.refetch();
  };

  // One definition for both entry points (the Reset button and the
  // filtered-empty state), so the two can never drift apart.
  const clearFilters = () => {
    setModelDraft("");
    setClientIPDraft("");
    setQueryDraft("");
    range.setPreset("24h");
    setFilter({
      channel_id: null,
      downstream_key_id: null,
      model: null,
      status: null,
      request_type: null,
      client_ip: null,
      slow_only: null,
      q: null,
    });
  };

  const histogramData = histogram.data;
  const sampled = histogramData?.total ?? 0;
  const slowShare = sampled > 0 ? (histogramData?.slow_count ?? 0) / sampled : 0;
  const maxBucket = Math.max(1, ...(histogramData?.buckets ?? [1]));
  // Older gateways omit matched/p99; treat them as "the sample is the window".
  const matched = histogramData?.matched ?? sampled;
  const p50 = histogramData?.p50_ms ?? 0;
  const p95 = histogramData?.p95_ms ?? 0;
  const p99 = histogramData?.p99_ms ?? 0;

  /**
   * Export exactly what the current filters matched (not just the visible
   * page) — the usual reason to open this page is to hand the evidence to
   * someone else.
   */
  const exportCSV = () => {
    const header = [
      t("common.time"),
      t("common.model"),
      ...(caps.upstream ? [t("common.route"), t("common.channel")] : []),
      t("logsPage.requestIp"),
      t("common.status"),
      t("logsPage.requestType"),
      t("logsPage.reasoningEffort"),
      t("common.tokens"),
      t("common.cacheTokens"),
      t("logsPage.duration"),
      t("common.firstByte"),
      t("logsPage.outputTps"),
      t("common.cost"),
      t("common.clientFamily"),
      ...(caps.upstream ? [t("logsPage.upstreamRequestId")] : []),
      "request_id",
      ...(caps.upstream ? [t("logsPage.errorDetail")] : []),
      t("logsPage.persistentMode"),
    ];
    const body = rows.map((log) => [
      log.created_at,
      log.model,
      ...(caps.upstream
        ? [log.route_pattern || "", channelName.get(log.channel_id) || t("common.unnamedChannel")]
        : []),
      log.client_ip ?? "",
      log.status,
      [
        log.stream ? t("logsPage.requestType.stream") : "",
        isCompactionRequest(log.path) ? t("logsPage.requestType.compaction") : "",
      ]
        .filter(Boolean)
        .join(", "),
      log.reasoning_effort ?? "",
      log.total_tokens ?? 0,
      `${log.cache_read_tokens ?? 0}/${log.cache_creation_tokens ?? 0}`,
      t("logsPage.seconds", { n: formatSeconds(logTotalLatencyMs(log)) }),
      log.first_byte_ms ? t("logsPage.seconds", { n: formatSeconds(log.first_byte_ms) }) : "",
      log.tokens_per_second ?? "",
      log.cost ?? "",
      clientLabel(log),
      ...(caps.upstream ? [log.upstream_request_id ?? ""] : []),
      log.request_id,
      ...(caps.upstream
        ? [
            // Export the whole walk when there was one: a CSV row that only
            // carries the final error hides exactly what the reader is looking
            // for after a failover.
            (log.attempts?.length ?? 0) > 1
              ? log
                  .attempts!.map(
                    (hop) =>
                      `${channelName.get(hop.channel_id) || t("common.unnamedChannel")} ${hop.status}${
                        hop.error_brief ? ` (${hop.error_brief})` : ""
                      }`,
                  )
                  .join(" → ")
              : (log.error_detail ?? log.error_brief ?? ""),
          ]
        : []),
      log.reasoning_persistent ? "persistent" : "",
    ]);
    downloadText(timestampedName("balbo-logs", "csv"), toCSV([header, ...body]));
  };

  return (
    <>
      {/* 延迟分布与时间区间控件放在一起。 */}
      <Panel className="latency-panel">
        <div className="panel-header latency-panel-header">
          <div className="cockpit-panel-title latency-panel-title">
            <Timer size={14} />
            <strong>
              {t(source.latencyHistogram ? "logsPage.histogram" : "logsPage.timeWindow")}
            </strong>
            {source.latencyHistogram ? (
              <Button
                variant="quiet"
                className={`latency-histogram-toggle${histogramExpanded ? " is-expanded" : ""}`}
                aria-expanded={histogramExpanded}
                aria-controls="logs-latency-distribution"
                onClick={() => setHistogramExpanded((expanded) => !expanded)}
              >
                <ChevronRight size={14} aria-hidden="true" />
                <span>{t(histogramExpanded ? "common.collapse" : "common.expand")}</span>
              </Button>
            ) : null}
          </div>
          <span className="panel-muted latency-panel-scope">
            {/* A bounded window is already spelled out by the picker's own
                caption; only the unbounded case needs a sample note. */}
            {!source.latencyHistogram || range.since || range.until
              ? null
              : t(caps.upstream ? "logsPage.histogramScope" : "logsPage.memberHistogramScope", {
                  n: sample.toLocaleString(),
                })}
          </span>
          <TimeRangePicker
            range={range}
            compact
            onRefresh={() => {
              // The picker already re-anchors rolling ranges. Fixed ranges
              // keep their bounds, so explicitly refetch their data instead.
              if (!range.rolling) refreshLogs();
            }}
          />
        </div>
        {source.latencyHistogram ? (
          <div id="logs-latency-distribution" hidden={!histogramExpanded}>
            {histogram.isPending ? (
              <p className="dashboard-empty">{t("common.working")}</p>
            ) : histogram.isError ? (
              <ErrorState error={histogram.error} retry={() => void histogram.refetch()} />
            ) : !histogramData || histogramData.total === 0 ? (
              <p className="dashboard-empty logs-histogram-empty">{t("logsPage.histogramEmpty")}</p>
            ) : (
              <>
                <div
                  className="latency-histogram-bars"
                  role="img"
                  aria-label={t("logsPage.histogramStats", {
                    total: histogramData.total,
                    slow: histogramData.slow_count,
                    p50: (p50 / 1000).toFixed(1),
                    p95: (p95 / 1000).toFixed(1),
                    p99: (p99 / 1000).toFixed(1),
                  })}
                >
                  {histogramData.buckets.map((count, index) => (
                    <div
                      key={index}
                      className={`latency-histogram-bar${
                        index >= HISTOGRAM_SLOW_FROM ? " is-slow" : ""
                      }`}
                      style={{ height: `${Math.max(4, (count / maxBucket) * 100)}%` }}
                      title={t("logsPage.histogramBucket", {
                        n: count,
                        share: `${((count / Math.max(1, histogramData.total)) * 100).toFixed(1)}%`,
                      })}
                    />
                  ))}
                </div>
                <div className="latency-histogram-labels">
                  {HISTOGRAM_LABELS.map((label, index) => (
                    <span key={index}>{label}</span>
                  ))}
                </div>
                <div className="latency-readouts">
                  <div className="latency-readout">
                    <span>{t("logsPage.stat.total")}</span>
                    <strong>{histogramData.total.toLocaleString()}</strong>
                  </div>
                  <div className="latency-readout">
                    <span>{t("logsPage.stat.slow")}</span>
                    <strong>{histogramData.slow_count.toLocaleString()}</strong>
                  </div>
                  <div className={`latency-readout${slowShare >= 0.05 ? " is-warn" : ""}`}>
                    <span>{t("logsPage.histogramSlowShare")}</span>
                    <strong>{(slowShare * 100).toFixed(1)}%</strong>
                  </div>
                  <div className="latency-readout">
                    <span>{t("logsPage.stat.p50")}</span>
                    <strong>{t("logsPage.seconds", { n: (p50 / 1000).toFixed(1) })}</strong>
                  </div>
                  <div className="latency-readout">
                    <span>{t("logsPage.stat.p95")}</span>
                    <strong>{t("logsPage.seconds", { n: (p95 / 1000).toFixed(1) })}</strong>
                  </div>
                  <div className="latency-readout">
                    <span>{t("logsPage.stat.p99")}</span>
                    <strong>{t("logsPage.seconds", { n: (p99 / 1000).toFixed(1) })}</strong>
                  </div>
                  <div className="latency-readout is-coverage">
                    <span>{t("logsPage.coverage")}</span>
                    <strong>
                      {matched <= sampled
                        ? t("logsPage.histogramCovered", {
                            matched: matched.toLocaleString(),
                          })
                        : t("logsPage.histogramCoverage", {
                            matched: matched.toLocaleString(),
                            sample: sampled.toLocaleString(),
                          })}
                    </strong>
                  </div>
                </div>
                <p className="latency-panel-hint">{t("logsPage.rangeScope")}</p>
              </>
            )}
          </div>
        ) : null}
      </Panel>

      <div className="logs-split">
        <Panel className="ops-list-panel">
          <form
            className="filter-bar log-filter-bar"
            onSubmit={(event) => {
              event.preventDefault();
              pagination.setPage(1);
              const changed = setFilter(
                {
                  model: modelDraft.trim() || null,
                  q: queryDraft.trim() || null,
                  client_ip: clientIPDraft.trim() || null,
                },
                false,
              );
              // 查询表示“按当前条件取最新数据”：滚动时间窗重新对齐到现在，
              // 固定时间窗且条件未变时 query key 不变，需要显式刷新。
              if (range.rolling) range.refresh();
              else if (!changed) refreshLogs();
            }}
          >
            <div className="log-filter-main">
              <div className="log-filter-query-row">
                {caps.upstream ? (
                  <div className="log-filter-select log-filter-limit">
                    <SearchableSelect
                      ariaLabel={t("logsPage.loadLimit")}
                      options={limitOptions}
                      value={String(limit)}
                      onChange={(value) => setFilter({ limit: value })}
                    />
                  </div>
                ) : null}
                {caps.upstream ? (
                  <div className="log-filter-select log-filter-channel">
                    <SearchableSelect
                      ariaLabel={t("ops.filterChannel")}
                      options={channelOptions}
                      value={String(channelId ?? 0)}
                      onChange={(value) =>
                        setFilter({ channel_id: Number(value) > 0 ? value : null })
                      }
                    />
                  </div>
                ) : null}
                <HeroInput
                  className="log-search-input"
                  type="text"
                  aria-label={t(caps.upstream ? "logsPage.search" : "logsPage.memberSearch")}
                  value={queryDraft}
                  placeholder={t(caps.upstream ? "logsPage.search" : "logsPage.memberSearch")}
                  onChange={(event) => setQueryDraft(event.target.value)}
                />
                <HeroInput
                  className="log-exact-input"
                  value={modelDraft}
                  aria-label={t("common.model")}
                  placeholder={t("common.model")}
                  onChange={(event) => setModelDraft(event.target.value)}
                />
                <div className="log-filter-select log-exact-token">
                  <SearchableSelect
                    ariaLabel={t("logsPage.token")}
                    options={tokenOptions}
                    value={String(keyIdParam ?? 0)}
                    onChange={(value) =>
                      setFilter({ downstream_key_id: Number(value) > 0 ? value : null })
                    }
                  />
                </div>
                <div className="log-filter-select log-filter-status">
                  <SearchableSelect
                    ariaLabel={t("common.status")}
                    options={[
                      { value: "all", label: t("logsPage.filterAllStatuses") },
                      { value: "success", label: t("logsPage.filterSuccess") },
                      { value: "failed", label: t("logsPage.filterFailed") },
                    ]}
                    value={statusFilter || "all"}
                    onChange={(value) => setFilter({ status: value === "all" ? null : value })}
                  />
                </div>
                <div className="log-filter-select log-filter-type">
                  <SearchableSelect
                    ariaLabel={t("logsPage.requestType")}
                    options={[
                      { value: "all", label: t("logsPage.filterAllTypes") },
                      { value: "stream", label: t("logsPage.requestType.stream") },
                      { value: "compaction", label: t("logsPage.requestType.compaction") },
                      { value: "other", label: t("logsPage.filterOtherType") },
                    ]}
                    value={requestType || "all"}
                    onChange={(value) =>
                      setFilter({ request_type: value === "all" ? null : value })
                    }
                  />
                </div>
                <HeroInput
                  className="log-ip-input"
                  type="text"
                  aria-label={t("logsPage.requestIp")}
                  placeholder={t("logsPage.requestIp")}
                  value={clientIPDraft}
                  onChange={(event) => setClientIPDraft(event.target.value)}
                />
              </div>
              <div className="log-filter-action-row">
                <div className="log-filter-left-actions">
                  <div className="log-quick-filters">
                    <div className="log-filter-switches">
                      <HeroSwitch
                        className="log-filter-toggle is-slow-filter"
                        isSelected={slowOnly}
                        aria-label={t("logsPage.slowOnly")}
                        onChange={(selected) => setFilter({ slow_only: selected ? "true" : null })}
                      >
                        <HeroSwitch.Content>{t("logsPage.slowOnly")}</HeroSwitch.Content>
                      </HeroSwitch>
                    </div>
                  </div>
                </div>
                <div className="log-filter-submit-actions">
                  <Button
                    className="log-reset-action"
                    variant="secondary"
                    type="button"
                    onClick={clearFilters}
                  >
                    {t("logsPage.reset")}
                  </Button>
                  <Button className="log-apply-action" variant="primary" type="submit">
                    {t("logsPage.query")}
                  </Button>
                  <Button
                    className="log-export-action"
                    variant="secondary"
                    icon={<Download size={15} />}
                    disabled={rows.length === 0 || logs.isPlaceholderData}
                    onClick={exportCSV}
                  >
                    {t("logsPage.export")}
                  </Button>
                  {logs.isPlaceholderData ? (
                    <span className="panel-muted" role="status">
                      {t("common.working")}
                    </span>
                  ) : null}
                </div>
              </div>
            </div>
          </form>

          <EntityState
            isLoading={logs.isPending}
            isError={logs.isError}
            error={logs.error}
            isEmpty={!rows.length}
            empty={
              hasFilters ? (
                // 空状态只描述当前结果，不猜测全站是否已有请求。
                <EmptyHero
                  title={t("logsPage.emptyFilteredTitle")}
                  body={t("logsPage.emptyFiltered")}
                  actions={
                    <Button variant="secondary" onClick={clearFilters}>
                      {t("logsPage.reset")}
                    </Button>
                  }
                />
              ) : (
                <p className="logs-empty-hint">{t("logsPage.empty")}</p>
              )
            }
            retry={() => logs.refetch()}
          >
            <ListShell
              footer={
                <PaginationBar
                  page={pagination.page}
                  totalPages={pagination.totalPages}
                  total={pagination.total}
                  pageSize={pagination.pageSize}
                  rangeStart={pagination.rangeStart}
                  rangeEnd={pagination.rangeEnd}
                  hasPrev={pagination.hasPrev}
                  hasNext={pagination.hasNext}
                  onPageChange={pagination.setPage}
                  onPageSizeChange={pagination.setPageSize}
                />
              }
            >
              <DataTable
                className="logs-table"
                headers={[
                  t("common.time"),
                  t("common.model"),
                  t("logsPage.reasoningEffort"),
                  // The operator's view of a row: which route and which
                  // channel served it, and what it cost. A member sees their
                  // own requests — the same table without the site's internals.
                  ...(caps.upstream ? [t("common.route"), t("common.channel")] : []),
                  t("logsPage.requestIp"),
                  t("common.status"),
                  t("common.tokens"),
                  ...(caps.pricing ? [t("common.cost")] : []),
                  <span className="log-latency-heading">{t("logsPage.latency")}</span>,
                  t("common.clientFamily"),
                  ...(caps.upstream ? [t("logsPage.diagnostic")] : []),
                ]}
              >
                {pageRows.map((log, rowIndex) => {
                  const streamFailed =
                    log.stream &&
                    log.status >= 200 &&
                    log.status < 300 &&
                    log.completion_outcome === "failed";
                  const expansionKey = log.request_id
                    ? `request:${log.request_id}`
                    : `log:${log.id}`;
                  return (
                    <Fragment key={log.id}>
                      <tr
                        className={`${log.status >= 400 || streamFailed ? "row-failed" : ""}${rowIndex % 2 === 1 ? " is-striped" : ""} log-row-clickable${expandedRequest === expansionKey ? " is-expanded" : ""}`}
                        onClick={() =>
                          setExpandedRequest((current) =>
                            current === expansionKey ? null : expansionKey,
                          )
                        }
                        title={t("logsPage.decisionHint")}
                      >
                        <td>{formatDate(log.created_at)}</td>
                        <td>
                          <strong className="log-model-name" title={log.model}>
                            {log.model}
                          </strong>
                          {log.upstream_model &&
                          log.upstream_model !== log.model &&
                          caps.upstream ? (
                            // Shared aliases: one client-facing name served by
                            // several real upstream models. Without this the row
                            // cannot be attributed after the fact.
                            <span
                              className="log-upstream-model"
                              title={t("logsPage.upstreamModelHint")}
                            >
                              {t("routing.memberOrigin", {
                                model: log.upstream_model,
                              })}
                            </span>
                          ) : null}
                          <small
                            className="mono"
                            title={
                              log.downstream_key_id ? keyName.get(log.downstream_key_id) : undefined
                            }
                          >
                            {log.downstream_key_id
                              ? keyName.get(log.downstream_key_id) ||
                                t("logsPage.filterMissingToken")
                              : "—"}
                          </small>
                        </td>
                        <td>
                          {log.reasoning_effort || log.reasoning_persistent ? (
                            <code className="log-effort">{reasoningSummary(log, t)}</code>
                          ) : (
                            "—"
                          )}
                        </td>
                        {caps.upstream ? (
                          <td>
                            {log.route_id ? (
                              <Link
                                to={`/models?model=${encodeURIComponent(log.route_pattern ?? "")}`}
                                title={log.route_pattern || undefined}
                              >
                                <code>{log.route_pattern || t("common.unnamedRoute")}</code>
                              </Link>
                            ) : (
                              "—"
                            )}
                          </td>
                        ) : null}
                        {caps.upstream ? (
                          <td>
                            <div className="log-channel-cell">
                              <span>
                                {channelName.get(log.channel_id) || t("common.unnamedChannel")}
                              </span>
                              {log.upstream_url ? (
                                <InfoTip
                                  label={t("logsPage.connectionAddress")}
                                  triggerLabel={t("logsPage.connectionAddress")}
                                  className="log-channel-connection-trigger"
                                  bubbleClassName="log-channel-connection-bubble"
                                  interactive
                                  content={
                                    <div className="log-channel-connection-content">
                                      <strong>{t("logsPage.connectionAddress")}</strong>
                                      <code>{log.upstream_url}</code>
                                    </div>
                                  }
                                />
                              ) : null}
                            </div>
                            {/* The whole walk, compactly: a failed-over request used to
												    appear once per channel and the operator had to stitch the
												    order together from request ids. One row, one trail. */}
                            {caps.upstream && (log.attempts?.length ?? 0) > 1 ? (
                              <FailoverTrail attempts={log.attempts!} channelName={channelName} />
                            ) : null}
                          </td>
                        ) : null}
                        <td>{log.client_ip ? <code>{log.client_ip}</code> : "—"}</td>
                        <td className="log-status-cell">
                          <div className="log-status-stack">
                            <span
                              className={`log-status-line${log.status >= 400 || streamFailed ? " is-bad" : log.status >= 300 ? " is-warn" : " is-ok"}`}
                            >
                              <span
                                className={`log-status-light${log.status >= 400 || streamFailed ? " is-bad" : log.status >= 300 ? " is-warn" : " is-ok"}`}
                                aria-hidden="true"
                              />
                              <StatusBadge
                                value={
                                  log.status >= 400 || streamFailed ? "failed" : String(log.status)
                                }
                              />
                              {log.error_brief || streamFailed ? (
                                <span className="log-error-label" title={log.error_brief}>
                                  {streamFailed
                                    ? t("logsPage.streamCompletionFailed")
                                    : log.error_brief === "upstream_concurrency_limit"
                                      ? t("logsPage.upstreamConcurrencyLimit")
                                      : isTransportType(log.error_detail)
                                        ? t(`ops.errorRules.type.${log.error_detail}`)
                                        : errorLabel(log.error_brief)}
                                </span>
                              ) : null}
                            </span>
                            {log.stream || isCompactionRequest(log.path) ? (
                              <span className="log-kind-badges">
                                {log.stream ? (
                                  <span className="log-kind-badge is-stream">
                                    {t("logsPage.requestType.stream")}
                                  </span>
                                ) : null}
                                {isCompactionRequest(log.path) ? (
                                  <span className="log-kind-badge is-compaction">
                                    {t("logsPage.requestType.compaction")}
                                  </span>
                                ) : null}
                              </span>
                            ) : null}
                          </div>
                        </td>
                        {/* 空 title 阻止继承整行的路由提示，避免遮挡明细。 */}
                        <td title="">
                          {[
                            log.total_tokens,
                            log.prompt_tokens,
                            log.completion_tokens,
                            log.cache_read_tokens,
                          ].some((value) => value != null) ? (
                            <span className="log-token-cell">
                              <span className="log-token-summary">
                                {log.prompt_tokens != null || log.completion_tokens != null ? (
                                  <strong title={t("logsPage.detail.tokenSplit")}>
                                    {(log.prompt_includes_cache_read
                                      ? Math.max(
                                          (log.prompt_tokens ?? 0) - (log.cache_read_tokens ?? 0),
                                          0,
                                        )
                                      : (log.prompt_tokens ?? 0)
                                    ).toLocaleString("en-US")}{" "}
                                    /{" "}
                                    <span>
                                      {(log.completion_tokens ?? 0).toLocaleString("en-US")}
                                    </span>
                                  </strong>
                                ) : (
                                  <strong>{(log.total_tokens ?? 0).toLocaleString("en-US")}</strong>
                                )}
                                <small>
                                  {t("logsPage.cacheReadShort", {
                                    n: (log.cache_read_tokens ?? 0).toLocaleString("en-US"),
                                  })}
                                </small>
                              </span>
                              <span
                                className="log-breakdown-hit-area"
                                onClick={(event) => event.stopPropagation()}
                              >
                                <TokenBreakdown log={log} />
                              </span>
                            </span>
                          ) : (
                            "—"
                          )}
                        </td>
                        {caps.pricing ? (
                          <td className="log-cost" title="">
                            {log.cost != null ? (
                              <span className="log-cost-cell">
                                <span>{formatCost(log.cost)}</span>
                                <span
                                  className="log-breakdown-hit-area"
                                  onClick={(event) => event.stopPropagation()}
                                >
                                  <CostBreakdown log={log} caps={caps} />
                                </span>
                              </span>
                            ) : (
                              "—"
                            )}
                          </td>
                        ) : null}
                        <td className="log-latency-cell">
                          <LatencyStack log={log} />
                        </td>
                        <td className="log-client-cell">
                          <span className="log-client" title={log.client_ua || undefined}>
                            {clientLabel(log) || "—"}
                          </span>
                        </td>
                        {caps.upstream ? (
                          <td className="log-diagnostic-action">
                            <Button
                              type="button"
                              variant="secondary"
                              onClick={(event) => {
                                event.stopPropagation();
                                setDiagnosticLog(log);
                              }}
                              aria-label={`${t("logsPage.shareDiagnostic")}: ${log.request_id || log.model}`}
                              title={t("logsPage.shareDiagnostic")}
                            >
                              {t("logsPage.shareDiagnostic")}
                            </Button>
                          </td>
                        ) : null}
                      </tr>
                      {expandedRequest === expansionKey ? (
                        <tr className="log-decision-row">
                          <td colSpan={8 + (caps.upstream ? 3 : 0) + (caps.pricing ? 1 : 0)}>
                            <div className="log-expand">
                              {/* The failover walk first: when a request was retried across
													    channels, "what happened" is a sequence, and the per-hop
													    errors are the evidence. The lineage below then describes
													    the hop that finally answered. */}
                              {caps.upstream && (log.attempts?.length ?? 0) > 1 ? (
                                <FailoverDetail
                                  attempts={log.attempts!}
                                  truncated={log.attempts_truncated}
                                  channelName={channelName}
                                />
                              ) : null}
                              {/* Where the request came from and where it went, before the
													    forensics: "who called, through what" is what an
													    operator asks first about a row they do not recognise. */}
                              {caps.upstream ? (
                                <LogChain log={log} channelName={channelName} keyName={keyName} />
                              ) : null}
                              <div className="log-expand-grid">
                                {log.error_detail ? (
                                  <div className="log-error-detail">
                                    <div className="log-error-detail-head">
                                      <strong>{t("logsPage.errorDetail")}</strong>
                                      <code>HTTP {log.status}</code>
                                    </div>
                                    <pre>
                                      {isTransportType(log.error_detail)
                                        ? t(`ops.errorRules.type.${log.error_detail}`)
                                        : log.error_detail}
                                    </pre>
                                  </div>
                                ) : null}
                                <LogDetails log={log} />
                                {caps.decision ? (
                                  <DecisionSnapshotView
                                    requestId={log.request_id}
                                    attempt={log.attempt}
                                  />
                                ) : null}
                              </div>
                            </div>
                          </td>
                        </tr>
                      ) : null}
                    </Fragment>
                  );
                })}
              </DataTable>
            </ListShell>
          </EntityState>
        </Panel>
      </div>
      {diagnosticLog ? (
        <Drawer
          title={t("logsPage.diagnostic")}
          onClose={() => {
            setDiagnosticLog(null);
            setDiagnosticCopyStatus("");
          }}
          width={680}
          className="request-diagnostic-drawer"
          footer={
            <div className="request-diagnostic-actions">
              <Button onClick={copyDiagnostic}>
                <Copy size={16} aria-hidden="true" />
                {t("logsPage.copyDiagnostic")}
              </Button>
              {diagnosticCopyStatus ? (
                <span role="status" className={`request-diagnostic-copy-${diagnosticCopyStatus}`}>
                  {t(
                    diagnosticCopyStatus === "copied"
                      ? "logsPage.diagnosticCopied"
                      : "logsPage.diagnosticCopyFailed",
                  )}
                </span>
              ) : null}
            </div>
          }
        >
          <RequestDiagnosticView
            log={diagnosticLog}
            channelName={channelName}
            keyName={keyName}
            decisionSnapshot={diagnosticSnapshot.data}
          />
        </Drawer>
      ) : null}
    </>
  );
}

export function Logs() {
  const { client, role } = useSession();
  const { t } = useI18n();
  const member = role === "member";
  const service = useMemo(() => api(client!), [client]);
  const memberAccount = useQuery({
    queryKey: ["me", "account"],
    queryFn: ({ signal }) => accountRequest<Account>("/me", { signal }),
    enabled: member,
    staleTime: 60_000,
  });
  // 成员只通过账户接口读取自己的请求记录。
  const source = useMemo<LogsSource>(
    () =>
      member
        ? memberLogsSource
        : {
            logs: (filters, signal) => service.proxyLogs(filters, signal),
            latencyHistogram: (sample, signal, window) =>
              service.proxyLogLatencyHistogram(sample, signal, window),
            channels: (signal) => service.channels(signal),
            keys: (signal) => service.keys(signal) as never,
            decisionSnapshot: (requestId, attempt, signal) =>
              service.decisionSnapshot(requestId, attempt, signal),
          },
    [member, service],
  );
  const [params] = useSearchParams();
  const rawTab = params.get("tab");
  const sections = [
    { value: "proxy", label: t("logsPage.tab.proxy") },
    { value: "live", label: t("logsPage.tab.live") },
    { value: "discovery", label: t("logsPage.tab.discovery") },
  ];
  const active = !member && (rawTab === "live" || rawTab === "discovery") ? rawTab : "proxy";

  if (!member && rawTab === "audit") {
    return <Navigate to="/system-logs" replace />;
  }
  if (member && memberAccount.isPending) return <Loading />;
  if (member && memberAccount.isError)
    return <ErrorState error={memberAccount.error} retry={() => void memberAccount.refetch()} />;
  if (member && memberAccount.data?.branding?.show_usage === false) {
    return (
      <Page
        title={t("logsPage.title")}
        description={t("logsPage.memberDescription")}
        hideHeading
        className="logs-page"
      >
        <p className="panel-hint">{t("dashboard.usageDisabled")}</p>
      </Page>
    );
  }

  const sectionLink = (value: string) => {
    const next = new URLSearchParams(params);
    if (value === "proxy") next.delete("tab");
    else {
      next.set("tab", value);
      // 渠道、模型与状态只用于筛选代理请求。
      next.delete("channel_id");
      next.delete("model");
      next.delete("status");
    }
    return { search: next.toString() };
  };

  return (
    <Page
      title={t("logsPage.title")}
      description={t(member ? "logsPage.memberDescription" : "logsPage.hubDescription")}
      hideHeading={member}
      className="logs-page"
    >
      <div className="ops-canvas">
        {!member && (
          <nav className="logs-section-nav" aria-label={t("logsPage.title")}>
            {sections.map(({ value, label }) => (
              <Link
                key={value}
                to={sectionLink(value)}
                aria-current={active === value ? "page" : undefined}
              >
                {label}
              </Link>
            ))}
          </nav>
        )}
        {active === "proxy" ? (
          <LogsView source={source} caps={member ? MEMBER_LOG_CAPS : ADMIN_LOG_CAPS} />
        ) : null}
        {active === "live" ? <LiveTracePanel /> : null}
        {active === "discovery" ? <DiscoveryPanel /> : null}
      </div>
    </Page>
  );
}
