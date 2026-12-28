/** Shared credential meta parsing (name / group / upstream_token_id / platform_user_id). */
export function parseCredentialMeta(metaJSON?: string): {
  name?: string;
  group?: string;
  upstream_token_id?: number;
  platform_user_id?: number;
  checkin_path?: string;
  checkin_method?: string;
  /** Raw parsed object, for callers that must round-trip unknown keys. */
  raw?: Record<string, unknown>;
} {
  if (!metaJSON?.trim()) return {};
  try {
    const parsed = JSON.parse(metaJSON) as Record<string, unknown>;
    const name = typeof parsed.name === "string" ? parsed.name : undefined;
    const group =
      typeof parsed.group === "string"
        ? parsed.group
        : typeof parsed.Group === "string"
          ? parsed.Group
          : undefined;
    const upstream =
      typeof parsed.upstream_token_id === "number" ? parsed.upstream_token_id : undefined;
    const checkinPath = typeof parsed.checkin_path === "string" ? parsed.checkin_path : undefined;
    const checkinMethod =
      typeof parsed.checkin_method === "string" ? parsed.checkin_method : undefined;
    return {
      name,
      group,
      upstream_token_id: upstream,
      platform_user_id: positiveInt(parsed.platform_user_id),
      checkin_path: checkinPath,
      checkin_method: checkinMethod,
      raw: parsed,
    };
  } catch {
    return {};
  }
}

/** 判断一条凭据是否满足当前站点签到协议所需的认证材料；这是表单预判，最终仍以服务端状态为准。 */
export function checkinCredentialReady(
  typeHint: string,
  credential?: {
    kind?: string;
    has_secret?: boolean;
    has_cookie?: boolean;
    auth_mode?: string;
  },
): boolean {
  if (!credential) return false;
  const type = (typeHint || "").trim().toLowerCase();
  if (type === "sub2api") {
    const authMode = (credential.auth_mode || "").trim().toLowerCase();
    return (
      credential.kind === "access_token" &&
      Boolean(credential.has_secret) &&
      (!authMode || authMode === "access_token")
    );
  }
  return Boolean(credential.has_secret || credential.has_cookie);
}

/** positiveInt coerces a number or a numeric string ("1544") to a positive int. */
function positiveInt(value: unknown): number | undefined {
  const parsed =
    typeof value === "number"
      ? value
      : typeof value === "string" && value.trim() !== ""
        ? Number(value.trim())
        : Number.NaN;
  return Number.isInteger(parsed) && parsed > 0 ? parsed : undefined;
}

/**
 * withCredentialMetaValue merges one key into an existing credential meta
 * document, preserving every other key verbatim.
 *
 * Store-owned keys (`checkin_path` / `checkin_method` / `headers` / `checkin_body`
 * for external check-in, `name` / `group` / `upstream_token_id` for API keys) must
 * survive a frontend round-trip, so the whole object is carried rather than
 * rebuilt.
 * `undefined` removes the key; removing the last key yields `"{}"` (an empty
 * object) rather than `""`, because the admin API treats an empty meta_json as
 * "field not supplied" and would otherwise ignore the removal.
 *
 * An unparsable existing document is discarded in favour of the single key:
 * writing a user id must not be blocked by legacy garbage.
 */
export function withCredentialMetaValue(
  metaJSON: string | undefined,
  key: string,
  value: number | string | undefined,
): string {
  const existing = parseCredentialMeta(metaJSON).raw ?? {};
  const next: Record<string, unknown> = { ...existing };
  if (value === undefined) delete next[key];
  else next[key] = value;
  return JSON.stringify(next);
}
