import { useId, useState } from "react";
import { CodeXml, ListFilter, Plus, X } from "lucide-react";
import { Button, IconButton, SelectControl, TextAreaControl, TextInput } from "../../components/ui";
import { useI18n } from "../../i18n";

const conditions = [
  "prefix",
  "contains",
  "suffix",
  "exact",
  "version_gte",
  "version_gt",
  "version_lte",
  "version_lt",
] as const;
type Condition = (typeof conditions)[number];
type Action = "auto" | "manual" | "reject";
type Draft = { action: Action; condition: Condition; text: string };
const examples: Draft[] = [
  { action: "auto", condition: "prefix", text: "gpt-" },
  { action: "auto", condition: "prefix", text: "claude-" },
  { action: "manual", condition: "contains", text: "-preview" },
];

const versionOperators = {
  version_gte: ">=",
  version_gt: ">",
  version_lte: "<=",
  version_lt: "<",
} as const;
const versionRulePattern = /^@version(>=|>|<=|<):(.+)$/;
const caseInsensitivePrefix = "@icase:";
const caseInsensitiveVersionPrefix = "@icase@version";

function isVersionCondition(condition: Condition) {
  return condition in versionOperators;
}

function makePattern(condition: Condition, text: string) {
  if (isVersionCondition(condition)) {
    return `@version${versionOperators[condition as keyof typeof versionOperators]}:${text}`;
  }
  const left = condition === "suffix" || condition === "contains";
  const right = condition === "prefix" || condition === "contains";
  return `${left ? "*" : ""}${text}${right ? "*" : ""}`;
}

// 只解析显示所需的数据。增删时按原始行定位，保留注释、空行和自定义通配符。
function readRule(line: string, index: number) {
  const raw = line.trim();
  if (!raw || raw.startsWith("#")) return [];
  const action: Action = raw.startsWith("!") ? "manual" : raw.startsWith("-") ? "reject" : "auto";
  const pattern = action === "auto" ? raw : raw.slice(1).trim();
  return [{ raw, index, action, pattern }];
}

const encoder = new TextEncoder();

export function ModelAdoptionRules({
  value,
  disabled,
  onChange,
  onCommit,
}: {
  value: string;
  disabled: boolean;
  onChange: (value: string) => void;
  onCommit: () => void;
}) {
  const { t } = useI18n();
  const hintId = useId();
  const [rawMode, setRawMode] = useState(false);
  const [draft, setDraft] = useState<Draft>({ action: "auto", condition: "prefix", text: "" });
  const lines = value.split("\n");
  const rules = lines.flatMap(readRule);
  const text = draft.text.trim();
  const example = examples.find(
    (item) =>
      item.action === draft.action && item.condition === draft.condition && item.text === text,
  );
  const pattern = example
    ? example.condition === "contains"
      ? `*${example.text}*`
      : makePattern(example.condition, example.text)
    : makePattern(draft.condition, text);
  const prefix = draft.action === "manual" ? "!" : draft.action === "reject" ? "-" : "";
  const raw = `${prefix}${pattern}`;
  const next = value + (value && !value.endsWith("\n") ? "\n" : "") + raw;

  function describePlain(pattern: string): string {
    if (!pattern) return t("ops.runtime.rule.incomplete");
    if (/^\*+$/.test(pattern)) return t("ops.runtime.rule.all");
    const versionRule = versionRulePattern.exec(pattern);
    const operator = versionRule?.[1];
    const reference = versionRule?.[2];
    if (operator && reference) {
      const condition = (
        Object.keys(versionOperators) as Array<keyof typeof versionOperators>
      ).find((key) => versionOperators[key] === operator);
      if (condition) {
        return t(`ops.runtime.rule.describe.${condition}`, { text: reference });
      }
    }
    const literal = pattern.replace(/^\*|\*$/g, "");
    if (!/[?*]/.test(literal)) {
      const condition = conditions.find((key) => makePattern(key, literal) === pattern);
      if (condition) return t(`ops.runtime.rule.describe.${condition}`, { text: literal });
    }
    return pattern.replace(/[?*]/g, (token) =>
      t(token === "*" ? "ops.runtime.rule.any" : "ops.runtime.rule.one"),
    );
  }

  function describe(pattern: string): string {
    const isVersion = pattern.startsWith(caseInsensitiveVersionPrefix);
    const caseInsensitiveName = pattern.startsWith(caseInsensitivePrefix);
    if (!isVersion && !caseInsensitiveName) return describePlain(pattern);
    const prefixLength = isVersion
      ? caseInsensitiveVersionPrefix.length
      : caseInsensitivePrefix.length;
    const plain = describePlain(pattern.slice(prefixLength));
    return t("ops.runtime.rule.describe.icase", {
      pattern: plain.replace(/^./, (first: string) =>
        t("ops.runtime.rule.describe.lowercaseFirst", { first }),
      ),
    });
  }

  function validate() {
    if (!text) return "";
    if (isVersionCondition(draft.condition)) {
      const versionReference = /^([^\s*?#!@]+?)(\d+(?:\.\d+)*)$/.exec(text);
      const family = versionReference?.[1];
      const version = versionReference?.[2];
      if (
        !family ||
        !version ||
        !/[^\d.]/.test(family) ||
        family.endsWith(".") ||
        /[*?]/.test(family)
      ) {
        return t("ops.runtime.rule.versionInvalid");
      }
    } else if (/[?*]/.test(text) || /^[!#]/.test(text)) {
      return t("ops.runtime.rule.literalOnly");
    }
    if (encoder.encode(pattern).length > 200 || encoder.encode(next).length > 8192) {
      return t("ops.runtime.rule.tooLong");
    }
    if (rules.some((rule) => rule.action === draft.action && rule.pattern === pattern)) {
      return t("ops.runtime.rule.duplicate");
    }
    return "";
  }

  const error = validate();
  function add() {
    if (disabled || !text || error) return;
    onChange(next);
    onCommit();
    setDraft({ ...draft, text: "" });
  }

  function action(value: Action) {
    return t(`ops.runtime.rule.${value}`);
  }

  return (
    <div className="adoption-workspace">
      <div className="adoption-editor">
        <div className="adoption-tools">
          {rawMode ? (
            <strong>{t("ops.runtime.autoAdoptPatterns")}</strong>
          ) : (
            <>
              <span className="muted">{t("ops.runtime.rule.examples")}</span>
              {examples.map((example) => (
                <Button
                  type="button"
                  key={example.text}
                  variant="secondary"
                  disabled={disabled}
                  onClick={() => setDraft(example)}
                >
                  {example.action === "manual"
                    ? t("ops.runtime.rule.previewExample")
                    : example.text + "*"}
                </Button>
              ))}
            </>
          )}
          <Button
            type="button"
            variant="quiet"
            icon={rawMode ? <ListFilter size={14} /> : <CodeXml size={14} />}
            onClick={() => setRawMode(!rawMode)}
          >
            {t(rawMode ? "ops.runtime.rule.visual" : "ops.runtime.rule.raw")}
          </Button>
        </div>
        {rawMode ? (
          <>
            <TextAreaControl
              rows={7}
              className="mono"
              placeholder={
                "gpt-*\n@version>=:gpt-6.1\n-@version<:gpt-6\n@icase:*llama-4*\n@icase@version>=:MiniMax-M3.1\n!*-preview*"
              }
              spellCheck={false}
              disabled={disabled}
              aria-label={t("ops.runtime.autoAdoptPatterns")}
              aria-describedby={hintId}
              value={value}
              onChange={(event) => onChange(event.target.value)}
            />
            <p id={hintId} className="muted">
              {t("ops.runtime.autoAdoptPatternsHint")}
            </p>
          </>
        ) : (
          <>
            <div className="adoption-builder">
              <div className="field">
                <span className="field-label">{t("ops.runtime.rule.action")}</span>
                <SelectControl
                  aria-label={t("ops.runtime.rule.action")}
                  disabled={disabled}
                  value={draft.action}
                  onChange={(event) => setDraft({ ...draft, action: event.target.value as Action })}
                >
                  <option value="auto">{action("auto")}</option>
                  <option value="manual">{action("manual")}</option>
                  <option value="reject">{action("reject")}</option>
                </SelectControl>
              </div>
              <div className="field">
                <span className="field-label">{t("ops.runtime.rule.condition")}</span>
                <SelectControl
                  aria-label={t("ops.runtime.rule.condition")}
                  disabled={disabled}
                  value={draft.condition}
                  onChange={(event) =>
                    setDraft({ ...draft, condition: event.target.value as Condition })
                  }
                >
                  {conditions.map((key) => (
                    <option key={key} value={key}>
                      {t(`ops.runtime.rule.${key}`)}
                    </option>
                  ))}
                </SelectControl>
              </div>
              <div className="field adoption-model">
                <label className="field-label" htmlFor={`${hintId}-text`}>
                  {t(
                    isVersionCondition(draft.condition)
                      ? "ops.runtime.rule.versionText"
                      : "ops.runtime.rule.text",
                  )}
                </label>
                <div className="adoption-model-entry">
                  <TextInput
                    id={`${hintId}-text`}
                    aria-label={t(
                      isVersionCondition(draft.condition)
                        ? "ops.runtime.rule.versionText"
                        : "ops.runtime.rule.text",
                    )}
                    aria-describedby={hintId}
                    aria-invalid={!!error}
                    disabled={disabled}
                    spellCheck={false}
                    placeholder={t(
                      `ops.runtime.rule.placeholder.${isVersionCondition(draft.condition) ? "version" : draft.condition}`,
                    )}
                    value={draft.text}
                    onChange={(event) => setDraft({ ...draft, text: event.target.value })}
                    onKeyDown={(event) => {
                      if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                        event.preventDefault();
                        add();
                      }
                    }}
                  />
                  <Button
                    type="button"
                    icon={<Plus size={14} />}
                    disabled={disabled || !text || !!error}
                    onClick={add}
                  >
                    {t("ops.runtime.rule.add")}
                  </Button>
                </div>
              </div>
            </div>
            <p id={hintId} className={error ? "adoption-error" : "muted"} aria-live="polite">
              {error ||
                (text
                  ? `${describe(pattern)} → ${action(draft.action)} (${raw})`
                  : t(
                      isVersionCondition(draft.condition)
                        ? "ops.runtime.rule.versionInputHint"
                        : "ops.runtime.rule.inputHint",
                    ))}
            </p>
          </>
        )}
      </div>
      <div className="adoption-preview">
        <div className="adoption-preview-head">
          <strong>{t("ops.runtime.autoAdoptPatterns")}</strong>
          <span className="muted">{t("ops.runtime.rule.count", { count: rules.length })}</span>
        </div>
        {rules.length > 0 ? (
          <ul className="adoption-list" aria-label={t("ops.runtime.autoAdoptPatterns")}>
            {rules.map((rule) => (
              <li key={rule.index}>
                <span
                  className={
                    rule.action === "manual"
                      ? "adoption-manual"
                      : rule.action === "reject"
                        ? "adoption-reject"
                        : "adoption-auto"
                  }
                >
                  {action(rule.action)}
                </span>
                <span>{describe(rule.pattern)}</span>
                <code>{rule.raw}</code>
                {!rawMode && (
                  <IconButton
                    type="button"
                    label={t("ops.runtime.rule.remove", { rule: rule.raw })}
                    disabled={disabled}
                    onClick={() => {
                      onChange(lines.filter((_, index) => index !== rule.index).join("\n"));
                      onCommit();
                    }}
                  >
                    <X size={15} aria-hidden="true" />
                  </IconButton>
                )}
              </li>
            ))}
          </ul>
        ) : (
          <p className="adoption-empty muted">{t("ops.runtime.rule.empty")}</p>
        )}
      </div>
    </div>
  );
}
