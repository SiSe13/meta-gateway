import {
  ChevronRight,
  Clock3,
  History,
  MousePointer2,
  Pencil,
  Play,
  Plus,
  Settings2,
} from "lucide-react";
import { Input as HeroInput } from "@heroui/react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { api } from "../../api/client";
import type { CheckinCredential, Site } from "../../api/types";
import { useAdminMutation } from "../../hooks/useAdminMutation";
import { useClientPagination } from "../../hooks/useClientPagination";
import { useI18n } from "../../i18n";
import { useSession } from "../../session";
import { useToast } from "../../toast";
import {
  SCHEDULE_PRESETS,
  scheduleFromSettings,
  settingsFromSchedule,
  type SchedulePresetId,
} from "../../lib/schedulePresets";
import { PaginationBar } from "../../components/PaginationBar";
import { UiDatePicker } from "../../components/UiDatePicker";
import { SearchableSelect } from "../../components/SearchableSelect";
import {
  Button,
  CheckboxControl,
  ConfirmDialog,
  DataTable,
  Dialog,
  ErrorState,
  IconButton,
  Loading,
  Panel,
  StatusBadge,
  formatDate,
} from "../../components/ui";
import { CheckinTimePicker } from "./CheckinTimePicker";
import {
  CheckinSettingsDialog,
  type CheckinSettingsTarget,
} from "../channels/CheckinSettingsDialog";
import { checkinNeedsPlatformUserID, siteSupportsCheckin } from "../channels/helpers";

/** Human-readable check-in category; falls back to the raw code. */
function checkinCategoryLabel(
  category: string,
  t: (key: string, vars?: Record<string, string | number>) => string,
): string {
  const key = `ops.checkinCategory.${category}`;
  const translated = t(key);
  // i18n returns the key itself when missing.
  if (translated === key) return category;
  return translated;
}

/** 将签到来源码转换为当前语言的名称。 */
function checkinSourceLabel(source: string, t: (key: string) => string): string {
  if (source === "manual") return t("ops.checkin.sourceManual");
  if (source === "scheduled") return t("ops.checkin.sourceScheduled");
  return source;
}

/** 签到奖励仅在展示时取整或保留两位小数。 */
function formatRewardAmount(amount: number, locale: string): string {
  return amount.toLocaleString(locale, {
    minimumFractionDigits: Number.isInteger(amount) ? 0 : 2,
    maximumFractionDigits: 2,
  });
}

function siteDisplayName(
  siteId: number,
  sitesById: Map<number, { name: string; base_url: string }>,
  t: (key: string, vars?: Record<string, string | number>) => string,
): string {
  const site = sitesById.get(siteId);
  return site?.name.trim() || site?.base_url.trim() || t("common.siteId", { id: siteId });
}

// localDateBounds 将浏览器本地日期转换为左闭右开的 RFC3339 时间范围。
function localDateBounds(day: string): { since: string; until: string } | null {
  if (!day) return null;
  const start = new Date(`${day}T00:00:00`);
  if (Number.isNaN(start.getTime())) return null;
  const end = new Date(start);
  end.setDate(end.getDate() + 1);
  return { since: start.toISOString(), until: end.toISOString() };
}

// todayLocalDate 返回浏览器本地日历日期作为默认筛选值。
function todayLocalDate(): string {
  const now = new Date();
  const pad = (value: number) => String(value).padStart(2, "0");
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
}

type CredentialSiteRow = {
  siteId: number;
  siteName: string;
  siteBaseUrl: string;
  sitePlatform: string;
  canAdd: boolean;
  credentials: CheckinCredential[];
};

type CredentialTaskRow = Omit<CredentialSiteRow, "credentials"> & {
  key: string;
  credential: CheckinCredential | null;
};

export function CheckinsPanel() {
  const { client } = useSession();
  const { t, locale } = useI18n();
  const toast = useToast();
  const s = api(client!);
  const qc = useQueryClient();
  const [status, setStatus] = useState("");
  const [siteId, setSiteId] = useState("");
  const [date, setDate] = useState(todayLocalDate);
  const [confirmRun, setConfirmRun] = useState(false);
  const [confirmCredential, setConfirmCredential] = useState<CheckinCredential | null>(null);
  const [credentialSiteId, setCredentialSiteId] = useState("");
  const [enabledOnly, setEnabledOnly] = useState(false);
  const [scheduleOpen, setScheduleOpen] = useState(false);
  const [credentialDialog, setCredentialDialog] = useState<CheckinSettingsTarget | null>(null);
  const runtime = useQuery({
    queryKey: ["runtime-settings"],
    queryFn: ({ signal }) => s.runtimeSettings(signal),
  });
  const [scheduleDraft, setScheduleDraft] = useState<{
    preset: SchedulePresetId;
    cron: string;
  } | null>(null);
  useEffect(() => {
    if (scheduleDraft) return;
    if (!runtime.data?.editable) return;
    setScheduleDraft(
      scheduleFromSettings({
        enabled: runtime.data.editable.checkin_enabled,
        cron: runtime.data.editable.checkin_cron,
      }),
    );
  }, [runtime.data, scheduleDraft]);
  const saveSchedule = useAdminMutation({
    mutationFn: async (next: { enabled: boolean; cron: string }) => {
      const { data } = await runtime.refetch({ throwOnError: true });
      const editable = data?.editable;
      if (!editable) throw new Error("runtime settings unavailable");
      return s.updateRuntimeSettings({
        ...editable,
        checkin_enabled: next.enabled,
        checkin_cron: next.cron,
      });
    },
    invalidateKeys: [["runtime-settings"]],
    onSuccess: () => {
      setScheduleOpen(false);
      toast.push({ tone: "success", message: t("ops.checkin.scheduleSaved") });
    },
  });
  const logs = useQuery({
    queryKey: ["checkin-logs", status, siteId, date],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({ limit: "500" });
      if (status) params.set("status", status);
      if (siteId) params.set("site_id", siteId);
      const bounds = localDateBounds(date);
      if (bounds) {
        params.set("since", bounds.since);
        params.set("until", bounds.until);
      }
      return s.checkinLogs(`?${params.toString()}`, signal);
    },
    retry: (failureCount, error) => {
      const message = error instanceof Error ? error.message : String(error);
      if (/plugin_disabled/i.test(message)) return false;
      const statusCode = (error as { status?: number } | null)?.status;
      if (statusCode === 404) return false;
      return failureCount < 2;
    },
  });
  const credentials = useQuery({
    queryKey: ["checkin-credentials"],
    queryFn: ({ signal }) => s.checkinCredentials(signal),
  });
  const sites = useQuery({
    queryKey: ["sites"],
    queryFn: ({ signal }) => s.sites(signal),
  });
  const sitesById = useMemo(() => {
    const map = new Map<number, Site>();
    for (const site of sites.data ?? []) {
      map.set(site.id, site);
    }
    return map;
  }, [sites.data]);
  const run = useMutation({
    mutationFn: s.runAllCheckins,
    onSuccess: (result) => {
      setConfirmRun(false);
      void qc.invalidateQueries({ queryKey: ["checkin-logs"] });
      void qc.invalidateQueries({ queryKey: ["checkin-credentials"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      void qc.invalidateQueries({ queryKey: ["channel-overviews"] });
      // The result strip below the table is easy to miss — especially when the
      // table is long. A toast makes a manual run's outcome explicit, and a
      // failed count is surfaced as an error rather than a quiet summary.
      toast.push({
        tone: result.failure_count > 0 ? "error" : "success",
        message: t("ops.checkinRunDone", {
          success: result.success_count,
          failure: result.failure_count,
          skipped: result.skipped_count,
        }),
      });
    },
    onError: (error) => {
      setConfirmRun(false);
      toast.pushError(error);
    },
  });
  const runOne = useAdminMutation({
    mutationFn: (credentialId: number) => s.runCredential(credentialId),
    invalidateKeys: [
      ["checkin-logs"],
      ["checkin-credentials"],
      ["credentials"],
      ["channel-overviews"],
    ],
    onSuccess: (result) => {
      setConfirmCredential(null);
      toast.push({
        tone: result.status === "success" ? "success" : "error",
        message: t("ops.checkin.runOneDone", {
          status:
            result.status === "success"
              ? t("ops.checkinCategory.checked_in")
              : checkinCategoryLabel(result.category, t),
        }),
      });
    },
    onError: (error) => {
      setConfirmCredential(null);
      toast.pushError(error);
    },
  });
  const checkinRows = logs.data ?? [];
  const credentialRows = useMemo(() => credentials.data ?? [], [credentials.data]);
  const credentialRowsBySite = useMemo(() => {
    const grouped = new Map<number, CheckinCredential[]>();
    for (const item of credentialRows) {
      const existing = grouped.get(item.site_id);
      if (existing) existing.push(item);
      else grouped.set(item.site_id, [item]);
    }
    return grouped;
  }, [credentialRows]);
  const credentialSiteRows = useMemo(() => {
    const rows: CredentialSiteRow[] = [];
    for (const site of sites.data ?? []) {
      const items = credentialRowsBySite.get(site.id) ?? [];
      const canAdd = siteSupportsCheckin(site.platform);
      if (!canAdd) continue;
      rows.push({
        siteId: site.id,
        siteName: site.name.trim() || site.base_url,
        siteBaseUrl: site.base_url,
        sitePlatform: site.platform,
        canAdd,
        credentials: items,
      });
    }
    return rows;
  }, [credentialRowsBySite, sites.data]);
  const credentialSiteOptions = useMemo(
    () =>
      credentialSiteRows.map((row) => ({
        value: String(row.siteId),
        label: row.siteName,
      })),
    [credentialSiteRows],
  );
  const credentialTaskRows = useMemo(() => {
    const rows: CredentialTaskRow[] = [];
    for (const site of credentialSiteRows) {
      if (site.credentials.length === 0) {
        if (!site.canAdd) continue;
        rows.push({
          key: `site:${site.siteId}`,
          siteId: site.siteId,
          siteName: site.siteName,
          siteBaseUrl: site.siteBaseUrl,
          sitePlatform: site.sitePlatform,
          canAdd: site.canAdd,
          credential: null,
        });
        continue;
      }
      for (const credential of site.credentials) {
        rows.push({
          key: `credential:${credential.credential_id}`,
          siteId: site.siteId,
          siteName: credential.site_name || site.siteName,
          siteBaseUrl: credential.site_base_url || site.siteBaseUrl,
          sitePlatform: credential.site_platform || site.sitePlatform,
          canAdd: site.canAdd,
          credential,
        });
      }
    }
    return rows;
  }, [credentialSiteRows]);
  const filteredCredentialRows = useMemo(
    () =>
      credentialTaskRows.filter((row) => {
        if (credentialSiteId && String(row.siteId) !== credentialSiteId) return false;
        return !enabledOnly || Boolean(row.credential?.checkin_enabled);
      }),
    [credentialSiteId, credentialTaskRows, enabledOnly],
  );
  const credentialPagination = useClientPagination(
    filteredCredentialRows,
    10,
    "checkin-credentials",
  );
  const credentialState = (item: CheckinCredential) => {
    if (!item.checkin_supported) return t("ops.checkin.credentialUnsupported");
    if (!item.credential_ready) return t("ops.checkin.credentialMissing");
    if (!item.has_credential) return t("ops.checkin.credentialMissing");
    if (item.status !== "enabled") return t("ops.checkinCategory.credential_disabled");
    if (item.needs_platform_user_id && !item.has_platform_user_id) {
      return t("ops.checkin.credentialNeedUserID");
    }
    return item.checkin_enabled
      ? t("ops.checkin.credentialEnabled")
      : t("ops.checkin.credentialDisabled");
  };
  const finance = useQuery({
    queryKey: ["finance"],
    queryFn: ({ signal }) => s.finance(signal),
    enabled: checkinRows.some(
      (row) => row.reward_kind !== "reward" && /^\d+$/.test(row.reward ?? ""),
    ),
    staleTime: 60_000,
  });
  const quotaBySite = useMemo(() => {
    const rates = new Map<number, { rate: number; source?: "site" | "default" }>();
    for (const item of finance.data?.items ?? []) {
      if (item.site_id && item.quota_per_unit > 0) {
        rates.set(item.site_id, {
          rate: item.quota_per_unit,
          source: item.quota_per_unit_source,
        });
      }
    }
    return rates;
  }, [finance.data]);
  const checkinPagination = useClientPagination(checkinRows, 15);
  const enabledCredentialCount = credentialRows.filter((item) => item.checkin_enabled).length;

  const schedule = scheduleDraft ?? { preset: "off" as const, cron: "" };
  const scheduleDirty =
    runtime.data != null &&
    scheduleDraft != null &&
    (scheduleDraft.preset === "off"
      ? runtime.data.editable.checkin_enabled
      : !runtime.data.editable.checkin_enabled ||
        runtime.data.editable.checkin_cron !== scheduleDraft.cron);

  return (
    <>
      <Panel
        className="checkin-credentials-panel"
        title={t("ops.checkin.credentialsTitle")}
        titleHelp={t("ops.checkin.credentialsHint")}
        collapsible
        defaultOpen={false}
        storageKey="checkin-credentials"
        summary={t("ops.checkin.credentialsSummary", {
          total: credentialRows.length,
          enabled: enabledCredentialCount,
        })}
      >
        <div className="checkin-credential-toolbar">
          <div className="checkin-credential-filters">
            <SearchableSelect
              ariaLabel={t("ops.checkin.credentialFilter")}
              value={credentialSiteId}
              onChange={(value) => {
                setCredentialSiteId(value);
                credentialPagination.setPage(1);
              }}
              options={[
                { value: "", label: t("ops.checkin.allCredentialSites") },
                ...credentialSiteOptions,
              ]}
            />
            <label className="check checkin-enabled-only">
              <CheckboxControl
                checked={enabledOnly}
                onChange={(event) => {
                  setEnabledOnly(event.target.checked);
                  credentialPagination.setPage(1);
                }}
                aria-label={t("ops.checkin.enabledOnly")}
              />
              <span>{t("ops.checkin.enabledOnly")}</span>
            </label>
          </div>
        </div>
        {credentials.isPending ? (
          <Loading />
        ) : credentials.isError ? (
          <ErrorState error={credentials.error} />
        ) : filteredCredentialRows.length ? (
          <DataTable
            headers={[
              t("ops.checkin.credentialSite"),
              t("ops.checkin.credentialAccounts"),
              t("ops.checkin.credentialState"),
              t("ops.checkin.credentialResult"),
              "",
            ]}
          >
            {credentialPagination.pageItems.map((row) => {
              const credential = row.credential;
              return (
                <tr key={row.key}>
                  <td className="checkin-credential-site">
                    <strong>{row.siteName}</strong>
                    <small>{row.sitePlatform}</small>
                  </td>
                  <td className="checkin-credential-owner">
                    {credential ? (
                      <div className="checkin-credential-account">
                        <span>
                          {credential.kind === "session"
                            ? t("ops.checkin.credentialSession")
                            : t("ops.checkin.credentialAccessToken")}
                          {credential.auth_mode?.trim().toLowerCase() === "cookie"
                            ? ` · ${t("ops.checkin.credentialCookie")}`
                            : ""}
                        </span>
                        <small>#{credential.credential_id}</small>
                      </div>
                    ) : (
                      <span className="muted">{t("ops.checkin.credentialNone")}</span>
                    )}
                  </td>
                  <td className="checkin-credential-task-state">
                    {credential ? (
                      <span
                        className={`checkin-credential-state ${
                          credential.checkin_enabled && credential.checkin_supported ? "is-on" : ""
                        }`}
                      >
                        {credentialState(credential)}
                      </span>
                    ) : (
                      <span className="checkin-credential-state">
                        {t("ops.checkin.credentialUnconfigured")}
                      </span>
                    )}
                  </td>
                  <td className="checkin-credential-latest">
                    {credential?.last_run_at ? (
                      <>
                        <StatusBadge value={credential.last_run_status ?? ""} />
                        <small>{formatDate(credential.last_run_at)}</small>
                      </>
                    ) : credential ? (
                      <span className="muted">{t("ops.checkin.credentialNeverRun")}</span>
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </td>
                  <td className="checkin-credential-action">
                    <div className="checkin-credential-actions">
                      {!credential && row.canAdd ? (
                        <IconButton
                          label={`${t("ops.checkin.addCredential")}: ${row.siteName}`}
                          title={`${t("ops.checkin.addCredential")}: ${row.siteName}`}
                          onClick={() =>
                            setCredentialDialog({
                              kind: "new",
                              siteId: row.siteId,
                              sitePlatform: row.sitePlatform,
                              needsPlatformUserID: checkinNeedsPlatformUserID(row.sitePlatform),
                              manageCheckin: true,
                            })
                          }
                        >
                          <Plus size={15} aria-hidden="true" />
                        </IconButton>
                      ) : null}
                      {credential ? (
                        <IconButton
                          label={`${t("ops.checkin.editCredential")}: ${row.siteName}`}
                          title={`${t("ops.checkin.editCredential")}: ${row.siteName}`}
                          onClick={() =>
                            setCredentialDialog({
                              kind: "credential",
                              credentialId: credential.credential_id,
                              siteId: credential.site_id,
                              sitePlatform: credential.site_platform,
                              enabled: credential.checkin_enabled,
                              needsPlatformUserID: credential.needs_platform_user_id,
                              checkinSupported: credential.checkin_supported,
                              manageCheckin: true,
                            })
                          }
                        >
                          <Pencil size={15} aria-hidden="true" />
                        </IconButton>
                      ) : null}
                      {credential ? (
                        <IconButton
                          label={`${t("ops.checkin.runOne")}: ${row.siteName}`}
                          title={`${t("ops.checkin.runOne")}: ${row.siteName}`}
                          disabled={
                            runOne.isPending ||
                            !credential.credential_ready ||
                            !credential.checkin_supported ||
                            credential.status !== "enabled"
                          }
                          onClick={() => setConfirmCredential(credential)}
                        >
                          <Play size={15} aria-hidden="true" />
                        </IconButton>
                      ) : null}
                    </div>
                  </td>
                </tr>
              );
            })}
          </DataTable>
        ) : (
          <p className="muted checkin-credentials-empty">
            {enabledOnly
              ? t("ops.checkin.noMatchingCredentials")
              : credentialSiteId
                ? t("ops.checkin.noCredentialsForSite")
                : t("ops.checkin.noCredentials")}
          </p>
        )}
        <PaginationBar
          page={credentialPagination.page}
          totalPages={credentialPagination.totalPages}
          total={credentialPagination.total}
          pageSize={credentialPagination.pageSize}
          rangeStart={credentialPagination.rangeStart}
          rangeEnd={credentialPagination.rangeEnd}
          hasPrev={credentialPagination.hasPrev}
          hasNext={credentialPagination.hasNext}
          onPageChange={credentialPagination.setPage}
          onPageSizeChange={credentialPagination.setPageSize}
        />
      </Panel>
      <Panel
        className="ops-list-panel checkin-history-panel"
        actions={
          <div className="checkin-log-toolbar">
            <div className="checkin-log-heading">
              <History size={19} aria-hidden="true" />
              <h2>{t("ops.checkin.historyTitle")}</h2>
              {logs.isSuccess && <span>{checkinRows.length}</span>}
            </div>
            <div className="checkin-log-filters">
              <SearchableSelect
                ariaLabel={t("ops.checkin.siteFilter")}
                value={siteId}
                onChange={setSiteId}
                options={[
                  { value: "", label: t("ops.checkin.allSites") },
                  ...(sites.data ?? []).map((site) => ({
                    value: String(site.id),
                    label: site.name.trim() || site.base_url || t("common.siteId", { id: site.id }),
                  })),
                ]}
              />
              <UiDatePicker
                ariaLabel={t("ops.checkin.dateFilter")}
                value={date}
                onChange={setDate}
              />
              <SearchableSelect
                ariaLabel={t("ops.statusFilter")}
                value={status}
                onChange={setStatus}
                options={[
                  { value: "", label: t("ops.allStatuses") },
                  { value: "success", label: t("status.success") },
                  { value: "failed", label: t("status.failed") },
                  { value: "unconfirmed", label: t("status.unconfirmed") },
                  { value: "skipped", label: t("status.skipped") },
                ]}
              />
            </div>
            <div className="checkin-log-actions">
              <Button
                className="checkin-run-button"
                icon={<Play size={16} />}
                disabled={run.isPending}
                onClick={() => setConfirmRun(true)}
              >
                {run.isPending ? t("ops.running") : t("ops.runEnabled")}
              </Button>
              <Button
                variant="secondary"
                icon={<Settings2 size={16} />}
                disabled={scheduleDraft == null}
                onClick={() => setScheduleOpen(true)}
              >
                {t("ops.checkin.settings")}
              </Button>
            </div>
          </div>
        }
      >
        {run.error && <ErrorState error={run.error} />}
        {run.data && (
          <div className="result-strip">
            <StatusBadge value={run.data.failure_count > 0 ? "failed" : "success"} />
            <span>
              {t("ops.checkinSummary", {
                success: run.data.success_count,
                failure: run.data.failure_count,
                skipped: run.data.skipped_count,
              })}
            </span>
          </div>
        )}
        {logs.isPending ? (
          <Loading />
        ) : logs.isError ? (
          <ErrorState error={logs.error} />
        ) : (
          <>
            <DataTable
              headers={[
                t("common.site"),
                t("common.status"),
                t("common.source"),
                t("ops.checkinDetail"),
                t("common.reward"),
                t("common.latency"),
                t("common.time"),
              ]}
              empty={!checkinRows.length}
              fill
            >
              {checkinPagination.pageItems.map((l) => {
                const raw = l.reward ?? "";
                const amount = Number(raw);
                const financeRate = quotaBySite.get(l.site_id);
                const siteRate = financeRate?.rate;
                const isNewApi = sitesById.get(l.site_id)?.platform === "new-api";
                const rate = siteRate ?? (isNewApi ? 500000 : 0);
                const legacyQuota =
                  !l.reward_kind && l.category === "checked_in" && rate > 0 && amount >= rate;
                const convert =
                  /^\d+$/.test(raw) &&
                  Number.isSafeInteger(amount) &&
                  rate > 0 &&
                  (l.reward_kind === "quota" || legacyQuota);
                const reward = convert
                  ? t(
                      legacyQuota || financeRate?.source !== "site"
                        ? "ops.checkin.rewardEstimated"
                        : "ops.checkin.rewardBalance",
                      { amount: formatRewardAmount(amount / rate, locale) },
                    )
                  : /^[+-]?\d*\.\d+$/.test(raw) && Math.abs(amount) < Number.MAX_SAFE_INTEGER
                    ? formatRewardAmount(amount, locale)
                    : raw;
                const label = checkinCategoryLabel(l.category, t);
                const message = l.message?.trim();
                const hasDetail =
                  l.status !== "success" &&
                  message &&
                  message !== label &&
                  message.toLowerCase() !== l.category.toLowerCase();
                return (
                  <tr key={l.id}>
                    <td className="checkin-row-site">
                      <strong>{siteDisplayName(l.site_id, sitesById, t)}</strong>
                    </td>
                    <td className="checkin-row-status">
                      <StatusBadge value={l.status} />
                    </td>
                    <td className="checkin-row-source">
                      <span>
                        {l.source === "scheduled" ? (
                          <Clock3 size={13} aria-hidden="true" />
                        ) : l.source === "manual" ? (
                          <MousePointer2 size={13} aria-hidden="true" />
                        ) : null}
                        {checkinSourceLabel(l.source, t)}
                      </span>
                    </td>
                    <td className="checkin-row-detail">
                      {hasDetail ? (
                        <details>
                          <summary>
                            <ChevronRight size={14} aria-hidden="true" />
                            <span>{label}</span>
                            <small aria-hidden="true">{message}</small>
                          </summary>
                          <p>{message}</p>
                        </details>
                      ) : (
                        <span>{label}</span>
                      )}
                    </td>
                    <td className="checkin-row-reward" data-label={t("common.reward")}>
                      {reward ? (
                        <span
                          title={convert ? t("ops.checkin.rewardBasis", { raw, rate }) : undefined}
                        >
                          {reward}
                        </span>
                      ) : (
                        <span className="is-empty">—</span>
                      )}
                    </td>
                    <td className="checkin-row-latency" data-label={t("common.latency")}>
                      {t("common.ms", { n: l.latency_ms })}
                    </td>
                    <td className="checkin-row-time">{formatDate(l.ran_at)}</td>
                  </tr>
                );
              })}
            </DataTable>
            <PaginationBar
              page={checkinPagination.page}
              totalPages={checkinPagination.totalPages}
              total={checkinPagination.total}
              pageSize={checkinPagination.pageSize}
              rangeStart={checkinPagination.rangeStart}
              rangeEnd={checkinPagination.rangeEnd}
              hasPrev={checkinPagination.hasPrev}
              hasNext={checkinPagination.hasNext}
              onPageChange={checkinPagination.setPage}
              onPageSizeChange={checkinPagination.setPageSize}
            />
          </>
        )}
        {confirmRun ? (
          <ConfirmDialog
            className="checkin-run-dialog"
            danger={false}
            title={t("ops.runEnabled")}
            message={t("ops.runEnabledConfirm")}
            confirmLabel={t("ops.runEnabled")}
            pending={run.isPending}
            error={run.error}
            onClose={() => setConfirmRun(false)}
            onConfirm={() => run.mutate()}
          />
        ) : null}
        {confirmCredential ? (
          <ConfirmDialog
            className="checkin-run-dialog"
            danger={false}
            title={t("ops.checkin.runOneConfirm")}
            message={t("ops.checkin.runOneMessage")}
            confirmLabel={t("ops.checkin.runOne")}
            pending={runOne.isPending}
            error={runOne.error}
            onClose={() => setConfirmCredential(null)}
            onConfirm={() => runOne.mutate(confirmCredential.credential_id)}
          />
        ) : null}
      </Panel>
      {scheduleOpen ? (
        <Dialog
          className="checkin-settings-dialog"
          title={t("ops.checkin.scheduleTitle")}
          onClose={() => setScheduleOpen(false)}
          busy={saveSchedule.isPending}
          actions={
            <>
              <Button variant="secondary" onClick={() => setScheduleOpen(false)}>
                {t("common.cancel")}
              </Button>
              <Button
                disabled={!scheduleDirty || saveSchedule.isPending || scheduleDraft == null}
                onClick={() =>
                  scheduleDraft && saveSchedule.mutate(settingsFromSchedule(scheduleDraft))
                }
              >
                {saveSchedule.isPending ? t("common.working") : t("ops.checkin.scheduleSave")}
              </Button>
            </>
          }
        >
          <p className="panel-lede muted">{t("ops.checkin.scheduleLede")}</p>
          <label className="check checkin-schedule-toggle">
            <CheckboxControl
              aria-label={t("ops.checkin.scheduleEnabled")}
              disabled={saveSchedule.isPending || scheduleDraft == null}
              checked={schedule.preset !== "off"}
              onChange={(e) => {
                if (!scheduleDraft) return;
                setScheduleDraft(
                  e.target.checked
                    ? { preset: "daily", cron: "0 8 * * *" }
                    : { preset: "off", cron: scheduleDraft.cron },
                );
              }}
            />
            <span>{t("ops.checkin.scheduleEnabled")}</span>
          </label>
          {schedule.preset !== "off" ? (
            <div className="form-grid is-spaced">
              <label className="field">
                <span>{t("ops.checkin.schedulePreset")}</span>
                <SearchableSelect
                  ariaLabel={t("ops.checkin.schedulePreset")}
                  disabled={saveSchedule.isPending}
                  value={schedule.preset}
                  onChange={(value) => {
                    const preset = value as SchedulePresetId;
                    if (!scheduleDraft) return;
                    const known = SCHEDULE_PRESETS.find((item) => item.id === preset);
                    setScheduleDraft({
                      preset,
                      cron:
                        preset === "custom"
                          ? scheduleDraft.cron
                          : (known?.cron ?? scheduleDraft.cron),
                    });
                  }}
                  options={SCHEDULE_PRESETS.filter((item) => item.id !== "off").map((item) => ({
                    value: item.id,
                    label: t(`ops.schedule.preset.${item.id}`),
                  }))}
                />
              </label>
              {schedule.preset === "custom" || schedule.preset === "daily" ? (
                <label className="field">
                  <span>{t("ops.checkin.scheduleCron")}</span>
                  <CheckinTimePicker
                    value={schedule.cron}
                    disabled={saveSchedule.isPending}
                    onChange={(cron) => setScheduleDraft({ preset: "custom", cron })}
                  />
                </label>
              ) : (
                <div className="field">
                  <span>{t("ops.checkin.scheduleCron")}</span>
                  <HeroInput className="mono" disabled value={schedule.cron} readOnly />
                </div>
              )}
            </div>
          ) : null}
          {runtime.data ? (
            <p className="ops-panel-context">
              <span>
                {t("ops.checkin.scheduleSource", {
                  source: t(
                    runtime.data.source === "admin_override"
                      ? "ops.runtime.sourceAdmin"
                      : "ops.runtime.sourceEnvironment",
                  ),
                })}
                {runtime.data.has_override ? "" : ` ${t("ops.checkin.scheduleEnvHint")}`}
              </span>
            </p>
          ) : null}
        </Dialog>
      ) : null}
      {credentialDialog ? (
        <CheckinSettingsDialog
          target={credentialDialog}
          t={t}
          onClose={() => setCredentialDialog(null)}
        />
      ) : null}
    </>
  );
}
