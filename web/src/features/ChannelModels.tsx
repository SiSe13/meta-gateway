import { ArrowLeft, Plus, RefreshCw, Trash2 } from "lucide-react";
import { Button as HeroButton, Checkbox as HeroCheckbox, Input as HeroInput } from "@heroui/react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, useMemo, useState } from "react";
import { useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useAvailability } from "../hooks/useAvailability";
import { AvailabilityIndicator } from "../components/AvailabilityIndicator";
import { api } from "../api/client";
import { useToast } from "../toast";
import type {
  Channel,
  ChannelOverview,
  DiscoveredModel,
  Route,
  RouteMember,
  RouteOverview,
} from "../api/types";
import { EntityState } from "../components/EntityState";
import { TelemetrySecondary, TelemetryStrip } from "../components/TelemetryStrip";
import { Button, ConfirmDialog, ErrorState, Loading, Page, Panel } from "../components/ui";
import { ResultStrip } from "../components/ResultStrip";
import { useAdminMutation } from "../hooks/useAdminMutation";
import { useI18n } from "../i18n";
import { useSession } from "../session";
import { MODEL_GROUP_ORDER, autoModelGroup } from "./models/modelGroups";
import { positiveId } from "../lib/positiveId";
import type { ModelSyncMode } from "./channels/SyncModePicker";
import { mappingRealName as mappingReal } from "../lib/alias";

const INVALIDATE = [
  ["channel-overviews"],
  ["model-changes"],
  ["channels"],
  ["routes"],
  ["route-overviews"],
  ["discovered-models"],
  ["members"],
  ["models"],
] as const;

type ModelBinding = { overview: RouteOverview; member: RouteMember };

function bindingRealModel(binding: ModelBinding): string {
  return (
    mappingReal(binding.member.mapping_json) ||
    mappingReal(binding.overview.route.mapping_json) ||
    binding.overview.route.model_pattern
  );
}

/**
 * Per-channel model management UI: enable/disable + outward aliases.
 * Reusable inside the edit drawer or on a standalone page.
 */
export function ChannelModelsPanel({
  channelId,
  channelName,
  inDialog = false,
  initialQuery,
}: {
  channelId: number;
  channelName?: string;
  inDialog?: boolean;
  // Seeds the search box so a deep link (?model=…) lands filtered on that
  // model — e.g. arriving from a routing member row.
  initialQuery?: string;
}) {
  const { client } = useSession();
  const { t } = useI18n();
  const service = api(client!);
  const queryClient = useQueryClient();

  // 弹框独立处理同步及反馈，避免结果被写到遮罩后的渠道列表。
  const refresh = useAdminMutation({
    mutationFn: () => service.refreshChannel(channelId),
    invalidateKeys: [...INVALIDATE, ["credentials"]],
    toastOnError: false,
  });

  const channels = useQuery({
    queryKey: ["channels"],
    queryFn: ({ signal }) => service.channels(signal),
  });
  const channel: Channel | undefined = (channels.data ?? []).find(
    (entry) => entry.id === channelId,
  );

  const discovered = useQuery({
    queryKey: ["discovered-models", channelId],
    queryFn: ({ signal }) => service.discoveredModels(channelId, signal),
  });
  const routeOverviews = useQuery({
    queryKey: ["route-overviews"],
    queryFn: ({ signal }) => service.routeOverviews(signal),
  });

  const availability = useAvailability({ channelId });
  const models = useMemo<DiscoveredModel[]>(() => discovered.data ?? [], [discovered.data]);
  const availabilityByName = useMemo(
    () => new Map((availability.data?.models ?? []).map((model) => [model.model, model])),
    [availability.data],
  );
  const [customName, setCustomName] = useState("");
  const [aliasInputs, setAliasInputs] = useState<Record<string, string>>({});
  const [query, setQuery] = useState(initialQuery ?? "");
  // Narrow the list by adoption state: enabled rows (member on and on),
  // disabled rows (parked/never adopted), or everything.
  const [statusFilter, setStatusFilter] = useState<"all" | "enabled" | "disabled">("all");
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());
  const [bulkMode, setBulkMode] = useState(false);
  const [optimisticEnabled, setOptimisticEnabled] = useState<Record<string, boolean>>({});

  // Vendor groups start collapsed so a long candidate list stays scannable.
  // Search or bulk mode forces them open, otherwise hidden rows would read
  // as empty results.
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(
    () => new Set(MODEL_GROUP_ORDER),
  );
  const toggleGroup = (group: string) =>
    setCollapsedGroups((previous) => {
      const next = new Set(previous);
      if (next.has(group)) next.delete(group);
      else next.add(group);
      return next;
    });
  const forcedOpen = query.trim() !== "" || bulkMode;

  // Resolve the model → member relation once per route snapshot. The previous
  // implementation scanned every route and member for every row, which made a
  // checkbox click do the same work dozens of times.
  const bindings = useMemo(() => {
    const aliases = new Map<string, ModelBinding>();
    const plain = new Map<string, ModelBinding>();
    for (const overview of routeOverviews.data ?? []) {
      const routeReal = mappingReal(overview.route.mapping_json);
      for (const candidate of overview.members ?? []) {
        if (candidate.member.channel_id !== channelId) continue;
        const binding = { overview, member: candidate.member };
        const memberReal = mappingReal(candidate.member.mapping_json);
        const real = memberReal || routeReal;
        if (real && real !== overview.route.model_pattern) {
          aliases.set(`${channelId}:${real}`, binding);
        }
        if (!real || real === overview.route.model_pattern) {
          plain.set(overview.route.model_pattern, binding);
        }
      }
    }
    return { aliases, plain };
  }, [routeOverviews.data, channelId]);

  const aliasFor = (realModel: string): ModelBinding | undefined =>
    bindings.aliases.get(`${channelId}:${realModel}`);

  const memberFor = (realModel: string): RouteMember | undefined =>
    aliasFor(realModel)?.member ?? bindings.plain.get(realModel)?.member;

  const isModelEnabled = (realModel: string, member = memberFor(realModel)) =>
    optimisticEnabled[`${channelId}:${realModel}`] ?? member?.enabled ?? false;

  const refreshLocalCounts = (routes: RouteOverview[]) => {
    const adopted = new Set<string>();
    const enabled = new Set<string>();
    for (const overview of routes) {
      for (const candidate of overview.members ?? []) {
        if (candidate.member.channel_id !== channelId) continue;
        const real = bindingRealModel({ overview, member: candidate.member });
        adopted.add(real);
        if (candidate.member.enabled) enabled.add(real);
      }
    }
    const discovered = queryClient.getQueryData<DiscoveredModel[]>([
      "discovered-models",
      channelId,
    ]);
    const discoveredNames = discovered
      ? new Set(discovered.filter((model) => model.available).map((model) => model.model_name))
      : null;
    queryClient.setQueryData<ChannelOverview[]>(["channel-overviews"], (previous) =>
      previous?.map((overview) => {
        if (overview.channel.id !== channelId) return overview;
        const total = discoveredNames
          ? new Set([...discoveredNames, ...adopted]).size
          : Math.max(overview.total_model_count ?? overview.discovered_model_count, adopted.size);
        return {
          ...overview,
          model_count: adopted.size,
          enabled_model_count: enabled.size,
          total_model_count: total,
        };
      }),
    );
  };

  const patchRouteOverviews = (updater: (routes: RouteOverview[]) => RouteOverview[]) => {
    const previous = queryClient.getQueryData<RouteOverview[]>(["route-overviews"]);
    if (!previous) return false;
    const next = updater(previous);
    queryClient.setQueryData(["route-overviews"], next);
    refreshLocalCounts(next);
    return true;
  };

  // 本地更新已经覆盖的查询；其余依赖查询只标脏，避免当前页面马上全量重拉。
  const markRelatedCachesStale = () => {
    for (const queryKey of INVALIDATE) {
      if (queryKey[0] === "route-overviews" || queryKey[0] === "channel-overviews") continue;
      void queryClient.invalidateQueries({ queryKey, refetchType: "none" });
    }
  };

  const refetchRelatedCaches = () => {
    void Promise.all(INVALIDATE.map((queryKey) => queryClient.invalidateQueries({ queryKey })));
  };

  const refreshRouteOverview = () => {
    void queryClient.invalidateQueries({ queryKey: ["route-overviews"] });
  };

  const patchMemberToggle = (
    routes: RouteOverview[],
    member: RouteMember,
    enabled: boolean,
    remove: boolean,
  ): RouteOverview[] => {
    return routes.flatMap((overview) => {
      if (!(overview.members ?? []).some((candidate) => candidate.member.id === member.id)) {
        return [overview];
      }
      const members = (overview.members ?? []).filter(
        (candidate) => candidate.member.id !== member.id,
      );
      if (remove) return members.length > 0 ? [{ ...overview, members }] : [];
      return [
        {
          ...overview,
          members: (overview.members ?? []).map((candidate) =>
            candidate.member.id === member.id
              ? { ...candidate, member: { ...candidate.member, enabled } }
              : candidate,
          ),
        },
      ];
    });
  };

  const patchAdoptedMember = (
    routes: RouteOverview[],
    route: Route,
    member: RouteMember,
  ): RouteOverview[] => {
    if (!channel) return routes;
    const candidate = {
      member,
      channel,
      credential_usable: false,
    } as RouteOverview["members"][number];
    const existing = routes.find((overview) => overview.route.id === route.id);
    if (!existing) return [...routes, { route, members: [candidate] }];
    if (existing.members.some((item) => item.member.id === member.id)) return routes;
    return routes.map((overview) =>
      overview.route.id === route.id
        ? { ...overview, members: [...overview.members, candidate] }
        : overview,
    );
  };

  // Shared route cleanup after a binding removal: a route only disappears
  // when the deleted member was its last one. The backend performs both
  // changes in one transaction so a concurrent attach cannot be cascaded away.
  const deleteMemberAndEmptyRoute = async (member: RouteMember) => {
    await service.deleteMemberAndEmptyRoute(member.id);
  };

  const toggleMember = useAdminMutation({
    mutationFn: async (
      member: RouteMember,
    ): Promise<{ member: RouteMember; enabled: boolean; remove: boolean }> => {
      // Manual-sync channels: unchecking removes the binding outright —
      // the checklist IS the routing state, and parking would pile up
      // disabled rows forever. Plain bindings only: alias mappings are
      // deliberate configuration, they park like on auto channels
      // (reconcile respects parked members; a deleted one would just be
      // re-adopted on the next sync anyway).
      if (channel?.model_sync_mode === "manual" && member.enabled && !member.mapping_json) {
        await deleteMemberAndEmptyRoute(member);
        return { member, enabled: false, remove: true };
      }
      const enabled = !member.enabled;
      await service.updateMember(member.id, {
        enabled,
      });
      return { member, enabled, remove: false };
    },
    onSuccess: ({ member, enabled, remove }) => {
      if (!patchRouteOverviews((routes) => patchMemberToggle(routes, member, enabled, remove))) {
        refetchRelatedCaches();
        return;
      }
      markRelatedCachesStale();
    },
    pendingIdOf: (member) => member.id,
  });

  // adoptModel wires one snapshot model into routing: reuse the route when its
  // name already exists (routes are global), otherwise create it, then attach
  // this channel's member. Adopted members share the exact parameters of
  // Reconcile-created ones (auto=1, manual_override=0), so upstream removals
  // recycle them through the same stale cleanup as auto-sync members.
  const adoptModel = async (realModel: string) => {
    const target = (routeOverviews.data ?? []).find(
      (entry) => entry.route.model_pattern === realModel,
    );
    const route =
      target?.route ??
      (await service.createRoute({
        model_pattern: realModel,
        enabled: true,
      }));
    const member = await service.createMember(route.id, {
      channel_id: channelId,
      priority: 0,
      weight: 100,
      enabled: true,
      auto: true,
      manual_override: false,
    });
    return { route, member };
  };

  const bulkToggle = useAdminMutation({
    mutationFn: async (input: {
      updates: { member: RouteMember; enabled: boolean }[];
      removals?: RouteMember[];
      adoptions?: string[];
    }) => {
      const applied: {
        member: RouteMember;
        enabled: boolean;
        remove: boolean;
      }[] = [];
      const failures: unknown[] = [];
      const updateTasks = input.updates.map(
        ({ member, enabled }) =>
          () =>
            service.updateMember(member.id, { enabled }).then(() => {
              applied.push({ member, enabled, remove: false });
            }),
      );
      for (let index = 0; index < updateTasks.length; index += 6) {
        const settled = await Promise.allSettled(
          updateTasks.slice(index, index + 6).map((run) => run()),
        );
        failures.push(
          ...settled
            .filter((result): result is PromiseRejectedResult => result.status === "rejected")
            .map((result) => result.reason),
        );
      }
      // Atomic delete-and-cleanup operations on one route are serialized to
      // avoid racing SQLite write transactions during large cleanup batches.
      for (const member of input.removals ?? []) {
        try {
          await deleteMemberAndEmptyRoute(member);
          applied.push({ member, enabled: false, remove: true });
        } catch (error) {
          failures.push(error);
        }
      }
      if (failures.length > 0) throw failures[0];
      const adopted: { route: Route; member: RouteMember }[] = [];
      for (const name of input.adoptions ?? []) {
        adopted.push(await adoptModel(name));
      }
      return { applied, adopted };
    },
    onSuccess: ({ applied, adopted }) => {
      const patched = patchRouteOverviews((routes) => {
        let next = routes;
        for (const { member, enabled, remove } of applied) {
          next = patchMemberToggle(next, member, enabled, remove);
        }
        for (const { route, member } of adopted) {
          next = patchAdoptedMember(next, route, member);
        }
        return next;
      });
      if (!patched) {
        refetchRelatedCaches();
        return;
      }
      markRelatedCachesStale();
      if (adopted.length > 0) refreshRouteOverview();
    },
    // 批量请求是并发的，失败时可能已经有一部分写成功；本地缓存没有覆盖这部分，
    // 必须重拉一次，避免界面停在乐观状态而服务端已经变了。
    onError: refetchRelatedCaches,
  });

  const adopt = useAdminMutation({
    mutationFn: adoptModel,
    onSuccess: ({ route, member }) => {
      if (!patchRouteOverviews((routes) => patchAdoptedMember(routes, route, member))) {
        refetchRelatedCaches();
        return;
      }
      markRelatedCachesStale();
      refreshRouteOverview();
    },
    pendingIdOf: (realModel) => realModel,
  });

  const toggleModel = (name: string, member?: RouteMember) => {
    const enabled = !isModelEnabled(name, member);
    const key = `${channelId}:${name}`;
    setOptimisticEnabled((current) => ({ ...current, [key]: enabled }));
    // 请求期间先显示目标状态，结束后清除覆盖并以服务端数据为准。
    const settle = () =>
      setOptimisticEnabled((current) => {
        if (!(key in current)) return current;
        const next = { ...current };
        delete next[key];
        return next;
      });

    if (member) toggleMember.mutate(member, { onSettled: settle });
    else adopt.mutate(name, { onSettled: settle });
  };

  // Parked bindings: disabled members on this channel that carry no alias
  // mapping. Cleanup removes them (and routes that become empty); alias
  // bindings stay because they are deliberate operator configuration.
  const parkedMembers = useMemo(() => {
    const out: RouteMember[] = [];
    for (const overview of routeOverviews.data ?? []) {
      if (overview.route.mapping_json) continue;
      for (const candidate of overview.members ?? []) {
        if (candidate.member.channel_id !== channelId) continue;
        if (candidate.member.enabled) continue;
        if (candidate.member.mapping_json) continue;
        out.push(candidate.member);
      }
    }
    return out;
  }, [routeOverviews.data, channelId]);

  const [cleanupOpen, setCleanupOpen] = useState(false);
  const [cleanupNote, setCleanupNote] = useState("");
  const cleanupParked = useAdminMutation({
    mutationFn: async () => {
      const targets = parkedMembers;
      let routes = 0;
      for (const member of targets) {
        const result = await service.deleteMemberAndEmptyRoute(member.id);
        if (result.route_deleted) routes += 1;
      }
      return { members: targets.length, routes };
    },
    invalidateKeys: [...INVALIDATE],
    onSuccess: ({ members, routes }) => {
      setCleanupNote(t("channels.modelsCleanupDone", { members, routes }));
    },
  });

  // Single-field PATCH: the admin API preserves every key the body omits, so
  // flipping the sync mode from here cannot touch the rest of the channel.
  const setSyncMode = useAdminMutation({
    mutationFn: (mode: ModelSyncMode) =>
      service.updateChannel(channelId, { model_sync_mode: mode }),
    invalidateKeys: [...INVALIDATE],
  });

  const toast = useToast();

  const saveAlias = useAdminMutation({
    mutationFn: (input: { realModel: string; alias: string }) =>
      service.setChannelModelAlias(channelId!, input.realModel, input.alias.trim()),
    invalidateKeys: [...INVALIDATE],
    onSuccess: (_routeId, input) =>
      setAliasInputs((previous) => {
        const next = { ...previous };
        delete next[input.realModel];
        return next;
      }),
  });

  const removeAlias = useAdminMutation({
    mutationFn: (realModel: string) =>
      service.setChannelModelAlias(channelId!, realModel, realModel),
    invalidateKeys: [...INVALIDATE],
    onSuccess: (_routeId, realModel) =>
      setAliasInputs((previous) => {
        const next = { ...previous };
        delete next[realModel];
        return next;
      }),
  });

  // Custom models: real upstream names attached to this channel that are not in
  // the discovered list. This includes alias-mapped names, since the route's
  // outward alias is not what reaches the upstream.
  const customModels = useMemo(() => {
    const discoveredNames = new Set(models.map((m) => m.model_name));
    const out = new Map<string, { name: string; routeId: number; member: RouteMember }>();
    for (const overview of routeOverviews.data ?? []) {
      for (const candidate of overview.members ?? []) {
        if (candidate.member.channel_id !== channelId) continue;
        const name = bindingRealModel({ overview, member: candidate.member });
        if (!name || discoveredNames.has(name) || out.has(name)) continue;
        out.set(name, {
          name,
          routeId: overview.route.id,
          member: candidate.member,
        });
      }
    }
    return [...out.values()];
  }, [models, routeOverviews.data, channelId]);

  const addCustom = useAdminMutation({
    mutationFn: async (name: string) => {
      const trimmed = name.trim();
      if (!trimmed || channelId == null) return;
      // Route names are global (unique model_pattern), while members are
      // channel-scoped. Reuse an existing route instead of failing with
      // a unique-constraint conflict when the name already exists.
      const existing = (routeOverviews.data ?? []).find(
        (overview) => overview.route.model_pattern === trimmed,
      );
      let routeId = existing?.route.id;
      const existingMember = existing?.members.find(
        (c) => c.member.channel_id === channelId,
      )?.member;
      if (routeId == null) {
        const created = await service.createRoute({
          model_pattern: trimmed,
          enabled: true,
        });
        routeId = created.id;
      } else if (existingMember) {
        // Already attached to this channel: either re-enable it or just
        // tell the user it exists (no silent no-op).
        if (!existingMember.enabled) {
          await service.updateMember(existingMember.id, {
            enabled: true,
          });
          toast.push({
            tone: "success",
            message: t("channels.customModelReenabled"),
          });
        } else {
          toast.push({
            tone: "info",
            message: t("channels.customModelExists", { name: trimmed }),
          });
        }
        return;
      }
      await service.createMember(routeId, {
        channel_id: channelId,
        priority: 0,
        weight: 100,
        enabled: true,
        auto: true,
        manual_override: true,
      });
      toast.push({
        tone: "success",
        message: t("channels.customModelAdded", { name: trimmed }),
      });
    },
    invalidateKeys: [...INVALIDATE],
  });

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase();
    const base: { key: string; name: string }[] = models.map((m) => ({
      key: m.model_name,
      name: m.model_name,
    }));
    const seen = new Set(base.map((item) => item.name));
    for (const custom of customModels) {
      if (!seen.has(custom.name)) {
        base.push({ key: custom.name, name: custom.name });
        seen.add(custom.name);
      }
    }
    const byNeedle = !needle
      ? base
      : base.filter(
          (item) =>
            item.name.toLowerCase().includes(needle) ||
            (aliasFor(item.name)?.overview.route.model_pattern ?? "")
              .toLowerCase()
              .includes(needle),
        );
    if (statusFilter === "all") return byNeedle;
    return byNeedle.filter((item) => {
      const member = memberFor(item.name);
      const enabled = isModelEnabled(item.name, member);
      return statusFilter === "enabled" ? enabled : !enabled;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [models, customModels, query, routeOverviews.data, statusFilter, optimisticEnabled]);

  const selectable = filtered;
  const allSelected = selectable.length > 0 && selectable.every((m) => selectedIds.has(m.key));

  const toggleSelect = (key: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(key)) {
        next.delete(key);
      } else {
        next.add(key);
      }
      return next;
    });
  };

  const toggleSelectAll = () => {
    if (!bulkMode) setBulkMode(true);
    setSelectedIds(allSelected ? new Set() : new Set(selectable.map((item) => item.key)));
  };

  const enterBulkMode = () => {
    // Entering batch mode is intentionally non-destructive: start with every
    // checkbox clear and let the operator choose the target models.
    setSelectedIds(new Set());
    setBulkMode(true);
  };

  const exitBulkMode = () => {
    setBulkMode(false);
    setSelectedIds(new Set());
  };

  const runBulk = (enabled: boolean) => {
    // Both operations act only on the selection. Enabling a subset is not
    // permission to disable every other upstream model on the channel.
    const manual = channel?.model_sync_mode === "manual";
    const updates: { member: RouteMember; enabled: boolean }[] = [];
    const removals: RouteMember[] = [];
    selectable.forEach((item) => {
      const member = memberFor(item.name);
      if (!member) return;
      const isSelected = selectedIds.has(item.key);
      if (!isSelected) return;
      const next = enabled;
      if (member.enabled === next) return;
      if (!next && manual && !member.mapping_json) {
        removals.push(member);
        return;
      }
      updates.push({ member, enabled: next });
    });
    const adoptions = enabled
      ? selectable
          .filter((item) => selectedIds.has(item.key) && memberFor(item.name) == null)
          .map((item) => item.name)
      : [];
    if (updates.length === 0 && removals.length === 0 && adoptions.length === 0) return;
    bulkToggle.mutate({ updates, removals, adoptions });
  };

  const selectedCount = selectable.filter((item) => selectedIds.has(item.key)).length;

  const enabledCount =
    models.filter((model) => isModelEnabled(model.model_name)).length +
    customModels.filter((custom) => isModelEnabled(custom.name, custom.member)).length;
  const aliasedCount = models.filter((model) => Boolean(aliasFor(model.model_name))).length;
  // "Adopted" = wired into routing (enabled or parked); "enabled" = currently
  // serving. Splitting them is what makes manual mode readable: a fresh
  // channel shows N models / 0 adopted by design, not because sync failed.
  const adoptedCount =
    models.filter((model) => memberFor(model.model_name) != null).length + customModels.length;
  const syncMode: ModelSyncMode = channel?.model_sync_mode ?? "manual";
  const syncModes = [
    { mode: "manual", label: t("channels.syncModeManual"), hint: t("channels.syncModeManualHint") },
    { mode: "rules", label: t("channels.syncModeRules"), hint: t("channels.syncModeRulesHint") },
    { mode: "auto", label: t("channels.syncModeAuto"), hint: t("channels.syncModeAutoHint") },
  ] as const;

  // Group the filtered rows by vendor family for scannable bulk selection;
  // known groups keep their defined order, anything else lands in "Other".
  const grouped = useMemo(() => {
    const buckets = new Map<string, { key: string; name: string }[]>();
    for (const item of filtered) {
      const group = autoModelGroup(item.name);
      const bucket = buckets.get(group);
      if (bucket) bucket.push(item);
      else buckets.set(group, [item]);
    }
    const known = MODEL_GROUP_ORDER.filter((group) => buckets.has(group)).map((group) => ({
      group,
      items: buckets.get(group)!,
    }));
    const extra = [...buckets.keys()]
      .filter((group) => !MODEL_GROUP_ORDER.includes(group))
      .map((group) => ({ group, items: buckets.get(group)! }));
    return [...known, ...extra];
  }, [filtered]);

  const Stats = inDialog ? TelemetrySecondary : TelemetryStrip;
  return (
    <>
      {!inDialog && (
        <div className="channel-models-panel-head">
          <div>
            <p className="page-kicker">
              {channel?.name || channelName || t("common.unnamedChannel")}
            </p>
          </div>
        </div>
      )}

      {/* Sync mode is the rule that decides everything below, so it is stated
          up front (and switchable) instead of being buried in the edit drawer. */}
      <div className={`channel-models-syncbar is-${syncMode}`}>
        <div className="channel-models-syncbar-copy">
          <strong>{t("channels.syncMode")}</strong>
          {!inDialog && (
            <span>
              {syncMode === "auto"
                ? t("channels.modelsSyncBannerAuto")
                : syncMode === "rules"
                  ? t("channels.syncModeRulesHint")
                  : t("channels.modelsSyncBannerManual")}
            </span>
          )}
        </div>
        <div
          className="channel-models-syncbar-switch"
          role="radiogroup"
          aria-label={t("channels.syncMode")}
        >
          {syncModes.map(({ mode, label, hint }) => (
            <HeroButton
              key={mode}
              type="button"
              variant="ghost"
              className={`channel-models-syncbar-option${syncMode === mode ? " is-active" : ""}`}
              aria-pressed={syncMode === mode}
              isDisabled={setSyncMode.isPending || refresh.isPending || !channel}
              ref={(element) => {
                if (!element) return;
                element.setAttribute("title", hint);
              }}
              onPress={() => setSyncMode.mutate(mode)}
            >
              {label}
            </HeroButton>
          ))}
        </div>
        {inDialog && (
          <Button
            variant="secondary"
            className="channel-models-sync-now"
            icon={<RefreshCw size={14} className={refresh.isPending ? "spin" : undefined} />}
            disabled={refresh.isPending || setSyncMode.isPending}
            onClick={() => {
              setSelectedIds(new Set());
              refresh.mutate();
            }}
          >
            {t("channels.fetchModels")}
          </Button>
        )}
      </div>

      {refresh.isPending ? (
        <Loading />
      ) : (
        <>
          {refresh.error ? <ErrorState error={refresh.error} /> : null}
          {refresh.data ? (
            <ResultStrip
              key={refresh.submittedAt}
              status="success"
              dismissAfterMs={3000}
              dismissLabel={t("common.dismiss")}
            >
              {t("channels.refreshResult", {
                name: channel?.name || channelName || t("common.unnamedChannel"),
                models: (refresh.data.models ?? []).length,
              })}
            </ResultStrip>
          ) : null}
          <Stats
            items={[
              {
                label: t("channels.modelsTotalStat"),
                value: models.length + customModels.length,
                tone: "primary",
                hint: t("channels.modelsTotalHint"),
              },
              {
                label: t("channels.modelsUpstreamStat"),
                value: models.length,
                hint: t("channels.modelsUpstreamHint"),
              },
              {
                label: t("channels.modelsAdoptedStat"),
                value: adoptedCount,
                tone: "info",
                hint: t("channels.modelsAdoptedHint"),
              },
              { label: t("common.enabled"), value: enabledCount, tone: "success" },
              { label: t("channels.aliasStat"), value: aliasedCount },
            ]}
          />
          {discovered.isSuccess && models.length > 0 ? (
            <div className="channel-models-upstream-summary" role="status">
              <strong>{t("channels.modelsUpstreamNames", { count: models.length })}</strong>
              <span className="channel-models-upstream-names">
                {models.map((model) => model.model_name).join(" · ")}
              </span>
            </div>
          ) : null}
          {discovered.isSuccess && routeOverviews.isSuccess && customModels.length > 0 ? (
            <p className="detail-section-empty is-quiet channel-models-tip" role="status">
              {t("channels.modelsOutsideCatalogHint", {
                current: models.length,
                count: customModels.length,
              })}
            </p>
          ) : null}
          {!inDialog && syncMode === "manual" && models.length > 0 ? (
            <p className="detail-section-empty is-quiet channel-models-tip">
              {t("channels.adoptHint")}
            </p>
          ) : null}
          {cleanupNote ? (
            <p className="detail-section-empty is-quiet" role="status">
              {cleanupNote}
            </p>
          ) : null}

          <Panel className="ops-list-panel">
            <div className="models-simple-toolbar">
              <HeroInput
                className="models-search"
                type="search"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={t("routing.searchPlaceholder")}
              />
              <div
                className="channel-model-status-filter"
                role="radiogroup"
                aria-label={t("channels.modelsFilterLabel")}
              >
                {(
                  [
                    ["all", t("channels.modelsFilterAll"), models.length + customModels.length],
                    ["enabled", t("channels.modelsFilterEnabled"), enabledCount],
                    [
                      "disabled",
                      t("channels.modelsFilterDisabled"),
                      models.length + customModels.length - enabledCount,
                    ],
                  ] as const
                ).map(([mode, label, count]) => (
                  <HeroButton
                    key={mode}
                    type="button"
                    variant="ghost"
                    className={statusFilter === mode ? "is-active" : ""}
                    aria-pressed={statusFilter === mode}
                    ref={(element) =>
                      element?.setAttribute("title", t("channels.modelsFilterHint"))
                    }
                    onPress={() => setStatusFilter(mode)}
                  >
                    {label}
                    <span className="channel-model-status-count">{count}</span>
                  </HeroButton>
                ))}
              </div>
              <div className="channel-model-add">
                <HeroInput
                  className="channel-model-add-input"
                  value={customName}
                  placeholder={t("channels.customModelPlaceholder")}
                  onChange={(event) => setCustomName(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key === "Enter" && customName.trim()) {
                      addCustom.mutate(customName);
                      setCustomName("");
                    }
                  }}
                />
                {customName.trim() ? (
                  <Button
                    variant="primary"
                    className="channel-model-action channel-model-action-add"
                    icon={<Plus size={14} />}
                    disabled={addCustom.isPending}
                    onClick={() => {
                      addCustom.mutate(customName);
                      setCustomName("");
                    }}
                  >
                    {t("channels.customModelAdd")}
                  </Button>
                ) : null}
              </div>
              {parkedMembers.length > 0 ? (
                <Button
                  variant="danger"
                  className="channel-model-action channel-model-action-cleanup"
                  icon={<Trash2 size={14} />}
                  disabled={cleanupParked.isPending}
                  title={t("channels.modelsCleanupHint")}
                  onClick={() => setCleanupOpen(true)}
                >
                  {t("channels.modelsCleanup", { n: parkedMembers.length })}
                </Button>
              ) : null}
              {bulkMode ? (
                <HeroCheckbox
                  className="channel-model-select-all"
                  aria-label={t("channels.modelsSelectAll")}
                  isSelected={allSelected}
                  isIndeterminate={!allSelected && selectedCount > 0}
                  onChange={toggleSelectAll}
                  isDisabled={bulkToggle.isPending}
                >
                  <HeroCheckbox.Content>
                    <HeroCheckbox.Control>
                      <HeroCheckbox.Indicator />
                    </HeroCheckbox.Control>
                    {t("channels.modelsSelectAll")}
                  </HeroCheckbox.Content>
                </HeroCheckbox>
              ) : (
                <Button
                  variant="secondary"
                  className="channel-alias-save channel-model-action"
                  onClick={enterBulkMode}
                >
                  {t("channels.modelsBulkSelect")}
                </Button>
              )}
              {bulkMode && selectedCount > 0 ? (
                <span className="channel-model-selected-count">
                  {t("channels.modelsSelectedCount", { n: selectedCount })}
                </span>
              ) : null}
              {bulkMode && selectedCount > 0 ? (
                <div className="channel-model-bulk-actions">
                  <Button
                    variant="secondary"
                    className="channel-alias-save"
                    disabled={bulkToggle.isPending}
                    onClick={() => runBulk(true)}
                  >
                    {t("channels.modelsEnableSelected")}
                  </Button>
                  <Button
                    variant="secondary"
                    className="channel-alias-save"
                    disabled={bulkToggle.isPending}
                    onClick={() => runBulk(false)}
                  >
                    {t("channels.modelsDisableSelected")}
                  </Button>
                  <Button
                    variant="quiet"
                    className="channel-alias-save"
                    disabled={bulkToggle.isPending}
                    onClick={() => setSelectedIds(new Set())}
                  >
                    {t("channels.modelsClearSelection")}
                  </Button>
                </div>
              ) : null}
              {bulkMode ? (
                <Button
                  variant="quiet"
                  className="channel-alias-save"
                  disabled={bulkToggle.isPending}
                  onClick={exitBulkMode}
                >
                  {t("channels.modelsBulkDone")}
                </Button>
              ) : null}
            </div>
            <EntityState
              isLoading={discovered.isLoading}
              isError={discovered.isError}
              error={discovered.error}
              isEmpty={models.length === 0 && customModels.length === 0}
              empty={<p className="detail-section-empty is-quiet">{t("channels.modelsEmpty")}</p>}
              retry={() => discovered.refetch()}
            >
              {filtered.length === 0 ? (
                <p className="detail-section-empty is-quiet">{t("channels.modelsFilterEmpty")}</p>
              ) : (
                <ul className="channel-model-list is-page">
                  {grouped.map(({ group, items }) => {
                    const isCollapsed = !forcedOpen && collapsedGroups.has(group);
                    return (
                      <Fragment key={group}>
                        <li
                          className={`channel-model-group-head${isCollapsed ? " is-collapsed" : ""}`}
                          onClick={() => toggleGroup(group)}
                          title={
                            isCollapsed ? t("channels.groupExpand") : t("channels.groupCollapse")
                          }
                        >
                          <span className="channel-model-group-name">{group}</span>
                          <span className="channel-model-group-count">{items.length}</span>
                        </li>
                        {!isCollapsed &&
                          items.map((item) => {
                            const member = memberFor(item.name);
                            const enabled = isModelEnabled(item.name, member);
                            const aliasInfo = aliasFor(item.name);
                            const alias = aliasInfo?.overview.route.model_pattern ?? "";
                            const inputValue = aliasInputs[item.name] ?? alias;
                            return (
                              <li
                                key={item.key}
                                className="channel-model-row is-alias has-availability"
                              >
                                {bulkMode ? (
                                  <HeroCheckbox
                                    className="channel-model-select"
                                    aria-label={t("channels.modelsSelectAll")}
                                    isSelected={selectedIds.has(item.key)}
                                    isDisabled={bulkToggle.isPending}
                                    onChange={() => toggleSelect(item.key)}
                                  >
                                    <HeroCheckbox.Content>
                                      <HeroCheckbox.Control>
                                        <HeroCheckbox.Indicator />
                                      </HeroCheckbox.Control>
                                    </HeroCheckbox.Content>
                                  </HeroCheckbox>
                                ) : (
                                  <HeroCheckbox
                                    className="channel-model-toggle"
                                    aria-label={
                                      member
                                        ? t("channels.modelEnabledHint")
                                        : t("channels.modelAdoptHint")
                                    }
                                    isSelected={enabled}
                                    isDisabled={
                                      member
                                        ? toggleMember.pendingId === member.id
                                        : adopt.pendingId === item.name
                                    }
                                    onChange={() => {
                                      toggleModel(item.name, member);
                                    }}
                                  >
                                    <HeroCheckbox.Content>
                                      <HeroCheckbox.Control>
                                        <HeroCheckbox.Indicator />
                                      </HeroCheckbox.Control>
                                    </HeroCheckbox.Content>
                                  </HeroCheckbox>
                                )}
                                <span className="mono truncate" title={item.name}>
                                  {item.name}
                                </span>
                                <AvailabilityIndicator
                                  item={availabilityByName.get(item.name)}
                                  loading={availability.isPending}
                                  error={availability.isError}
                                />
                                <span className="channel-model-alias">
                                  <HeroInput
                                    className="channel-model-alias-input"
                                    value={inputValue}
                                    placeholder={t("channels.aliasPlaceholder")}
                                    onChange={(event) =>
                                      setAliasInputs((previous) => ({
                                        ...previous,
                                        [item.name]: event.target.value,
                                      }))
                                    }
                                  />
                                  {aliasInfo && inputValue === alias ? (
                                    <HeroButton
                                      type="button"
                                      variant="ghost"
                                      className="icon-button"
                                      aria-label={t("channels.aliasRemove")}
                                      ref={(element) =>
                                        element?.setAttribute("title", t("channels.aliasRemove"))
                                      }
                                      isDisabled={removeAlias.isPending}
                                      onPress={() => removeAlias.mutate(item.name)}
                                    >
                                      <Trash2 size={13} />
                                    </HeroButton>
                                  ) : inputValue.trim() !== alias ? (
                                    <Button
                                      variant="secondary"
                                      className="channel-alias-save"
                                      disabled={saveAlias.isPending || !inputValue.trim()}
                                      onClick={() =>
                                        saveAlias.mutate({
                                          realModel: item.name,
                                          alias: inputValue,
                                        })
                                      }
                                    >
                                      {t("channels.aliasSave")}
                                    </Button>
                                  ) : null}
                                </span>
                              </li>
                            );
                          })}
                      </Fragment>
                    );
                  })}
                </ul>
              )}
            </EntityState>
          </Panel>
        </>
      )}
      {cleanupOpen ? (
        <ConfirmDialog
          title={t("channels.modelsCleanup", { n: parkedMembers.length })}
          confirmLabel={t("channels.modelsCleanupConfirmLabel")}
          message={t("channels.modelsCleanupConfirm", {
            n: parkedMembers.length,
          })}
          onClose={() => {
            if (!cleanupParked.isPending) setCleanupOpen(false);
          }}
          onConfirm={() =>
            cleanupParked.mutate(undefined, {
              onSuccess: () => setCleanupOpen(false),
            })
          }
          pending={cleanupParked.isPending}
          error={cleanupParked.error}
        />
      ) : null}
    </>
  );
}

/** Standalone route page (/models/channel/:id) wrapper. */
export function ChannelModels() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const params = useParams();
  const [searchParams] = useSearchParams();
  const channelId = positiveId(params.channelId);

  if (channelId == null) {
    return (
      <Page title={t("channels.modelsSection")} description="">
        <ErrorState error={new Error("invalid channel id")} />
      </Page>
    );
  }

  return (
    <Page
      title={t("channels.modelsSection")}
      description={t("channels.modelsManageHint")}
      actions={
        <Button variant="secondary" icon={<ArrowLeft size={14} />} onClick={() => navigate("/")}>
          {t("channels.backToChannels")}
        </Button>
      }
    >
      <ChannelModelsPanel
        channelId={channelId}
        initialQuery={searchParams.get("model") ?? undefined}
      />
    </Page>
  );
}
