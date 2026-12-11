import {
  Check,
  ChevronDown,
  ChevronUp,
  Eye,
  HeartPulse,
  Pencil,
  RefreshCw,
  Trash2,
} from "lucide-react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Button as HeroButton, Input as HeroInput, Switch as HeroSwitch } from "@heroui/react";
import { api } from "../api/client";
import type { Channel, ChannelKeyTestResult, Credential } from "../api/types";
import { ModelPicker } from "../components/ModelPicker";
import { ResultStrip } from "../components/ResultStrip";
import { SearchableSelect } from "../components/SearchableSelect";
import { SecretRevealDialog } from "../components/SecretRevealDialog";
import {
  Button,
  CheckboxControl,
  ConfirmDialog,
  Dialog,
  ErrorState,
  Field,
  InfoTip,
} from "../components/ui";
import { useAdminMutation } from "../hooks/useAdminMutation";
import { useI18n } from "../i18n";
import { formatGroupName } from "../lib/format";
import { apiKeyLooksWrong, keyHintFor, splitApiKeys } from "../lib/apiKeyPaste";
import type { KeyPaste } from "../lib/apiKeyPaste";
import { mappingRealName } from "../lib/alias";
import { useSession } from "../session";
import { formatErrorMessage } from "../formatError";
import { parseCredentialMeta, withCredentialMetaValue } from "./credentialMeta";

/**
 * Pool tiers this drawer exposes, mirroring domain.CredentialPriority*.
 * Higher goes first; keys that share a tier rotate, so equal tiers spread the
 * traffic instead of pinning it on whichever key happens to come first.
 */
const KEY_TIERS = [
  {
    value: 10,
    label: "channels.keyTierPreferred",
    hint: "channels.keyTierPreferredHint",
  },
  {
    value: 0,
    label: "channels.keyTierBalanced",
    hint: "channels.keyTierBalancedHint",
  },
  {
    value: -10,
    label: "channels.keyTierBackup",
    hint: "channels.keyTierBackupHint",
  },
] as const;

/**
 * matchesModel reports whether one allowlist entry covers a model: an exact
 * name, or a "*" suffix prefix wildcard — the same syntax the proxy's per-key
 * allowlist accepts.
 */
function matchesModel(entry: string, model: string): boolean {
  if (entry.endsWith("*")) return model.startsWith(entry.slice(0, -1));
  return entry === model;
}

/**
 * Centered dialog with the full API-key management UI for one channel.
 */
export function ChannelKeysDialog({
  channel,
  apiKeys,
  pending,
  accountSyncSupported,
  addApiKeyPending,
  syncKeysPending,
  syncModelsPending,
  syncModelsError,
  syncModelsModelCount,
  onToggleKey,
  onUpdateKeyModels,
  onUpdateKeyPriority,
  onDeleteKey,
  onAddApiKey,
  onSyncKeys,
  onSyncModels,
  onClose,
}: {
  channel: Channel;
  apiKeys: Credential[];
  pending: boolean;
  accountSyncSupported: boolean;
  addApiKeyPending?: boolean;
  syncKeysPending?: boolean;
  syncModelsPending?: boolean;
  syncModelsError?: unknown;
  syncModelsModelCount?: number;
  onToggleKey: (id: number, enabled: boolean) => void;
  onUpdateKeyModels: (id: number, modelsCsv: string) => void;
  onUpdateKeyPriority: (id: number, priority: number) => void;
  onDeleteKey: (id: number) => void;
  onAddApiKey: (secret: string, name?: string) => void;
  onSyncKeys: () => void;
  onSyncModels: () => void;
  onClose: () => void;
}) {
  const { client } = useSession();
  const { t, status } = useI18n();
  const service = api(client!);
  const queryClient = useQueryClient();
  const [apiKeyName, setApiKeyName] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [pastedKeys, setPastedKeys] = useState<KeyPaste | null>(null);
  // What the last paste added, so a multi-key submit cannot look like a no-op.
  const [pasteSummary, setPasteSummary] = useState<{ added: number; duplicates: number } | null>(
    null,
  );
  const pendingPaste = pastedKeys ?? splitApiKeys(apiKey);
  const keyHint = keyHintFor(channel.type_hint ?? "");
  const keyWarning =
    pendingPaste.keys.length === 1 &&
    apiKeyLooksWrong(channel.type_hint ?? "", pendingPaste.keys[0] ?? "");
  const [keyModelsDraft, setKeyModelsDraft] = useState<Record<number, string>>({});
  const [expandedModelIds, setExpandedModelIds] = useState<Set<number>>(() => new Set());
  const [aliasModelByKey, setAliasModelByKey] = useState<Record<number, string>>({});
  const [aliasDrafts, setAliasDrafts] = useState<Record<string, string>>({});
  const [keySyncResults, setKeySyncResults] = useState<
    Record<number, { count?: number; error?: unknown }>
  >({});
  // Reveal: decrypt and show the plaintext secret of one credential.
  const [revealing, setRevealing] = useState<Credential | null>(null);
  const [revealedSecret, setRevealedSecret] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<Credential | null>(null);
  const [keyNameDraft, setKeyNameDraft] = useState("");
  const [confirmingDelete, setConfirmingDelete] = useState<{
    id: number;
    label: string;
  } | null>(null);
  const routeOverviews = useQuery({
    queryKey: ["route-overviews"],
    queryFn: ({ signal }) => service.routeOverviews(signal),
  });
  const aliasesByModel = useMemo(() => {
    const aliases = new Map<string, string>();
    for (const overview of routeOverviews.data ?? []) {
      for (const candidate of overview.members ?? []) {
        if (candidate.channel.id !== channel.id) continue;
        const real =
          candidate.upstream_model ||
          mappingRealName(candidate.member.mapping_json) ||
          mappingRealName(overview.route.mapping_json);
        if (real && real !== overview.route.model_pattern) {
          aliases.set(real, overview.route.model_pattern);
        }
      }
    }
    return aliases;
  }, [channel.id, routeOverviews.data]);
  const reveal = useAdminMutation({
    mutationFn: (v: { siteId: number; id: number }) => service.revealCredential(v.siteId, v.id),
    toastOnError: false,
    onSuccess: (result) => setRevealedSecret(result.secret),
  });
  const renameKey = useAdminMutation({
    mutationFn: (input: { credential: Credential; name: string }) =>
      service.updateCredential(input.credential.id, {
        kind: input.credential.kind,
        meta_json: withCredentialMetaValue(
          input.credential.meta_json,
          "name",
          input.name || undefined,
        ),
      }),
    invalidateKeys: [["credentials"]],
    toastOnError: false,
    onSuccess: () => setRenaming(null),
  });
  const refreshCredential = useAdminMutation({
    mutationFn: (credentialId: number) =>
      service.refreshChannelCredential(channel.id, credentialId),
    pendingIdOf: (credentialId) => credentialId,
    invalidateKeys: [
      ["credentials"],
      ["channel-overviews"],
      ["channels"],
      ["discovered-models", channel.id],
      ["route-overviews"],
      ["routes"],
      ["models"],
    ],
    toastOnError: false,
    onSuccess: (result, credentialId) =>
      setKeySyncResults((previous) => ({
        ...previous,
        [credentialId]: { count: result.models?.length ?? 0 },
      })),
    onError: (error, credentialId) =>
      setKeySyncResults((previous) => ({ ...previous, [credentialId]: { error } })),
  });
  const saveModelAlias = useAdminMutation({
    mutationFn: (input: { model: string; alias: string }) =>
      service.setChannelModelAlias(channel.id, input.model, input.alias.trim()),
    invalidateKeys: [["route-overviews"], ["routes"], ["models"], ["channel-overviews"]],
    onSuccess: (_result, input) =>
      setAliasDrafts((previous) => {
        const next = { ...previous };
        delete next[input.model];
        return next;
      }),
  });
  const removeModelAlias = useAdminMutation({
    mutationFn: (model: string) => service.setChannelModelAlias(channel.id, model, model),
    invalidateKeys: [["route-overviews"], ["routes"], ["models"], ["channel-overviews"]],
    onSuccess: (_result, model) =>
      setAliasDrafts((previous) => {
        const next = { ...previous };
        delete next[model];
        return next;
      }),
  });

  // —— 批量操作：勾选、测活、删除 ——
  // Selection is the operator's own; a round of 测活 then decides what to do
  // with it (the dead ones are usually what they came to delete).
  const [selected, setSelected] = useState<Set<number>>(() => new Set());
  const [testResults, setTestResults] = useState<Record<number, ChannelKeyTestResult>>({});
  const [testingIds, setTestingIds] = useState<Set<number>>(() => new Set());
  const [testNotice, setTestNotice] = useState<string | null>(null);
  const [deleteNotice, setDeleteNotice] = useState<string | null>(null);
  const [confirmingBatch, setConfirmingBatch] = useState(false);

  const toggleSelected = (id: number) => {
    setSelected((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };
  const allSelected = apiKeys.length > 0 && apiKeys.every((key) => selected.has(key.id));
  const toggleAll = () =>
    setSelected(allSelected ? new Set() : new Set(apiKeys.map((key) => key.id)));
  const failedIds = apiKeys.filter((key) => testResults[key.id]?.ok === false).map((key) => key.id);

  // 测活 is a read-only diagnostic: one request per key against the upstream's
  // model list. It reports; it never disables or deletes anything.
  const testKeys = useMutation({
    mutationFn: (ids: number[]) => service.testChannelKeys(channel.id, ids),
    onMutate: (ids: number[]) => {
      setTestingIds(new Set(ids));
      setTestNotice(null);
      setDeleteNotice(null);
    },
    onSuccess: (report) => {
      setTestResults((previous) => {
        const next = { ...previous };
        for (const result of report.results) next[result.credential_id] = result;
        return next;
      });
      setTestingIds(new Set());
      setTestNotice(
        t("channels.keyTestSummary", {
          ok: report.ok,
          failed: report.failed,
          total: report.tested,
        }),
      );
    },
    onError: () => setTestingIds(new Set()),
  });

  // Deleting in bulk is the same call the single-row trash icon makes, repeated.
  // The loop is here rather than server-side so one refusal cannot take the rest
  // of the batch with it; the counts say what actually happened.
  const deleteSelected = useMutation({
    mutationFn: async (ids: number[]) => {
      let deleted = 0;
      const failed: number[] = [];
      for (const id of ids) {
        try {
          await service.deleteCredential(id);
          deleted += 1;
        } catch {
          failed.push(id);
        }
      }
      return { deleted, failed };
    },
    onSuccess: ({ deleted, failed }) => {
      void queryClient.invalidateQueries({ queryKey: ["credentials"] });
      void queryClient.invalidateQueries({ queryKey: ["channel-overviews"] });
      setSelected(new Set(failed));
      setTestResults((previous) => {
        const next: Record<number, ChannelKeyTestResult> = {};
        for (const [key, result] of Object.entries(previous)) {
          if (failed.includes(Number(key))) next[Number(key)] = result;
        }
        return next;
      });
      setDeleteNotice(
        failed.length > 0
          ? t("channels.keyDeletePartial", { deleted, failed: failed.length })
          : t("channels.keyDeleteDone", { deleted }),
      );
      setConfirmingBatch(false);
    },
  });

  const canSyncModels = apiKeys.some((key) => key.status === "enabled" && key.has_secret);
  const originalKeyName = renaming
    ? (parseCredentialMeta(renaming.meta_json).name?.trim() ?? "")
    : "";
  const renameDirty = renaming !== null && keyNameDraft.trim() !== originalKeyName;

  const toggleModelPicker = (id: number) => {
    setExpandedModelIds((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const submitAdd = () => {
    if (pending || addApiKeyPending) return;
    // A pending multi-line paste is normalized on submit: every unique key is
    // added, duplicates are reported instead of silently dropped. The name is
    // only applied when a single key is submitted — labelling three different
    // keys the same would be a lie.
    const { keys, duplicates } = pendingPaste;
    if (keys.length === 0) return;
    const label = keys.length === 1 ? apiKeyName.trim() || undefined : undefined;
    keys.forEach((secret, index) => onAddApiKey(secret, index === 0 ? label : undefined));
    setPasteSummary(keys.length > 1 || duplicates > 0 ? { added: keys.length, duplicates } : null);
    setApiKey("");
    setPastedKeys(null);
    setApiKeyName("");
  };

  /** 保存控制台显示名称，并保留该凭证元数据中的其它字段。 */
  const submitRename = () => {
    if (!renaming || renameKey.isPending || !renameDirty) return;
    renameKey.mutate({
      credential: renaming,
      name: keyNameDraft.trim(),
    });
  };

  return (
    <Dialog
      className="channel-keys-dialog"
      title={`${t("channels.apiKeysTitle")} · ${channel.name}`}
      onClose={onClose}
    >
      <section className="credential-key-panel">
        <div className="credential-key-panel-head">
          <p>{t("channels.apiKeysHint")}</p>
          <div className="credential-key-sync-actions">
            {accountSyncSupported ? (
              <Button
                variant="secondary"
                disabled={
                  pending ||
                  Boolean(syncKeysPending || syncModelsPending || refreshCredential.isPending)
                }
                title={t("channels.keyImportHint")}
                onClick={onSyncKeys}
              >
                {syncKeysPending ? t("common.loading") : t("channels.syncKeys")}
              </Button>
            ) : null}
            <Button
              variant="secondary"
              className="credential-key-sync-button"
              icon={<RefreshCw size={14} />}
              disabled={
                pending ||
                !canSyncModels ||
                Boolean(
                  syncKeysPending ||
                  syncModelsPending ||
                  addApiKeyPending ||
                  refreshCredential.isPending,
                ) ||
                testingIds.size > 0
              }
              title={t("channels.keySyncModelsHint")}
              onClick={onSyncModels}
            >
              {syncModelsPending ? t("ops.refreshing") : t("channels.keySyncModels")}
            </Button>
          </div>
        </div>
        {syncModelsError ? (
          <ErrorState error={syncModelsError} />
        ) : syncModelsModelCount !== undefined ? (
          <ResultStrip tone={syncModelsModelCount === 0 ? "error" : "success"}>
            {syncModelsModelCount === 0
              ? t("channels.keyModelsEmptyResult")
              : t("channels.keyModelsSyncResult", { n: syncModelsModelCount })}
          </ResultStrip>
        ) : null}

        {apiKeys.length > 0 ? (
          <div className="credential-key-bulk">
            <div className="check credential-key-bulk-all">
              <CheckboxControl
                aria-label={t("channels.keySelectAll")}
                checked={allSelected}
                disabled={pending}
                onChange={toggleAll}
              />
              <span>{t("channels.keySelectAll")}</span>
            </div>
            <span className="muted credential-key-bulk-count">
              {t("channels.keySelectedCount", { n: selected.size })}
            </span>
            <Button
              variant="quiet"
              className="credential-key-test-button"
              icon={<HeartPulse size={14} />}
              disabled={
                pending ||
                Boolean(syncModelsPending) ||
                refreshCredential.isPending ||
                testingIds.size > 0 ||
                deleteSelected.isPending
              }
              title={t("channels.keyTestHint")}
              onClick={() =>
                testKeys.mutate(selected.size > 0 ? [...selected] : apiKeys.map((key) => key.id))
              }
            >
              {testingIds.size > 0
                ? t("channels.keyTesting")
                : selected.size > 0
                  ? t("channels.keyTestSelected", { n: selected.size })
                  : t("channels.keyTestAll")}
            </Button>
            {failedIds.length > 0 ? (
              <HeroButton
                type="button"
                variant="ghost"
                className="credential-key-bulk-link"
                onPress={() => setSelected(new Set(failedIds))}
              >
                {t("channels.keySelectFailed", { n: failedIds.length })}
              </HeroButton>
            ) : null}
            {testNotice || deleteNotice ? (
              <span className="muted credential-key-bulk-notice">{deleteNotice ?? testNotice}</span>
            ) : null}
            <Button
              variant="quiet"
              icon={<Trash2 size={14} />}
              className="credential-key-bulk-delete credential-key-delete-button"
              disabled={pending || selected.size === 0 || deleteSelected.isPending}
              onClick={() => setConfirmingBatch(true)}
            >
              {t("channels.keyDeleteSelected", { n: selected.size })}
            </Button>
          </div>
        ) : null}

        {apiKeys.length === 0 ? (
          <p className="exchange-panel-note">{t("channels.apiKeysEmpty")}</p>
        ) : (
          <ul className="credential-key-list">
            {apiKeys.map((item) => {
              const meta = parseCredentialMeta(item.meta_json);
              const enabled = item.status === "enabled";
              const label = meta.name?.trim() || t("channels.apiKeyUnnamed", { id: item.id });
              const groupLabel = formatGroupName(meta.group, t);
              const selectedModels = (keyModelsDraft[item.id] ?? item.models_csv ?? "")
                .split(",")
                .map((model) => model.trim())
                .filter(Boolean);
              const modelsExpanded = expandedModelIds.has(item.id);
              const tier = item.priority ?? 0;
              const ownModels = item.models ?? [];
              // 只用当前 Key 的上游结果，避免把其他 Key 的模型写进显式白名单。
              const hasSnapshot = ownModels.length > 0 || item.model_count === 0;
              const outOfScope = hasSnapshot
                ? selectedModels.filter(
                    (model) => !ownModels.some((own) => matchesModel(model, own)),
                  )
                : [];
              const aliasSources =
                ownModels.length > 0
                  ? ownModels
                  : selectedModels.filter((model) => !model.endsWith("*"));
              const aliasModels = [
                ...new Set(
                  aliasSources.filter(
                    (model) => model !== "" && !model.includes("*") && !model.includes("?"),
                  ),
                ),
              ];
              const selectedAliasModel =
                aliasModelByKey[item.id] && aliasModels.includes(aliasModelByKey[item.id]!)
                  ? aliasModelByKey[item.id]!
                  : (aliasModels[0] ?? "");
              const currentAlias = aliasesByModel.get(selectedAliasModel) ?? "";
              const aliasValue = aliasDrafts[selectedAliasModel] ?? currentAlias;
              return (
                <li
                  key={item.id}
                  className={["credential-key-row", !enabled ? "is-disabled" : ""]
                    .filter(Boolean)
                    .join(" ")}
                >
                  <div className="credential-key-row-head">
                    <span className="credential-key-select">
                      <CheckboxControl
                        checked={selected.has(item.id)}
                        disabled={pending}
                        aria-label={t("channels.keySelectOne", { name: label })}
                        onChange={() => toggleSelected(item.id)}
                      />
                    </span>
                    <div className="credential-key-main">
                      <strong>{label}</strong>
                      <small>
                        {groupLabel}
                        {!item.has_secret ? ` · ${t("channels.apiKeyNoSecret")}` : ""}
                        {item.model_count != null && item.model_count >= 0
                          ? ` · ${t("channels.apiKeyModelCount", {
                              count: item.model_count,
                            })}`
                          : ""}
                      </small>
                    </div>
                    <div className="credential-key-actions">
                      {/* The pool tier sits where the old read-only "preferred"
                          tag used to: same concept, upgraded from a label into
                          the control that sets it. */}
                      <div
                        className="sync-mode-toggle credential-key-tier"
                        role="radiogroup"
                        aria-label={t("channels.keyTier")}
                      >
                        {KEY_TIERS.map((option) => {
                          const active = tier === option.value;
                          return (
                            <HeroButton
                              key={option.value}
                              type="button"
                              variant="ghost"
                              isDisabled={pending}
                              className={active ? "is-active" : ""}
                              aria-pressed={active}
                              {...{ title: t(option.hint) }}
                              onPress={() => {
                                if (!active) {
                                  onUpdateKeyPriority(item.id, option.value);
                                }
                              }}
                            >
                              {t(option.label)}
                            </HeroButton>
                          );
                        })}
                      </div>
                      <HeroSwitch
                        className={`credential-key-status ${enabled ? "is-enabled" : "is-disabled"}`}
                        isSelected={enabled}
                        isDisabled={pending}
                        onChange={(nextEnabled) => onToggleKey(item.id, nextEnabled)}
                      >
                        <HeroSwitch.Content>
                          <HeroSwitch.Control>
                            <HeroSwitch.Thumb />
                          </HeroSwitch.Control>
                          {enabled ? t("common.enabled") : t("common.disabled")}
                        </HeroSwitch.Content>
                      </HeroSwitch>
                      <span className="credential-key-action-group">
                        <HeroButton
                          type="button"
                          variant="ghost"
                          isIconOnly
                          className={[
                            "icon-button credential-key-action credential-key-action-rename",
                            renaming?.id === item.id ? "is-active" : "",
                          ]
                            .filter(Boolean)
                            .join(" ")}
                          aria-label={t("channels.apiKeyRename")}
                          aria-expanded={renaming?.id === item.id}
                          aria-controls={
                            renaming?.id === item.id
                              ? `credential-key-rename-${item.id}`
                              : undefined
                          }
                          {...{ title: t("channels.apiKeyRename") }}
                          isDisabled={pending || renameKey.isPending}
                          onPress={() => {
                            if (renaming?.id === item.id) {
                              setRenaming(null);
                              return;
                            }
                            renameKey.reset();
                            setRenaming(item);
                            setKeyNameDraft(meta.name ?? "");
                          }}
                        >
                          <Pencil size={14} />
                        </HeroButton>
                        {item.has_secret ? (
                          <HeroButton
                            type="button"
                            variant="ghost"
                            isIconOnly
                            className="icon-button credential-key-action credential-key-action-reveal"
                            aria-label={t("channels.apiKeyReveal")}
                            {...{ title: t("channels.apiKeyReveal") }}
                            isDisabled={pending || reveal.isPending}
                            onPress={() => {
                              reveal.reset();
                              setRevealedSecret(null);
                              setRevealing(item);
                              reveal.mutate({
                                siteId: channel.site_id!,
                                id: item.id,
                              });
                            }}
                          >
                            <Eye size={15} />
                          </HeroButton>
                        ) : null}
                        <HeroButton
                          type="button"
                          variant="ghost"
                          isIconOnly
                          className="icon-button credential-key-action credential-key-action-delete"
                          aria-label={t("channels.apiKeyDelete")}
                          {...{ title: t("channels.apiKeyDelete") }}
                          isDisabled={pending}
                          onPress={() => {
                            setConfirmingDelete({ id: item.id, label });
                          }}
                        >
                          <Trash2 size={15} />
                        </HeroButton>
                      </span>
                    </div>
                  </div>
                  {renaming?.id === item.id ? (
                    <form
                      id={`credential-key-rename-${item.id}`}
                      className="credential-key-rename"
                      onSubmit={(event) => {
                        event.preventDefault();
                        submitRename();
                      }}
                    >
                      <Field
                        label={t("channels.apiKeyNameLabel")}
                        hint={t("channels.apiKeyRenameHint")}
                        error={
                          renameKey.isError ? formatErrorMessage(renameKey.error, t) : undefined
                        }
                      >
                        <HeroInput
                          autoFocus
                          aria-label={t("channels.apiKeyNameLabel")}
                          value={keyNameDraft}
                          placeholder={t("channels.apiKeyNamePlaceholder")}
                          disabled={renameKey.isPending}
                          onChange={(event) => {
                            setKeyNameDraft(event.target.value);
                            if (renameKey.isError) renameKey.reset();
                          }}
                        />
                      </Field>
                      <div className="form-actions">
                        <Button
                          type="button"
                          variant="secondary"
                          disabled={renameKey.isPending}
                          onClick={() => setRenaming(null)}
                        >
                          {t("common.cancel")}
                        </Button>
                        <Button type="submit" loading={renameKey.isPending} disabled={!renameDirty}>
                          {t("common.save")}
                        </Button>
                      </div>
                    </form>
                  ) : null}
                  {testingIds.has(item.id) ? (
                    <p className="credential-key-test is-pending">{t("channels.keyTesting")}</p>
                  ) : testResults[item.id] ? (
                    <p
                      className={`credential-key-test ${
                        testResults[item.id]!.ok ? "is-ok" : "is-failed"
                      }`}
                    >
                      {testResults[item.id]!.ok
                        ? testResults[item.id]!.model_count > 0
                          ? t("channels.keyTestOk", {
                              count: testResults[item.id]!.model_count,
                              ms: testResults[item.id]!.latency_ms,
                            })
                          : t("channels.keyTestOkEmpty", { ms: testResults[item.id]!.latency_ms })
                        : t("channels.keyTestFailed", {
                            reason: status(testResults[item.id]!.category || "upstream_failure"),
                          })}
                      {testResults[item.id]!.ok &&
                      (testResults[item.id]!.sample?.length ?? 0) > 0 ? (
                        <span className="credential-key-test-sample">
                          {testResults[item.id]!.sample!.join(", ")}
                          {testResults[item.id]!.model_count > testResults[item.id]!.sample!.length
                            ? " …"
                            : ""}
                        </span>
                      ) : null}
                      {!testResults[item.id]!.ok && testResults[item.id]!.error ? (
                        <span className="credential-key-test-sample">
                          {testResults[item.id]!.error}
                        </span>
                      ) : null}
                    </p>
                  ) : null}
                  <div className="credential-key-model-control">
                    <div className="credential-key-model-toggle-row">
                      <span className="credential-key-model-label">
                        <span>{t("keys.modelAllowlist")}</span>
                        <InfoTip label={t("channels.keyModelsHint")} />
                      </span>
                      <div className="credential-key-model-buttons">
                        <Button
                          variant="quiet"
                          className="credential-key-single-sync"
                          icon={<RefreshCw size={13} />}
                          loading={refreshCredential.pendingId === item.id}
                          disabled={
                            pending ||
                            !enabled ||
                            !item.has_secret ||
                            refreshCredential.isPending ||
                            Boolean(syncModelsPending) ||
                            testingIds.size > 0
                          }
                          title={t("channels.keySyncOneHint")}
                          onClick={() => {
                            setKeySyncResults((previous) => {
                              const next = { ...previous };
                              delete next[item.id];
                              return next;
                            });
                            refreshCredential.mutate(item.id);
                          }}
                        >
                          {t("channels.keySyncOne")}
                        </Button>
                        <HeroButton
                          type="button"
                          variant="ghost"
                          className={`credential-key-model-toggle ${modelsExpanded ? "is-open" : ""}`}
                          aria-label={t("channels.keyModelsToggle")}
                          aria-expanded={modelsExpanded}
                          aria-controls={`credential-key-models-${item.id}`}
                          onPress={() => toggleModelPicker(item.id)}
                        >
                          <span className="credential-key-model-summary">
                            {selectedModels.length > 0
                              ? t("channels.keyModelsSelected", {
                                  n: selectedModels.length,
                                })
                              : t(
                                  hasSnapshot
                                    ? "channels.keyModelsAll"
                                    : "channels.keyModelsUnknown",
                                )}
                          </span>
                          {modelsExpanded ? (
                            <ChevronUp size={16} aria-hidden="true" />
                          ) : (
                            <ChevronDown size={16} aria-hidden="true" />
                          )}
                        </HeroButton>
                      </div>
                    </div>
                    {keySyncResults[item.id]?.error ? (
                      <p className="credential-key-test is-failed">
                        {formatErrorMessage(keySyncResults[item.id]!.error, t)}
                      </p>
                    ) : keySyncResults[item.id]?.count !== undefined ? (
                      <p className="credential-key-test is-ok">
                        {keySyncResults[item.id]!.count === 0
                          ? t("channels.keyModelsEmptyResult")
                          : t("channels.keySyncOneResult", {
                              n: keySyncResults[item.id]!.count!,
                            })}
                      </p>
                    ) : null}
                    {modelsExpanded ? (
                      <div
                        id={`credential-key-models-${item.id}`}
                        className="credential-key-model-editor"
                      >
                        {!hasSnapshot ? (
                          <p className="credential-key-model-note">
                            {t(
                              syncModelsPending ? "ops.refreshing" : "channels.keyModelsNoSnapshot",
                            )}
                          </p>
                        ) : null}
                        {outOfScope.length > 0 ? (
                          <p className="credential-key-model-note is-warning">
                            {t("channels.keyModelsOutOfScope", {
                              n: outOfScope.length,
                            })}
                          </p>
                        ) : null}
                        {hasSnapshot || selectedModels.length > 0 ? (
                          <ModelPicker
                            options={ownModels.map((name) => ({ name }))}
                            selected={selectedModels}
                            onChange={(selected) => {
                              const next = selected.join(",");
                              setKeyModelsDraft((prev) => ({
                                ...prev,
                                [item.id]: next,
                              }));
                              onUpdateKeyModels(item.id, next);
                            }}
                            placeholder={t("channels.keyModelsPlaceholder")}
                            emptyLabel={t("channels.modelsEmpty")}
                            className="credential-key-model-picker"
                          />
                        ) : null}
                        {aliasModels.length > 0 ? (
                          <div className="credential-key-alias-control">
                            <Field
                              label={t("channels.keyModelAlias")}
                              hint={t("channels.keyModelAliasHint")}
                            >
                              <div className="credential-key-alias-row">
                                <SearchableSelect
                                  options={aliasModels.map((model) => ({
                                    value: model,
                                    label: model,
                                  }))}
                                  value={selectedAliasModel}
                                  onChange={(model) =>
                                    setAliasModelByKey((previous) => ({
                                      ...previous,
                                      [item.id]: model,
                                    }))
                                  }
                                  ariaLabel={t("channels.keyModelAliasModel")}
                                  placeholder={t("channels.keyModelAliasModel")}
                                />
                                <HeroInput
                                  aria-label={t("channels.keyModelAliasValue")}
                                  value={aliasValue}
                                  placeholder={t("channels.keyModelAliasPlaceholder")}
                                  disabled={saveModelAlias.isPending || removeModelAlias.isPending}
                                  onChange={(event) =>
                                    setAliasDrafts((previous) => ({
                                      ...previous,
                                      [selectedAliasModel]: event.target.value,
                                    }))
                                  }
                                />
                                {aliasValue.trim() !== currentAlias && aliasValue.trim() ? (
                                  <Button
                                    variant="secondary"
                                    icon={<Check size={14} />}
                                    disabled={saveModelAlias.isPending}
                                    loading={
                                      saveModelAlias.isPending &&
                                      saveModelAlias.variables?.model === selectedAliasModel
                                    }
                                    onClick={() =>
                                      saveModelAlias.mutate({
                                        model: selectedAliasModel,
                                        alias: aliasValue,
                                      })
                                    }
                                  >
                                    {t("channels.aliasSave")}
                                  </Button>
                                ) : null}
                                {currentAlias ? (
                                  <Button
                                    variant="quiet"
                                    className="credential-key-alias-remove"
                                    icon={<Trash2 size={14} />}
                                    disabled={removeModelAlias.isPending}
                                    loading={
                                      removeModelAlias.isPending &&
                                      removeModelAlias.variables === selectedAliasModel
                                    }
                                    onClick={() => removeModelAlias.mutate(selectedAliasModel)}
                                  >
                                    {t("channels.aliasRemove")}
                                  </Button>
                                ) : null}
                              </div>
                            </Field>
                          </div>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                </li>
              );
            })}
          </ul>
        )}

        <Field label={t("channels.apiKeyAdd")} hint={t("channels.apiKeyAddHint")}>
          <div className="credential-key-add-row">
            <HeroInput
              className="credential-key-name-input"
              value={apiKeyName}
              onChange={(e) => setApiKeyName(e.target.value)}
              placeholder={t("channels.apiKeyNamePlaceholder")}
              disabled={pending || Boolean(addApiKeyPending)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  submitAdd();
                }
              }}
            />
            <HeroInput
              className="credential-key-secret-input"
              spellCheck={false}
              autoComplete="off"
              value={pastedKeys ? "" : apiKey}
              onChange={(e) => {
                setApiKey(e.target.value);
                setPastedKeys(null);
                setPasteSummary(null);
              }}
              onPaste={(event) => {
                const text = event.clipboardData.getData("text");
                const parsed = splitApiKeys(text);
                if (
                  text.includes("\n") ||
                  text.includes("\r") ||
                  parsed.keys.length > 1 ||
                  parsed.duplicates > 0
                ) {
                  event.preventDefault();
                  setPasteSummary(null);
                  if (parsed.keys.length > 1 || parsed.duplicates > 0) {
                    setApiKey("");
                    setPastedKeys(parsed);
                  } else {
                    setApiKey(parsed.keys[0] ?? "");
                    setPastedKeys(null);
                  }
                }
              }}
              placeholder={t("channels.apiKeyPlaceholder")}
              disabled={pending || Boolean(addApiKeyPending)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  submitAdd();
                }
              }}
            />
            <Button
              variant="primary"
              className="credential-key-add-submit"
              disabled={pending || Boolean(addApiKeyPending) || pendingPaste.keys.length === 0}
              onClick={submitAdd}
            >
              {addApiKeyPending ? t("common.loading") : t("channels.apiKeyAddSave")}
            </Button>
          </div>
          {keyHint ? (
            <p className="map-section-hint">{t("channels.keyFormatHint", { hint: keyHint })}</p>
          ) : null}
          {keyWarning ? (
            <p className="map-row-error">
              {t("channels.keyFormatMismatch", {
                type: channel.type_hint || channel.name,
                hint: keyHint || "-",
              })}
            </p>
          ) : null}
          {pasteSummary ? (
            <p className="map-section-hint">
              {t("channels.apiKeyPasteAdded", { n: pasteSummary.added })}
              {pasteSummary.duplicates > 0
                ? ` · ${t("channels.apiKeyPasteDuplicates", { n: pasteSummary.duplicates })}`
                : ""}
            </p>
          ) : pendingPaste.keys.length > 1 || pendingPaste.duplicates > 0 ? (
            <p className="map-section-hint">
              {t("channels.apiKeyPasteCount", { n: pendingPaste.keys.length })}
              {pendingPaste.duplicates > 0
                ? ` · ${t("channels.apiKeyPasteDuplicates", { n: pendingPaste.duplicates })}`
                : ""}
            </p>
          ) : null}
        </Field>
      </section>
      {revealing && (
        <SecretRevealDialog
          title={t("channels.apiKeyRevealTitle")}
          warning={t("channels.apiKeyRevealWarning")}
          secret={revealedSecret}
          pending={reveal.isPending}
          error={reveal.error}
          onRetry={() => reveal.mutate({ siteId: channel.site_id!, id: revealing.id })}
          closeLabel={t("common.close")}
          copyLabel={t("keys.copyToken")}
          onClose={() => {
            if (!reveal.isPending) setRevealing(null);
          }}
        />
      )}
      {confirmingDelete ? (
        <ConfirmDialog
          title={t("channels.apiKeyDelete")}
          message={t("channels.apiKeyDeleteConfirm", {
            name: confirmingDelete.label,
          })}
          pending={pending}
          onClose={() => setConfirmingDelete(null)}
          onConfirm={() => {
            onDeleteKey(confirmingDelete.id);
            setConfirmingDelete(null);
          }}
        />
      ) : null}
      {confirmingBatch ? (
        <ConfirmDialog
          title={t("channels.keyDeleteSelectedTitle")}
          message={t("channels.keyDeleteSelectedConfirm", { n: selected.size })}
          pending={deleteSelected.isPending}
          onClose={() => setConfirmingBatch(false)}
          onConfirm={() => deleteSelected.mutate([...selected])}
        />
      ) : null}
    </Dialog>
  );
}
