import { Cable, ChevronDown, ListPlus, Trash2 } from "lucide-react";
import { Button as HeroButton } from "@heroui/react";
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api/client";
import { ModelPicker } from "../../components/ModelPicker";
import { SearchableSelect, type SelectOption } from "../../components/SearchableSelect";
import {
  Button,
  ConfirmDialog,
  Dialog,
  ErrorState,
  Field,
  IconButton,
  InfoTip,
  TextInput,
  TextAreaControl,
  SelectControl,
} from "../../components/ui";
import { useI18n } from "../../i18n";
import { formatGroupName } from "../../lib/format";
import { PROVIDER_BASE_URLS } from "../../connectionTypes";
import { apiKeyLooksWrong, keyHintFor } from "../../lib/apiKeyPaste";
import { useSession } from "../../session";
import { useToast } from "../../toast";
import { TYPE_OPTIONS } from "./helpers";
import { ResponsesToChatField } from "./ResponsesToChatField";
import {
  TYPE_GROUPS,
  normalizeBase,
  normalizeTypeChoice,
  type ConnectionAdvancedPatch,
  type CreateConnectionInput,
} from "./helpers";
import { SyncModePicker, type ModelSyncMode } from "./SyncModePicker";

/** What the gateway will really call for a base URL + channel type. */
type EndpointPreview = {
  protocol?: string;
  chat_url?: string;
  models_url?: string;
  /** Downstream protocols served through another shape, and how. */
  surfaces?: Array<{ downstream?: string[]; mode?: string }>;
};

/**
 * Protocol ids come from the backend's protocol families. An id the picker does
 * not know falls back to the raw value rather than showing an empty label.
 */
const PROTOCOL_LABELS: Record<string, string> = {
  openai: "channels.upstreamProtocol.openai",
  anthropic: "channels.upstreamProtocol.anthropic",
  gemini: "channels.upstreamProtocol.gemini",
};

/** The same families named the way a user of them would say it. */
const PROTOCOL_TARGETS: Record<string, string> = {
  openai: "channels.protocolTarget.openai",
  anthropic: "channels.protocolTarget.anthropic",
  gemini: "channels.protocolTarget.gemini",
};

export function AddChannelDialog({
  existingGroups = [],
  pending,
  error,
  onClose,
  onSave,
}: {
  existingGroups?: string[];
  pending: boolean;
  error: unknown;
  onClose: () => void;
  onSave: (value: CreateConnectionInput, options: { verify: boolean }) => void;
}) {
  const { t } = useI18n();
  const { client } = useSession();
  const service = api(client!);
  const queryClient = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [baseUrl, setBaseUrl] = useState("");
  const [secret, setSecret] = useState("");
  const [typeHint, setTypeHint] = useState("openai-compatible");
  const [typePickerOpen, setTypePickerOpen] = useState(false);
  // Whether the operator has stated the type themselves. Auto-detection only
  // fills the field while it is still untouched: the detector is a heuristic
  // (it reported `new-api` for Zhipu's URL on a bare `user-self-401` response),
  // so letting it overwrite an explicit pick silently reverted "智谱 GLM" back to
  // "New API" on blur — taking the correct preset base URL with it.
  // Use a ref so an in-flight URL detection sees a manual selection made after
  // blur. A state value captured by the promise callback can be stale and let
  // the heuristic overwrite the operator's choice.
  const typeTouched = useRef(false);
  const [groupName, setGroupName] = useState("default");
  const [groupToDelete, setGroupToDelete] = useState<string | null>(null);
  const [showAdvanced, setShowAdvanced] = useState(false);
  // The endpoint the gateway would actually call for this base URL AND type.
  // The provider presets are only as good as the URL builder, and a preset whose
  // base lands on the wrong path is invisible until the first request 404s —
  // which is what used to push operators into hand-written endpoint overrides.
  // The type belongs to the question: the same host serves OpenAI chat, OpenAI
  // Responses or Anthropic Messages, and each joins the base differently.
  const [endpointPreview, setEndpointPreview] = useState<EndpointPreview | null>(null);
  // Model list pulled from the upstream before anything is saved. Holding it
  // here (rather than creating the channel first and discovering after) is the
  // point: a wrong URL or key costs a retry, not a half-configured channel.
  const [upstreamModels, setUpstreamModels] = useState<string[] | null>(null);
  const [picked, setPicked] = useState<string[]>([]);
  const [fetchingModels, setFetchingModels] = useState(false);
  const [modelsError, setModelsError] = useState<unknown>(null);
  const [modelsPartialFailures, setModelsPartialFailures] = useState(0);
  const modelsSeq = useRef(0);
  const resetModelPreview = () => {
    modelsSeq.current++;
    setUpstreamModels(null);
    setPicked([]);
    setFetchingModels(false);
    setModelsError(null);
    setModelsPartialFailures(0);
  };
  // Only fields the operator touched. An empty patch means "whatever the
  // backend defaults to", which is why the values start undefined instead of
  // being pre-filled with what the form happens to render.
  const [advanced, setAdvanced] = useState<ConnectionAdvancedPatch>({});
  const setAdvancedField = <K extends keyof ConnectionAdvancedPatch>(
    key: K,
    value: ConnectionAdvancedPatch[K],
  ) => setAdvanced((current) => ({ ...current, [key]: value }));

  const apiKeys = Array.from(
    new Set(
      secret
        .split(/\r?\n/)
        .map((key) => key.trim())
        .filter(Boolean),
    ),
  );
  const canSubmit = Boolean(baseUrl.trim() && apiKeys.length > 0);
  const canFetchModels = canSubmit && !pending && !fetchingModels;
  const groupOptions: SelectOption[] = Array.from(
    new Set(["default", ...existingGroups.map((group) => group.trim()).filter(Boolean)]),
  ).map((group) => ({ value: group, label: formatGroupName(group, t), group: "existing" }));
  const selectedGroupIsDeletable =
    groupName !== "default" && existingGroups.some((group) => group.trim() === groupName);
  // 分组只是渠道标签；删除时将该组的渠道统一移入默认分组。
  const deleteGroup = useMutation({
    mutationFn: (group: string) => service.deleteChannelGroup(group),
    onSuccess: async (_result, group) => {
      setGroupName("default");
      setGroupToDelete(null);
      toast.push({ tone: "success", message: t("channels.groupDeletedToast", { name: group }) });
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["channel-overviews"] }),
        queryClient.invalidateQueries({ queryKey: ["channels"] }),
        queryClient.invalidateQueries({ queryKey: ["finance"] }),
      ]);
    },
  });

  // Re-resolved whenever either half of the answer changes: the base URL and
  // the type are separate questions, and the preview is the join of the two.
  // The sequence keeps a slow earlier answer from overwriting a newer one — a
  // stale preview is the same lie this panel exists to prevent.
  const previewSeq = useRef(0);
  const refreshEndpointPreview = (url: string, type: string) => {
    const trimmed = url.trim();
    const seq = ++previewSeq.current;
    if (!trimmed) {
      setEndpointPreview(null);
      return;
    }
    service
      .endpointPreview(trimmed, type)
      .then((next) => {
        if (seq === previewSeq.current) setEndpointPreview(next);
      })
      .catch(() => {
        if (seq === previewSeq.current) setEndpointPreview(null);
      });
  };
  // A hint, not a rule: relay sites issue whatever token they like, so a
  // mismatch only ever earns a note next to the field.
  const secretHint = keyHintFor(typeHint);
  const secretLooksWrong = apiKeyLooksWrong(typeHint, apiKeys[0] ?? "");

  // 新站点默认按需勾选；自动同步仍可在此单独选择。
  // Sites are looked up only to answer one question in the interface: when this
  // base URL already exists as a site, "follow the site" can name the policy it
  // would actually follow instead of showing a blank inheritance.
  const sites = useQuery({
    queryKey: ["sites"],
    queryFn: ({ signal }) => service.sites(signal),
    retry: false,
  });
  const matchedSite = (sites.data ?? []).find(
    (site) => normalizeBase(site.base_url) === normalizeBase(baseUrl),
  );
  const inheritedPolicyLabel = matchedSite
    ? t("channels.callPolicyInherit", {
        policy: t(
          matchedSite.call_policy === "real_calls_only"
            ? "channels.keepalive.policyRealCallsOnly"
            : "channels.keepalive.policyAllowProbe",
        ),
      })
    : t("channels.callPolicyInheritUnknown");
  const [syncMode, setSyncMode] = useState<ModelSyncMode>("manual");

  const fetchModels = async () => {
    const seq = ++modelsSeq.current;
    setFetchingModels(true);
    setModelsError(null);
    setModelsPartialFailures(0);
    const models = new Set<string>();
    let failed = 0;
    let firstError: unknown;
    // 逐把查询，避免并发请求给同一上游造成突发压力；模型名按原样去重并保留首次出现顺序。
    for (const key of apiKeys) {
      try {
        const result = await service.previewChannelModels({
          base_url: baseUrl.trim(),
          secret: key,
          type_hint: typeHint,
        });
        result.models.forEach((model) => models.add(model));
      } catch (err) {
        failed += 1;
        firstError ??= err;
      }
      // 切换站点或密钥后，丢弃旧结果，也不再查询旧列表中的下一把密钥。
      if (seq !== modelsSeq.current) return;
    }
    if (failed === apiKeys.length) {
      setModelsError(firstError);
      setUpstreamModels(null);
      setPicked([]);
    } else {
      setUpstreamModels(Array.from(models));
      // Fetching lists what the upstream serves; it is not a decision to serve
      // all of it. Nothing is ticked until the operator ticks it.
      setPicked([]);
      setModelsPartialFailures(failed);
    }
    setFetchingModels(false);
  };

  const submit = (options: { verify: boolean }) =>
    onSave(
      {
        name,
        base_url: baseUrl,
        secret: apiKeys[0] ?? "",
        additionalSecrets: apiKeys.slice(1),
        type_hint: typeHint,
        group_name: groupName,
        model_sync_mode: syncMode,
        // Omitted when nothing was fetched: "never fetched" is not the same
        // statement as "fetched and picked none".
        ...(upstreamModels && syncMode === "manual" ? { models_csv: picked.join(",") } : {}),
        ...(Object.keys(advanced).length > 0 ? { advanced } : {}),
      },
      options,
    );

  return (
    <Dialog
      className="channels-add-dialog"
      title={t("channels.add")}
      onClose={onClose}
      busy={pending || deleteGroup.isPending}
      preventBackdropDismiss={typePickerOpen}
      actions={
        <>
          <Button variant="secondary" onClick={onClose} disabled={pending}>
            {t("common.cancel")}
          </Button>
          <Button
            icon={<Cable size={16} />}
            disabled={pending || !canSubmit}
            onClick={() => submit({ verify: true })}
          >
            {pending ? t("common.working") : t("channels.saveAndVerify")}
          </Button>
        </>
      }
    >
      <div className="ops-panel-context">
        <span>{t("channels.addHint")}</span>
      </div>
      <div className="form-grid form-grid-single">
        <Field label={t("common.name")}>
          <TextInput
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder={t("channels.namePlaceholder")}
            disabled={pending}
          />
        </Field>
        <Field label={t("common.baseUrl")} hint={t("channels.baseUrlHint")}>
          <TextInput
            type="url"
            required
            value={baseUrl}
            onChange={(e) => {
              previewSeq.current++;
              setEndpointPreview(null);
              resetModelPreview();
              setBaseUrl(e.target.value);
            }}
            onBlur={() => {
              // AAH-style auto-detection: sniff the platform from the URL so
              // the operator does not have to pick the type manually.
              const url = baseUrl.trim();
              if (!url) return;
              refreshEndpointPreview(url, typeHint);
              const seq = previewSeq.current;
              service
                .detectSiteType(url)
                .then((detected) => {
                  // Never clobber an explicit choice: the operator picked a
                  // provider, and this heuristic has no authority over that.
                  if (
                    seq !== previewSeq.current ||
                    typeTouched.current ||
                    detected.family === typeHint
                  )
                    return;
                  if (detected.family && TYPE_OPTIONS.some((o) => o.value === detected.family)) {
                    resetModelPreview();
                    setTypeHint(detected.family);
                    // Detection just changed which protocol the channel speaks.
                    refreshEndpointPreview(url, detected.family);
                  }
                })
                .catch(() => undefined);
            }}
            placeholder="https://api.example.com"
            disabled={pending}
          />
          {endpointPreview?.chat_url ? (
            <>
              <small className="field-preview">
                {t("channels.upstreamProtocol", {
                  protocol: t(
                    PROTOCOL_LABELS[endpointPreview.protocol ?? ""] ??
                      endpointPreview.protocol ??
                      "",
                  ),
                })}
              </small>
              <small className="field-preview mono" title={endpointPreview.chat_url}>
                {t("channels.endpointPreview", { url: endpointPreview.chat_url })}
              </small>
              {/* What a client speaking a DIFFERENT protocol gets. "This upstream
                  is OpenAI-shaped" does not answer for a Codex or Claude client,
                  and the answer differs per type. */}
              {endpointPreview.surfaces?.map((surface) => {
                const targetLabel = PROTOCOL_TARGETS[endpointPreview.protocol ?? ""];
                const target = targetLabel ? t(targetLabel) : (endpointPreview.protocol ?? "");
                return (
                  <small
                    className="field-preview"
                    key={`${surface.mode}:${surface.downstream?.join("+")}`}
                  >
                    {t(
                      surface.mode === "native_fallback"
                        ? advanced.responses_to_chat_models?.trim()
                          ? "channels.surface.modelChat"
                          : "channels.surface.nativeFallback"
                        : "channels.surface.translated",
                      {
                        clients: (surface.downstream ?? [])
                          .map((id) => t(`channels.surface.client.${id}`))
                          .join(" / "),
                        target: target,
                      },
                    )}
                  </small>
                );
              })}
              {endpointPreview.models_url ? (
                <small className="field-preview mono" title={endpointPreview.models_url}>
                  {t("channels.endpointPreviewModels", { url: endpointPreview.models_url })}
                </small>
              ) : null}
            </>
          ) : null}
        </Field>
        <Field label={t("common.type")}>
          <SearchableSelect
            options={TYPE_OPTIONS}
            groups={TYPE_GROUPS}
            value={typeHint}
            onChange={(next) => {
              const provider = normalizeTypeChoice(next ?? "") || "openai-compatible";
              // 空值或仍是旧类型预设地址时，切换类型后同步切换默认地址。
              const current = baseUrl.trim().replace(/\/+$/, "");
              const previousDefault = PROVIDER_BASE_URLS[typeHint]?.replace(/\/+$/, "");
              const nextBase =
                !current || current === previousDefault
                  ? (PROVIDER_BASE_URLS[provider] ?? "")
                  : baseUrl;
              if (provider !== typeHint || nextBase !== baseUrl) resetModelPreview();
              setBaseUrl(nextBase);
              setTypeHint(provider);
              typeTouched.current = true;
              refreshEndpointPreview(nextBase, provider);
            }}
            disabled={pending}
            allowCustom
            placeholder={t("common.type")}
            onOpenChange={setTypePickerOpen}
          />
        </Field>
        <Field label={t("channels.group")} hint={t("channels.groupHint")}>
          <div className="channel-group-picker">
            <SearchableSelect
              options={groupOptions}
              groups={["existing"]}
              value={groupName}
              onChange={setGroupName}
              disabled={pending || deleteGroup.isPending}
              allowCustom
              placeholder={t("channels.group")}
              customLabel={t("channels.groupCustom")}
              customPlaceholder={t("channels.groupCustomPlaceholder")}
              ariaLabel={t("channels.group")}
            />
            {selectedGroupIsDeletable ? (
              <IconButton
                label={t("channels.groupDeleteAction", { name: formatGroupName(groupName, t) })}
                title={t("channels.groupDeleteAction", { name: formatGroupName(groupName, t) })}
                disabled={pending || deleteGroup.isPending}
                onClick={() => {
                  deleteGroup.reset();
                  setGroupToDelete(groupName);
                }}
              >
                <Trash2 size={15} />
              </IconButton>
            ) : null}
          </div>
        </Field>
        <Field label={t("common.secret")} hint={secretHint || undefined}>
          <TextAreaControl
            className="channels-secret-input"
            aria-label={t("common.secret")}
            required
            value={secret}
            onChange={(e) => {
              resetModelPreview();
              setSecret(e.target.value);
            }}
            placeholder={t("channels.multipleKeysHint")}
            disabled={pending}
          />
          {secretLooksWrong ? (
            <p className="map-row-error">
              {t("channels.keyFormatMismatch", {
                type: typeHint,
                hint: secretHint,
              })}
            </p>
          ) : null}
        </Field>
      </div>

      <section
        className="detail-section connection-subpanel"
        aria-label={t("channels.modelsSection")}
      >
        <div className="detail-section-head">
          <h3>{t("channels.modelsSection")}</h3>
          {upstreamModels ? (
            <span className="detail-section-count">{upstreamModels.length}</span>
          ) : null}
          {/* Same header shape as the channel detail's model block: the title on
              the left, the thing you can do about it on the right. */}
          <div className="detail-section-actions">
            <HeroButton
              type="button"
              variant="ghost"
              className="detail-section-expand connection-manage-button"
              onPress={fetchModels}
              isDisabled={!canFetchModels}
              {...{
                title: canFetchModels
                  ? t("channels.modelsFetchHint")
                  : t("channels.modelsFetchNeedsInput"),
              }}
            >
              <ListPlus size={12} className={fetchingModels ? "spin" : undefined} />
              {fetchingModels ? t("common.working") : t("channels.modelsFetch")}
            </HeroButton>
          </div>
        </div>
        <SyncModePicker value={syncMode} onChange={setSyncMode} disabled={pending} />
        {upstreamModels === null ? (
          <p className="detail-section-empty is-quiet">{t("channels.modelsFetchHint")}</p>
        ) : null}
        {modelsError ? <ErrorState error={modelsError} /> : null}
        {modelsPartialFailures > 0 ? (
          <p className="field-preview">
            {t("channels.modelsPartialFailures", { count: modelsPartialFailures })}
          </p>
        ) : null}
        {upstreamModels !== null ? (
          <>
            <p className="muted">
              {upstreamModels.length === 0
                ? t("channels.modelsFetchedEmpty")
                : t("channels.modelsFetchedCount", { n: upstreamModels.length })}
              {syncMode === "auto" ? ` · ${t("channels.modelsAutoNote")}` : ""}
            </p>
            {/* 自动同步先应用全局规则，需手动确认的模型可在同步后勾选。 */}
            {syncMode === "manual" && upstreamModels.length > 0 ? (
              <ModelPicker
                options={upstreamModels.map((name) => ({ name }))}
                selected={picked}
                onChange={setPicked}
                emptyLabel={t("channels.modelsFetchedEmpty")}
              />
            ) : null}
          </>
        ) : null}
      </section>

      <HeroButton
        type="button"
        variant="ghost"
        className={`advanced-toggle${showAdvanced ? " is-open" : ""}`}
        onPress={() => setShowAdvanced((value) => !value)}
      >
        <ChevronDown size={13} />
        {showAdvanced
          ? t("channels.hideAdvanced")
          : Object.keys(advanced).length > 0
            ? t("channels.showAdvancedWithCount", { n: Object.keys(advanced).length })
            : t("channels.showAdvanced")}
      </HeroButton>
      {showAdvanced ? (
        <div className="advanced-fields">
          <div className="form-grid">
            {/* Only touched fields are sent (see ConnectionAdvancedPatch): the
                empty box means "backend default", not "zero". */}
            <Field label={t("common.priority")} hint={t("channels.priorityHint")}>
              <TextInput
                type="number"
                value={advanced.priority ?? ""}
                placeholder="0"
                onChange={(event) =>
                  setAdvancedField(
                    "priority",
                    event.target.value === "" ? undefined : Number(event.target.value) || 0,
                  )
                }
                disabled={pending}
              />
            </Field>
            <Field label={t("common.weight")} hint={t("channels.weightHint")}>
              <TextInput
                type="number"
                value={advanced.weight ?? ""}
                placeholder="100"
                onChange={(event) =>
                  setAdvancedField(
                    "weight",
                    event.target.value === "" ? undefined : Number(event.target.value) || 0,
                  )
                }
                disabled={pending}
              />
            </Field>
            <Field
              label={t("channels.maxReasoningEffort")}
              hint={t("channels.maxReasoningEffortHint")}
            >
              <SelectControl
                value={advanced.max_reasoning_effort ?? ""}
                onChange={(event) =>
                  setAdvancedField(
                    "max_reasoning_effort",
                    event.target.value === "" ? undefined : event.target.value,
                  )
                }
                disabled={pending}
              >
                <option value="">{t("channels.maxReasoningEffortNone")}</option>
                {["none", "minimal", "low", "medium", "high", "xhigh", "max"].map((level) => (
                  <option key={level} value={level}>
                    {level}
                  </option>
                ))}
              </SelectControl>
            </Field>
            <Field label={t("channels.maxConcurrent")} hint={t("channels.maxConcurrentHint")}>
              <TextInput
                type="number"
                min={0}
                max={10000}
                value={advanced.max_concurrent ?? ""}
                placeholder="0"
                onChange={(event) =>
                  setAdvancedField(
                    "max_concurrent",
                    event.target.value === ""
                      ? undefined
                      : Math.max(0, Number(event.target.value) || 0),
                  )
                }
                disabled={pending}
              />
            </Field>
            <Field label={t("channels.nonStreamTimeout")} hint={t("channels.nonStreamTimeoutHint")}>
              <TextInput
                type="number"
                min={0}
                max={86400}
                value={advanced.non_stream_timeout_seconds ?? ""}
                placeholder="0"
                onChange={(event) =>
                  setAdvancedField(
                    "non_stream_timeout_seconds",
                    event.target.value === ""
                      ? undefined
                      : Math.max(0, Math.min(86400, Number(event.target.value) || 0)),
                  )
                }
                disabled={pending}
              />
            </Field>
            <ResponsesToChatField
              models={upstreamModels ?? []}
              value={advanced.responses_to_chat_models ?? ""}
              onChange={(models) => setAdvancedField("responses_to_chat_models", models)}
              disabled={pending}
            />
            <Field label={t("channels.streamPolicy")} hint={t("channels.streamPolicyHint")}>
              <SelectControl
                value={advanced.stream_policy ?? ""}
                onChange={(event) =>
                  setAdvancedField(
                    "stream_policy",
                    event.target.value === ""
                      ? undefined
                      : (event.target.value as ConnectionAdvancedPatch["stream_policy"]),
                  )
                }
                disabled={pending}
              >
                <option value="">{t("channels.streamPolicyDefault")}</option>
                <option value="force_stream">{t("channels.streamPolicyForceStream")}</option>
                <option value="force_non_stream">{t("channels.streamPolicyForceNonStream")}</option>
              </SelectControl>
            </Field>
            <Field label={t("channels.proxyUrl")} hint={t("channels.proxyUrlHint")}>
              <TextInput
                type="url"
                value={advanced.proxy_url ?? ""}
                placeholder="http://127.0.0.1:7897"
                onChange={(event) =>
                  setAdvancedField(
                    "proxy_url",
                    event.target.value === "" ? undefined : event.target.value,
                  )
                }
                disabled={pending}
              />
            </Field>
            <Field label={t("channels.callPolicy")} hint={t("channels.callPolicyHint")}>
              <SelectControl
                value={advanced.call_policy ?? ""}
                onChange={(event) =>
                  setAdvancedField(
                    "call_policy",
                    event.target.value === ""
                      ? undefined
                      : (event.target.value as ConnectionAdvancedPatch["call_policy"]),
                  )
                }
                disabled={pending}
              >
                <option value="">{inheritedPolicyLabel}</option>
                <option value="allow_probe">{t("channels.keepalive.policyAllowProbe")}</option>
                <option value="real_calls_only">
                  {t("channels.keepalive.policyRealCallsOnly")}
                </option>
              </SelectControl>
            </Field>
          </div>
          <div className="stack-tight">
            <Button
              variant="secondary"
              disabled={pending || !canSubmit}
              onClick={() => submit({ verify: false })}
            >
              {t("channels.saveOnly")}
            </Button>
            <InfoTip label={t("channels.saveOnlyHint")} />
          </div>
        </div>
      ) : null}

      {error ? <ErrorState error={error} /> : null}
      {groupToDelete ? (
        <ConfirmDialog
          title={t("channels.groupDeleteTitle")}
          message={t("channels.groupDeleteConfirm", {
            name: formatGroupName(groupToDelete, t),
          })}
          pending={deleteGroup.isPending}
          error={deleteGroup.error}
          onClose={() => {
            if (deleteGroup.isPending) return;
            setGroupToDelete(null);
            deleteGroup.reset();
          }}
          onConfirm={() => deleteGroup.mutate(groupToDelete)}
        />
      ) : null}
    </Dialog>
  );
}
