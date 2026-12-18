import { Button as HeroButton } from "@heroui/react";
import { ChevronDown } from "lucide-react";
import { useState } from "react";
import { ModelPicker } from "../../components/ModelPicker";
import { Field, TextInput } from "../../components/ui";
import { useI18n } from "../../i18n";

export function ResponsesToChatField({
  models,
  value,
  disabled,
  onChange,
}: {
  models: string[];
  value: string;
  disabled: boolean;
  onChange: (value: string) => void;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const selected = [
    ...new Set(
      value
        .split(",")
        .map((name) => name.trim())
        .filter(Boolean),
    ),
  ];
  return (
    <div style={{ gridColumn: "1 / -1" }}>
      <Field label={t("channels.responsesToChat")} hint={t("channels.responsesToChatHint")}>
        <TextInput
          aria-label={t("channels.responsesToChat")}
          placeholder={t("channels.responsesToChatPlaceholder")}
          value={value}
          onChange={(event) => onChange(event.target.value)}
          disabled={disabled}
        />
      </Field>
      <HeroButton
        type="button"
        variant="ghost"
        className={`advanced-toggle${open ? " is-open" : ""}`}
        aria-expanded={open}
        isDisabled={disabled}
        onPress={() => setOpen(!open)}
      >
        <ChevronDown size={13} />
        {t("channels.responsesToChatPick", { n: selected.length })}
      </HeroButton>
      {open && !disabled && (
        <ModelPicker
          options={[...models, ...selected]
            .filter((name) => !/[*?,\r\n]/.test(name))
            .map((name) => ({ name }))}
          selected={selected}
          onChange={(next) => onChange(next.join(","))}
          emptyLabel={t("channels.modelsFetchedEmpty")}
        />
      )}
    </div>
  );
}
