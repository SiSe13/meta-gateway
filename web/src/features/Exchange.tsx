import {
  CheckCheck,
  CheckCircle2,
  Download,
  FileJson,
  RotateCcw,
  Search,
  ShieldAlert,
  Upload,
  X,
} from "lucide-react";
import { Accordion, Input as HeroInput, Radio, RadioGroup } from "@heroui/react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { api } from "../api/client";
import type {
  ImportResult,
  WebDAVSettings,
  WebDAVSettingsUpdate,
  WebDAVSyncDirection,
  WebDAVSyncMode,
  WebDAVSyncResult,
} from "../api/types";
import { useI18n } from "../i18n";
import { formatGroupName } from "../lib/format";
import { formatWebDAVResultMessage } from "../lib/webdavResult";
import { useSession } from "../session";
import { useUnsavedChanges } from "../lib/unsavedChanges";
import {
  Button,
  CheckboxControl,
  Dialog,
  ErrorState,
  Field,
  InfoTip,
  Panel,
  SelectControl,
  StatusBadge,
} from "../components/ui";
import { useToast } from "../toast";
import {
  scheduleFromSettings,
  settingsFromSchedule,
  type WebDAVSchedulePresetId,
} from "../lib/webdavSchedule";
import {
  isEncryptedBackup,
  previewDocument,
  skipReasonKey,
  type BackupPreview,
} from "../lib/aahBackup";

const MAX_IMPORT_BYTES = 10 * 1024 * 1024;

/** WebDAV settings have independent AAH import and cloud backup connections. */
type WebDAVSecretKey =
  "password" | "backup_password" | "upload_password" | "upload_backup_password";
type WebDAVFormScope = "aah" | "cloud" | "all";

/** Both saved connections and their editable secret drafts. */
interface WebdavFormState {
  url: string;
  username: string;
  password: string;
  backup_password: string;
  clear_password: boolean;
  clear_backup_password: boolean;
  upload_url: string;
  upload_username: string;
  upload_password: string;
  upload_backup_password: string;
  clear_upload_password: boolean;
  clear_upload_backup_password: boolean;
  upload_schedule: WebDAVSchedulePresetId;
  upload_cron: string;
}

function emptyWebdavForm(): WebdavFormState {
  return {
    url: "",
    username: "",
    password: "",
    backup_password: "",
    clear_password: false,
    clear_backup_password: false,
    upload_url: "",
    upload_username: "",
    upload_password: "",
    upload_backup_password: "",
    clear_upload_password: false,
    clear_upload_backup_password: false,
    upload_schedule: "off",
    upload_cron: "0 */6 * * *",
  };
}

/** A server document → the form's own shape. Secrets come back blank (keep). */
function formFromSettings(settings: WebDAVSettings): WebdavFormState {
  const uploadSchedule = settings.upload_enabled
    ? scheduleFromSettings(settings.upload_cron || "")
    : { preset: "off" as const, cron: "0 */6 * * *" };
  return {
    ...emptyWebdavForm(),
    url: settings.url ?? "",
    username: settings.username ?? "",
    upload_url: settings.upload_url ?? "",
    upload_username: settings.upload_username ?? "",
    upload_schedule: uploadSchedule.preset,
    upload_cron: uploadSchedule.cron,
  };
}

/**
 * The form's shape → exactly what a save sends. This is the single mapping the
 * dirty check compares against: a blank password means "keep the stored one",
 * so an untouched secret field can never read as an edit.
 */
function webdavPayload(
  form: WebdavFormState,
  scope: WebDAVFormScope = "all",
  saved?: WebDAVSettings,
): WebDAVSettingsUpdate {
  const keepAah = scope === "cloud";
  const keepCloud = scope === "aah";
  const savedUploadSchedule = saved?.upload_enabled
    ? scheduleFromSettings(saved.upload_cron || "").cron
    : "off";
  return {
    shared_connection: false,
    enabled: false,
    upload_enabled: keepCloud ? (saved?.upload_enabled ?? false) : form.upload_schedule !== "off",
    url: keepAah ? (saved?.url ?? "") : form.url.trim(),
    username: keepAah ? (saved?.username ?? "") : form.username,
    password: keepAah ? "" : form.password,
    backup_password: keepAah ? "" : form.backup_password,
    clear_password: keepAah ? false : form.clear_password,
    clear_backup_password: keepAah ? false : form.clear_backup_password,
    upload_url: keepCloud ? (saved?.upload_url ?? "") : form.upload_url.trim(),
    upload_username: keepCloud ? (saved?.upload_username ?? "") : form.upload_username,
    upload_password: keepCloud ? "" : form.upload_password,
    upload_backup_password: keepCloud ? "" : form.upload_backup_password,
    clear_upload_password: keepCloud ? false : form.clear_upload_password,
    clear_upload_backup_password: keepCloud ? false : form.clear_upload_backup_password,
    download_cron: "off",
    upload_cron: keepCloud
      ? savedUploadSchedule
      : settingsFromSchedule({
          preset: form.upload_schedule,
          cron: form.upload_cron,
        }).cron,
  };
}

/** The saved-state fingerprint: the payload the server last confirmed. */
function webdavBaselineOf(settings: WebDAVSettings): string {
  return JSON.stringify(webdavPayload(formFromSettings(settings)));
}

export function Exchange({ embedded = false }: { embedded?: boolean } = {}) {
  const { client } = useSession();
  const { t } = useI18n();
  const s = api(client!);
  const qc = useQueryClient();
  const channels = useQuery({
    queryKey: ["channels"],
    queryFn: ({ signal }) => s.channels(signal),
  });
  const [selected, setSelected] = useState<number[]>([]);
  const [channelQuery, setChannelQuery] = useState("");
  const [secretWarning, setSecretWarning] = useState(false);
  const [fileName, setFileName] = useState("");
  const [fileSize, setFileSize] = useState(0);
  const [document, setDocument] = useState<unknown>(null);
  const [parseError, setParseError] = useState<string | null>(null);
  const [dragging, setDragging] = useState(false);
  const [importResult, setImportResult] = useState<ImportResult | null>(null);
  // Encrypted AAH backups need their unlock password before the server can
  // read them; the same password the WebDAV pull would use.
  const [unlockPassword, setUnlockPassword] = useState("");
  const [needsUnlock, setNeedsUnlock] = useState(false);
  const [webdavDownloadResult, setWebdavDownloadResult] = useState<WebDAVSyncResult | null>(null);
  const [webdavUploadResult, setWebdavUploadResult] = useState<WebDAVSyncResult | null>(null);
  const [webdavBackupImportResult, setWebdavBackupImportResult] = useState<WebDAVSyncResult | null>(
    null,
  );
  const [webdavSyncMode, setWebdavSyncMode] = useState<WebDAVSyncMode>("incremental");
  const [aahImportMode, setAahImportMode] = useState<WebDAVSyncMode>("incremental");
  const [confirmReplaceSync, setConfirmReplaceSync] = useState<"cloud" | "aah" | null>(null);
  const [webdavSaveNoticeOpen, setWebdavSaveNoticeOpen] = useState(false);
  const [webdavForm, setWebdavForm] = useState<WebdavFormState>(emptyWebdavForm);
  // The last payload the server confirmed. "Dirty" means the form drifted from
  // it, which is what the leave guard reports.
  const [webdavBaseline, setWebdavBaseline] = useState<string | null>(null);
  const [webdavFormHydrated, setWebdavFormHydrated] = useState(false);
  // A settle-time callback reads the *current* form through this ref: the
  // mutation's own closure holds the form as it was when the PUT was sent.
  const webdavFormRef = useRef(webdavForm);
  webdavFormRef.current = webdavForm;
  const input = useRef<HTMLInputElement>(null);
  const toast = useToast();

  // Every form stays mounted on one page, so nothing is thrown away by a
  // task switch; only a real page leave needs a prompt.
  const webdavPayloadNow = webdavPayload(webdavForm);
  const webdavDirty =
    webdavBaseline !== null && JSON.stringify(webdavPayloadNow) !== webdavBaseline;
  useUnsavedChanges(webdavDirty);

  const filteredChannels = useMemo(() => {
    const q = channelQuery.trim().toLowerCase();
    const list = channels.data ?? [];
    if (!q) return list;
    return list.filter(
      (c) =>
        c.name.toLowerCase().includes(q) ||
        c.base_url.toLowerCase().includes(q) ||
        String(c.id).includes(q) ||
        (c.group_name ?? "").toLowerCase().includes(q),
    );
  }, [channels.data, channelQuery]);

  const exportAll = selected.length === 0;
  const preview: BackupPreview | null = document !== null ? previewDocument(document) : null;
  const encryptedFile = document !== null && isEncryptedBackup(document);
  const unlockMissing = (encryptedFile || needsUnlock) && !unlockPassword.trim();

  const exp = useMutation({
    mutationFn: async ({ secrets }: { secrets: boolean }) => {
      // 密钥导出要求显式的通道 ID；空选择用于元数据导出的“全部通道”语义。
      const channelIds =
        secrets && exportAll ? (channels.data ?? []).map((channel) => channel.id) : selected;
      const data = await s.exportData(secrets, channelIds);
      const blob = new Blob([JSON.stringify(data, null, 2)], {
        type: "application/json",
      });
      const url = URL.createObjectURL(blob);
      const a = window.document.createElement("a");
      a.href = url;
      a.download = `meta-gateway-${secrets ? "secret-" : "metadata-"}export.json`;
      a.click();
      URL.revokeObjectURL(url);
      return data;
    },
    onSuccess: (data) => {
      setSecretWarning(false);
      if (data.skipped?.length) {
        toast.push({
          tone: "info",
          message: t("exchange.exportSkipped", {
            n: data.skipped.length,
          }),
        });
      }
    },
  });

  const imp = useMutation({
    mutationFn: () =>
      encryptedFile ? s.importEncryptedData(document, unlockPassword) : s.importData(document),
    onSuccess: (result) => {
      setImportResult(result);
      void qc.invalidateQueries({ queryKey: ["sites"] });
      void qc.invalidateQueries({ queryKey: ["credentials"] });
      void qc.invalidateQueries({ queryKey: ["channels"] });
      void qc.invalidateQueries({ queryKey: ["channel-overviews"] });
      void qc.invalidateQueries({ queryKey: ["routes"] });
      void qc.invalidateQueries({ queryKey: ["route-overviews"] });
      void qc.invalidateQueries({ queryKey: ["keys"] });
      void qc.invalidateQueries({ queryKey: ["models"] });
      void qc.invalidateQueries({ queryKey: ["proxy-logs"] });
      void qc.invalidateQueries({ queryKey: ["checkin-logs"] });
      void qc.invalidateQueries({ queryKey: ["audit"] });
      setDocument(null);
      setFileName("");
      setFileSize(0);
      setParseError(null);
      setUnlockPassword("");
      setNeedsUnlock(false);
      if (input.current) input.current.value = "";
    },
    onError: (error) => {
      // Dropped an encrypted backup without its password: reveal the field
      // instead of making the operator guess.
      const message =
        error instanceof Error ? error.message.toLowerCase() : String(error).toLowerCase();
      if (message.includes("unlock password") || message.includes("backup_unlock_required")) {
        setNeedsUnlock(true);
      }
    },
  });

  const webdavStatus = useQuery({
    queryKey: ["webdav-status"],
    queryFn: ({ signal }) => s.webdavStatus(signal),
    retry: (n, err) => {
      const status = (err as { status?: number } | null)?.status;
      if (status === 404) return false;
      return n < 2;
    },
  });
  const webdavSettings = useQuery({
    queryKey: ["webdav-settings"],
    queryFn: ({ signal }) => s.webdavSettings(signal),
    retry: (n, err) => {
      const status = (err as { status?: number } | null)?.status;
      if (status === 404) return false;
      return n < 2;
    },
  });

  /**
   * Adopt a server document. Every call also moves the dirty baseline, because
   * each caller is looking at values the server just confirmed: the first
   * hydrate, a quiet refetch while nothing is unsaved, and a successful save.
   */
  const applyWebdavSettings = (settings: WebDAVSettings) => {
    webdavFormRef.current = formFromSettings(settings);
    setWebdavForm(webdavFormRef.current);
    setWebdavBaseline(webdavBaselineOf(settings));
  };

  useEffect(() => {
    const settings = webdavSettings.data;
    if (!settings) return;
    // A refetch while the operator is mid-edit must not overwrite the draft;
    // the first document always lands so the form has something to show.
    if (webdavFormHydrated && webdavDirty) return;
    applyWebdavSettings(settings);
    setWebdavFormHydrated(true);
    // Rehydrate on a new server document, never just because a save made the draft clean.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [webdavSettings.data]);

  const invalidateAfterWebdavImport = () => {
    void qc.invalidateQueries({ queryKey: ["sites"] });
    void qc.invalidateQueries({ queryKey: ["credentials"] });
    void qc.invalidateQueries({ queryKey: ["channels"] });
    void qc.invalidateQueries({ queryKey: ["channel-overviews"] });
    void qc.invalidateQueries({ queryKey: ["routes"] });
    void qc.invalidateQueries({ queryKey: ["route-overviews"] });
    void qc.invalidateQueries({ queryKey: ["models"] });
    void qc.invalidateQueries({ queryKey: ["webdav-status"] });
    void qc.invalidateQueries({ queryKey: ["webdav-settings"] });
  };

  const webdavSave = useMutation({
    mutationFn: ({ payload }: { scope: WebDAVFormScope; payload: WebDAVSettingsUpdate }) =>
      s.updateWebdavSettings(payload),
    onSuccess: (
      settings: WebDAVSettings,
      sent: { scope: WebDAVFormScope; payload: WebDAVSettingsUpdate },
    ) => {
      const untouched =
        JSON.stringify(webdavPayload(webdavFormRef.current)) === JSON.stringify(sent.payload);
      if (untouched) {
        // Adopt the server's normalised values (cleared secrets included); a
        // response that arrived after its own input would otherwise leave the
        // field looking permanently unsaved.
        applyWebdavSettings(settings);
      } else {
        // The operator kept typing while the PUT was in flight. Their newer
        // draft wins, but the save still moved the server's baseline.
        setWebdavBaseline(webdavBaselineOf(settings));
      }
      void qc.invalidateQueries({ queryKey: ["webdav-status"] });
      void qc.invalidateQueries({ queryKey: ["webdav-settings"] });
      setWebdavSaveNoticeOpen(true);
    },
  });

  // Test and sync run after a save so a typed password is not ignored; that
  // save is real, so it moves the baseline the same way the Save button does.
  const persistWebdavForm = async (scope: WebDAVFormScope) => {
    const sent = webdavPayload(webdavFormRef.current, scope, webdavSettings.data);
    const settings = await s.updateWebdavSettings(sent);
    if (JSON.stringify(webdavPayload(webdavFormRef.current)) === JSON.stringify(sent))
      applyWebdavSettings(settings);
    else setWebdavBaseline(webdavBaselineOf(settings));
    void qc.invalidateQueries({ queryKey: ["webdav-status"] });
    void qc.invalidateQueries({ queryKey: ["webdav-settings"] });
    return settings;
  };

  const webdavTest = useMutation({
    // Always persist form first so typed passwords are not ignored.
    mutationFn: async ({ direction }: { direction: WebDAVSyncDirection }) => {
      await persistWebdavForm(direction === "download" ? "aah" : "cloud");
      return s.webdavTest(direction);
    },
    onSuccess: (result, variables) => {
      if (variables.direction === "download") {
        setWebdavDownloadResult(result);
      } else if (variables.direction === "backup_import") {
        setWebdavBackupImportResult(result);
      } else {
        setWebdavUploadResult(result);
      }
      void qc.invalidateQueries({ queryKey: ["webdav-status"] });
    },
    onError: (_error, variables) => {
      if (variables.direction === "download") {
        setWebdavDownloadResult(null);
      } else if (variables.direction === "backup_import") {
        setWebdavBackupImportResult(null);
      } else {
        setWebdavUploadResult(null);
      }
      void qc.invalidateQueries({ queryKey: ["webdav-status"] });
    },
  });

  const webdavSync = useMutation({
    mutationFn: async ({
      direction,
      mode,
    }: {
      direction: WebDAVSyncDirection;
      mode: WebDAVSyncMode;
    }) => {
      await persistWebdavForm(direction === "download" ? "aah" : "cloud");
      return s.webdavSync(direction, mode);
    },
    onSuccess: (result, variables) => {
      if (variables.direction === "download") {
        setWebdavDownloadResult(result);
        if (result.import) {
          setImportResult(result.import);
        }
        invalidateAfterWebdavImport();
      } else if (variables.direction === "backup_import") {
        setWebdavBackupImportResult(result);
        if (result.import) {
          setImportResult(result.import);
        }
        invalidateAfterWebdavImport();
      } else {
        setWebdavUploadResult(result);
        void qc.invalidateQueries({ queryKey: ["webdav-status"] });
      }
    },
    onError: (_error, variables) => {
      if (variables.direction === "download") {
        setWebdavDownloadResult(null);
      } else if (variables.direction === "backup_import") {
        setWebdavBackupImportResult(null);
      } else {
        setWebdavUploadResult(null);
      }
      void qc.invalidateQueries({ queryKey: ["webdav-status"] });
    },
  });

  // One WebDAV write at a time: test and sync persist the form before acting,
  // so a second click while any of them is in flight could race its own PUT.
  const webdavBusy = webdavSave.isPending || webdavTest.isPending || webdavSync.isPending;

  const updateWebdavSchedule = (preset: WebDAVSchedulePresetId) => {
    setWebdavForm((prev) => {
      const mapped = settingsFromSchedule({ preset, cron: prev.upload_cron });
      return { ...prev, upload_schedule: preset, upload_cron: mapped.cron };
    });
  };

  const webdavScheduleField = () => {
    const schedule = webdavForm.upload_schedule;
    const cron = webdavForm.upload_cron;
    return (
      <div className="webdav-schedule-fields">
        <Field label={t("exchange.webdavSchedule")} hint={t("exchange.webdavScheduleHint")}>
          <SelectControl
            className="webdav-schedule-select"
            value={schedule}
            onChange={(event) => updateWebdavSchedule(event.target.value as WebDAVSchedulePresetId)}
          >
            {(
              [
                "off",
                "hourly",
                "every3h",
                "every6h",
                "every12h",
                "daily",
                "custom",
              ] as WebDAVSchedulePresetId[]
            ).map((id) => (
              <option key={id} value={id}>
                {t(`exchange.webdavSchedule.${id}`)}
              </option>
            ))}
          </SelectControl>
        </Field>
        {schedule === "custom" ? (
          <Field label={t("exchange.webdavCron")} hint={t("exchange.webdavCronHint")}>
            <HeroInput
              value={cron}
              onChange={(event) =>
                setWebdavForm((prev) => ({ ...prev, upload_cron: event.target.value }))
              }
              placeholder="0 */6 * * *"
              className="mono"
            />
          </Field>
        ) : null}
      </div>
    );
  };

  const webdavModeField = (
    mode: WebDAVSyncMode,
    onChange: (value: WebDAVSyncMode) => void,
    name: string,
    hint: string,
  ) => (
    <Field label={t("exchange.webdavMode")} hint={hint}>
      <RadioGroup
        className="webdav-mode-grid"
        aria-label={t("exchange.webdavMode")}
        name={name}
        value={mode}
        onChange={(value) => onChange(value as WebDAVSyncMode)}
      >
        <Radio
          className={mode === "incremental" ? "webdav-mode-card is-selected" : "webdav-mode-card"}
          value="incremental"
        >
          <Radio.Content>
            <Radio.Control>
              <Radio.Indicator />
            </Radio.Control>
            <span className="webdav-mode-copy">
              <strong>{t("exchange.webdavMode.incremental")}</strong>
              <span className="field-hint">{t("exchange.webdavMode.incrementalHint")}</span>
            </span>
          </Radio.Content>
        </Radio>
        <Radio
          className={
            mode === "replace"
              ? "webdav-mode-card is-danger is-selected"
              : "webdav-mode-card is-danger"
          }
          value="replace"
        >
          <Radio.Content>
            <Radio.Control>
              <Radio.Indicator />
            </Radio.Control>
            <span className="webdav-mode-copy">
              <strong>{t("exchange.webdavMode.replace")}</strong>
              <span className="field-hint">{t("exchange.webdavMode.replaceHint")}</span>
            </span>
          </Radio.Content>
        </Radio>
      </RadioGroup>
    </Field>
  );

  // secretField renders one direction's secret input in plain text; typing
  // replaces the stored secret, and clearing the field after editing removes it.
  const secretField = (
    key: WebDAVSecretKey,
    label: string,
    hint: string | undefined,
    hasStored: boolean,
    placeholder?: string,
  ) => {
    const clearKey = `clear_${key}` as const;
    return (
      <Field label={label} hint={hint}>
        <HeroInput
          type="text"
          value={webdavForm[key]}
          onChange={(event) => {
            const value = event.target.value;
            setWebdavForm((prev) => ({
              ...prev,
              [key]: value,
              [clearKey]: value === "",
            }));
          }}
          placeholder={hasStored && !webdavForm[key] ? "••••••••" : placeholder}
          autoComplete="off"
        />
      </Field>
    );
  };

  const webdavResultFor = (
    direction: "download" | "upload" | "backup_import",
  ): WebDAVSyncResult | null => {
    const fresh =
      direction === "download"
        ? webdavDownloadResult
        : direction === "backup_import"
          ? webdavBackupImportResult
          : webdavUploadResult;
    const status = webdavStatus.data;
    const saved =
      direction === "backup_import"
        ? status?.last_backup_import
        : direction === "download"
          ? status?.last_download
          : status?.last_upload;
    if (!fresh) return saved ?? null;
    return saved && Date.parse(saved.fetched_at) > Date.parse(fresh.fetched_at) ? saved : fresh;
  };

  // 每个连接只展示最近一次结果，完整诊断信息按需在悬浮提示里查看。
  const webdavResultTip = (directions: Array<"download" | "upload" | "backup_import">) => {
    const result = directions
      .map(webdavResultFor)
      .filter((item) => item !== null)
      .sort((a, b) => Date.parse(b.fetched_at) - Date.parse(a.fetched_at))[0];
    if (!result) return null;
    const resultStatus =
      result.status === "success" || result.status === "skipped" ? result.status : "failed";
    const details = [
      t(`status.${resultStatus}`),
      formatWebDAVResultMessage(result, t),
      result.encrypted ? t("exchange.webdavEncrypted") : null,
      result.latency_ms != null ? `${result.latency_ms} ${t("exchange.webdavMilliseconds")}` : null,
      result.target_url ? `${t("exchange.webdavResolvedTarget")}\n${result.target_url}` : null,
    ]
      .filter((line) => line !== null)
      .join("\n");
    return (
      <InfoTip label={details} className="webdav-last-result">
        {t("exchange.webdavLastResult")}
      </InfoTip>
    );
  };

  async function choose(file?: File | null) {
    if (!file) return;
    setImportResult(null);
    setFileName(file.name);
    setFileSize(file.size);
    setParseError(null);
    setUnlockPassword("");
    setNeedsUnlock(false);
    if (file.size > MAX_IMPORT_BYTES) {
      setDocument(null);
      setParseError(t("exchange.fileTooLarge"));
      return;
    }
    try {
      setDocument(JSON.parse(await file.text()));
    } catch {
      setDocument(null);
      setParseError(t("exchange.parseError"));
    }
  }

  function clearFile() {
    setDocument(null);
    setFileName("");
    setFileSize(0);
    setParseError(null);
    setUnlockPassword("");
    setNeedsUnlock(false);
    if (input.current) input.current.value = "";
  }

  function toggleAllVisible(checked: boolean) {
    const ids = filteredChannels.map((c) => c.id);
    if (!checked) {
      setSelected((prev) => prev.filter((id) => !ids.includes(id)));
      return;
    }
    setSelected((prev) => {
      const next = new Set(prev);
      for (const id of ids) next.add(id);
      return Array.from(next);
    });
  }

  const visibleSelected = filteredChannels.filter((c) => selected.includes(c.id)).length;

  const formatSection = (
    <Accordion className="exchange-format-details" variant="surface">
      <Accordion.Item>
        <Accordion.Heading>
          <Accordion.Trigger>{t("exchange.formatSupport")}</Accordion.Trigger>
        </Accordion.Heading>
        <Accordion.Panel>
          <Accordion.Body>
            <p className="exchange-panel-note">{t("exchange.formatSupportHint")}</p>
            <ul className="exchange-format-list">
              <li className="exchange-format-card">
                <div className="exchange-format-card-top">
                  <span className="exchange-format-icon is-primary" aria-hidden="true">
                    <FileJson size={17} />
                  </span>
                  <span className="exchange-format-badge is-primary">
                    {t("exchange.formatBadge.native")}
                  </span>
                </div>
                <strong>{t("exchange.formatCanonical")}</strong>
                <p>{t("exchange.formatCanonicalHint")}</p>
              </li>
              <li className="exchange-format-card">
                <div className="exchange-format-card-top">
                  <span className="exchange-format-icon" aria-hidden="true">
                    <FileJson size={17} />
                  </span>
                  <span className="exchange-format-badge">{t("exchange.formatBadge.compat")}</span>
                </div>
                <strong>{t("exchange.formatNewApi")}</strong>
                <p>{t("exchange.formatNewApiHint")}</p>
              </li>
              <li className="exchange-format-card">
                <div className="exchange-format-card-top">
                  <span className="exchange-format-icon" aria-hidden="true">
                    <FileJson size={17} />
                  </span>
                  <span className="exchange-format-badge">{t("exchange.formatBadge.compat")}</span>
                </div>
                <strong>{t("exchange.formatAah")}</strong>
                <p>{t("exchange.formatAahHint")}</p>
              </li>
            </ul>
          </Accordion.Body>
        </Accordion.Panel>
      </Accordion.Item>
    </Accordion>
  );

  const webdavSection = (
    <section className="exchange-support webdav-panel" aria-label={t("exchange.webdavTitle")}>
      <div className="exchange-support-head">
        <div className="exchange-heading-with-tip">
          <strong>{t("exchange.webdavTitle")}</strong>
          <InfoTip label={t("exchange.webdavHint")} />
        </div>
      </div>

      <div className="webdav-connection">
        <Field label={t("exchange.webdavUrl")} hint={t("exchange.webdavUrlHint")}>
          <HeroInput
            value={webdavForm.upload_url}
            onChange={(event) =>
              setWebdavForm((prev) => ({ ...prev, upload_url: event.target.value }))
            }
            placeholder="https://dav.jianguoyun.com/dav/…"
            autoComplete="off"
          />
        </Field>
        <div className="form-grid">
          <Field label={t("exchange.webdavUsername")}>
            <HeroInput
              value={webdavForm.upload_username}
              onChange={(event) =>
                setWebdavForm((prev) => ({ ...prev, upload_username: event.target.value }))
              }
              autoComplete="username"
            />
          </Field>
          {secretField(
            "upload_password",
            t("exchange.webdavPassword"),
            webdavSettings.data?.has_upload_password ? t("exchange.webdavPasswordKeep") : undefined,
            Boolean(webdavSettings.data?.has_upload_password),
          )}
        </div>
        <div className="webdav-secret-schedule-grid">
          <div className="webdav-backup-password-field">
            {secretField(
              "upload_backup_password",
              t("exchange.webdavBackupPassword"),
              t("exchange.webdavBackupPasswordHint"),
              Boolean(webdavSettings.data?.has_upload_backup_password),
              t("exchange.webdavBackupPasswordPlaceholder"),
            )}
          </div>
          {webdavScheduleField()}
        </div>
      </div>

      {webdavModeField(
        webdavSyncMode,
        setWebdavSyncMode,
        "webdav-cloud-import-mode",
        t("exchange.webdavModeHint"),
      )}

      <div className="webdav-panel-footer">
        <p className="exchange-panel-note">{t("exchange.webdavWorkflowHint")}</p>
        <div className="webdav-panel-actions">
          <div className="webdav-action-group webdav-manual-actions">
            <Button
              variant="primary"
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() => webdavSync.mutate({ direction: "upload", mode: "incremental" })}
            >
              {webdavSync.isPending && webdavSync.variables?.direction === "upload"
                ? t("common.loading")
                : t("exchange.webdavBackupNow")}
            </Button>
            <Button
              variant={webdavSyncMode === "replace" ? "danger" : "secondary"}
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() => {
                if (webdavSyncMode === "replace") {
                  setConfirmReplaceSync("cloud");
                  return;
                }
                webdavSync.mutate({ direction: "backup_import", mode: "incremental" });
              }}
            >
              {webdavSync.isPending && webdavSync.variables?.direction === "backup_import"
                ? t("common.loading")
                : t("exchange.webdavImportNow")}
            </Button>
            {webdavSettings.data?.upload_configured ? (
              <span className="webdav-ready-pill">{t("exchange.webdavReady")}</span>
            ) : (
              <span className="exchange-empty">{t("exchange.webdavCardNotConfigured")}</span>
            )}
            {webdavResultTip(["upload", "backup_import"])}
          </div>
          <div className="webdav-action-group webdav-settings-actions">
            <Button
              variant="secondary"
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() => webdavTest.mutate({ direction: "upload" })}
            >
              {webdavTest.isPending && webdavTest.variables?.direction === "upload"
                ? t("common.loading")
                : t("exchange.webdavTestConnection")}
            </Button>
            <Button
              variant="secondary"
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() =>
                webdavSave.mutate({
                  scope: "cloud",
                  payload: webdavPayload(webdavForm, "cloud", webdavSettings.data),
                })
              }
            >
              {webdavSave.isPending && webdavSave.variables?.scope === "cloud"
                ? t("common.loading")
                : t("exchange.webdavSave")}
            </Button>
          </div>
        </div>
      </div>

      {confirmReplaceSync ? (
        <Dialog
          title={t("exchange.webdavReplaceConfirmTitle")}
          danger
          onClose={() => setConfirmReplaceSync(null)}
          actions={
            <>
              <Button variant="secondary" onClick={() => setConfirmReplaceSync(null)}>
                {t("common.cancel")}
              </Button>
              <Button
                variant="danger"
                disabled={webdavSync.isPending}
                onClick={() => {
                  const source = confirmReplaceSync;
                  setConfirmReplaceSync(null);
                  webdavSync.mutate({
                    direction: source === "aah" ? "download" : "backup_import",
                    mode: "replace",
                  });
                }}
              >
                {t("exchange.webdavReplaceConfirmAction")}
              </Button>
            </>
          }
        >
          <p>
            {t(
              confirmReplaceSync === "aah"
                ? "exchange.aahWebdavReplaceConfirmBody"
                : "exchange.webdavReplaceConfirmBody",
            )}
          </p>
        </Dialog>
      ) : null}

      {((webdavSave.isError && webdavSave.variables?.scope === "cloud") ||
        (webdavTest.isError && webdavTest.variables?.direction !== "download") ||
        (webdavSync.isError && webdavSync.variables?.direction !== "download")) && (
        <ErrorState
          error={
            (webdavSave.isError ? webdavSave.error : null) ??
            (webdavTest.isError ? webdavTest.error : null) ??
            webdavSync.error
          }
        />
      )}

      {webdavSaveNoticeOpen ? (
        <Dialog
          title={t("exchange.webdavSaveDialogTitle")}
          onClose={() => setWebdavSaveNoticeOpen(false)}
          actions={
            <Button onClick={() => setWebdavSaveNoticeOpen(false)}>
              {t("exchange.webdavSaveDialogDismiss")}
            </Button>
          }
        >
          <p>{t("exchange.webdavSaved")}</p>
        </Dialog>
      ) : null}
    </section>
  );

  const aahImportSection = (
    <section
      className="exchange-support aah-import-panel"
      aria-label={t("exchange.importAahWebdavTitle")}
    >
      <div className="exchange-support-head">
        <div className="exchange-heading-with-tip">
          <strong>{t("exchange.importAahWebdavTitle")}</strong>
          <InfoTip label={t("exchange.importAahWebdavHint")} />
        </div>
      </div>
      <div className="webdav-connection">
        <Field label={t("exchange.aahWebdavUrl")} hint={t("exchange.aahWebdavUrlHint")}>
          <HeroInput
            value={webdavForm.url}
            onChange={(event) => setWebdavForm((prev) => ({ ...prev, url: event.target.value }))}
            placeholder="https://dav.example.com/remote.php/dav/files/user/"
            autoComplete="off"
          />
        </Field>
        <div className="form-grid">
          <Field label={t("exchange.webdavUsername")}>
            <HeroInput
              value={webdavForm.username}
              onChange={(event) =>
                setWebdavForm((prev) => ({ ...prev, username: event.target.value }))
              }
              autoComplete="username"
            />
          </Field>
          {secretField(
            "password",
            t("exchange.webdavPassword"),
            webdavSettings.data?.has_password ? t("exchange.webdavPasswordKeep") : undefined,
            Boolean(webdavSettings.data?.has_password),
          )}
        </div>
        {secretField(
          "backup_password",
          t("exchange.aahBackupPassword"),
          t("exchange.aahBackupPasswordHint"),
          Boolean(webdavSettings.data?.has_backup_password),
          t("exchange.aahBackupPasswordPlaceholder"),
        )}
      </div>

      {webdavModeField(
        aahImportMode,
        setAahImportMode,
        "webdav-aah-import-mode",
        t("exchange.aahWebdavModeHint"),
      )}

      <div className="webdav-panel-footer aah-import-footer">
        <div className="webdav-panel-actions">
          <div className="webdav-action-group webdav-manual-actions">
            <Button
              variant={aahImportMode === "replace" ? "danger" : "primary"}
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() => {
                if (aahImportMode === "replace") {
                  setConfirmReplaceSync("aah");
                  return;
                }
                webdavSync.mutate({ direction: "download", mode: "incremental" });
              }}
            >
              {webdavSync.isPending && webdavSync.variables?.direction === "download"
                ? t("common.loading")
                : t("exchange.importAahWebdavNow")}
            </Button>
            {webdavSettings.data?.download_configured ? (
              <span className="webdav-ready-pill">{t("exchange.webdavReady")}</span>
            ) : (
              <span className="exchange-empty">{t("exchange.webdavCardNotConfigured")}</span>
            )}
            {webdavResultTip(["download"])}
          </div>
          <div className="webdav-action-group webdav-settings-actions">
            <Button
              variant="secondary"
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() => webdavTest.mutate({ direction: "download" })}
            >
              {webdavTest.isPending && webdavTest.variables?.direction === "download"
                ? t("common.loading")
                : t("exchange.aahWebdavTest")}
            </Button>
            <Button
              variant="secondary"
              disabled={webdavBusy || !webdavFormHydrated}
              onClick={() =>
                webdavSave.mutate({
                  scope: "aah",
                  payload: webdavPayload(webdavForm, "aah", webdavSettings.data),
                })
              }
            >
              {webdavSave.isPending && webdavSave.variables?.scope === "aah"
                ? t("common.loading")
                : t("exchange.aahWebdavSave")}
            </Button>
          </div>
        </div>
      </div>

      {((webdavSave.isError && webdavSave.variables?.scope === "aah") ||
        (webdavTest.isError && webdavTest.variables?.direction === "download") ||
        (webdavSync.isError && webdavSync.variables?.direction === "download")) && (
        <ErrorState
          error={
            (webdavSave.isError ? webdavSave.error : null) ??
            (webdavTest.isError ? webdavTest.error : null) ??
            webdavSync.error
          }
        />
      )}
    </section>
  );

  const exportPanel = (
    <section className="exchange-subpanel exchange-export-subpanel">
      <header className="exchange-subpanel-header">
        <h3>{t("exchange.exportTitle")}</h3>
        <span className="exchange-count-pill">
          {exportAll
            ? t("exchange.allChannels")
            : t("exchange.selectedCount", { n: selected.length })}
        </span>
      </header>
      <div className="exchange-toolbar">
        <div className="exchange-search">
          <Search size={14} aria-hidden="true" />
          <HeroInput
            value={channelQuery}
            onChange={(e) => setChannelQuery(e.target.value)}
            placeholder={t("exchange.searchChannels")}
            aria-label={t("exchange.searchChannels")}
          />
        </div>
        <div className="toolbar exchange-selection-actions">
          <Button
            className="exchange-select-visible"
            icon={<CheckCheck size={15} />}
            disabled={!filteredChannels.length}
            onClick={() => toggleAllVisible(true)}
          >
            {t("exchange.selectVisible")}
          </Button>
          <Button
            variant="secondary"
            className="exchange-clear-selection"
            icon={<RotateCcw size={14} />}
            disabled={!selected.length}
            onClick={() => setSelected([])}
          >
            {t("exchange.clearSelection")}
          </Button>
        </div>
      </div>

      <div className="selection-list">
        <label className="check">
          <CheckboxControl
            checked={exportAll}
            onChange={() => setSelected([])}
            aria-label={t("exchange.allChannels")}
          />
          <span>{t("exchange.allChannels")}</span>
        </label>
        {channels.isPending ? (
          <span className="exchange-empty">{t("common.loading")}</span>
        ) : channels.isError ? (
          <ErrorState error={channels.error} retry={() => channels.refetch()} />
        ) : !filteredChannels.length ? (
          <span className="exchange-empty">
            {(channels.data?.length ?? 0) === 0 ? t("exchange.noChannels") : t("sites.searchEmpty")}
          </span>
        ) : (
          filteredChannels.map((c) => (
            <label className="check" key={c.id}>
              <CheckboxControl
                checked={exportAll || selected.includes(c.id)}
                aria-label={c.name}
                onChange={(e) =>
                  setSelected(
                    e.target.checked ? [...selected, c.id] : selected.filter((id) => id !== c.id),
                  )
                }
              />
              <span className="exchange-channel-label">
                <strong>{c.name}</strong>
                <small>
                  {formatGroupName(c.group_name, t)}
                  {c.status !== "enabled" ? ` · ${c.status}` : ""}
                </small>
              </span>
            </label>
          ))
        )}
      </div>

      {!exportAll && filteredChannels.length > 0 ? (
        <p className="exchange-panel-note">
          {t("exchange.selectedCount", { n: visibleSelected })} / {filteredChannels.length}
        </p>
      ) : null}

      {exp.error && <ErrorState error={exp.error} />}
      <div className="toolbar exchange-actions">
        <Button
          variant="primary"
          icon={<Download size={16} />}
          disabled={exp.isPending || channels.isPending}
          onClick={() => exp.mutate({ secrets: false })}
        >
          {t("exchange.downloadMetadata")}
        </Button>
        <Button
          variant="danger"
          icon={<ShieldAlert size={16} />}
          disabled={exp.isPending || channels.isPending}
          onClick={() => setSecretWarning(true)}
        >
          {t("exchange.exportSecrets")}
        </Button>
      </div>
    </section>
  );

  const importPanel = (
    <section className="exchange-subpanel exchange-import-subpanel">
      <header className="exchange-subpanel-header">
        <h3>{t("exchange.importTitle")}</h3>
      </header>
      <p className="exchange-panel-note">{t("exchange.importExternalBackupHint")}</p>
      <Button
        className={["drop-zone", dragging ? "is-dragging" : "", document !== null ? "is-ready" : ""]
          .filter(Boolean)
          .join(" ")}
        onClick={() => input.current?.click()}
        onDragEnter={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={(e) => {
          e.preventDefault();
          if (e.currentTarget === e.target) setDragging(false);
        }}
        onDrop={(e) => {
          e.preventDefault();
          setDragging(false);
          void choose(e.dataTransfer.files?.[0]);
        }}
        aria-label={t("exchange.chooseFile")}
      >
        {document !== null ? <CheckCircle2 size={28} /> : <FileJson size={28} />}
        <strong>{fileName || t("exchange.chooseFile")}</strong>
        <span>
          {fileName
            ? `${(fileSize / 1024).toFixed(1)} KiB · ${t("exchange.dropHint")}`
            : t("exchange.dropHint")}
        </span>
        <span className="drop-zone-limit">{t("exchange.maxSize")}</span>
        <input
          ref={input}
          hidden
          type="file"
          accept="application/json,.json"
          onChange={(e) => void choose(e.target.files?.[0])}
        />
      </Button>

      {fileName ? (
        <div className="exchange-file-bar">
          <span className="mono">{fileName}</span>
          <Button
            variant="quiet"
            icon={<X size={14} />}
            onClick={(e) => {
              e.stopPropagation();
              clearFile();
            }}
          >
            {t("exchange.removeFile")}
          </Button>
        </div>
      ) : null}

      {encryptedFile || needsUnlock ? (
        <div className="exchange-unlock">
          <strong>{t("exchange.encryptedTitle")}</strong>
          <p className="exchange-panel-note">{t("exchange.encryptedHint")}</p>
          <Field label={t("exchange.unlockPassword")}>
            <HeroInput
              type="password"
              autoComplete="off"
              value={unlockPassword}
              onChange={(e) => setUnlockPassword(e.target.value)}
            />
          </Field>
        </div>
      ) : null}

      {parseError && <ErrorState error={parseError} />}

      {preview && (
        <div className="exchange-preview">
          <div className="exchange-preview-head">
            <strong>{t("exchange.previewTitle")}</strong>
            {preview.importable === true ? (
              <StatusBadge value="ready" />
            ) : preview.importable === false ? (
              <StatusBadge value="unavailable" />
            ) : (
              <StatusBadge value="info" />
            )}
          </div>
          <div className="exchange-preview-grid">
            <div>
              <span>{t("exchange.previewFormat")}</span>
              <strong>
                {preview.kind === "encrypted"
                  ? t("exchange.previewEncrypted")
                  : preview.kind === "canonical"
                    ? preview.format
                    : preview.format === "all-api-hub"
                      ? t("exchange.formatAah")
                      : preview.format === "unknown"
                        ? t("exchange.previewUnknown")
                        : preview.format}
              </strong>
            </div>
            <div>
              <span>{t("exchange.previewVersion")}</span>
              <strong>{preview.version}</strong>
            </div>
            <div>
              <span>{t("exchange.previewItems")}</span>
              <strong>{preview.items}</strong>
            </div>
            <div>
              <span>{t("exchange.previewImportable")}</span>
              <strong>
                {preview.importable === true
                  ? t("exchange.previewYes")
                  : preview.importable === false
                    ? t("exchange.previewNo")
                    : t("exchange.previewUnknown")}
              </strong>
            </div>
          </div>
          {preview.kind === "encrypted" || needsUnlock ? (
            <p className="exchange-panel-note">{t("exchange.unlockRequired")}</p>
          ) : preview.importable === false ? (
            <p className="exchange-panel-note">
              {preview.format === "all-api-hub" && preview.items === 0
                ? t("exchange.previewEmptyBackup")
                : t("exchange.exportHint")}
            </p>
          ) : (
            <p className="exchange-panel-note">{t("exchange.readyImport")}</p>
          )}
        </div>
      )}

      {imp.error && <ErrorState error={imp.error} />}

      <div className="toolbar exchange-actions">
        <Button
          icon={<Upload size={16} />}
          disabled={!document || imp.isPending || preview?.importable === false || unlockMissing}
          onClick={() => {
            imp.reset();
            imp.mutate();
          }}
        >
          {imp.isPending
            ? t("exchange.importing")
            : encryptedFile
              ? t("exchange.importEncrypted")
              : t("exchange.import")}
        </Button>
      </div>
      {imp.isPending ? <p className="exchange-panel-note">{t("exchange.importingHint")}</p> : null}

      {importResult && (
        <div className="import-result">
          <div className="exchange-preview-head">
            <h3>{t("exchange.importComplete")}</h3>
            {(() => {
              // Import always means rows were written. The badge only reflects
              // post-import key sync / model discovery — never reuse channel
              // health "degraded" (shown as 不可达 / Unreachable).
              const postImportIssues =
                (importResult.key_sync_failure_count ?? 0) > 0 ||
                importResult.discovery_failure_count > 0 ||
                (importResult.skipped?.length ?? 0) > 0;
              const missingKeys = (importResult.missing_api_key_count ?? 0) > 0;
              const badge = postImportIssues ? "partial" : missingKeys ? "warning" : "success";
              return <StatusBadge value={badge} />;
            })()}
          </div>
          <div className="import-result-stats">
            <span>
              {t("exchange.created")} <strong>{importResult.created_count}</strong>
            </span>
            <span>
              {t("exchange.updated")} <strong>{importResult.updated_count}</strong>
              <small className="muted"> ({t("exchange.updatedHint")})</small>
            </span>
            <span>
              {t("exchange.adopted")} <strong>{importResult.adopted_count}</strong>
            </span>
            <span>
              {t("exchange.keySyncOK")} <strong>{importResult.key_sync_success_count ?? 0}</strong>
            </span>
            <span>
              {t("exchange.relayReady")} <strong>{importResult.relay_ready_count ?? 0}</strong>
            </span>
            <span>
              {t("exchange.missingApiKey")}{" "}
              <strong>{importResult.missing_api_key_count ?? 0}</strong>
            </span>
          </div>
          <p className="exchange-panel-note">
            {t("exchange.importSavedNote", {
              n: importResult.channel_ids?.length ?? 0,
            })}
          </p>
          {(importResult.key_sync_failure_count ?? 0) > 0 ||
          importResult.discovery_failure_count > 0 ? (
            <p className="exchange-panel-note">
              {t("exchange.importPartialNote", {
                discovery: importResult.discovery_failure_count,
                keySync: importResult.key_sync_failure_count ?? 0,
              })}
            </p>
          ) : (importResult.missing_api_key_count ?? 0) > 0 ? (
            <p className="exchange-panel-note">
              {t("exchange.importMissingKeyNote", {
                n: importResult.missing_api_key_count ?? 0,
              })}
            </p>
          ) : null}
          {(importResult.skipped?.length ?? 0) > 0 ? (
            <div className="import-discovery-list">
              <strong>
                {t("exchange.skippedTitle", {
                  n: importResult.skipped?.length ?? 0,
                })}
              </strong>
              <p className="exchange-panel-note">{t("exchange.skippedNote")}</p>
              <ul>
                {(importResult.skipped ?? []).slice(0, 8).map((row) => (
                  <li key={`skip-${row.index}-${row.reason}`}>
                    <span>{row.name || t("common.unnamedEntry")}</span>
                    <small className="mono">
                      {t(`exchange.skipReason.${skipReasonKey(row.reason)}`)}
                    </small>
                  </li>
                ))}
              </ul>
              {(importResult.skipped?.length ?? 0) > 8 ? (
                <p className="exchange-panel-note">
                  {t("exchange.importIssuesMore", {
                    n: (importResult.skipped?.length ?? 0) - 8,
                  })}
                </p>
              ) : null}
            </div>
          ) : null}
          {(() => {
            const keyIssues = (importResult.key_sync ?? []).filter(
              (item) =>
                item.status === "failed" ||
                item.category === "keys_masked" ||
                item.category === "empty_token_list",
            );
            const discIssues = (importResult.discovery ?? []).filter(
              (item) =>
                item.status === "failed" ||
                (item.status === "skipped" && item.category !== "needs_api_key"),
            );
            if (!keyIssues.length && !discIssues.length) {
              return <p className="exchange-panel-note">{t("exchange.importNoIssues")}</p>;
            }
            const shownKeys = keyIssues.slice(0, 8);
            const shownDisc = discIssues.slice(0, 8);
            return (
              <div className="import-discovery-list">
                <strong>{t("exchange.importIssues")}</strong>
                <ul>
                  {shownKeys.map((item) => (
                    <li key={`ks-${item.channel_id}-${item.status}`}>
                      <span>
                        {t("exchange.issueKeySync")} ·{" "}
                        {channels.data?.find((channel) => channel.id === item.channel_id)?.name ||
                          t("common.unnamedChannel")}
                      </span>
                      <StatusBadge value={item.status} />
                      {item.category ? <small className="mono">{item.category}</small> : null}
                    </li>
                  ))}
                  {shownDisc.map((item) => (
                    <li key={`d-${item.channel_id}-${item.status}`}>
                      <span>
                        {t("exchange.issueDiscovery")} ·{" "}
                        {channels.data?.find((channel) => channel.id === item.channel_id)?.name ||
                          t("common.unnamedChannel")}
                      </span>
                      <StatusBadge value={item.status} />
                      {item.category ? <small className="mono">{item.category}</small> : null}
                    </li>
                  ))}
                </ul>
                {keyIssues.length + discIssues.length > 16 ? (
                  <p className="exchange-panel-note">
                    {t("exchange.importIssuesMore", {
                      n: keyIssues.length + discIssues.length - 16,
                    })}
                  </p>
                ) : null}
              </div>
            );
          })()}
        </div>
      )}
    </section>
  );

  const secretWarningDialog = secretWarning ? (
    <Dialog
      danger
      title={t("exchange.secretTitle")}
      onClose={() => setSecretWarning(false)}
      actions={
        <>
          <Button variant="secondary" onClick={() => setSecretWarning(false)}>
            {t("common.cancel")}
          </Button>
          <Button
            variant="danger"
            disabled={exp.isPending}
            onClick={() => exp.mutate({ secrets: true })}
          >
            {t("exchange.downloadSensitive")}
          </Button>
        </>
      }
    >
      <p>{t("exchange.secretBody")}</p>
    </Dialog>
  ) : null;

  // One page again: the three concerns stack instead of hiding behind tabs.
  // Tabs hid how much a task asks of you and forced a click to see the rest.
  const body = (
    <>
      {formatSection}
      <div className="exchange-webdav-grid">
        {webdavSection}
        {aahImportSection}
      </div>
      <Panel title={t("app.nav.exchange")} className="exchange-workspace">
        <div className="exchange-grid">
          {importPanel}
          {exportPanel}
        </div>
      </Panel>
      {secretWarningDialog}
    </>
  );

  if (embedded) return <div className="exchange-embedded">{body}</div>;
  return <main className="page exchange-page">{body}</main>;
}
