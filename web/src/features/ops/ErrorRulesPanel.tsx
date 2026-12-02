import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { GitBranch, Plus } from "lucide-react";
import { Button as HeroButton, Input as HeroInput } from "@heroui/react";
import { api } from "../../api/client";
import type { ErrorPassRule } from "../../api/types";
import { useAdminMutation } from "../../hooks/useAdminMutation";
import { useI18n } from "../../i18n";
import { useSession } from "../../session";
import {
  CheckboxControl,
  ConfirmDialog,
  Dialog,
  Field,
  InfoTip,
  SelectControl,
} from "../../components/ui";
import { RuleEditorFooter } from "./RuleEditorFooter";

export // Upstream error rules: status/keyword → passthrough / rewrite / failover /
// ignore_monitor. Read live on every request, so edits apply instantly.
function ErrorRulesPanel() {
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
          className="icon-button runtime-rule-add"
          isIconOnly
          aria-label={t("ops.errorRules.add")}
          onPress={() =>
            setDraft({
              name: "",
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
      {items.length === 0 ? (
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
              <span className={"error-rule-badge is-" + rule.action}>{rule.action}</span>
              <span className="error-rule-name">{rule.name}</span>
              <code className="error-rule-cond">
                {rule.status_code || t("ops.errorRules.any4xx")} · {rule.keyword || "*"}
              </code>
              {rule.model_glob ? <code className="error-rule-cond">{rule.model_glob}</code> : null}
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
          onClose={() => setDraft(null)}
          onSave={(value) => {
            save.mutate(value as ErrorPassRule);
            setDraft(null);
          }}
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
  const patch = (p: Partial<ErrorPassRule>) => setForm((current) => ({ ...current, ...p }));
  return (
    <Dialog
      title={form.id ? t("ops.errorRules.edit") : t("ops.errorRules.add")}
      onClose={onClose}
      busy={pending}
    >
      <div className="meta-form">
        <Field label={t("ops.errorRules.name")}>
          <HeroInput
            value={form.name ?? ""}
            onChange={(e) => patch({ name: e.target.value })}
            disabled={pending}
          />
        </Field>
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
            value={form.action ?? "passthrough"}
            onChange={(e) =>
              patch({
                action: e.target.value as "passthrough" | "rewrite" | "ignore_monitor" | "failover",
              })
            }
            disabled={pending}
          >
            <option value="passthrough">{t("ops.errorRules.actionPassthrough")}</option>
            <option value="rewrite">{t("ops.errorRules.actionRewrite")}</option>
            <option value="failover">{t("ops.errorRules.actionFailover")}</option>
            <option value="ignore_monitor">{t("ops.errorRules.actionIgnore")}</option>
          </SelectControl>
        </Field>
        {form.action === "rewrite" ? (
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
      </div>
      <RuleEditorFooter
        pending={pending}
        error={error}
        onCancel={onClose}
        onSave={() => onSave(form)}
      />
    </Dialog>
  );
}
