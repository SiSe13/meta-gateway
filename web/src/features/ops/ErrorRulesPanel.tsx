import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { GitBranch, Plus } from "lucide-react";
import { Button as HeroButton, Input as HeroInput } from "@heroui/react";
import { api } from "../../api/client";
import type { ErrorPassRule } from "../../api/types";
import { useAdminMutation } from "../../hooks/useAdminMutation";
import { useI18n } from "../../i18n";
import { isTransportType, transportTypes } from "../../lib/transportErrors";
import { useSession } from "../../session";
import {
  CheckboxControl,
  ConfirmDialog,
  ErrorState,
  Field,
  InfoTip,
  Loading,
  SelectControl,
} from "../../components/ui";
import { RuleEditorDialog } from "./RuleEditorDialog";

const actionLabelKeys = {
  passthrough: "ops.errorRules.actionPassthrough",
  rewrite: "ops.errorRules.actionRewrite",
  failover: "ops.errorRules.actionFailover",
  ignore_monitor: "ops.errorRules.actionIgnore",
} as const satisfies Record<ErrorPassRule["action"], string>;

const transportActions = {
  passthrough: "ops.errorRules.stop",
  failover: actionLabelKeys.failover,
} as const;

export function ErrorRulesPanel() {
  const { client } = useSession();
  const service = api(client!);
  const { t } = useI18n();
  const query = useQuery({
    queryKey: ["error-rules"],
    queryFn: ({ signal }) => service.errorRules(signal),
  });
  const [draft, setDraft] = useState<Partial<ErrorPassRule> | null>(null);
  // Deleting a rule is irreversible and was firing straight from the click,
  // unlike every other delete in the console. Hold the target until confirmed.
  const [confirmDelete, setConfirmDelete] = useState<ErrorPassRule | null>(null);
  const save = useAdminMutation({
    mutationFn: (value: ErrorPassRule) =>
      value.id ? service.updateErrorRule(value.id, value) : service.createErrorRule(value),
    invalidateKeys: [["error-rules"]],
    toastOnError: false,
  });
  const remove = useAdminMutation({
    mutationFn: (id: number) => service.deleteErrorRule(id),
    invalidateKeys: [["error-rules"]],
  });
  const items = query.data?.items ?? [];
  const addButtonTitle = { title: t("ops.errorRules.add") };
  return (
    <section className="panel runtime-section runtime-tool-error-rules" id="runtime-error-rules">
      <div className="panel-header">
        <div className="panel-title">
          <h3>{t("ops.errorRules.title")}</h3>
          {/* Keep the explanation beside its title; the add action stays at the far edge. */}
          <InfoTip label={t("ops.errorRules.hint")} />
        </div>
        <HeroButton
          {...addButtonTitle}
          type="button"
          className="runtime-rule-add"
          isIconOnly
          aria-label={t("ops.errorRules.add")}
          onPress={() =>
            setDraft({
              name: "",
              error_type: "http",
              status_code: 0,
              keyword: "",
              model_glob: "",
              channel_id: 0,
              action: "passthrough",
              rewrite_to: 0,
              enabled: true,
            })
          }
        >
          <Plus size={16} strokeWidth={2.25} aria-hidden="true" />
        </HeroButton>
      </div>
      <p className="muted panel-lede">{t("ops.errorRules.lede")}</p>
      {query.isPending ? (
        <Loading />
      ) : query.isError ? (
        <ErrorState error={query.error} retry={() => void query.refetch()} />
      ) : items.length === 0 ? (
        <div className="runtime-rule-empty-state">
          <span className="runtime-rule-empty-icon" aria-hidden="true">
            <GitBranch size={18} />
          </span>
          <p>{t("ops.errorRules.empty")}</p>
        </div>
      ) : (
        <div className="error-rules-list">
          {items.map((rule) => (
            <div key={rule.id} className="error-rule-row">
              <span className={"error-rule-badge is-" + rule.action}>
                {t(
                  isTransportType(rule.error_type) && rule.action === "passthrough"
                    ? transportActions.passthrough
                    : actionLabelKeys[rule.action],
                )}
              </span>
              <span className="error-rule-name">{rule.name}</span>
              <code className="error-rule-cond">
                {isTransportType(rule.error_type)
                  ? t(`ops.errorRules.type.${rule.error_type}`)
                  : `${rule.status_code || t("ops.errorRules.any4xx")} · ${rule.keyword || "*"}`}
              </code>
              {rule.model_glob ? <code className="error-rule-cond">{rule.model_glob}</code> : null}
              {rule.action === "failover" ? (
                <InfoTip
                  label={t("ops.errorRules.failoverRiskBadge")}
                  triggerLabel={t("ops.errorRules.failoverRiskBadge")}
                  content={t("ops.errorRules.toolFailoverRisk")}
                >
                  <span className="error-rule-risk">{t("ops.errorRules.failoverRiskBadge")}</span>
                </InfoTip>
              ) : null}
              {!rule.enabled ? (
                <span className="error-rule-off">{t("common.disabled")}</span>
              ) : null}
              <span className="flex-spacer" />
              <HeroButton
                type="button"
                className="error-rule-edit"
                onPress={() => setDraft({ ...rule })}
              >
                {t("common.edit")}
              </HeroButton>
              <HeroButton
                type="button"
                className="error-rule-del"
                onPress={() => setConfirmDelete(rule)}
              >
                {t("common.delete")}
              </HeroButton>
            </div>
          ))}
        </div>
      )}
      {draft ? (
        <ErrorRuleEditor
          value={draft}
          pending={save.isPending}
          error={save.error as Error | null}
          onClose={() => {
            save.reset();
            setDraft(null);
          }}
          onSave={(value) =>
            save.mutate(value as ErrorPassRule, { onSuccess: () => setDraft(null) })
          }
        />
      ) : null}
      {confirmDelete ? (
        <ConfirmDialog
          title={t("ops.errorRules.deleteTitle")}
          message={t("ops.errorRules.deleteConfirm")}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => {
            remove.mutate(confirmDelete.id!);
            setConfirmDelete(null);
          }}
          onClose={() => setConfirmDelete(null)}
        />
      ) : null}
    </section>
  );
}

function ErrorRuleEditor({
  value,
  pending,
  error,
  onClose,
  onSave,
}: {
  value: Partial<ErrorPassRule>;
  pending: boolean;
  error?: Error | null;
  onClose: () => void;
  onSave: (value: Partial<ErrorPassRule>) => void;
}) {
  const { t } = useI18n();
  const [form, setForm] = useState<Partial<ErrorPassRule>>(value);
  const transport = isTransportType(form.error_type);
  const patch = (p: Partial<ErrorPassRule>) => setForm((current) => ({ ...current, ...p }));
  return (
    <RuleEditorDialog
      title={form.id ? t("ops.errorRules.edit") : t("ops.errorRules.add")}
      name={form.name ?? ""}
      onNameChange={(name) => patch({ name })}
      onClose={onClose}
      pending={pending}
      error={error}
      onSave={(name) =>
        onSave(
          transport
            ? { ...form, name, status_code: 0, keyword: "", rewrite_to: 0 }
            : { ...form, name },
        )
      }
    >
      <Field label={t("ops.errorRules.type.label")}>
        <SelectControl
          aria-label={t("ops.errorRules.type.label")}
          value={form.error_type ?? "http"}
          onChange={(e) => {
            const type = e.target.value;
            patch({
              error_type: isTransportType(type) ? type : "http",
              action: form.action === "failover" ? "failover" : "passthrough",
            });
          }}
          disabled={pending}
        >
          {["http", ...transportTypes].map((type) => (
            <option key={type} value={type}>
              {t(`ops.errorRules.type.${type}`)}
            </option>
          ))}
        </SelectControl>
      </Field>
      {!transport && (
        <>
          <Field label={t("ops.errorRules.status")}>
            <HeroInput
              type="number"
              min={0}
              max={599}
              value={form.status_code ?? 0}
              onChange={(e) => patch({ status_code: Number(e.target.value) || 0 })}
              disabled={pending}
            />
          </Field>
          <Field label={t("ops.errorRules.keyword")}>
            <HeroInput
              value={form.keyword ?? ""}
              placeholder="rate limit, insufficient_quota, temporarily unavailable…"
              onChange={(e) => patch({ keyword: e.target.value })}
              disabled={pending}
            />
          </Field>
        </>
      )}
      <Field label={t("ops.errorRules.modelGlob")}>
        <HeroInput
          value={form.model_glob ?? ""}
          placeholder="gpt-*"
          onChange={(e) => patch({ model_glob: e.target.value })}
          disabled={pending}
        />
      </Field>
      <Field label={t("ops.errorRules.action")}>
        <SelectControl
          aria-label={t("ops.errorRules.action")}
          value={form.action ?? "passthrough"}
          onChange={(e) => patch({ action: e.target.value as ErrorPassRule["action"] })}
          disabled={pending}
        >
          {Object.entries(transport ? transportActions : actionLabelKeys).map(
            ([action, labelKey]) => (
              <option key={action} value={action}>
                {t(labelKey)}
              </option>
            ),
          )}
        </SelectControl>
      </Field>
      {transport && form.action === "failover" && (
        <p className="warning" role="status">
          {t("ops.errorRules.transportRisk")}
        </p>
      )}
      {!transport && form.action === "failover" && (
        <p className="warning" role="status">
          {t("ops.errorRules.toolFailoverRisk")}
        </p>
      )}
      {!transport && form.action === "rewrite" ? (
        <Field label={t("ops.errorRules.rewriteTo")}>
          <HeroInput
            type="number"
            min={100}
            max={599}
            value={form.rewrite_to ?? 0}
            onChange={(e) => patch({ rewrite_to: Number(e.target.value) || 0 })}
            disabled={pending}
          />
        </Field>
      ) : null}
      <label className="check is-tight">
        <CheckboxControl
          checked={form.enabled ?? true}
          onChange={(e) => patch({ enabled: e.target.checked })}
          disabled={pending}
        />
        <span>{t("common.enabled")}</span>
      </label>
    </RuleEditorDialog>
  );
}
