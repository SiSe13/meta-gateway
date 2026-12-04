import { useEffect, useState, type ChangeEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { ImagePlus, QrCode } from "lucide-react";
import { Button, ErrorState, Field, Loading, Panel, TextInput } from "../components/ui";
import { useUnsavedChanges } from "../lib/unsavedChanges";
import { useI18n } from "../i18n";
import { useAdminMutation } from "../hooks/useAdminMutation";
import { useSession } from "../session";

export interface LoginSupportSettings {
  wechat_id: string;
  qr_image: string;
}

const MAX_QR_BYTES = 512 * 1024;

/** 管理登录页公开展示的客服微信号与二维码。 */
export function LoginSupportSettingsPanel() {
  const { client } = useSession();
  const { t } = useI18n();
  const query = useQuery({
    queryKey: ["login-support-settings"],
    queryFn: ({ signal }) => client!.get<LoginSupportSettings>("/admin/login-support", signal),
  });
  const [draft, setDraft] = useState<LoginSupportSettings | null>(null);
  const [baseline, setBaseline] = useState("");
  const [fileError, setFileError] = useState("");
  const current = query.data;

  useEffect(() => {
    if (!current) return;
    const serialized = JSON.stringify(current);
    if (!baseline || serialized === baseline) {
      setDraft(current);
      setBaseline(serialized);
    }
  }, [current, baseline]);

  const save = useAdminMutation({
    mutationFn: (value: LoginSupportSettings) =>
      client!.put<LoginSupportSettings>("/admin/login-support", value),
    invalidateKeys: [["login-support-settings"]],
    onSuccess: (value) => {
      setDraft(value);
      setBaseline(JSON.stringify(value));
      setFileError("");
    },
  });
  const dirty = draft !== null && JSON.stringify(draft) !== baseline;
  useUnsavedChanges(dirty);

  if (query.isError) return <ErrorState error={query.error} retry={() => void query.refetch()} />;
  if (query.isPending || !draft) return <Loading />;

  const chooseQRCode = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (!file) return;
    if (!(file.type === "image/jpeg" || file.type === "image/png")) {
      setFileError(t("loginSupport.imageTypeError"));
      return;
    }
    if (file.size > MAX_QR_BYTES) {
      setFileError(t("loginSupport.imageSizeError"));
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result !== "string") {
        setFileError(t("loginSupport.imageReadError"));
        return;
      }
      setDraft((value) => (value ? { ...value, qr_image: reader.result as string } : value));
      setFileError("");
    };
    reader.onerror = () => setFileError(t("loginSupport.imageReadError"));
    reader.readAsDataURL(file);
  };

  return (
    <div className="login-support-settings">
      <Panel title={t("loginSupport.title")}>
        <p className="panel-hint">{t("loginSupport.hint")}</p>
        <div className="form-grid">
          <Field label={t("loginSupport.wechatId")}>
            <TextInput
              value={draft.wechat_id}
              maxLength={128}
              autoComplete="off"
              onChange={(event) => setDraft({ ...draft, wechat_id: event.target.value })}
            />
          </Field>
          <Field label={t("loginSupport.qrCode")}>
            <label className="login-support-upload">
              <ImagePlus size={16} aria-hidden="true" />
              <span>{t("loginSupport.uploadQr")}</span>
              <input type="file" accept="image/jpeg,image/png" onChange={chooseQRCode} />
            </label>
          </Field>
        </div>
        {fileError ? (
          <p role="alert" className="inline-error">
            {fileError}
          </p>
        ) : null}
        <div className="login-support-preview">
          {draft.qr_image ? (
            <img src={draft.qr_image} alt={t("loginSupport.qrCode")} />
          ) : (
            <div className="login-support-preview-empty">
              <QrCode size={24} aria-hidden="true" />
              <span>{t("loginSupport.noQr")}</span>
            </div>
          )}
          <div>
            <strong>{draft.wechat_id || t("loginSupport.noWechat")}</strong>
            <p>{t("loginSupport.previewHint")}</p>
          </div>
          {draft.qr_image ? (
            <Button
              variant="quiet"
              type="button"
              disabled={save.isPending}
              onClick={() => setDraft({ ...draft, qr_image: "" })}
            >
              {t("loginSupport.removeQr")}
            </Button>
          ) : null}
        </div>
        {save.isError ? (
          <p role="alert" className="inline-error">
            {t("loginSupport.saveError")}
          </p>
        ) : null}
        <div className="form-actions">
          <Button
            type="button"
            loading={save.isPending}
            disabled={!dirty || Boolean(fileError)}
            onClick={() => save.mutate(draft)}
          >
            {t("loginSupport.save")}
          </Button>
        </div>
      </Panel>
    </div>
  );
}
