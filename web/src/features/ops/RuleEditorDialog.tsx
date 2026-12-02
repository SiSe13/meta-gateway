import { useRef, useState, type ReactNode } from "react";
import { Dialog, Field, TextInput } from "../../components/ui";
import { useI18n } from "../../i18n";
import { RuleEditorFooter } from "./RuleEditorFooter";

export function RuleEditorDialog({
  title,
  name,
  onNameChange,
  pending,
  error,
  onClose,
  onSave,
  children,
}: {
  title: string;
  name: string;
  onNameChange: (name: string) => void;
  pending: boolean;
  error?: Error | null;
  onClose: () => void;
  onSave: (name: string) => void;
  children: ReactNode;
}) {
  const { t } = useI18n();
  const nameInput = useRef<HTMLInputElement>(null);
  const [submitted, setSubmitted] = useState(false);
  const trimmedName = name.trim();
  return (
    <Dialog title={title} className="runtime-rule-dialog" onClose={onClose} busy={pending}>
      <div className="meta-form">
        <Field
          label={t("common.name")}
          required
          error={submitted && !trimmedName ? t("ops.rules.nameRequired") : undefined}
        >
          <TextInput
            ref={nameInput}
            value={name}
            onChange={(event) => onNameChange(event.target.value)}
            disabled={pending}
          />
        </Field>
        {children}
      </div>
      <RuleEditorFooter
        pending={pending}
        error={error}
        onCancel={onClose}
        onSave={() => {
          if (!trimmedName) {
            setSubmitted(true);
            nameInput.current?.focus();
            return;
          }
          onSave(trimmedName);
        }}
      />
    </Dialog>
  );
}
