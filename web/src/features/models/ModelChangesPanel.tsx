import { ArrowRight, ChevronDown, ChevronUp, RefreshCw, RotateCcw, Search } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { Checkbox as HeroCheckbox, Input as HeroInput } from "@heroui/react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../../api/client";
import { PaginationBar } from "../../components/PaginationBar";
import { SearchableSelect, type SelectOption } from "../../components/SearchableSelect";
import type {
  ModelChange,
  ModelDiscardPreview,
  ModelDiscardRequest,
  ModelReplacementPreview,
  ModelReplacementRequest,
} from "../../api/types";
import {
  Button,
  CheckboxControl,
  ConfirmDialog,
  Dialog,
  Empty,
  SelectControl,
} from "../../components/ui";
import { useAdminMutation } from "../../hooks/useAdminMutation";
import { useClientPagination } from "../../hooks/useClientPagination";
import { useI18n } from "../../i18n";
import { formatGroupName } from "../../lib/format";
import { useSession } from "../../session";
import "./modelChanges.css";

const INVALIDATE = [
  ["model-changes"],
  ["route-overviews"],
  ["routes"],
  ["members"],
  ["models"],
  ["explain"],
  ["missing-models"],
  ["channel-overviews"],
];
type ChangePreset = "" | "additions" | "removals" | "confirmed" | "partial" | "impact";
type Filters = {
  open: boolean;
  channel: string;
  kind: string;
  status: string;
  days: string;
  query: string;
  preset: ChangePreset;
};
const INITIAL: Filters = {
  open: false,
  channel: "",
  kind: "",
  status: "pending",
  days: "",
  query: "",
  preset: "",
};
function readFilters(): Filters {
  try {
    const saved = JSON.parse(sessionStorage.getItem("models.changes") || "{}");
    // 旧版的「符合规则」筛选并入「新增待接入」。
    if (saved?.preset === "matches") saved.preset = "additions";
    return { ...INITIAL, ...saved };
  } catch {
    return INITIAL;
  }
}

// 仅将没有路由成员受影响的移除视为无影响变更。
function harmless(item: ModelChange): boolean {
  return item.status === "pending" && item.kind === "removed" && item.members.length === 0;
}

function matchesPreset(item: ModelChange, preset: ChangePreset): boolean {
  if (preset === "confirmed") return item.confirmed === true;
  if (preset === "partial") return item.partial_keys === true;
  if (preset === "impact") return item.members.length > 0;
  return true;
}

function matchesSearch(item: ModelChange, query: string): boolean {
  if (!query || `${item.model_name} ${item.channel_name}`.toLowerCase().includes(query))
    return true;
  return item.members.some(
    (member) =>
      member.route_name.toLowerCase().includes(query) ||
      member.model_pattern.toLowerCase().includes(query),
  );
}

// Bindings a removal may delete outright: a wildcard pattern with no constant
// rewrite answers for every model it matches, so dropping it would take
// unrelated models down too.
function discardableMembers(item: ModelChange) {
  return item.members.filter((member) => member.deletable);
}

// Whole days a pending removal has gone unhandled, from first detection.
function missingDays(item: ModelChange): number {
  const detected = Date.parse(item.detected_at);
  if (Number.isNaN(detected)) return 0;
  return Math.floor((Date.now() - detected) / 86_400_000);
}

// Local extension of the model workspace: compact reminder, inline history,
// then a protected selection → server preview → explicit apply workflow.
export function ModelChangesPanel({
  openRequest = 0,
  hideWhenQuiet = false,
}: { openRequest?: number; hideWhenQuiet?: boolean } = {}) {
  const { client } = useSession();
  const { t } = useI18n();
  const navigate = useNavigate();
  const service = api(client!);
  const [filters, setFilters] = useState(readFilters);
  useEffect(() => {
    if (openRequest > 0) setFilters((current) => ({ ...current, open: true }));
  }, [openRequest]);
  const [selected, setSelected] = useState<number[]>([]);
  const [replacement, setReplacement] = useState<ModelChange[] | null>(null);
  const [discard, setDiscard] = useState<ModelChange[] | null>(null);
  const [adoption, setAdoption] = useState<number[] | null>(null);
  const [ignoreIds, setIgnoreIds] = useState<number[] | null>(null);
  const [message, setMessage] = useState("");
  const discardDone = (result: { removed: number; routes: number }) => {
    setDiscard(null);
    setSelected([]);
    setMessage(t("modelChanges.discardDone", { members: result.removed, routes: result.routes }));
  };
  const directDiscard = useAdminMutation({
    mutationFn: async (request: ModelDiscardRequest) => {
      // 已确认缺失只省略人工确认；服务端仍在事务中核对绑定和路由快照。
      const preview = await service.previewModelDiscard(request);
      return service.applyModelDiscard({ ...request, preview_token: preview.preview_token });
    },
    invalidateKeys: INVALIDATE,
    onSuccess: discardDone,
  });
  const bulkAdopt = useAdminMutation({
    mutationFn: (ids: number[]) => service.adoptModelChanges(ids, false),
    invalidateKeys: INVALIDATE,
    toastOnError: false,
    onSuccess: ({ adopted, skipped }) => {
      setAdoption(null);
      setSelected(skipped);
      setMessage(t("modelChanges.bulkAdoptDone", { done: adopted, skipped: skipped.length }));
    },
  });
  const startDiscard = (rows: ModelChange[]) => {
    setMessage("");
    if (!rows.every((row) => row.confirmed)) {
      setDiscard(rows);
      return;
    }
    directDiscard.mutate({
      change_ids: rows.map((row) => row.id),
      member_ids: [...new Set(rows.flatMap(discardableMembers).map((member) => member.member_id))],
    });
  };
  useEffect(() => {
    try {
      sessionStorage.setItem("models.changes", JSON.stringify(filters));
    } catch {
      /* Storage unavailable. */
    }
  }, [filters]);
  const changes = useQuery({
    queryKey: ["model-changes"],
    queryFn: ({ signal }) => service.modelChanges(signal),
    refetchInterval: 60_000,
  });
  const ignore = useAdminMutation({
    mutationFn: service.ignoreModelChanges,
    invalidateKeys: [["model-changes"]],
    toastOnError: false,
    onSuccess: () => {
      setIgnoreIds(null);
      setSelected([]);
    },
  });
  const items = changes.data?.items ?? [];
  const summary = changes.data?.summary;
  const pendingItems = items.filter((item) => item.status === "pending");
  const pendingAdditions = pendingItems.filter(
    (item) => item.kind === "added" && !item.adopted,
  ).length;
  const pendingRemovals = pendingItems.filter((item) => item.kind === "removed").length;
  const confirmedRemovals = pendingItems.filter(
    (item) => item.kind === "removed" && item.confirmed,
  ).length;
  const partialRemovals = pendingItems.filter(
    (item) => item.kind === "removed" && item.partial_keys,
  ).length;
  const kind = filters.preset
    ? filters.preset === "additions"
      ? "added"
      : "removed"
    : filters.kind;
  const query = filters.query.trim().toLowerCase();
  const since = Date.now() - Number(filters.days) * 86_400_000;
  const visible = items.filter(
    (item) =>
      (!filters.channel || String(item.channel_id) === filters.channel) &&
      (!kind || item.kind === kind) &&
      (!filters.status || item.status === filters.status) &&
      (!filters.days || Date.parse(item.detected_at) >= since) &&
      !(filters.status === "pending" && item.kind === "added" && item.adopted) &&
      matchesPreset(item, filters.preset) &&
      matchesSearch(item, query),
  );
  const pagination = useClientPagination(visible, 20, "model-change-history");
  const pending = visible.filter((item) => item.status === "pending");
  const chosen = pending.filter((item) => selected.includes(item.id));
  const hasRemovals = chosen.some((item) => item.kind === "removed");
  const selectedAdditions = chosen.filter((item) => item.kind === "added" && !item.adopted);
  const replaceable =
    chosen.length > 0 &&
    chosen.every(
      (item) =>
        item.kind === "removed" &&
        item.members.length > 0 &&
        item.channel_id === chosen[0]!.channel_id,
    );
  const discardable =
    chosen.length > 0 &&
    chosen.every((item) => item.kind === "removed" && discardableMembers(item).length > 0);
  // Why the delete button is off, in the operator's own terms: nothing bound to
  // delete, or a wildcard the route has not pinned to one upstream model.
  const discardHint = (item: ModelChange) =>
    !item.members.length
      ? t("modelChanges.discardNoBinding")
      : discardableMembers(item).length
        ? t("modelChanges.discardHint")
        : t("modelChanges.discardWildcard");
  const replaceDisabledHint = chosen.some((item) => item.kind !== "removed")
    ? t("modelChanges.bulkReplaceRemovalsOnly")
    : chosen.some((item) => item.members.length === 0)
      ? t("modelChanges.bulkNoMembers")
      : t("modelChanges.sameChannel");
  const discardDisabledHint = chosen.some((item) => item.kind !== "removed")
    ? t("modelChanges.bulkReplaceRemovalsOnly")
    : chosen.some((item) => item.members.length === 0)
      ? t("modelChanges.bulkNoMembers")
      : chosen.some((item) => discardableMembers(item).length === 0)
        ? t("modelChanges.bulkWildcard")
        : t("modelChanges.bulkDiscardHint");
  const selectionHints = [
    ...new Set(
      [
        hasRemovals && !replaceable ? replaceDisabledHint : "",
        hasRemovals && !discardable ? discardDisabledHint : "",
      ].filter(Boolean),
    ),
  ];
  const harmlessVisible = visible.filter(harmless);
  const busy = directDiscard.isPending || bulkAdopt.isPending || ignore.isPending;
  const channels = [
    ...new Map(items.map((item) => [item.channel_id, item.channel_name])).entries(),
  ];
  const channelOptions: SelectOption[] = [
    { value: "", label: t("modelChanges.allChannels") },
    ...channels.map(([id, name]) => ({ value: String(id), label: name })),
  ];
  const kindOptions: SelectOption[] = [
    { value: "", label: t("modelChanges.allKinds") },
    ...["added", "removed"].map((kind) => ({
      value: kind,
      label: t(`modelChanges.${kind}`),
    })),
  ];
  const statusOptions: SelectOption[] = [
    { value: "", label: t("modelChanges.allStatuses") },
    ...["pending", "ignored", "applied", "resolved"].map((status) => ({
      value: status,
      label: t(`modelChanges.${status}`),
    })),
  ];
  const timeOptions: SelectOption[] = [
    { value: "", label: t("modelChanges.allTime") },
    { value: "1", label: t("modelChanges.lastDay") },
    { value: "7", label: t("modelChanges.lastDays", { days: 7 }) },
    { value: "30", label: t("modelChanges.lastDays", { days: 30 }) },
  ];
  const canReset = Boolean(
    filters.query || filters.channel || kind || filters.days || filters.status !== INITIAL.status,
  );
  const setFilter = (patch: Partial<Filters>) => {
    setFilters((current) => ({ ...current, ...patch }));
    setSelected([]);
    pagination.setPage(1);
  };
  const togglePreset = (preset: Exclude<ChangePreset, "">) => {
    setFilter({
      open: true,
      kind: "",
      status: "pending",
      preset: filters.preset === preset ? "" : preset,
    });
  };
  if (
    hideWhenQuiet &&
    !filters.open &&
    !message &&
    !changes.isError &&
    !summary?.added &&
    !summary?.removed &&
    !summary?.confirmed
  )
    return null;
  return (
    <section className="model-changes" aria-label={t("modelChanges.title")}>
      <div className="model-changes-summary">
        <div className="model-changes-title-row">
          <RefreshCw size={15} aria-hidden="true" />
          <strong>{t("modelChanges.title")}</strong>
          <Link className="model-change-rules-link" to="/settings?tab=runtime&section=sync">
            {t("modelChanges.configureRules")}
          </Link>
          <Button
            variant="secondary"
            aria-expanded={filters.open}
            aria-controls="model-change-history"
            onClick={() => setFilter({ open: !filters.open })}
            icon={filters.open ? <ChevronUp size={14} /> : <ChevronDown size={14} />}
          >
            {t(
              filters.open
                ? "modelChanges.collapse"
                : summary && summary.added + summary.removed > 0
                  ? "modelChanges.open"
                  : "modelChanges.history",
            )}
          </Button>
        </div>
        {changes.data ? (
          <div className="model-change-summary-metrics" aria-label={t("modelChanges.summaryLabel")}>
            {pendingAdditions > 0 ? (
              <button
                type="button"
                className={`model-change-summary-chip${
                  filters.preset === "additions" ? " is-active" : ""
                }`}
                aria-label={t("modelChanges.summaryAdded", { count: pendingAdditions })}
                aria-pressed={filters.preset === "additions"}
                onClick={() => togglePreset("additions")}
              >
                <span>{t("modelChanges.summaryAddedLabel")}</span>
                <strong>{pendingAdditions}</strong>
              </button>
            ) : null}
            {pendingRemovals > 0 ? (
              <button
                type="button"
                className={`model-change-summary-chip${
                  filters.preset === "removals" ? " is-active" : ""
                }`}
                aria-label={t("modelChanges.summaryRemovals", { count: pendingRemovals })}
                aria-pressed={filters.preset === "removals"}
                onClick={() => togglePreset("removals")}
              >
                <span>{t("modelChanges.summaryRemovalsLabel")}</span>
                <strong>{pendingRemovals}</strong>
              </button>
            ) : null}
            {confirmedRemovals > 0 ? (
              <button
                type="button"
                className={`model-change-summary-chip is-danger${
                  filters.preset === "confirmed" ? " is-active" : ""
                }`}
                aria-label={t("modelChanges.summaryConfirmed", { count: confirmedRemovals })}
                aria-pressed={filters.preset === "confirmed"}
                onClick={() => togglePreset("confirmed")}
              >
                <span>{t("modelChanges.confirmedBadge")}</span>
                <strong>{confirmedRemovals}</strong>
              </button>
            ) : null}
            {summary && summary.affected_routes > 0 ? (
              <button
                type="button"
                className={`model-change-summary-chip${
                  filters.preset === "impact" ? " is-active" : ""
                }`}
                aria-label={t("modelChanges.summaryAffected", {
                  count: summary.affected_routes,
                })}
                aria-pressed={filters.preset === "impact"}
                onClick={() => togglePreset("impact")}
              >
                <span>{t("modelChanges.summaryAffectedLabel")}</span>
                <strong>{summary.affected_routes}</strong>
              </button>
            ) : null}
            {partialRemovals > 0 ? (
              <button
                type="button"
                className={`model-change-summary-chip is-warning${
                  filters.preset === "partial" ? " is-active" : ""
                }`}
                aria-label={t("modelChanges.summaryPartial", { count: partialRemovals })}
                aria-pressed={filters.preset === "partial"}
                title={t("modelChanges.summaryPartialHint")}
                onClick={() => togglePreset("partial")}
              >
                <span>{t("modelChanges.partialKeys")}</span>
                <strong>{partialRemovals}</strong>
              </button>
            ) : null}
          </div>
        ) : null}
      </div>
      {message ? <p role="status">{message}</p> : null}
      {changes.isError ? (
        <div className="inline-error" role="alert">
          {String(changes.error)}{" "}
          <Button variant="secondary" onClick={() => changes.refetch()}>
            {t("common.retry")}
          </Button>
        </div>
      ) : null}
      {filters.open ? (
        <div id="model-change-history" className="model-change-history">
          <p className="muted">
            {t(kind === "added" ? "modelChanges.rulesHint" : "modelChanges.hint")}
          </p>
          <div className="model-change-filters">
            <div className="model-change-filter-search">
              <Search aria-hidden="true" size={15} />
              <HeroInput
                type="search"
                aria-label={t("modelChanges.searchChanges")}
                placeholder={t("modelChanges.searchChanges")}
                value={filters.query}
                onChange={(e) => setFilter({ query: e.target.value })}
              />
            </div>
            <div className="model-change-filter-select">
              <SearchableSelect
                ariaLabel={t("modelChanges.allChannels")}
                options={channelOptions}
                value={filters.channel}
                onChange={(value) => setFilter({ channel: value })}
              />
            </div>
            <div className="model-change-filter-select">
              <SearchableSelect
                ariaLabel={t("modelChanges.kind")}
                options={kindOptions}
                value={kind}
                onChange={(value) => setFilter({ kind: value, preset: "" })}
              />
            </div>
            <div className="model-change-filter-select">
              <SearchableSelect
                ariaLabel={t("modelChanges.status")}
                options={statusOptions}
                value={filters.status}
                onChange={(value) => setFilter({ status: value, kind, preset: "" })}
              />
            </div>
            <div className="model-change-filter-select">
              <SearchableSelect
                ariaLabel={t("modelChanges.detectedTime")}
                options={timeOptions}
                value={filters.days}
                onChange={(value) => setFilter({ days: value })}
              />
            </div>
            <Button
              variant="secondary"
              className="model-change-filter-reset"
              disabled={!canReset}
              onClick={() => setFilter({ ...INITIAL, open: true })}
              icon={<RotateCcw size={14} aria-hidden="true" />}
            >
              {t("modelChanges.reset")}
            </Button>
          </div>
          {pending.length ? (
            <div className="model-change-bulk">
              <HeroCheckbox
                isSelected={chosen.length === pending.length}
                isIndeterminate={chosen.length > 0 && chosen.length < pending.length}
                isDisabled={busy}
                onChange={(checked) => setSelected(checked ? pending.map((item) => item.id) : [])}
              >
                <HeroCheckbox.Content>
                  <HeroCheckbox.Control>
                    <HeroCheckbox.Indicator />
                  </HeroCheckbox.Control>
                  {t("modelChanges.selectAll", { count: pending.length })}
                </HeroCheckbox.Content>
              </HeroCheckbox>
              {chosen.length ? (
                <>
                  {selectedAdditions.length ? (
                    <Button
                      disabled={busy}
                      onClick={() => {
                        bulkAdopt.reset();
                        setAdoption(selectedAdditions.map((item) => item.id));
                      }}
                    >
                      {t("modelChanges.bulkAdopt", { count: selectedAdditions.length })}
                    </Button>
                  ) : null}
                  {hasRemovals ? (
                    <>
                      <Button
                        disabled={!replaceable || busy}
                        onClick={() => setReplacement(chosen)}
                      >
                        {t("modelChanges.bulk", { count: chosen.length })}
                      </Button>
                      <Button
                        variant="secondary"
                        disabled={!discardable || busy}
                        title={discardable ? undefined : discardDisabledHint}
                        onClick={() => startDiscard(chosen)}
                      >
                        {t("modelChanges.bulkDiscard", { count: chosen.length })}
                      </Button>
                    </>
                  ) : null}
                  <Button
                    variant="secondary"
                    disabled={busy}
                    onClick={() => {
                      ignore.reset();
                      setIgnoreIds(chosen.map((item) => item.id));
                    }}
                  >
                    {t("modelChanges.ignore")}
                  </Button>
                  {selectionHints.map((hint) => (
                    <span className="muted model-change-selection-hint" key={hint}>
                      {hint}
                    </span>
                  ))}
                </>
              ) : harmlessVisible.length ? (
                <Button
                  className="model-change-ignore-harmless"
                  variant="secondary"
                  disabled={busy}
                  title={t("modelChanges.ignoreHarmlessHint")}
                  onClick={() => {
                    ignore.reset();
                    setIgnoreIds(harmlessVisible.map((item) => item.id));
                  }}
                >
                  {t("modelChanges.ignoreHarmless", { count: harmlessVisible.length })}
                </Button>
              ) : null}
            </div>
          ) : null}
          {visible.length > 20 ? (
            <PaginationBar
              {...pagination}
              onPageChange={pagination.setPage}
              onPageSizeChange={pagination.setPageSize}
            />
          ) : null}
          {changes.isPending ? (
            <Empty>{t("common.loading")}</Empty>
          ) : !visible.length ? (
            <Empty>{t("modelChanges.empty")}</Empty>
          ) : (
            <div className="model-change-list">
              {pagination.pageItems.map((item) => (
                <article
                  key={item.id}
                  className={`model-change-row ${item.kind === "added" ? "is-addition" : "is-removal"}`}
                >
                  <div className="model-change-heading">
                    {item.status === "pending" ? (
                      <CheckboxControl
                        aria-label={t("modelChanges.select", {
                          model: item.model_name,
                          channel: item.channel_name,
                        })}
                        checked={selected.includes(item.id)}
                        disabled={busy}
                        onChange={(e) =>
                          setSelected((current) =>
                            e.target.checked
                              ? [...current, item.id]
                              : current.filter((id) => id !== item.id),
                          )
                        }
                      />
                    ) : null}
                    <strong className="mono">{item.model_name}</strong>
                    <span className={item.kind === "removed" ? "model-change-warning" : "muted"}>
                      {t(`modelChanges.${item.kind}`)}
                    </span>
                    {item.status === "pending" &&
                    item.kind === "added" &&
                    item.matches_rules &&
                    !item.adopted ? (
                      <span className="model-change-match">{t("modelChanges.pendingAuto")}</span>
                    ) : (
                      <span className="muted">{t(`modelChanges.${item.status}`)}</span>
                    )}
                    {item.status === "pending" && item.kind === "added" && item.adopted ? (
                      <span
                        className="live-trace-chain-hop is-ok"
                        title={t("modelChanges.adoptedHint")}
                      >
                        {t("modelChanges.adoptedChip")}
                      </span>
                    ) : null}
                  </div>
                  <div className="model-change-meta">
                    <span>{item.channel_name}</span>
                    {item.kind === "added" && item.site_count != null ? (
                      <span>{t("modelChanges.siteCount", { count: item.site_count })}</span>
                    ) : null}
                    <time dateTime={item.detected_at}>
                      {new Date(item.detected_at).toLocaleString()}
                    </time>
                    {item.status === "pending" &&
                    item.kind === "removed" &&
                    missingDays(item) >= 1 ? (
                      <span className="muted">
                        {t("modelChanges.missingFor", { days: missingDays(item) })}
                      </span>
                    ) : null}
                    {item.kind === "removed" &&
                    (item.confirmed ||
                      item.partial_keys ||
                      (item.flap_count ?? 0) > 0 ||
                      item.runtime_blocked ||
                      item.members.some((member) => !member.deletable)) ? (
                      <span className="model-change-signals">
                        {item.partial_keys ? (
                          <span
                            className="model-change-signal is-partial"
                            title={t("modelChanges.partialKeysHint")}
                          >
                            {t("modelChanges.partialKeys")}
                          </span>
                        ) : null}
                        {item.confirmed ? (
                          <span
                            className="model-change-signal is-confirmed"
                            title={t("modelChanges.confirmedHint", { count: item.miss_count ?? 0 })}
                          >
                            {t("modelChanges.confirmedBadge")}
                          </span>
                        ) : null}
                        {(item.flap_count ?? 0) > 0 ? (
                          <span className="model-change-signal is-flap">
                            {t("modelChanges.flap", { count: item.flap_count ?? 0 })}
                          </span>
                        ) : null}
                        {item.runtime_blocked ? (
                          <span
                            className="model-change-signal is-runtime"
                            title={t("modelChanges.blockedAtHint", {
                              time: item.blocked_at
                                ? new Date(item.blocked_at).toLocaleString()
                                : "—",
                            })}
                          >
                            {t("modelChanges.runtimeBlocked")}
                          </span>
                        ) : null}
                        {item.members.some((member) => !member.deletable) ? (
                          <span
                            className="model-change-signal is-wildcard"
                            title={t("modelChanges.discardWildcard")}
                          >
                            {t("modelChanges.wildcardImpact")}
                          </span>
                        ) : null}
                      </span>
                    ) : null}
                  </div>
                  {item.kind === "removed" ? (
                    <>
                      <div className="model-change-removal-layout">
                        <div className="model-change-removal-impact">
                          <span className="model-change-detail-label">
                            {t("modelChanges.summaryAffectedLabel")}
                          </span>
                          {item.members.length ? (
                            <ul className="model-change-impacts">
                              {item.members.map((member) => (
                                <li key={member.member_id}>
                                  <strong className="mono">{member.model_pattern}</strong>
                                  {member.route_name &&
                                  member.route_name !== member.model_pattern ? (
                                    <span>{member.route_name}</span>
                                  ) : null}
                                  <span className="model-change-group">
                                    {t("modelChanges.member", {
                                      group: formatGroupName(member.group_name, t),
                                    })}
                                  </span>
                                </li>
                              ))}
                            </ul>
                          ) : (
                            <p className="muted">{t("modelChanges.noImpact")}</p>
                          )}
                        </div>
                        <div className="model-change-removal-candidates">
                          <span className="model-change-detail-label">
                            {t("modelChanges.sameSync")}
                          </span>
                          {item.candidates.length ? (
                            <div
                              className="model-change-candidates"
                              title={t("modelChanges.candidates")}
                            >
                              {item.candidates.map((name) => (
                                <code key={name}>{name}</code>
                              ))}
                            </div>
                          ) : (
                            <p className="muted">{t("modelChanges.noCandidates")}</p>
                          )}
                        </div>
                      </div>
                      {item.status === "pending" ? (
                        <div className="model-change-actions">
                          <Button
                            className="model-change-replace"
                            variant="secondary"
                            disabled={!item.members.length || directDiscard.isPending}
                            onClick={() => setReplacement([item])}
                          >
                            {t("modelChanges.replace")}
                          </Button>
                          <Button
                            className="model-change-discard"
                            variant="secondary"
                            disabled={!discardableMembers(item).length || directDiscard.isPending}
                            title={
                              !discardableMembers(item).length
                                ? discardHint(item)
                                : item.confirmed
                                  ? t("modelChanges.discardConfirmedHint")
                                  : discardHint(item)
                            }
                            onClick={() => startDiscard([item])}
                          >
                            {t(
                              item.confirmed
                                ? "modelChanges.discardConfirmed"
                                : "modelChanges.discard",
                            )}
                          </Button>
                          <Button
                            variant="secondary"
                            disabled={directDiscard.isPending}
                            onClick={() => {
                              ignore.reset();
                              setIgnoreIds([item.id]);
                            }}
                          >
                            {t("modelChanges.ignore")}
                          </Button>
                        </div>
                      ) : null}
                    </>
                  ) : null}
                  {item.status === "pending" && item.kind === "added" ? (
                    <div className="model-change-actions">
                      {!item.adopted ? (
                        <Button
                          className="model-change-adopt"
                          variant="secondary"
                          onClick={() =>
                            navigate(
                              `/models/channel/${item.channel_id}?model=${encodeURIComponent(item.model_name)}`,
                            )
                          }
                        >
                          {t("modelChanges.adopt")}
                        </Button>
                      ) : null}
                      <Button
                        variant="secondary"
                        onClick={() => {
                          ignore.reset();
                          setIgnoreIds([item.id]);
                        }}
                      >
                        {t("modelChanges.ignore")}
                      </Button>
                    </div>
                  ) : null}
                </article>
              ))}
            </div>
          )}
        </div>
      ) : null}
      {replacement ? (
        <ReplacementDialog
          changes={replacement}
          onClose={() => setReplacement(null)}
          onDone={(count) => {
            setReplacement(null);
            setSelected([]);
            setMessage(t("modelChanges.done", { count }));
          }}
        />
      ) : null}
      {discard ? (
        <DiscardDialog changes={discard} onClose={() => setDiscard(null)} onDone={discardDone} />
      ) : null}
      {adoption ? (
        <ConfirmDialog
          title={t("modelChanges.bulkAdoptTitle")}
          confirmLabel={t("modelChanges.bulkAdoptConfirmAction", { count: adoption.length })}
          message={t("modelChanges.bulkAdoptConfirm", { count: adoption.length })}
          danger={false}
          onClose={() => {
            if (!bulkAdopt.isPending) setAdoption(null);
          }}
          onConfirm={() => bulkAdopt.mutate(adoption)}
          pending={bulkAdopt.isPending}
          error={bulkAdopt.error}
        />
      ) : null}
      {ignoreIds ? (
        <ConfirmDialog
          title={t("modelChanges.ignore")}
          confirmLabel={t("modelChanges.ignore")}
          message={t("modelChanges.ignoreConfirm", { count: ignoreIds.length })}
          onClose={() => {
            if (!ignore.isPending) setIgnoreIds(null);
          }}
          onConfirm={() => ignore.mutate(ignoreIds)}
          pending={ignore.isPending}
          error={ignore.error}
        />
      ) : null}
    </section>
  );
}

function ReplacementDialog({
  changes,
  onClose,
  onDone,
}: {
  changes: ModelChange[];
  onClose: () => void;
  onDone: (count: number) => void;
}) {
  const { client } = useSession();
  const { t } = useI18n();
  const service = api(client!);
  const sourceChannel = changes[0]!.channel_id;
  const members = [
    ...new Map(
      changes.flatMap((change) => change.members).map((member) => [member.member_id, member]),
    ).values(),
  ];
  const [memberIds, setMemberIds] = useState(members.map((member) => member.member_id));
  const [crossChannel, setCrossChannel] = useState(false);
  const [targetChannel, setTargetChannel] = useState(sourceChannel);
  const [targetModel, setTargetModel] = useState("");
  const [modelQuery, setModelQuery] = useState("");
  const [preview, setPreview] = useState<{
    result: ModelReplacementPreview;
    request: ModelReplacementRequest;
  } | null>(null);
  const previewHeading = useRef<HTMLHeadingElement>(null);
  const targetModelField = useRef<HTMLLabelElement>(null);
  const previousStep = useRef(false);
  useEffect(() => {
    if (preview) previewHeading.current?.focus();
    // 返回选择步骤后，把键盘焦点交还给可搜索模型下拉框。
    else if (previousStep.current)
      targetModelField.current?.querySelector<HTMLButtonElement>("button")?.focus();
    previousStep.current = preview !== null;
  }, [preview]);
  const channels = useQuery({
    queryKey: ["channels"],
    queryFn: ({ signal }) => service.channels(signal),
  });
  const inventory = useQuery({
    queryKey: ["replacement-models", targetChannel],
    queryFn: ({ signal }) => service.discoveredModels(targetChannel, signal),
    staleTime: 0,
  });
  const candidates = new Set(
    targetChannel === sourceChannel ? changes.flatMap((change) => change.candidates) : [],
  );
  const models = [
    ...new Set(
      (inventory.data ?? []).filter((model) => model.available).map((model) => model.model_name),
    ),
  ].sort((a, b) => Number(candidates.has(b)) - Number(candidates.has(a)) || a.localeCompare(b));
  const visibleModels = models.filter(
    (model) => model.toLowerCase().includes(modelQuery.toLowerCase()) || model === targetModel,
  );
  const prepare = useAdminMutation({
    mutationFn: service.previewModelReplacement,
    toastOnError: false,
    onSuccess: (result, request) => setPreview({ result, request }),
  });
  const apply = useAdminMutation({
    mutationFn: service.applyModelReplacement,
    toastOnError: false,
    invalidateKeys: INVALIDATE,
    onSuccess: (data) => onDone(data.updated),
  });
  const busy = prepare.isPending || apply.isPending;
  const changeTarget = (channel: number) => {
    setTargetChannel(channel);
    setTargetModel("");
    setModelQuery("");
    prepare.reset();
  };
  const channelName = (id: number) =>
    channels.data?.find((channel) => channel.id === id)?.name ??
    (id === sourceChannel ? changes[0]!.channel_name : t("common.unnamedChannel"));
  return (
    <Dialog
      title={t("modelChanges.replaceTitle")}
      onClose={() => {
        if (!busy) onClose();
      }}
    >
      <p className="model-change-preserve">{t("modelChanges.preserve")}</p>
      {preview ? (
        <>
          <h3 ref={previewHeading} tabIndex={-1}>
            {t("modelChanges.previewTitle")}
          </h3>
          <div className="model-change-preview">
            {preview.result.items.map((item) => (
              <div key={item.member_id}>
                <strong className="mono">{item.model_pattern}</strong>
                <span className="muted">{item.route_name}</span>
                <div className="model-change-mapping">
                  <span>
                    {channelName(item.source_channel_id)}
                    <code>{item.source_model}</code>
                  </span>
                  <ArrowRight size={18} aria-hidden="true" />
                  <span>
                    {channelName(item.target_channel_id)}
                    <code>{item.target_model}</code>
                  </span>
                </div>
              </div>
            ))}
          </div>
          {apply.error ? (
            <div role="alert" className="inline-error">
              {t("modelChanges.stale")} {String(apply.error)}
            </div>
          ) : null}
          <div className="dialog-actions">
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => {
                setPreview(null);
                prepare.reset();
                apply.reset();
              }}
            >
              {t("modelChanges.back")}
            </Button>
            <Button
              disabled={busy || !!apply.error || !preview.result.items.length}
              onClick={() =>
                apply.mutate({ ...preview.request, preview_token: preview.result.preview_token })
              }
            >
              {busy
                ? t("common.working")
                : t("modelChanges.confirm", { count: preview.result.items.length })}
            </Button>
          </div>
        </>
      ) : (
        <>
          <fieldset disabled={busy} className="model-replacement-fields">
            <label className="check">
              <CheckboxControl
                checked={crossChannel}
                onChange={(e) => {
                  setCrossChannel(e.target.checked);
                  changeTarget(sourceChannel);
                }}
              />
              {t("modelChanges.cross")}
            </label>
            {crossChannel ? (
              <p className="model-change-warning">{t("modelChanges.crossWarning")}</p>
            ) : null}
            <label>
              {t("modelChanges.targetChannel")}
              <SelectControl
                value={targetChannel}
                disabled={!crossChannel}
                onChange={(e) => changeTarget(Number(e.target.value))}
              >
                <option value={sourceChannel}>{channelName(sourceChannel)}</option>
                {crossChannel
                  ? (channels.data ?? [])
                      .filter(
                        (channel) => channel.id !== sourceChannel && channel.status === "enabled",
                      )
                      .map((channel) => (
                        <option value={channel.id} key={channel.id}>
                          {channel.name}
                        </option>
                      ))
                  : null}
              </SelectControl>
            </label>
            {channels.isError || inventory.isError ? (
              <div className="inline-error" role="alert">
                {String(channels.error || inventory.error)}
                <Button
                  variant="secondary"
                  onClick={() => {
                    void channels.refetch();
                    void inventory.refetch();
                  }}
                >
                  {t("common.retry")}
                </Button>
              </div>
            ) : null}
            <label>
              {t("modelChanges.search")}
              <HeroInput value={modelQuery} onChange={(e) => setModelQuery(e.target.value)} />
            </label>
            <label ref={targetModelField}>
              {t("modelChanges.targetModel")}
              <SelectControl
                value={targetModel}
                disabled={inventory.isPending || inventory.isError}
                onChange={(e) => {
                  setTargetModel(e.target.value);
                  prepare.reset();
                }}
              >
                <option value="">
                  {t(inventory.isPending ? "common.loading" : "modelChanges.chooseModel")}
                </option>
                {visibleModels.map((model) => (
                  <option key={model} value={model}>
                    {model}
                    {candidates.has(model) ? ` — ${t("modelChanges.added")}` : ""}
                  </option>
                ))}
              </SelectControl>
            </label>
            {!inventory.isPending && !inventory.isError && !models.length ? (
              <p className="muted">{t("modelChanges.noTargets")}</p>
            ) : null}
            <h3>{t("modelChanges.members")}</h3>
            <div className="model-replacement-members">
              {members.map((member) => (
                <label className="check" key={member.member_id}>
                  <CheckboxControl
                    checked={memberIds.includes(member.member_id)}
                    onChange={(e) => {
                      setMemberIds((ids) =>
                        e.target.checked
                          ? [...ids, member.member_id]
                          : ids.filter((id) => id !== member.member_id),
                      );
                      prepare.reset();
                    }}
                  />
                  <span>
                    <strong className="mono">{member.model_pattern}</strong>
                    <small>
                      {member.route_name} ·{" "}
                      {t("modelChanges.member", {
                        group: formatGroupName(member.group_name, t),
                      })}
                    </small>
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          {prepare.error ? (
            <div className="inline-error" role="alert">
              {String(prepare.error)}
            </div>
          ) : null}
          <div className="dialog-actions">
            <Button variant="secondary" disabled={busy} onClick={onClose}>
              {t("common.cancel")}
            </Button>
            <Button
              disabled={
                busy || !memberIds.length || !models.includes(targetModel) || inventory.isError
              }
              onClick={() =>
                prepare.mutate({
                  change_ids: changes.map((change) => change.id),
                  member_ids: memberIds,
                  target_channel_id: targetChannel,
                  target_model: targetModel,
                })
              }
            >
              {busy ? t("common.working") : t("modelChanges.preview")}
            </Button>
          </div>
        </>
      )}
    </Dialog>
  );
}

/**
 * Handling a removal by deletion rather than by repointing: the upstream
 * retired the model, so the binding is dead weight — and the public route name
 * it sits on is a name nobody should keep calling. Two steps, like the
 * replacement dialog: the server previews exactly which members go and which
 * routes vanish with them (their LAST member), then apply carries the preview
 * token, so a route that gained a member in between is never wiped by a stale
 * click. A wildcard binding only answers for the models its pattern matches,
 * so it cannot be discarded until the route pins the upstream name.
 */
function DiscardDialog({
  changes,
  onClose,
  onDone,
}: {
  changes: ModelChange[];
  onClose: () => void;
  onDone: (result: { removed: number; routes: number }) => void;
}) {
  const { client } = useSession();
  const { t } = useI18n();
  const service = api(client!);
  const members = [
    ...new Map(
      changes.flatMap((change) => change.members).map((member) => [member.member_id, member]),
    ).values(),
  ];
  const [memberIds, setMemberIds] = useState(
    members.filter((member) => member.deletable).map((member) => member.member_id),
  );
  const [preview, setPreview] = useState<{
    result: ModelDiscardPreview;
    request: ModelDiscardRequest;
  } | null>(null);
  const previewHeading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (preview) previewHeading.current?.focus();
  }, [preview]);
  const prepare = useAdminMutation({
    mutationFn: service.previewModelDiscard,
    toastOnError: false,
    onSuccess: (result, request) => setPreview({ result, request }),
  });
  const apply = useAdminMutation({
    mutationFn: service.applyModelDiscard,
    toastOnError: false,
    invalidateKeys: INVALIDATE,
    onSuccess: (data) => onDone(data),
  });
  const busy = prepare.isPending || apply.isPending;
  return (
    <Dialog
      title={t("modelChanges.discardTitle")}
      onClose={() => {
        if (!busy) onClose();
      }}
    >
      <p className="model-change-preserve">{t("modelChanges.discardPreserve")}</p>
      {preview ? (
        <>
          <h3 ref={previewHeading} tabIndex={-1}>
            {t("modelChanges.discardPreviewTitle")}
          </h3>
          <p className="muted">
            {t("modelChanges.discardImpact", {
              members: preview.result.items.length,
              routes: preview.result.routes,
            })}
          </p>
          <div className="model-change-preview">
            {preview.result.items.map((item) => (
              <div key={item.member_id}>
                <strong className="mono">{item.model_pattern}</strong>
                <span className="muted">
                  {item.route_name} · {formatGroupName(item.group_name, t)}
                </span>
                {/* One value and what deleting it costs — not the "from → to"
                    pair the replacement preview draws. Sharing that three-column
                    grid put this note into the 18px arrow column, where it
                    rendered one character per line. */}
                <div className="model-change-note">
                  <code>{item.upstream_model}</code>
                  <span className={item.route_deleted ? "model-change-warning" : "muted"}>
                    {t(
                      item.route_deleted
                        ? "modelChanges.discardRouteDeleted"
                        : "modelChanges.discardRouteKept",
                      { count: item.route_members },
                    )}
                  </span>
                </div>
              </div>
            ))}
          </div>
          {apply.error ? (
            <div role="alert" className="inline-error">
              {t("modelChanges.discardStale")} {String(apply.error)}
            </div>
          ) : null}
          <div className="dialog-actions">
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => {
                setPreview(null);
                prepare.reset();
                apply.reset();
              }}
            >
              {t("modelChanges.back")}
            </Button>
            <Button
              disabled={busy || !!apply.error || !preview.result.items.length}
              onClick={() =>
                apply.mutate({ ...preview.request, preview_token: preview.result.preview_token })
              }
            >
              {busy
                ? t("common.working")
                : t("modelChanges.discardConfirm", { count: preview.result.items.length })}
            </Button>
          </div>
        </>
      ) : (
        <>
          <fieldset disabled={busy} className="model-replacement-fields">
            <h3>{t("modelChanges.members")}</h3>
            <div className="model-replacement-members">
              {members.map((member) => (
                <label
                  className={`check${member.deletable ? "" : " is-disabled"}`}
                  key={member.member_id}
                >
                  <CheckboxControl
                    disabled={!member.deletable}
                    checked={memberIds.includes(member.member_id)}
                    onChange={(e) => {
                      setMemberIds((ids) =>
                        e.target.checked
                          ? [...ids, member.member_id]
                          : ids.filter((id) => id !== member.member_id),
                      );
                      prepare.reset();
                    }}
                  />
                  <span>
                    <strong className="mono">{member.model_pattern}</strong>
                    <small>
                      {member.route_name} ·{" "}
                      {t("modelChanges.member", {
                        group: formatGroupName(member.group_name, t),
                      })}
                    </small>
                    {member.deletable ? null : (
                      <small className="model-change-warning">
                        {t("modelChanges.discardWildcard")}
                      </small>
                    )}
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          {prepare.error ? (
            <div className="inline-error" role="alert">
              {String(prepare.error)}
            </div>
          ) : null}
          <div className="dialog-actions">
            <Button variant="secondary" disabled={busy} onClick={onClose}>
              {t("common.cancel")}
            </Button>
            <Button
              disabled={busy || !memberIds.length}
              onClick={() =>
                prepare.mutate({
                  change_ids: changes.map((change) => change.id),
                  member_ids: memberIds,
                })
              }
            >
              {busy ? t("common.working") : t("modelChanges.discardPreview")}
            </Button>
          </div>
        </>
      )}
    </Dialog>
  );
}
