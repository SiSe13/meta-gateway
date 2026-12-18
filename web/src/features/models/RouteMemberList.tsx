import { useState } from "react";
import { Button as HeroButton, Checkbox as HeroCheckbox } from "@heroui/react";
import { BillingRuleDialog } from "./BillingRulePanel";
import { nativeAmount } from "./pricingTypes";
import { GripVertical, Network, Power, RotateCcw, Shield, Target } from "lucide-react";
import type { FinanceItem, Route, RoutingCandidate } from "../../api/types";
import { useAvailability } from "../../hooks/useAvailability";
import { AvailabilityIndicator } from "../../components/AvailabilityIndicator";
import { ActionMenu } from "../../components/ActionMenu";
import { StatusBadge } from "../../components/ui";
import { CooldownHint } from "./CooldownHint";
import { memberActions } from "./memberActions";
import { candidateState, isActiveCooldown, originModelOf, sortMembers } from "./routingPolicy";

/**
 * The routing list for one route: a row per member, with the controls that decide
 * what the gateway will actually use.
 *
 * Each row carries a lot of derived truth — where the member's model name came
 * from, the effective weight after the router's scoring, whether the operator
 * protected it from automatic changes, whether it is in cooldown or out of
 * credit, and whether a cooldown is current or already history — plus drag
 * reordering and per-row maintenance actions. It lived inside the detail panel of
 * a 2,300-line component; the calculations stay where they were (routingPolicy),
 * this file only decides how they are shown and which button does what.
 */
type Text = (key: string, vars?: Record<string, string | number>) => string;

/** The router's own explanation for a route, when the backend answered. */
type Explain = {
  data?: {
    candidates: Array<{ candidate: RoutingCandidate; score?: number; reasons: string[] }>;
  };
};

export type RouteMemberListProps = {
  t: Text;
  route: Route;
  /** The route's own model name, used when a member does not rename it. */
  selectedModel: string;
  /** Members that belong to the group currently being viewed. */
  members: RoutingCandidate[];
  explain: Explain;
  /** Per-member credit/call finance, when the board has it. */
  financeItems: FinanceItem[];
  /* Drag reordering. */
  dragMemberId: number | null;
  setDragMemberId: (id: number | null) => void;
  reorderMembers: {
    isPending: boolean;
    mutate: (next: RoutingCandidate[]) => unknown;
  };
  /* Bulk selection over members. */
  bulkSelect: boolean;
  selectedMemberIds: Set<number>;
  toggleMemberSelect: (id: number) => void;
  /* Actions. */
  navigate: (to: string) => void;
  enableChannel: { pendingId?: number | string | null; mutate: (id: number) => unknown };
  mutations: {
    upstreamProtocol: {
      isPending: boolean;
      mutate: (input: {
        ids: number[];
        protocol: "auto" | "responses" | "chat" | "messages";
      }) => unknown;
    };
    toggleMember: {
      pendingId?: number | string | null;
      mutate: (entry: RoutingCandidate["member"]) => unknown;
    };
    pinMember: {
      isPending?: boolean;
      mutate: (input: { route: Route; memberId: number | null }) => unknown;
    };
    clearHealth: {
      pendingId?: number | string | null;
      isPending?: boolean;
      mutate: (id: number) => unknown;
    };
    saveMember: { reset: () => void };
  };
  setMember: (entry: RoutingCandidate["member"]) => void;
  setRemoveMember: (entry: RoutingCandidate["member"]) => void;
};

export function RouteMemberList(props: RouteMemberListProps) {
  const {
    t,
    route,
    selectedModel,
    members,
    explain,
    financeItems,
    dragMemberId,
    setDragMemberId,
    reorderMembers,
    bulkSelect,
    selectedMemberIds,
    toggleMemberSelect,
    navigate,
    enableChannel,
    mutations,
    setMember,
    setRemoveMember,
  } = props;

  const [billing, setBilling] = useState<RoutingCandidate | null>(null);
  const availability = useAvailability({ routeIds: [route.id!] });
  // A column of dashes is a column of nothing: the availability cell only
  // exists where the route has at least one reading. While the query is in
  // flight the column stays, so the rows do not jump when it lands.
  const showsAvailability =
    availability.isPending ||
    (availability.data?.members ?? []).some((item) => item.primary?.ratio != null);
  const applyOrder = (next: RoutingCandidate[]) => reorderMembers.mutate(next);

  return (
    <>
      {" "}
      {billing ? (
        <BillingRuleDialog
          model={selectedModel}
          memberId={billing.member.id}
          siteId={billing.channel.site_id}
          upstreamModel={originModelOf(billing.member, route) || selectedModel}
          channelName={billing.channel.name}
          onClose={() => setBilling(null)}
        />
      ) : null}
      <div className="route-member-list">
        {members.map((candidate, rowIndex) => {
          const entry = candidate.member;
          const upstreamProtocol = candidate.upstream_protocol ?? "auto";
          const origin = originModelOf(entry, route);
          const financeInfo = financeItems.find((item) => item.channel_id === entry.channel_id);
          const evaluation = explain.data?.candidates.find(
            (item) => item.candidate.member.id === entry.id,
          );
          const activeCooldown = isActiveCooldown(entry);
          const autoDisabled = candidate.channel.status === "auto_disabled";
          const state = autoDisabled
            ? "auto_disabled"
            : evaluation?.reasons.includes("circuit_open")
              ? "circuit_open"
              : candidateState(candidate);
          // An expired cooldown is history, not an actionable cooldown. A disabled member
          // still needs an explicit recovery action, unless the whole channel is parked
          // (the channel-level recovery button handles that).
          const canResetMemberHealth =
            !autoDisabled && (activeCooldown || (!entry.enabled && entry.fail_count > 0));
          const resetActionIsCooldown = activeCooldown && entry.enabled;
          const busy =
            mutations.toggleMember.pendingId === entry.id ||
            mutations.clearHealth.pendingId === entry.id ||
            reorderMembers.isPending;
          const moveBy = (delta: number) => {
            const from = members.findIndex((item) => item.member.id === entry.id);
            const to = from + delta;
            if (from < 0 || to < 0 || to >= members.length) return;
            const next = [...members];
            const temp = next[from]!;
            next[from] = next[to]!;
            next[to] = temp;
            applyOrder(next);
          };
          return (
            <div
              className={`member-row${showsAvailability ? " has-availability" : ""}${dragMemberId === entry.id ? " is-dragging" : ""}${autoDisabled ? " is-auto-disabled" : ""}${bulkSelect && selectedMemberIds.has(entry.id) ? " is-selected" : ""}`}
              key={entry.id}
              draggable={!reorderMembers.isPending && !bulkSelect}
              onDragStart={(event) => {
                setDragMemberId(entry.id);
                event.dataTransfer.effectAllowed = "move";
                event.dataTransfer.setData("text/plain", String(entry.id));
              }}
              onDragOver={(event) => {
                event.preventDefault();
                event.dataTransfer.dropEffect = "move";
              }}
              onDrop={(event) => {
                event.preventDefault();
                const sourceId = Number(event.dataTransfer.getData("text/plain"));
                setDragMemberId(null);
                if (!sourceId || sourceId === entry.id) return;
                const current = sortMembers(members);
                const from = current.findIndex((item) => item.member.id === sourceId);
                const to = current.findIndex((item) => item.member.id === entry.id);
                if (from < 0 || to < 0) return;
                const next = [...current];
                const [moved] = next.splice(from, 1);
                if (!moved) return;
                next.splice(to, 0, moved);
                applyOrder(next);
              }}
              onDragEnd={() => setDragMemberId(null)}
            >
              {bulkSelect ? (
                <HeroCheckbox
                  className="member-bulk-check"
                  aria-label={t("routing.bulkToggleSelect")}
                  isSelected={selectedMemberIds.has(entry.id)}
                  onChange={() => toggleMemberSelect(entry.id)}
                >
                  <HeroCheckbox.Content>
                    <HeroCheckbox.Control>
                      <HeroCheckbox.Indicator />
                    </HeroCheckbox.Control>
                  </HeroCheckbox.Content>
                </HeroCheckbox>
              ) : (
                <HeroButton
                  variant="ghost"
                  type="button"
                  className="member-drag-handle"
                  aria-label={t("routing.orderLabel")}
                  ref={(element) => element?.setAttribute("title", t("routing.reorderHint"))}
                >
                  <GripVertical size={16} />
                </HeroButton>
              )}
              <div className="member-row-main">
                <strong>
                  <HeroButton
                    variant="ghost"
                    type="button"
                    className="member-channel-link"
                    ref={(element) =>
                      element?.setAttribute("title", t("routing.openChannelModels"))
                    }
                    onPress={() =>
                      navigate(
                        `/models/channel/${candidate.channel.id}?model=${encodeURIComponent(
                          origin || selectedModel,
                        )}`,
                      )
                    }
                  >
                    {candidate.channel.name}
                  </HeroButton>
                  {origin ? (
                    <span className="member-origin-badge" title={t("routing.memberOriginHint")}>
                      {t("routing.memberOrigin", { model: origin })}
                    </span>
                  ) : null}
                  {upstreamProtocol !== "auto" ? (
                    <span className="member-origin-badge" title={t("routing.upstreamProtocolHint")}>
                      {t(`routing.upstreamProtocol.${upstreamProtocol}`)}
                    </span>
                  ) : null}
                </strong>
                <small>
                  {rowIndex + 1}
                  {" · "}
                  <span title={t("routing.priorityHint")}>
                    {t("routing.priorityLabel")}: {entry.priority}
                  </span>
                  {" · "}
                  <span title={t("routing.weightHint")}>
                    {t("routing.weightLabel")}: {entry.weight}
                  </span>
                  {entry.price_source ? (
                    <>
                      {" · "}
                      <span
                        className={`member-price-source is-${entry.price_source}`}
                        title={t(
                          entry.price_source === "site"
                            ? "routing.priceSourceSiteHint"
                            : "routing.priceSourceManualHint",
                        )}
                      >
                        {t(
                          entry.price_source === "site"
                            ? "routing.priceSourceSite"
                            : "routing.priceSourceManual",
                        )}
                      </span>
                    </>
                  ) : null}
                  {(() => {
                    const score = evaluation?.score;
                    if (score == null || Math.abs(score - entry.weight) < 0.01) {
                      return null;
                    }
                    return (
                      <>
                        {" → "}
                        <span
                          className="member-effective-weight"
                          title={t("routing.baseWeightHint")}
                        >
                          {Math.round(score)}
                        </span>
                      </>
                    );
                  })()}
                  {entry.manual_override ? (
                    <>
                      {" "}
                      <span className="member-protected" title={t("routing.protectedHint")}>
                        <Shield size={12} /> {t("routing.protectedLabel")}
                      </span>
                    </>
                  ) : null}
                  {/* A balance nobody could read says nothing: “unknown” is not an
                    answer an operator can act on, and the row is here for routing. */}
                  {financeInfo?.balance_known &&
                  financeInfo.unit &&
                  financeInfo.quota_per_unit > 0 ? (
                    <span className="member-finance" title={financeInfo.observed_at ?? ""}>
                      {" · "}
                      {t("billing.nativeBalance", {
                        value: nativeAmount(
                          financeInfo.balance / financeInfo.quota_per_unit,
                          financeInfo.unit,
                          t("billing.credit"),
                        ),
                      })}
                      {financeInfo.balance_status === "stale" ||
                      financeInfo.balance_status === "refresh_failed"
                        ? ` · ${t("billing.refreshFailed")}`
                        : null}
                    </span>
                  ) : null}
                  {entry.fail_count > 0
                    ? ` · ${t(activeCooldown ? "routing.failCount" : "routing.failureHistory", {
                        count: entry.fail_count,
                      })}`
                    : null}
                  {activeCooldown && entry.last_error ? ` · ${entry.last_error}` : null}
                  {activeCooldown ? (
                    <>
                      {" "}
                      <CooldownHint until={entry.cooldown_until!} />
                    </>
                  ) : null}
                </small>
              </div>
              {showsAvailability ? (
                <div className="member-availability">
                  <AvailabilityIndicator
                    item={availability.data?.members.find((item) => item.member_id === entry.id)}
                    loading={availability.isPending}
                    error={availability.isError}
                  />
                </div>
              ) : null}
              <div className="member-controls">
                {route.routing_mode === "single" && route.single_member_id === entry.id ? (
                  <span
                    className="member-pin-chip"
                    title={t("routing.singleModeBanner", { name: candidate.channel.name })}
                  >
                    <Target size={11} />
                    {t("routing.pinChip")}
                  </span>
                ) : null}
                <span className="member-row-state">
                  <StatusBadge value={state} />
                </span>
                {candidate.channel.status === "auto_disabled" ? (
                  <HeroButton
                    variant="ghost"
                    type="button"
                    className="member-clear-health"
                    ref={(element) =>
                      element?.setAttribute("title", t("routing.reenableChannelHint"))
                    }
                    isDisabled={enableChannel.pendingId === candidate.channel.id}
                    onPress={() => enableChannel.mutate(candidate.channel.id)}
                  >
                    <Power size={13} />
                    {t("routing.reenableChannel")}
                  </HeroButton>
                ) : null}
                {canResetMemberHealth ? (
                  <HeroButton
                    variant="ghost"
                    type="button"
                    className="member-clear-health"
                    ref={(element) =>
                      element?.setAttribute(
                        "title",
                        t(
                          resetActionIsCooldown
                            ? "routing.clearHealth"
                            : "routing.recoverMemberHint",
                        ),
                      )
                    }
                    isDisabled={mutations.clearHealth.isPending}
                    onPress={() => mutations.clearHealth.mutate(entry.id)}
                  >
                    <RotateCcw size={13} />
                    {t(resetActionIsCooldown ? "routing.clearHealth" : "routing.recoverMember")}
                  </HeroButton>
                ) : null}
                <HeroButton
                  variant="ghost"
                  type="button"
                  className="icon-button"
                  aria-label={t("routing.moveUp")}
                  ref={(element) => element?.setAttribute("title", t("routing.moveUp"))}
                  isDisabled={busy || rowIndex <= 0}
                  onPress={() => moveBy(-1)}
                >
                  ↑
                </HeroButton>
                <HeroButton
                  variant="ghost"
                  type="button"
                  className="icon-button"
                  aria-label={t("routing.moveDown")}
                  ref={(element) => element?.setAttribute("title", t("routing.moveDown"))}
                  isDisabled={busy || rowIndex >= members.length - 1}
                  onPress={() => moveBy(1)}
                >
                  ↓
                </HeroButton>
                <ActionMenu
                  compact
                  label={t("common.moreActions")}
                  disabled={busy || bulkSelect}
                  items={[
                    {
                      key: "billing",
                      label: t("billing.open"),
                      onSelect: () => setBilling(candidate),
                    },
                    {
                      key: "upstreamProtocol",
                      icon: <Network size={14} />,
                      label: t("routing.upstreamProtocolChoose"),
                      description: origin || selectedModel,
                      options: (["auto", "responses", "chat", "messages"] as const).map(
                        (protocol) => ({
                          label: t(`routing.upstreamProtocol.${protocol}`),
                          value: protocol,
                          current: candidate.upstream_protocol === protocol,
                          disabled:
                            !candidate.upstream_protocol ||
                            candidate.upstream_protocol === protocol ||
                            mutations.upstreamProtocol.isPending,
                          disabledReason: !candidate.upstream_protocol
                            ? t("routing.upstreamProtocolUnavailable")
                            : undefined,
                          onSelect: () =>
                            mutations.upstreamProtocol.mutate({ ids: [entry.id], protocol }),
                        }),
                      ),
                      disabled: !candidate.upstream_protocol,
                      disabledReason: !candidate.upstream_protocol
                        ? t("routing.upstreamProtocolUnavailable")
                        : undefined,
                      onSelect: () => {},
                    },
                    ...memberActions(entry, {
                      t,
                      route,
                      memberCount: members.length,
                      canResetHealth: canResetMemberHealth,
                      resetIsCooldown: resetActionIsCooldown,
                      mutations,
                      setMember,
                      setRemoveMember,
                    }),
                  ]}
                />
              </div>
            </div>
          );
        })}
      </div>
    </>
  );
}
