import { ExternalLink, Link2, RefreshCw, Search, SlidersHorizontal } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { api } from "../api/client";
import { useAdminMutation } from "../hooks/useAdminMutation";
import { useI18n } from "../i18n";
import { useSession } from "../session";
import {
  Button,
  ErrorState,
  Loading,
  Page,
  Panel,
  SelectControl,
  formatDate,
} from "../components/ui";
import {
  matchFreeQuotaConnections,
  sortFreeQuotaOffers,
  type FreeQuotaConnections,
} from "./freeQuotaMatch";

const COVERAGE_KEYS: Record<string, string> = {
  existing_repo: "freeQuota.existingRepo",
  manual: "freeQuota.manual",
  quota_or_free_api: "freeQuota.quotaOrFree",
};

const COVERAGE_CLASS: Record<string, string> = {
  existing_repo: "is-ready",
  manual: "is-manual",
  quota_or_free_api: "is-auto",
};

/**
 * 判断额度是否至少关联到一个已接入站点或渠道。
 */
function hasConnections(connections: FreeQuotaConnections | undefined): boolean {
  return Boolean(connections && (connections.sites.length || connections.channels.length));
}

/**
 * 展示公开的免费额度清单；本页只读，执行能力仍由签到与连接配置决定。
 */
export function FreeQuota() {
  const { client } = useSession();
  const { locale, t } = useI18n();
  const service = api(client!);
  const [query, setQuery] = useState("");
  const [coverage, setCoverage] = useState("");
  const [connectedOnly, setConnectedOnly] = useState(false);
  const inventory = useQuery({
    queryKey: ["free-quota"],
    queryFn: ({ signal }) => service.freeQuota(signal),
  });
  const sites = useQuery({
    queryKey: ["sites"],
    queryFn: ({ signal }) => service.sites(signal),
  });
  const channelOverviews = useQuery({
    queryKey: ["channel-overviews"],
    queryFn: ({ signal }) => service.channelOverviews(signal),
  });
  const refresh = useAdminMutation({
    mutationFn: service.refreshFreeQuota,
    invalidateKeys: [["free-quota"]],
  });

  const offers = useMemo(
    () => sortFreeQuotaOffers(inventory.data?.inventory.items ?? []),
    [inventory.data],
  );
  const channels = useMemo(
    () => channelOverviews.data?.map((overview) => overview.channel) ?? [],
    [channelOverviews.data],
  );
  const connectionsByOffer = useMemo(
    () =>
      new Map(
        offers.map((offer) => [
          offer.index,
          matchFreeQuotaConnections(offer, sites.data ?? [], channels),
        ]),
      ),
    [channels, offers, sites.data],
  );
  const connectionsPending = sites.isPending || channelOverviews.isPending;
  const connectionsReady = !connectionsPending && sites.isSuccess && channelOverviews.isSuccess;
  const connectionsUnavailable = sites.isError || channelOverviews.isError;
  const filtered = useMemo(() => {
    const needle = query.trim().toLocaleLowerCase();
    return offers.filter((offer) => {
      const connections = connectionsByOffer.get(offer.index);
      if (coverage && offer.coverage !== coverage) return false;
      if (connectedOnly && !hasConnections(connections)) return false;
      if (!needle) return true;
      const connectionNames = [
        ...(connections?.sites.map((site) => site.name) ?? []),
        ...(connections?.channels.map((channel) => channel.name) ?? []),
      ];
      return [
        offer.title,
        offer.provider,
        offer.amount,
        offer.coverage,
        offer.url,
        ...connectionNames,
      ]
        .join(" ")
        .toLocaleLowerCase()
        .includes(needle);
    });
  }, [connectedOnly, connectionsByOffer, coverage, offers, query]);

  return (
    <Page title={t("freeQuota.title")} hideHeading className="free-quota-page">
      <div className="free-quota-toolbar">
        <div className="free-quota-filter-surface">
          <div className="free-quota-filters">
            <label className="free-quota-search">
              <Search size={16} aria-hidden="true" />
              <input
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={t("freeQuota.search")}
                aria-label={t("freeQuota.search")}
              />
            </label>
            <div className="free-quota-filter-controls">
              <SlidersHorizontal size={14} aria-hidden="true" />
              <SelectControl
                aria-label={t("freeQuota.filter")}
                value={coverage}
                onChange={(event) => setCoverage(event.target.value)}
              >
                <option value="">{t("freeQuota.all")}</option>
                <option value="existing_repo">{t("freeQuota.existingRepo")}</option>
                <option value="manual">{t("freeQuota.manual")}</option>
                <option value="quota_or_free_api">{t("freeQuota.quotaOrFree")}</option>
              </SelectControl>
              <label
                className="free-quota-connected-only"
                title={connectionsUnavailable ? t("freeQuota.connectionUnavailable") : undefined}
              >
                <input
                  type="checkbox"
                  checked={connectedOnly}
                  disabled={!connectionsReady}
                  onChange={(event) => setConnectedOnly(event.target.checked)}
                />
                <span>{t("freeQuota.connectedOnly")}</span>
              </label>
            </div>
          </div>
          <Button
            className="free-quota-refresh"
            variant="secondary"
            icon={<RefreshCw size={15} className={refresh.isPending ? "spin" : ""} />}
            disabled={refresh.isPending}
            onClick={() => refresh.mutate()}
          >
            {refresh.isPending ? t("common.working") : t("freeQuota.refresh")}
          </Button>
        </div>
        <div className="free-quota-toolbar-meta">
          {connectionsUnavailable ? (
            <span className="free-quota-connection-error" role="status">
              {t("freeQuota.connectionUnavailable")}
            </span>
          ) : null}
          {inventory.data ? (
            <span className="free-quota-count">
              {t("freeQuota.count", { count: filtered.length })} ·{" "}
              {t("freeQuota.updated", { time: formatDate(inventory.data.fetched_at) })}
            </span>
          ) : null}
        </div>
      </div>
      {refresh.error ? <ErrorState error={refresh.error} /> : null}
      {inventory.isPending ? (
        <Loading />
      ) : inventory.isError ? (
        <ErrorState error={inventory.error} />
      ) : (
        <Panel className="free-quota-panel">
          {filtered.length ? (
            <div className="free-quota-list">
              {filtered.map((offer) => {
                const connections = connectionsByOffer.get(offer.index);
                const linkedNames = connections?.sites.length
                  ? connections.sites.map((site) => site.name)
                  : (connections?.channels.map((channel) => channel.name) ?? []);
                const uniqueLinkedNames = [...new Set(linkedNames)];
                const visibleNames = uniqueLinkedNames.slice(0, 2);
                const remainingNames = uniqueLinkedNames.length - visibleNames.length;
                const linkedLabel = [
                  visibleNames.join(locale === "zh-CN" ? "、" : ", "),
                  remainingNames ? t("freeQuota.connectedMore", { count: remainingNames }) : "",
                ]
                  .filter(Boolean)
                  .join(" ");
                return (
                  <article className="free-quota-row" key={offer.index}>
                    <div className="free-quota-main">
                      <div className="free-quota-title-line">
                        <strong>{offer.title}</strong>
                        <span
                          className={`free-quota-coverage ${COVERAGE_CLASS[offer.coverage] ?? ""}`}
                        >
                          {COVERAGE_KEYS[offer.coverage]
                            ? t(COVERAGE_KEYS[offer.coverage]!)
                            : offer.coverage}
                        </span>
                      </div>
                      <p>
                        {offer.provider}
                        {offer.amount ? ` · ${offer.amount}` : ""}
                      </p>
                      {hasConnections(connections) && connections ? (
                        <p className="free-quota-connection">
                          <Link2 size={13} aria-hidden="true" />
                          <span>{t("freeQuota.connectedTo", { names: linkedLabel })}</span>
                          <span className="free-quota-confidence">
                            {connections.confidence === "exact"
                              ? t("freeQuota.connectionExact")
                              : t("freeQuota.connectionLikely")}
                          </span>
                          {connections.sites.length && connections.channels.length ? (
                            <span className="free-quota-channel-count">
                              {t("freeQuota.channelCount", {
                                count: connections.channels.length,
                              })}
                            </span>
                          ) : null}
                        </p>
                      ) : null}
                      {offer.how ? <p className="free-quota-how">{offer.how}</p> : null}
                    </div>
                    <div className="free-quota-meta">
                      {offer.deadline ? (
                        <span className="free-quota-meta-date is-deadline">
                          <b>{t("freeQuota.deadline")}</b> {offer.deadline}
                        </span>
                      ) : null}
                      {offer.verified_at ? (
                        <span className="free-quota-meta-date">
                          <b>{t("freeQuota.verified")}</b> {offer.verified_at}
                        </span>
                      ) : null}
                      {offer.url ? (
                        <a href={offer.url} target="_blank" rel="noreferrer">
                          {t("freeQuota.details")} <ExternalLink size={12} aria-hidden="true" />
                        </a>
                      ) : null}
                    </div>
                  </article>
                );
              })}
            </div>
          ) : (
            <p className="free-quota-empty">{t("freeQuota.empty")}</p>
          )}
        </Panel>
      )}
    </Page>
  );
}
