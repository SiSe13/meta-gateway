import { useEffect, useMemo, useState } from "react";
import { Image as ImageIcon, MessageSquare } from "lucide-react";
import { api } from "../api/client";
import { Page, Tabs } from "../components/ui";
import { useI18n } from "../i18n";
import { useSession } from "../session";
import { accountRequest } from "../team/transport";
import { adminRunner, memberRunner, type WorkbenchRunner } from "./workbench/runner";
import ImageStudio from "./workbench/ImageStudio";
import Playground from "./workbench/Playground";

/**
 * The workbench: generate an image, hold a conversation.
 *
 * The two roles run different machines behind the same page (see
 * workbench/runner.ts): staff probe through /admin/try/* with the deployment
 * bearer, a member probes with one of their own tokens through the real /v1, so
 * their quota, billing and request log behave exactly as they will for their own
 * code. What they see is identical, which is the point — an earlier split had a
 * second, simpler workbench for members, and the same page then looked like two
 * different products.
 *
 * The model capability registry used to be a third tab here; it is catalog data
 * rather than a thing you run, so it now lives behind the Models page's tools
 * menu (`CapabilityRegistryDialog`) next to the model list it describes.
 */
type TabValue = "images" | "text";

// Web Crypto 不可用时也保持令牌作用域稳定，指纹只用于分隔本地缓存。
function fallbackTokenFingerprint(value: string): string {
  let left = 0x811c9dc5;
  let right = 0x9e3779b9;
  for (let index = 0; index < value.length; index++) {
    const code = value.charCodeAt(index);
    left = Math.imul(left ^ code, 0x01000193);
    right = Math.imul(right ^ code, 0x85ebca6b);
  }
  return `${(left >>> 0).toString(16)}${(right >>> 0).toString(16)}`;
}

// 管理员原始令牌没有公开账号 ID，因此用摘要作为本地存储命名空间。
async function bearerScope(token: string): Promise<string> {
  try {
    const digest = await globalThis.crypto.subtle.digest(
      "SHA-256",
      new TextEncoder().encode(token),
    );
    const fingerprint = Array.from(new Uint8Array(digest), (byte) =>
      byte.toString(16).padStart(2, "0"),
    ).join("");
    return `bearer:${fingerprint}`;
  } catch {
    // Web Crypto can be unavailable in embedded webviews; never store the
    // credential itself as a storage key.
    return `bearer:${fallbackTokenFingerprint(token)}`;
  }
}

// 身份服务不可用时使用一次性空间，避免回退到其他账号的缓存。
function temporaryScope(): string {
  const nonce = globalThis.crypto?.randomUUID?.() ?? Math.random().toString(36).slice(2);
  return `temporary:${Date.now().toString(36)}:${nonce}`;
}

export default function Workbench() {
  const { client, role, token } = useSession();
  const { t } = useI18n();
  const [tab, setTab] = useState<TabValue>("images");
  const sessionMarker = `${role ?? "token"}:${token ?? ""}`;
  const [resolvedIdentity, setResolvedIdentity] = useState<{
    marker: string;
    scope: string;
  } | null>(null);
  const scope = resolvedIdentity?.marker === sessionMarker ? resolvedIdentity.scope : null;

  useEffect(() => {
    let active = true;
    setResolvedIdentity(null);
    if (!token && role === null) return;

    void (async () => {
      let identityScope = "";
      if (role !== null) {
        try {
          const account = await accountRequest<{ user?: { id?: number } }>("/me");
          const userID = account.user?.id;
          if (typeof userID === "number" && Number.isSafeInteger(userID) && userID > 0) {
            identityScope = `team-user:${userID}`;
          }
        } catch {
          // An unavailable identity lookup must not expose another account's
          // history; a temporary scope keeps this visit usable without resume.
        }
      } else if (token) {
        identityScope = await bearerScope(token);
      }
      if (active) {
        setResolvedIdentity({
          marker: sessionMarker,
          scope: identityScope || temporaryScope(),
        });
      }
    })();

    return () => {
      active = false;
    };
  }, [role, sessionMarker, token]);

  // Built once per session, not per render: the member runner caches the key it
  // remembered from the catalogue and the plaintext tokens it revealed, and a
  // fresh instance every render threw both away — the probe then reported "no
  // usable token" the moment anything re-rendered between catalogue and send.
  const runner: WorkbenchRunner = useMemo(
    () => (client && role !== "member" ? adminRunner(api(client), t) : memberRunner()),
    [client, role, t],
  );
  return (
    <Page title={t("workbench.title")} description={t("workbench.desc")}>
      <Tabs
        items={[
          { value: "images", label: t("workbench.tabImages"), icon: <ImageIcon size={13} /> },
          { value: "text", label: t("workbench.tabText"), icon: <MessageSquare size={13} /> },
        ]}
        active={tab}
        onChange={(value) => setTab(value as TabValue)}
      />
      {scope ? (
        <>
          <div hidden={tab !== "images"}>
            <ImageStudio
              key={`images:${scope}`}
              active={tab === "images"}
              runner={runner}
              scope={scope}
            />
          </div>
          <div hidden={tab !== "text"}>
            <Playground
              key={`text:${scope}`}
              active={tab === "text"}
              runner={runner}
              scope={scope}
            />
          </div>
        </>
      ) : (
        <div aria-busy="true" />
      )}
    </Page>
  );
}
