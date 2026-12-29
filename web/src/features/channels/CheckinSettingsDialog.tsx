import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { ChannelOverview } from "../../api/types";
import { api } from "../../api/client";
import { Button, CheckboxControl, Dialog, ErrorState, Field, TextInput } from "../../components/ui";
import { SearchableSelect } from "../../components/SearchableSelect";
import { useAdminMutation } from "../../hooks/useAdminMutation";
import { useAutomationMaster } from "../../hooks/useAutomationMaster";
import { useToast } from "../../toast";
import { useSession } from "../../session";
import { parseCredentialMeta, withCredentialMetaValue } from "../credentialMeta";
import { credentialPatch, credentialShouldBeRemoved } from "./credentialPatch";
import { SECRET_MASK, checkinNeedsPlatformUserID, userAuthFieldsFor } from "./helpers";
import { userCredentialFor } from "./channelCredentials";

type Text = (key: string, vars?: Record<string, string | number>) => string;

/** 签到页按具体凭据打开配置，避免同站点多个账号时改到别的登录态。 */
export type CheckinSettingsTarget =
  | {
      kind: "overview";
      overview: ChannelOverview;
      enabled: boolean;
      manageCheckin?: boolean;
    }
  | {
      kind: "credential";
      credentialId: number;
      siteId: number;
      sitePlatform: string;
      enabled: boolean;
      needsPlatformUserID: boolean;
      checkinSupported: boolean;
      manageCheckin: boolean;
    }
  | {
      kind: "new";
      siteId: number;
      sitePlatform: string;
      needsPlatformUserID: boolean;
      manageCheckin: boolean;
    };

export function CheckinSettingsDialog({
  target,
  t,
  onClose,
}: {
  target: CheckinSettingsTarget;
  t: Text;
  onClose: () => void;
}) {
  const { client } = useSession();
  const service = api(client!);
  const toast = useToast();
  const checkinMaster = useAutomationMaster("checkin_enabled");
  const isOverview = target.kind === "overview";
  const overview = isOverview ? target.overview : undefined;
  const manageCheckin = target.manageCheckin ?? true;
  const enabled = target.kind === "new" ? false : target.enabled;
  const siteId = target.kind === "overview" ? target.overview.channel.site_id : target.siteId;
  const siteType = isOverview
    ? overview?.site_platform || overview?.channel.type_hint || ""
    : target.sitePlatform;
  const needUserID =
    target.kind === "overview"
      ? Boolean(target.overview.checkin_needs_user_id ?? target.overview.checkin_supported)
      : target.needsPlatformUserID || checkinNeedsPlatformUserID(siteType);
  const credentials = useQuery({
    queryKey: ["credentials", siteId],
    queryFn: ({ signal }) => service.credentials(siteId!, signal),
    enabled: typeof siteId === "number" && siteId > 0,
  });
  const credential = isOverview
    ? userCredentialFor(overview, credentials.data ?? [])
    : target.kind === "credential"
      ? (credentials.data ?? []).find((item) => item.id === target.credentialId)
      : undefined;
  const [userID, setUserID] = useState("");
  const [userToken, setUserToken] = useState("");
  const [userCookie, setUserCookie] = useState("");
  const [checkinPath, setCheckinPath] = useState("");
  const [checkinMethod, setCheckinMethod] = useState("");
  const [checkinEnabledDraft, setCheckinEnabledDraft] = useState(enabled);
  const [seededTarget, setSeededTarget] = useState<string | null>(null);
  useEffect(() => {
    setCheckinEnabledDraft(enabled);
  }, [enabled]);
  const credentialMeta = parseCredentialMeta(credential?.meta_json);
  const storedUserID = credentialMeta.platform_user_id;
  const storedCheckinPath = credentialMeta.checkin_path;
  const storedCheckinMethod = credentialMeta.checkin_method;
  const isSub2API = siteType.trim().toLowerCase().replaceAll("_", "-") === "sub2api";
  const defaultCheckinPath = defaultCheckinPathFor(siteType);
  const enabledBefore = credential?.checkin_enabled ?? false;

  useEffect(() => {
    if (credentials.isPending) return;
    const targetKey =
      target.kind === "credential"
        ? `credential:${target.credentialId}`
        : target.kind === "new"
          ? `new:${target.siteId}:${target.sitePlatform}`
          : `overview:${overview?.channel.id}`;
    if (targetKey === seededTarget) return;
    setSeededTarget(targetKey);
    setUserID(storedUserID ? String(storedUserID) : "");
    setUserToken(credential?.has_secret ? SECRET_MASK : "");
    setUserCookie(credential?.has_cookie ? SECRET_MASK : "");
    setCheckinPath(storedCheckinPath || defaultCheckinPath);
    setCheckinMethod(storedCheckinMethod || "");
  }, [
    credential,
    credentials.isPending,
    defaultCheckinPath,
    overview?.channel.id,
    seededTarget,
    storedCheckinMethod,
    storedCheckinPath,
    storedUserID,
    target,
  ]);

  const save = useAdminMutation({
    mutationFn: async () => {
      const normalizedID = userID.trim();
      if (
        manageCheckin &&
        checkinEnabledDraft &&
        needUserID &&
        !/^[1-9][0-9]*$/.test(normalizedID)
      ) {
        throw new Error(t("channels.userIDInvalid"));
      }
      const nextID = normalizedID ? Number(normalizedID) : undefined;
      const normalizedPath = checkinPath.trim();
      if (manageCheckin && normalizedPath && !isValidCheckinPath(normalizedPath)) {
        throw new Error(t("channels.checkinPathInvalid"));
      }

      const tokenRaw = userToken.trim();
      const cookieRaw = userCookie.trim();
      const tokenKept = tokenRaw === SECRET_MASK;
      const cookieKept = cookieRaw === SECRET_MASK;
      const token = tokenKept ? "" : tokenRaw;
      const cookie = cookieKept ? "" : cookieRaw;
      const hasUserAccessToken = tokenKept ? Boolean(credential?.has_secret) : Boolean(token);
      if (manageCheckin && checkinEnabledDraft && isSub2API && !hasUserAccessToken) {
        throw new Error(t("channels.sub2apiCheckinNeedsAccessToken"));
      }
      const authMode = cookieKept
        ? credential?.auth_mode || (token ? "access_token" : "cookie")
        : cookie
          ? token
            ? "auto"
            : "cookie"
          : "access_token";
      const secretChanged = !tokenKept && (token !== "" || Boolean(credential?.has_secret));
      const cookieChanged = !cookieKept && (cookie !== "" || Boolean(credential?.has_cookie));
      if (
        manageCheckin &&
        checkinEnabledDraft &&
        !token &&
        !cookie &&
        !credential?.has_secret &&
        !credential?.has_cookie
      ) {
        throw new Error(t("channels.checkinNeedsUserCredential"));
      }

      let savedCredentialId = credential?.id;
      const checkinEnabled = credential?.checkin_enabled ?? false;
      if (
        credential &&
        credentialShouldBeRemoved({
          userCred: credential,
          userToken: token,
          userCookie: cookie,
          secretChanged,
          cookieChanged,
        })
      ) {
        await service.deleteCredential(credential.id);
        return null;
      }

      if (credential) {
        const checkinPathChanged =
          manageCheckin && normalizedPath !== (storedCheckinPath || defaultCheckinPath);
        const checkinMethodChanged = manageCheckin && checkinMethod !== (storedCheckinMethod || "");
        const userIDChanged = manageCheckin && nextID !== storedUserID;
        const migrateSub2Credential =
          isSub2API &&
          (credential.kind !== "access_token" ||
            credential.auth_mode !== "access_token" ||
            Boolean(credential.has_cookie));
        const patch = credentialPatch({
          userCred: credential,
          userToken: token,
          userCookie: cookie,
          userID: nextID,
          userAuthMode: authMode,
          secretChanged,
          cookieChanged,
          metaChanged: userIDChanged,
          forceAccessToken: migrateSub2Credential,
          clearCookie: isSub2API && Boolean(credential.has_cookie),
        }) as Parameters<typeof service.updateCredential>[1];
        if (checkinPathChanged || checkinMethodChanged || userIDChanged) {
          let nextMeta = userCredMeta(credential.meta_json, normalizedPath, defaultCheckinPath);
          if (checkinMethodChanged) {
            nextMeta = withCredentialMetaValue(
              nextMeta,
              "checkin_method",
              checkinMethod || undefined,
            );
          }
          if (userIDChanged) {
            nextMeta = withCredentialMetaValue(nextMeta, "platform_user_id", nextID);
          }
          patch.meta_json = nextMeta;
        }
        if (Object.keys(patch).length > 0) {
          await service.updateCredential(credential.id, patch);
        }
      } else if ((token || cookie) && siteId) {
        let metaJSON: string | undefined;
        if (manageCheckin && normalizedPath !== defaultCheckinPath) {
          metaJSON = withCredentialMetaValue(metaJSON, "checkin_path", normalizedPath || undefined);
        }
        if (manageCheckin && checkinMethod) {
          metaJSON = withCredentialMetaValue(metaJSON, "checkin_method", checkinMethod);
        }
        if (manageCheckin && nextID) {
          metaJSON = withCredentialMetaValue(metaJSON, "platform_user_id", nextID);
        }
        const created = await service.createCredential(siteId, {
          kind: "access_token",
          ...(token ? { secret: token } : {}),
          ...(cookie ? { cookie } : {}),
          ...(metaJSON ? { meta_json: metaJSON } : {}),
          auth_mode: authMode,
          status: "enabled",
        });
        savedCredentialId = created.id;
      }

      if (manageCheckin && savedCredentialId && checkinEnabled !== checkinEnabledDraft) {
        await service.setCheckin(savedCredentialId, checkinEnabledDraft);
        if (checkinEnabledDraft && (await checkinMaster.enable())) {
          toast.push({ tone: "success", message: t("channels.checkinMasterAutoOn") });
        }
      }
      return savedCredentialId ?? null;
    },
    invalidateKeys: [
      ["credentials"],
      ["channel-overviews"],
      ["checkin-credentials"],
      ["checkin-logs"],
      ["runtime-settings"],
    ],
    onSuccess: onClose,
  });

  const userIDInvalid = userID !== "" && !/^[1-9][0-9]*$/.test(userID.trim());
  const checkinPathInvalid = checkinPath.trim() !== "" && !isValidCheckinPath(checkinPath.trim());
  const loading = credentials.isPending;
  const busy = save.isPending;
  const authFields = userAuthFieldsFor(siteType);
  const showToken = authFields === "token" || authFields === "both" || authFields === "none";
  const showCookie = authFields === "both" || authFields === "cookie";
  const hasCredentialMaterial =
    (userToken === SECRET_MASK && Boolean(credential?.has_secret)) ||
    (userCookie === SECRET_MASK && Boolean(credential?.has_cookie)) ||
    (userToken.trim() !== "" && userToken !== SECRET_MASK) ||
    (userCookie.trim() !== "" && userCookie !== SECRET_MASK);
  const hasUserAccessToken =
    userToken === SECRET_MASK ? Boolean(credential?.has_secret) : userToken.trim() !== "";
  const tokenRequired = manageCheckin && checkinEnabledDraft && isSub2API;

  return (
    <Dialog
      title={
        target.kind === "new"
          ? t("ops.checkin.addCredential")
          : manageCheckin
            ? t("channels.checkinSection")
            : t("channels.userCredentialSettings")
      }
      onClose={onClose}
      busy={busy}
      className="checkin-settings-dialog"
      actions={
        <>
          <Button variant="secondary" disabled={busy} onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            disabled={
              busy ||
              loading ||
              (manageCheckin &&
                checkinEnabledDraft &&
                needUserID &&
                (!userID.trim() || userIDInvalid)) ||
              (manageCheckin && checkinEnabledDraft && isSub2API && !hasUserAccessToken) ||
              !hasCredentialMaterial
            }
            onClick={() => save.mutate()}
          >
            {manageCheckin && checkinEnabledDraft && !enabledBefore
              ? t("channels.checkinEnable")
              : t("common.save")}
          </Button>
        </>
      }
    >
      {loading ? (
        <p className="muted">{t("common.loading")}</p>
      ) : (
        <div className="checkin-settings-fields">
          {showToken ? (
            <Field
              label={t("channels.userToken")}
              required={tokenRequired}
              hint={
                tokenRequired
                  ? t("channels.sub2apiCheckinTokenHint")
                  : credential?.has_secret
                    ? t("channels.userTokenPresentHint")
                    : t("channels.userTokenHint")
              }
            >
              <TextInput
                type="password"
                autoComplete="new-password"
                value={userToken}
                onChange={(event) => setUserToken(event.target.value)}
                placeholder={
                  credential?.has_secret
                    ? t("channels.editSecretPlaceholder")
                    : t("channels.userTokenEmptyPlaceholder")
                }
                disabled={busy}
              />
            </Field>
          ) : null}
          {showCookie ? (
            <Field
              label={t("channels.userCookie")}
              hint={
                isSub2API
                  ? t("channels.sub2apiCookieHint")
                  : credential?.has_cookie
                    ? t("channels.userCookiePresentHint")
                    : t("channels.userCookieHint")
              }
            >
              <TextInput
                type="password"
                autoComplete="new-password"
                value={userCookie}
                onChange={(event) => setUserCookie(event.target.value)}
                placeholder={
                  credential?.has_cookie
                    ? t("channels.editSecretPlaceholder")
                    : t("channels.userCookiePlaceholder")
                }
                disabled={busy}
              />
            </Field>
          ) : null}
          {isSub2API && credential?.has_cookie && !credential?.has_secret ? (
            <p className="checkin-settings-missing">{t("channels.sub2apiAccessTokenRequired")}</p>
          ) : null}
          {manageCheckin ? (
            <div className="checkin-endpoint-grid">
              <Field
                label={t("channels.checkinPath")}
                hint={t("channels.checkinPathHint", { path: defaultCheckinPath })}
                error={checkinPathInvalid ? t("channels.checkinPathInvalid") : undefined}
              >
                <TextInput
                  type="text"
                  value={checkinPath}
                  onChange={(event) => setCheckinPath(event.target.value)}
                  placeholder={defaultCheckinPath}
                  disabled={busy}
                />
              </Field>
              <Field label={t("channels.checkinMethod")} hint={t("channels.checkinMethodHint")}>
                <SearchableSelect
                  ariaLabel={t("channels.checkinMethod")}
                  value={checkinMethod}
                  onChange={setCheckinMethod}
                  disabled={busy}
                  options={[
                    { value: "", label: t("channels.checkinMethodDefault") },
                    { value: "POST", label: "POST" },
                    { value: "GET", label: "GET" },
                  ]}
                />
              </Field>
            </div>
          ) : null}
          {manageCheckin && target.kind !== "overview" ? (
            <label className="check checkin-task-toggle">
              <CheckboxControl
                aria-label={t("ops.checkin.enableTask")}
                disabled={busy}
                checked={checkinEnabledDraft}
                onChange={(event) => setCheckinEnabledDraft(event.target.checked)}
              />
              <span>{t("ops.checkin.enableTask")}</span>
            </label>
          ) : null}
          {manageCheckin ? (
            <Field
              label={t("channels.userID")}
              hint={t("channels.userIDHint")}
              required={checkinEnabledDraft && needUserID}
              error={userIDInvalid ? t("channels.userIDInvalid") : undefined}
            >
              <TextInput
                inputMode="numeric"
                value={userID}
                onChange={(event) => setUserID(event.target.value.trim())}
                placeholder={t("channels.userIDPlaceholder")}
                disabled={busy}
              />
            </Field>
          ) : null}
          {save.isError ? <ErrorState error={save.error} /> : null}
        </div>
      )}
    </Dialog>
  );
}

/** 根据站点协议选择默认签到接口，允许操作员按部署版本覆盖。 */
function defaultCheckinPathFor(typeHint: string): string {
  switch (typeHint.trim().toLowerCase()) {
    case "external-checkin":
      return "/api/checkin/spin";
    case "sub2api":
      return "/api/v1/redeem/checkin/status";
    default:
      return "/api/user/checkin";
  }
}

/** 签到路径只允许站点内的绝对路径，避免覆盖站点域名或 URL 参数。 */
function isValidCheckinPath(path: string): boolean {
  return path.startsWith("/") && !/[\\?#%]/.test(path) && !path.split("/").includes("..");
}

/** 将默认路径作为“无覆盖”保存，避免以后默认值更新后被旧值钉死。 */
function userCredMeta(metaJSON: string | undefined, path: string, defaultPath: string): string {
  return withCredentialMetaValue(
    metaJSON,
    "checkin_path",
    path && path !== defaultPath ? path : undefined,
  );
}
