import { useId, useState } from "react";
import { X } from "lucide-react";
import { Button, IconButton, SelectControl, TextAreaControl, TextInput } from "../../components/ui";
import { useI18n } from "../../i18n";
import { SettingState } from "./runtimeControls";

const conditions = ["prefix", "contains", "suffix", "exact"] as const;
type Condition = (typeof conditions)[number];
type Draft = { manual: boolean; condition: Condition; text: string };
const examples: Draft[] = [
  { manual: false, condition: "prefix", text: "gpt-" },
  { manual: false, condition: "prefix", text: "claude-" },
  { manual: true, condition: "contains", text: "-preview" },
];

function makePattern(condition: Condition, text: string) {
  const left = condition === "suffix" || condition === "contains";
  const right = condition === "prefix" || condition === "contains";
  return `${left ? "*" : ""}${text}${right ? "*" : ""}`;
}

// 只解析显示所需的数据。增删时按原始行定位，保留注释、空行和自定义通配符。
function readRule(line: string, index: number) {
  const raw = line.trim();
  if (!raw || raw.startsWith("#")) return [];
  const manual = raw.startsWith("!");
  const pattern = manual ? raw.slice(1).trim() : raw;
  return [{ raw, index, manual, pattern }];
}

const encoder = new TextEncoder();

export function ModelAdoptionRules({
  value,
  minSites,
  disabled,
  changed,
  onChange,
  onCommit,
}: {
  value: string;
  minSites: number;
  disabled: boolean;
  changed: boolean;
  onChange: (value: string) => void;
  onCommit: () => void;
}) {
  const { t } = useI18n();
  const hintId = useId();
  const [rawMode, setRawMode] = useState(false);
  const [draft, setDraft] = useState<Draft>({ manual: false, condition: "prefix", text: "" });
  const lines = value.split("\n");
  const rules = lines.flatMap(readRule);
  const text = draft.text.trim();
  const pattern = makePattern(draft.condition, text);
  const raw = `${draft.manual ? "!" : ""}${pattern}`;
  const next = value + (value && !value.endsWith("\n") ? "\n" : "") + raw;

  function describe(pattern: string) {
    if (!pattern) return t("ops.runtime.rule.incomplete");
    if (/^\*+$/.test(pattern)) return t("ops.runtime.rule.all");
    const literal = pattern.replace(/^\*|\*$/g, "");
    if (!/[?*]/.test(literal)) {
      const condition = conditions.find((key) => makePattern(key, literal) === pattern);
      if (condition) return t(`ops.runtime.rule.describe.${condition}`, { text: literal });
    }
    return pattern.replace(/[?*]/g, (token) =>
      t(token === "*" ? "ops.runtime.rule.any" : "ops.runtime.rule.one"),
    );
  }

  function validate() {
    if (!text) return "";
    if (/[?*]/.test(text) || /^[!#]/.test(text)) return t("ops.runtime.rule.literalOnly");
    if (encoder.encode(pattern).length > 200 || encoder.encode(next).length > 8192) {
      return t("ops.runtime.rule.tooLong");
    }
    if (rules.some((rule) => rule.manual === draft.manual && rule.pattern === pattern)) {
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

  function action(manual: boolean) {
    return t(manual ? "ops.runtime.rule.manual" : "ops.runtime.rule.auto");
  }

  return (
    <details className="runtime-auto-adopt-advanced wide">
      <summary>
        <span>{t("ops.runtime.autoAdoptAdvanced")}</span>
        {rules.length > 0 && (
          <span className="muted">{t("ops.runtime.rule.count", { count: rules.length })}</span>
        )}
        {changed && <SettingState state="changed" />}
      </summary>
      <div className="adoption-editor">
        <p className="muted">
          {minSites === 0
            ? t("ops.runtime.autoAdoptNamesOnly")
            : t("ops.runtime.autoAdoptGuide", { count: minSites })}
        </p>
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
                  {example.manual ? t("ops.runtime.rule.previewExample") : example.text + "*"}
                </Button>
              ))}
            </>
          )}
          <Button type="button" variant="quiet" onClick={() => setRawMode(!rawMode)}>
            {t(rawMode ? "ops.runtime.rule.visual" : "ops.runtime.rule.raw")}
          </Button>
        </div>
        {rawMode ? (
          <>
            <TextAreaControl
              rows={4}
              className="mono"
              placeholder={"gpt-*\nclaude-*\n!*-preview*"}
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
              <SelectControl
                aria-label={t("ops.runtime.rule.action")}
                disabled={disabled}
                value={draft.manual ? "manual" : "auto"}
                onChange={(event) =>
                  setDraft({ ...draft, manual: event.target.value === "manual" })
                }
              >
                <option value="auto">{action(false)}</option>
                <option value="manual">{action(true)}</option>
              </SelectControl>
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
              <TextInput
                aria-label={t("ops.runtime.rule.text")}
                aria-describedby={hintId}
                aria-invalid={!!error}
                disabled={disabled}
                spellCheck={false}
                placeholder={t(`ops.runtime.rule.placeholder.${draft.condition}`)}
                value={draft.text}
                onChange={(event) => setDraft({ ...draft, text: event.target.value })}
                onKeyDown={(event) => {
                  if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                    event.preventDefault();
                    add();
                  }
                }}
              />
              <Button type="button" disabled={disabled || !text || !!error} onClick={add}>
                {t("ops.runtime.rule.add")}
              </Button>
            </div>
            <p id={hintId} className={error ? "adoption-error" : "muted"} aria-live="polite">
              {error ||
                (text
                  ? `${describe(pattern)} → ${action(draft.manual)} (${raw})`
                  : t("ops.runtime.rule.inputHint"))}
            </p>
          </>
        )}
        {rules.length > 0 && (
          <ul className="adoption-list" aria-label={t("ops.runtime.autoAdoptPatterns")}>
            {rules.map((rule) => (
              <li key={rule.index}>
                <span className={rule.manual ? "adoption-manual" : "adoption-auto"}>
                  {action(rule.manual)}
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
        )}
      </div>
    </details>
  );
}
