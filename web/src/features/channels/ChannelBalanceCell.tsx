import { useQuery } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { api } from "../../api/client";
import type { ChannelOverview, FinanceItem } from "../../api/types";
import { Button, InfoTip } from "../../components/ui";
import { useI18n } from "../../i18n";
import { useSession } from "../../session";
import { useToast } from "../../toast";

/** 单行手动查余额；后台巡检取得更新的读数后，自动切回共享快照。 */
export function ChannelBalanceCell({
  overview,
  snapshot,
}: {
  overview: ChannelOverview;
  snapshot?: FinanceItem;
}) {
  const { channel } = overview;
  const { t } = useI18n();
  const { client } = useSession();
  const toast = useToast();
  const financeSupported = overview.finance_supported ?? overview.account_supported;
  const canRefresh =
    financeSupported &&
    (overview.has_user_credential || (overview.account_supported && overview.has_api_key)) &&
    overview.site_usable;
  const probe = useQuery({
    queryKey: [
      "channel-balance",
      channel.id,
      channel.site_id,
      channel.base_url,
      channel.credential_id,
    ],
    queryFn: () => api(client!).probeAccount(channel.id),
    enabled: false,
    retry: false,
  });
  const live =
    canRefresh &&
    probe.data &&
    (!snapshot?.observed_at || Date.parse(probe.data.checked_at) > Date.parse(snapshot.observed_at))
      ? probe.data
      : undefined;
  const balance = live ? live.quota : snapshot?.balance_known ? snapshot.balance : undefined;
  const reading = live ?? snapshot;
  const unlimited = reading?.unlimited_quota === true;
  const used = live
    ? live.used_quota
    : snapshot?.api_key_quota && !snapshot.api_key_used_known
      ? undefined
      : (snapshot?.quota_used ?? 0);
  const formatAmount = (value: number) => {
    const amount =
      snapshot && snapshot.quota_per_unit > 0 ? value / snapshot.quota_per_unit : value;
    const formatted = amount.toLocaleString(undefined, {
      minimumFractionDigits: 2,
      maximumFractionDigits: 2,
    });
    if (!snapshot?.unit) return t("billing.quotaPoints", { value: formatted });
    return snapshot.unit.kind === "iso" ? `${formatted} ${snapshot.unit.code}` : formatted;
  };
  const label = t("channels.refreshSiteBalance", { name: channel.name });
  const refresh = async () => {
    const result = await probe.refetch({ cancelRefetch: false });
    if (result.isError) {
      toast.pushError(result.error);
    } else if (result.data?.quota == null && !result.data?.unlimited_quota) {
      toast.push({
        tone: "info",
        message: t("channels.balanceNotReported", { name: channel.name }),
      });
    } else {
      toast.push({
        tone: "success",
        message: t("channels.balanceUpdated", { name: channel.name }),
      });
    }
  };
  const value = (
    <span className="channel-finance-values">
      <strong className="channel-finance-amount">
        {unlimited
          ? t("channels.keyQuotaUnlimited")
          : balance == null
            ? (reading?.provider_summary ?? t("channels.balanceUnavailable"))
            : formatAmount(balance)}
        {canRefresh && (
          <RefreshCw
            size={12}
            aria-hidden="true"
            className={probe.isFetching ? "spin" : undefined}
          />
        )}
      </strong>
      {(balance != null || unlimited) && (
        <span className="channel-finance-used">
          {reading?.api_key_quota && <>{t("channels.keyQuota")} · </>}
          <span>{t("channels.used")}</span> {used == null ? "—" : formatAmount(used)}
        </span>
      )}
      {balance == null && !unlimited && reading?.provider_summary ? (
        <span className="channel-finance-used">{reading.provider_summary}</span>
      ) : null}
    </span>
  );

  if (!canRefresh) {
    return balance != null || unlimited || reading?.provider_summary ? (
      value
    ) : (
      <span className="channel-finance-unavailable">
        {t("channels.balanceUnavailable")}
        <InfoTip label={t("channels.balanceUnavailableHint")} />
      </span>
    );
  }
  return (
    <Button
      variant="quiet"
      className="channel-balance-refresh"
      title={label}
      aria-busy={probe.isFetching}
      disabled={probe.isFetching}
      onClick={() => void refresh()}
    >
      <span className="sr-only">{label}: </span>
      {value}
    </Button>
  );
}
