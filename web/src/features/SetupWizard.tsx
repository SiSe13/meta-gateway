import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { Check, Copy } from "lucide-react";
import { Button as HeroButton } from "@heroui/react";
import { SearchableSelect } from "../components/SearchableSelect";
import { TYPE_GROUPS, TYPE_OPTIONS } from "./channels/helpers";
import { candidateState } from "./models/routingPolicy";
import { ModePanel } from "../team/ModePanel";
import { ApiError, api } from "../api/client";
import type { CreatedDownstreamKey, ImportResult } from "../api/types";
import { useI18n } from "../i18n";
import { useSession } from "../session";
import { Button, Dialog, Field, TextInput } from "../components/ui";
import { isEncryptedBackup, skipReasonKey } from "../lib/aahBackup";
import { formatErrorMessage } from "../formatError";

const DONE_KEY = "mg.setup-wizard.done";

const STEPS = [
  "wizard.stepWelcome",
  "wizard.stepConnection",
  "wizard.stepKey",
  "wizard.stepDone",
] as const;

const tabRoleProps = { role: "tab" };
const WIZARD_TYPE_OPTIONS = TYPE_OPTIONS.filter((option) => option.value !== "__custom__");

/**
 * First-run setup dialog: collects the first upstream site and downstream
 * token, then shows the relay endpoint. The parent opens it over the current
 * page and persists dismissal in localStorage.
 */
export function SetupWizard({ onClose }: { onClose?: () => void } = {}) {
  const { client } = useSession();
  const s = api(client!);
  const { t, locale } = useI18n();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [step, setStep] = useState(0);
  const [connName, setConnName] = useState("");
  const [typeHint, setTypeHint] = useState("openai-compatible");
  const [baseUrl, setBaseUrl] = useState("");
  const [secret, setSecret] = useState("");
  const [channelId, setChannelId] = useState<number | null>(null);
  const [connTab, setConnTab] = useState<"manual" | "aah">("manual");
  const [importMode, setImportMode] = useState<"file" | "webdav">("file");
  const [imported, setImported] = useState<ImportResult | null>(null);
  const [unlockPassword, setUnlockPassword] = useState("");
  const [needsUnlock, setNeedsUnlock] = useState(false);
  const [webdav, setWebdav] = useState({
    url: "",
    username: "",
    password: "",
    backup_password: "",
  });
  const [webdavTested, setWebdavTested] = useState(false);
  const [keyName, setKeyName] = useState<string | null>(null);
  const [createdKey, setCreatedKey] = useState<CreatedDownstreamKey | null>(null);
  const [keyCopied, setKeyCopied] = useState(false);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);

  const finish = (destination?: string) => {
    localStorage.setItem(DONE_KEY, "1");
    onClose?.();
    if (destination || !onClose) navigate(destination ?? "/", { replace: true });
  };

  const createConnection = useMutation({
    mutationFn: async () => {
      const res = await s.createConnection({
        name: connName.trim() || undefined,
        base_url: baseUrl.trim(),
        secret: secret.trim(),
        type_hint: typeHint,
      });
      return res;
    },
    onSuccess: (res) => {
      setChannelId(res.channel.id);
      setError("");
      queryClient.invalidateQueries({ queryKey: ["channel-overviews"] });
    },
    onError: (err) => setError(err instanceof Error ? err.message : String(err)),
  });

  const syncModels = useMutation({
    mutationFn: (id: number) => s.refreshChannel(id),
    onSuccess: () => {
      setError("");
      queryClient.invalidateQueries({ queryKey: ["channel-overviews"] });
      queryClient.invalidateQueries({ queryKey: ["route-overviews"] });
      queryClient.invalidateQueries({ queryKey: ["discovered-models"] });
      queryClient.invalidateQueries({ queryKey: ["model-changes"] });
    },
    // A failed sync usually means the upstream key is wrong; non-blocking.
    onError: () => setError(t("wizard.syncFail")),
  });

  // 同步只返回增量。已有绑定、停用的路由和其他站点的模型都不能用新增数量判断。
  const setupChannels = new Set(imported?.channel_ids);
  if (channelId != null) setupChannels.add(channelId);
  const routes = useQuery({
    queryKey: ["route-overviews"],
    queryFn: ({ signal }) => s.routeOverviews(signal),
    enabled: step === 3 && setupChannels.size > 0,
    staleTime: 0,
    retry: false,
  });
  const hasReadyModel = routes.data?.some(
    ({ route, members }) =>
      route.enabled &&
      members?.some(
        (candidate) =>
          setupChannels.has(candidate.channel.id) && candidateState(candidate) === "ready",
      ),
  );
  const canPickModels = channelId != null && !!syncModels.data?.models?.length;
  const setupStatus = () => {
    if (!setupChannels.size) return "noSite";
    if (routes.isPending || routes.isFetching) return "checking";
    if (routes.isError) return "failed";
    if (!hasReadyModel) return canPickModels ? "select" : "sync";
    return createdKey ? "ready" : "key";
  };
  const status = setupStatus();
  const statusMessage = {
    noSite: "wizard.noSite",
    checking: "common.loading",
    failed: "wizard.checkFailed",
    select: "wizard.pickHint",
    sync: "wizard.siteHint",
    key: "wizard.keyHint",
    ready: "wizard.doneDesc",
  } as const;

  const describeError = (err: unknown) =>
    formatErrorMessage(
      err instanceof ApiError || typeof err === "string"
        ? err
        : err instanceof Error
          ? err.message
          : String(err),
      t,
    );

  const importBackup = useMutation({
    // An AAH backup may be encrypted; unlock it server-side with the same
    // envelope implementation the WebDAV pull uses.
    mutationFn: async (doc: unknown) =>
      isEncryptedBackup(doc) ? s.importEncryptedData(doc, unlockPassword) : s.importData(doc),
    onSuccess: (res) => {
      setImported(res);
      setError("");
      setNeedsUnlock(false);
      // Adoption kicks off discovery server-side; refresh the checklist.
      queryClient.invalidateQueries({ queryKey: ["channel-overviews"] });
    },
    onError: (err) => {
      const message = err instanceof Error ? err.message.toLowerCase() : String(err).toLowerCase();
      if (message.includes("unlock password") || message.includes("backup_unlock_required")) {
        setNeedsUnlock(true);
      }
      setError(describeError(err));
    },
  });

  const onImportFile = async (file: File | undefined) => {
    if (!file) return;
    setImported(null);
    setError("");
    setUnlockPassword("");
    setNeedsUnlock(false);
    try {
      const doc: unknown = JSON.parse(await file.text());
      importBackup.mutate(doc);
    } catch {
      setError(t("wizard.importInvalid"));
    }
  };

  // WebDAV import: persist the connection, then pull the backup through the
  // same admin endpoint the Exchange page uses.
  const persistWebdav = () =>
    s.updateWebdavSettings({
      enabled: true,
      upload_enabled: false,
      url: webdav.url.trim(),
      username: webdav.username,
      password: webdav.password,
      backup_password: webdav.backup_password,
      upload_url: "",
      upload_username: "",
      // Scheduling stays off: the wizard connects the drive, it does not
      // silently enable recurring imports.
      download_cron: "off",
      upload_cron: "off",
    });

  const webdavTest = useMutation({
    mutationFn: async () => {
      await persistWebdav();
      return s.webdavTest("download");
    },
    onSuccess: () => {
      setWebdavTested(true);
      setError("");
    },
    onError: (err) => {
      setWebdavTested(false);
      setError(describeError(err));
    },
  });

  const webdavImport = useMutation({
    mutationFn: async () => {
      await persistWebdav();
      return s.webdavSync("download", "incremental");
    },
    onSuccess: (result) => {
      setWebdavTested(true);
      setImported(result.import ?? null);
      setError("");
      queryClient.invalidateQueries({ queryKey: ["channel-overviews"] });
    },
    onError: (err) => setError(describeError(err)),
  });

  const webdavReady =
    webdav.url.trim().length > 0 && webdav.username.trim().length > 0 && webdav.password.length > 0;

  const createKey = useMutation({
    mutationFn: async (name: string) => s.createKey({ name }),
    onSuccess: (created) => {
      // Keep the one-time plaintext on screen with a fresh name field, so
      // several keys can be created back to back without leaving the wizard.
      setCreatedKey(created);
      setKeyName("");
      setError("");
      queryClient.invalidateQueries({ queryKey: ["keys"] });
    },
    onError: (err) => setError(err instanceof Error ? err.message : String(err)),
  });

  const copyKey = async () => {
    if (!createdKey) return;
    try {
      await navigator.clipboard.writeText(createdKey.token);
      setKeyCopied(true);
      setTimeout(() => setKeyCopied(false), 1500);
    } catch {
      // Clipboard unavailable; the token stays selectable.
    }
  };

  // The onboarding curl shows the token this very wizard just minted (a mg-…
  // secret, since the gateway is not OpenAI and imposes no prefix of its own);
  // before a key exists the line keeps a neutral placeholder rather than
  // claiming an sk- shape no endpoint here requires.
  const tokenForCurl = createdKey?.token ?? "mg-…";
  const curl = `curl ${window.location.origin}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${tokenForCurl}" \\
  -d '{"model":"<model>","messages":[{"role":"user","content":"hi"}]}'`;

  const copyCurl = async () => {
    try {
      await navigator.clipboard.writeText(curl);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // Clipboard unavailable; the text stays selectable.
    }
  };

  return (
    <Dialog
      title={t("wizard.title")}
      onClose={() => finish()}
      closeAction={
        <HeroButton type="button" className="setup-wizard-skip" onPress={() => finish()}>
          {t("wizard.skip")}
        </HeroButton>
      }
      preventBackdropDismiss
      busy={
        createConnection.isPending ||
        syncModels.isPending ||
        importBackup.isPending ||
        webdavTest.isPending ||
        webdavImport.isPending ||
        createKey.isPending
      }
      className="setup-wizard-dialog"
    >
      <div className="setup-wizard">
        <div className="setup-wizard-card">
          <p className="setup-wizard-subtitle">{t("wizard.subtitle")}</p>
          <div className="setup-wizard-dots" aria-hidden>
            {STEPS.map((key, dot) => (
              <span key={key} className={dot <= step ? "is-on" : ""} />
            ))}
          </div>

          {error ? <p className="setup-wizard-error">{error}</p> : null}

          {step === 0 ? (
            <section>
              <h2>{t("wizard.welcomeTitle")}</h2>
              <p className="setup-wizard-desc">{t("wizard.welcomeDesc")}</p>
              <div className="setup-wizard-mode-intro">
                <h3>{t("wizard.editionTitle")}</h3>
                <p className="setup-wizard-desc">{t("wizard.editionHint")}</p>
              </div>
              <ModePanel
                request={(path, init) => client!.request(path, init)}
                locale={locale}
                className="runtime-card runtime-card-mode setup-wizard-mode"
              />
              <div className="setup-wizard-actions">
                <span />
                <Button onClick={() => setStep(1)}>{t("wizard.next")}</Button>
              </div>
            </section>
          ) : null}

          {step === 1 ? (
            <section>
              <h2>{t("wizard.connTitle")}</h2>
              <p className="setup-wizard-desc">{t("wizard.connDesc")}</p>
              <div className="setup-wizard-tabs" role="tablist">
                <HeroButton
                  type="button"
                  {...tabRoleProps}
                  aria-selected={connTab === "manual"}
                  className={connTab === "manual" ? "is-active" : ""}
                  onPress={() => setConnTab("manual")}
                >
                  {t("wizard.manualTab")}
                </HeroButton>
                <HeroButton
                  type="button"
                  {...tabRoleProps}
                  aria-selected={connTab === "aah"}
                  className={connTab === "aah" ? "is-active" : ""}
                  onPress={() => setConnTab("aah")}
                >
                  {t("wizard.importTab")}
                </HeroButton>
              </div>
              {connTab === "manual" ? (
                <>
                  <Field label={t("wizard.name")}>
                    <TextInput
                      value={connName}
                      onChange={(e) => setConnName(e.target.value)}
                      disabled={channelId != null}
                      placeholder="my-upstream"
                    />
                  </Field>
                  <Field label={t("wizard.connectionType")}>
                    <SearchableSelect
                      options={WIZARD_TYPE_OPTIONS}
                      groups={TYPE_GROUPS}
                      value={typeHint}
                      onChange={(next) => setTypeHint(next || "openai-compatible")}
                      ariaLabel={t("wizard.connectionType")}
                      placeholder={t("common.type")}
                      disabled={channelId != null}
                    />
                  </Field>
                  <Field label={t("wizard.baseUrl")}>
                    <TextInput
                      required
                      value={baseUrl}
                      onChange={(e) => setBaseUrl(e.target.value)}
                      disabled={channelId != null}
                      placeholder="https://api.example.com"
                    />
                  </Field>
                  <Field label={t("wizard.secret")}>
                    <TextInput
                      required
                      type="password"
                      autoComplete="new-password"
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                      disabled={channelId != null}
                    />
                  </Field>
                  <div className="setup-wizard-form-actions">
                    {channelId != null ? (
                      <p className="setup-wizard-ok">
                        <Check size={13} /> {t("wizard.connCreated")}
                      </p>
                    ) : (
                      <Button
                        disabled={createConnection.isPending || !baseUrl.trim() || !secret.trim()}
                        onClick={() => createConnection.mutate()}
                      >
                        {createConnection.isPending ? t("common.loading") : t("wizard.createConn")}
                      </Button>
                    )}
                    {channelId != null && !syncModels.isSuccess ? (
                      <Button
                        variant="secondary"
                        disabled={syncModels.isPending}
                        onClick={() => syncModels.mutate(channelId)}
                      >
                        {syncModels.isPending ? t("wizard.syncing") : t("wizard.trySync")}
                      </Button>
                    ) : null}
                  </div>
                  {syncModels.data ? (
                    <p className="setup-wizard-desc" role="status">
                      {t("wizard.synced", {
                        count: syncModels.data.models?.length ?? 0,
                        added: syncModels.data.created_members,
                      })}
                    </p>
                  ) : null}
                </>
              ) : (
                <>
                  <p className="setup-wizard-desc">{t("wizard.importHint")}</p>
                  <div
                    className="setup-wizard-tabs is-sub"
                    role="group"
                    aria-label={t("wizard.importTab")}
                  >
                    <HeroButton
                      type="button"
                      aria-pressed={importMode === "file"}
                      className={importMode === "file" ? "is-active" : ""}
                      onPress={() => setImportMode("file")}
                    >
                      {t("wizard.importFromFile")}
                    </HeroButton>
                    <HeroButton
                      type="button"
                      aria-pressed={importMode === "webdav"}
                      className={importMode === "webdav" ? "is-active" : ""}
                      onPress={() => setImportMode("webdav")}
                    >
                      {t("wizard.importFromWebdav")}
                    </HeroButton>
                  </div>

                  {importMode === "file" ? (
                    <>
                      <label className="setup-wizard-file">
                        <input
                          type="file"
                          accept="application/json,.json"
                          disabled={importBackup.isPending}
                          onChange={(e) => {
                            onImportFile(e.target.files?.[0]);
                            e.currentTarget.value = "";
                          }}
                        />
                        <span>
                          {importBackup.isPending ? t("common.loading") : t("wizard.pickFile")}
                        </span>
                      </label>
                      {needsUnlock ? (
                        <Field label={t("exchange.unlockPassword")}>
                          <TextInput
                            type="password"
                            autoComplete="off"
                            value={unlockPassword}
                            onChange={(e) => setUnlockPassword(e.target.value)}
                          />
                        </Field>
                      ) : null}
                    </>
                  ) : (
                    <>
                      <p className="setup-wizard-desc">{t("wizard.webdavHint")}</p>
                      <Field label={t("wizard.webdavUrl")}>
                        <TextInput
                          value={webdav.url}
                          onChange={(e) => setWebdav((prev) => ({ ...prev, url: e.target.value }))}
                          placeholder="https://dav.jianguoyun.com/dav/"
                          autoComplete="off"
                        />
                      </Field>
                      <Field label={t("wizard.webdavUsername")}>
                        <TextInput
                          value={webdav.username}
                          onChange={(e) =>
                            setWebdav((prev) => ({
                              ...prev,
                              username: e.target.value,
                            }))
                          }
                          autoComplete="username"
                        />
                      </Field>
                      <Field
                        label={t("wizard.webdavPassword")}
                        hint={t("wizard.webdavPasswordHint")}
                      >
                        <TextInput
                          type="password"
                          autoComplete="off"
                          value={webdav.password}
                          onChange={(e) =>
                            setWebdav((prev) => ({
                              ...prev,
                              password: e.target.value,
                            }))
                          }
                        />
                      </Field>
                      <Field
                        label={t("wizard.webdavBackupPassword")}
                        hint={t("wizard.webdavBackupPasswordHint")}
                      >
                        <TextInput
                          type="password"
                          autoComplete="off"
                          value={webdav.backup_password}
                          onChange={(e) =>
                            setWebdav((prev) => ({
                              ...prev,
                              backup_password: e.target.value,
                            }))
                          }
                        />
                      </Field>
                      <div className="setup-wizard-inline-actions">
                        <Button
                          variant="secondary"
                          disabled={!webdavReady || webdavTest.isPending || webdavImport.isPending}
                          onClick={() => webdavTest.mutate()}
                        >
                          {webdavTest.isPending ? t("common.loading") : t("wizard.webdavTest")}
                        </Button>
                        <Button
                          disabled={!webdavReady || webdavTest.isPending || webdavImport.isPending}
                          onClick={() => webdavImport.mutate()}
                        >
                          {webdavImport.isPending ? t("common.loading") : t("wizard.webdavImport")}
                        </Button>
                      </div>
                      {webdavTested && !webdavImport.isSuccess ? (
                        <p className="setup-wizard-ok">
                          <Check size={13} /> {t("wizard.webdavTestOk")}
                        </p>
                      ) : null}
                    </>
                  )}

                  {imported ? (
                    <p className="setup-wizard-ok">
                      <Check size={13} />{" "}
                      {importMode === "webdav"
                        ? t("wizard.webdavDone", {
                            created: imported.created_count,
                            updated: imported.updated_count,
                          })
                        : t("wizard.importDone", {
                            created: imported.created_count,
                            updated: imported.updated_count,
                          })}
                    </p>
                  ) : webdavImport.isSuccess ? (
                    <p className="setup-wizard-ok">
                      <Check size={13} /> {t("wizard.webdavSaved")}
                    </p>
                  ) : null}

                  {(imported?.skipped?.length ?? 0) > 0 ? (
                    <div className="setup-wizard-skipped">
                      <p className="setup-wizard-desc">
                        {t("wizard.importSkipped", {
                          n: imported?.skipped?.length ?? 0,
                        })}
                      </p>
                      <ul>
                        {(imported?.skipped ?? []).slice(0, 5).map((row) => (
                          <li key={`wiz-skip-${row.index}-${row.reason}`}>
                            <span>{row.name || t("common.unnamedEntry")}</span>
                            <small>{t(`exchange.skipReason.${skipReasonKey(row.reason)}`)}</small>
                          </li>
                        ))}
                      </ul>
                    </div>
                  ) : null}
                </>
              )}
              <div className="setup-wizard-actions">
                <Button variant="secondary" onClick={() => setStep(0)}>
                  {t("wizard.back")}
                </Button>
                <Button
                  variant={channelId != null || imported ? "primary" : "secondary"}
                  disabled={
                    createConnection.isPending ||
                    syncModels.isPending ||
                    importBackup.isPending ||
                    webdavImport.isPending
                  }
                  onClick={() => {
                    setError("");
                    setStep(2);
                  }}
                >
                  {channelId != null || imported ? t("wizard.next") : t("wizard.later")}
                </Button>
              </div>
            </section>
          ) : null}

          {step === 2 ? (
            <section className="setup-wizard-key-step">
              <h2>{t("wizard.keyTitle")}</h2>
              <p className="setup-wizard-desc">{t("wizard.keyDesc")}</p>
              <Field label={t("wizard.keyName")}>
                <TextInput
                  value={keyName ?? t("wizard.keyDefaultName")}
                  onChange={(e) => setKeyName(e.target.value)}
                  placeholder={t("keys.namePlaceholder")}
                />
              </Field>
              {createdKey ? (
                <>
                  <p className="setup-wizard-ok">
                    <Check size={13} /> {t("wizard.keyCreated")}
                  </p>
                  <div className="setup-wizard-curl">
                    <div className="setup-wizard-curl-head">
                      <span>Bearer</span>
                      <HeroButton type="button" onPress={copyKey}>
                        <Copy size={12} />
                        {keyCopied ? t("setup.copied") : t("setup.copy")}
                      </HeroButton>
                    </div>
                    <code>{createdKey.token}</code>
                  </div>
                  <Button
                    variant="secondary"
                    disabled={createKey.isPending}
                    onClick={() => setCreatedKey(null)}
                  >
                    {t("wizard.createAnother")}
                  </Button>
                </>
              ) : (
                <div className="setup-wizard-form-actions">
                  <Button
                    disabled={createKey.isPending}
                    onClick={() => createKey.mutate(keyName?.trim() || t("wizard.keyDefaultName"))}
                  >
                    {t("wizard.createKey")}
                  </Button>
                </div>
              )}
              <div className="setup-wizard-actions">
                <Button variant="secondary" onClick={() => setStep(1)}>
                  {t("wizard.back")}
                </Button>
                <Button
                  variant="secondary"
                  disabled={createKey.isPending}
                  onClick={() => {
                    setError("");
                    setStep(3);
                  }}
                >
                  {createdKey ? t("wizard.next") : t("wizard.later")}
                </Button>
              </div>
            </section>
          ) : null}

          {step === 3 ? (
            <section>
              <h2>{t(status === "ready" ? "wizard.doneTitle" : "wizard.setupStatus")}</h2>
              <p className="setup-wizard-desc" role="status">
                {t(statusMessage[status])}
              </p>
              {status === "ready" ? (
                <div className="setup-wizard-curl">
                  <div className="setup-wizard-curl-head">
                    <span>curl</span>
                    <HeroButton type="button" onPress={copyCurl}>
                      <Copy size={12} />
                      {copied ? t("setup.copied") : t("setup.copy")}
                    </HeroButton>
                  </div>
                  <pre>{curl}</pre>
                </div>
              ) : null}
              <div className="setup-wizard-actions setup-wizard-finish-actions">
                <Button
                  variant={status === "ready" ? "primary" : "secondary"}
                  onClick={() => finish()}
                >
                  {t("wizard.enter")}
                </Button>
                {status === "failed" ? (
                  <Button onClick={() => routes.refetch()}>{t("common.retry")}</Button>
                ) : null}
                {status === "select" ? (
                  <Button onClick={() => finish(`/models/channel/${channelId}`)}>
                    {t("wizard.pickModels")}
                  </Button>
                ) : null}
                {status === "sync" || status === "noSite" ? (
                  <Button onClick={() => finish("/channels")}>{t("wizard.manageSites")}</Button>
                ) : null}
                {status === "key" ? (
                  <Button onClick={() => setStep(2)}>{t("wizard.createKey")}</Button>
                ) : null}
              </div>
            </section>
          ) : null}
        </div>
      </div>
    </Dialog>
  );
}
