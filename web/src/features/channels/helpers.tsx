import type { ChannelOverview, ModelSyncMode } from "../../api/types";
import { type SelectOption } from "../../components/SearchableSelect";
import { CONNECTION_TYPE_OPTIONS } from "../../connectionTypes";
import { channelReadiness } from "../channelHealth";

export const TYPE_OPTIONS: SelectOption[] = [
  ...CONNECTION_TYPE_OPTIONS.map((option) => ({
    value: option.value,
    label: option.label,
    labelKey: `channels.type.${option.value}`,
    group: option.group,
  })),
  { value: "__custom__", label: "Custom…", labelKey: "channels.type.custom", group: "other" },
];

export const TYPE_GROUPS = ["core", "cn", "intl", "relay", "other"];

/**
 * Which user-account credential fields a channel type can make use of.
 * "token" = 仅用户 Access Token（Sub2API），"both" = 用户 Access Token +
 * 用户 Cookie（New-API-family 凭据），
 * "cookie" = cookie-only (generic external check-in sites), "none" = the type
 * has no user-account system (plain OpenAI-compatible relays, official
 * provider APIs, unsupported families) — the fields would be dead weight.
 */
export type UserAuthFields = "token" | "both" | "cookie" | "none";

const TOKEN_ONLY_USER_AUTH_TYPES = new Set(["sub2api", "modelscope"]);
const COOKIE_ONLY_USER_AUTH_TYPES = new Set(["external-checkin"]);

// 与后端 adapters.SiteProfileFor 保持一致：只有 New-API 家族且不是 one-api 的
// 签到适配器会发送 New-Api-User；新增凭据时不能因为站点还没有凭据就漏填。
const NEW_API_FAMILY_TYPES = new Set([
  "new-api",
  "anyrouter",
  "veloera",
  "done-hub",
  "one-hub",
  "v-api",
  "voapi",
  "super-api",
  "rix-api",
  "neo-api",
  "wong-gongyi",
]);
const CHECKIN_PLATFORM_TYPES = new Set([
  ...NEW_API_FAMILY_TYPES,
  "one-api",
  "sub2api",
  "modelscope",
  "external-checkin",
]);

/** Type ids the picker offers by name. Anything else is hand-typed. */
const KNOWN_CHANNEL_TYPES = new Set(CONNECTION_TYPE_OPTIONS.map((option) => option.value));

/**
 * True when the operator is wiring an endpoint on their own terms — the
 * literal "custom" type, or an id the picker does not know (typed in the
 * free-text row). Only these types open the endpoint/field mapping panel from
 * scratch: for everything else the mapping is a protocol contract that ships
 * with the provider (backend `proxy.ProviderProfile`), not a form to fill in.
 */
export function isCustomChannelType(typeHint: string): boolean {
  const key = (typeHint || "").trim().toLowerCase();
  if (!key) return false;
  if (key === "custom") return true;
  return !KNOWN_CHANNEL_TYPES.has(key);
}

const NO_USER_AUTH_TYPES = new Set([
  // Plain OpenAI-compatible relays and official provider APIs.
  "openai-compatible",
  "anthropic",
  "gemini",
  "deepseek",
  "moonshot",
  "zhipu",
  "qwen",
  "doubao",
  "siliconflow",
  "minimax",
  "stepfun",
  "lingyiwanwu",
  "baichuan",
  "spark",
  "hunyuan",
  "qianfan",
  "modelbest",
  "openrouter",
  "groq",
  "xai",
  "mistral",
  "perplexity",
  "typesafe",
  // Site families with no server-side account adapter.
  "octopus",
  "axonhub",
  "claude-code-hub",
]);

export function userAuthFieldsFor(typeHint: string): UserAuthFields {
  const key = (typeHint || "").trim().toLowerCase();
  if (!key) return "both";
  if (TOKEN_ONLY_USER_AUTH_TYPES.has(key)) return "token";
  if (COOKIE_ONLY_USER_AUTH_TYPES.has(key)) return "cookie";
  if (NO_USER_AUTH_TYPES.has(key)) return "none";
  // New-API-family brands and unknown/custom brands: the backend defaults
  // unknown families to the New-API profile, so keep the fields available.
  return "both";
}

/** 只对带有签到适配器的站点平台开放「新增签到凭据」入口。 */
export function siteSupportsCheckin(platform: string): boolean {
  const key = canonicalCheckinPlatform(platform);
  return CHECKIN_PLATFORM_TYPES.has(key) || NEW_API_FAMILY_TYPES.has(key);
}

/** 与后端 checkinCredentialView.NeedsPlatformID 使用相同的平台判定。 */
export function checkinNeedsPlatformUserID(platform: string): boolean {
  const key = canonicalCheckinPlatform(platform);
  return NEW_API_FAMILY_TYPES.has(key);
}

function canonicalCheckinPlatform(platform: string): string {
  const key = (platform || "").trim().toLowerCase().replaceAll("_", "-");
  switch (key) {
    case "newapi":
      return "new-api";
    case "oneapi":
      return "one-api";
    case "superapi":
      return "super-api";
    case "rixapi":
      return "rix-api";
    default:
      return key;
  }
}

export /** Value shown in secret inputs when a credential is stored; keeping it means "don't change". */
const SECRET_MASK = "••••••••••";

export type ConnectionHealthFilter = "all" | "ready" | "attention" | "missing_key";

export function isMissingAPIKey(overview: ChannelOverview) {
  return !overview.has_api_key;
}

export type CreateConnectionInput = {
  name: string;
  base_url: string;
  secret: string;
  additionalSecrets?: string[];
  type_hint: string;
  group_name?: string;
  /** Empty/undefined = inherit the Admin-configured default. */
  model_sync_mode?: ModelSyncMode;
  /** The models this channel serves. Omitted when the dialog never fetched a
   *  list, which is different from "fetched and picked none". */
  models_csv?: string;
  /** 新站点的默认并发和用户修改过的高级设置。 */
  advanced?: ConnectionAdvancedPatch;
};

export type ConnectionAdvancedPatch = {
  priority?: number;
  weight?: number;
  max_reasoning_effort?: string;
  max_concurrent?: number;
  non_stream_timeout_seconds?: number;
  stream_policy?: "" | "force_stream" | "force_non_stream";
  proxy_url?: string;
  call_policy?: "" | "allow_probe" | "real_calls_only";
};

export function normalizeBase(url: string) {
  return url.trim().replace(/\/+$/, "");
}

export function needsVerify(overview: ChannelOverview) {
  return channelReadiness(overview) === "unverified" || overview.model_count === 0;
}

export function capabilityFlags(overview: ChannelOverview) {
  const hasUser = Boolean(overview.has_user_credential);
  const hasPlatformUserID = Boolean(overview.has_platform_user_id);
  const hasAPIKey = Boolean(overview.has_api_key);
  const modelsReady = overview.model_count > 0;
  const checkinScheduled = Boolean(overview.checkin_enabled);
  // Site-family capabilities gate account management and check-in independently.
  const checkinSupported = Boolean(overview.checkin_supported);
  const accountSupported = Boolean(overview.account_supported);
  const financeSupported = Boolean(overview.finance_supported ?? overview.account_supported);
  const requiresUserID = overview.checkin_needs_user_id ?? checkinSupported;
  const checkinReady = hasUser && (!requiresUserID || hasPlatformUserID) && checkinSupported;
  const checkinNeedsUserID = hasUser && !hasPlatformUserID && requiresUserID;
  return {
    hasUser,
    hasPlatformUserID,
    hasAPIKey,
    checkinSupported,
    accountSupported,
    financeSupported,
    /** Token + user id present; manual check-in is fully prepared. */
    checkinCapable: checkinReady,
    checkinReady,
    checkinNeedsUserID,
    /** Scheduled check-in is enabled on a user credential. */
    checkinScheduled: checkinScheduled && checkinReady,
    /** User token exists but schedule is off. */
    checkinOff: checkinReady && !checkinScheduled,
    /** No user token at all — cannot check in. */
    noUserToken: !hasUser,
    missingAPIKey: !hasAPIKey,
    /** An access token is stored, was checked, and that check failed — the token itself is the problem. */
    tokenProblem:
      hasUser &&
      Boolean(overview.last_account_probe_at) &&
      overview.last_account_probe_ok === false,
    modelsReady,
    needsKeyForRelay: !hasAPIKey,
  };
}

/**
 * The type picker's "Custom…" marker mapped onto the id the gateway understands.
 *
 * The picker's sentinel (`__custom__`) is a UI concept — it means "none of the
 * listed families, I am wiring this endpoint on my own terms". The backend's id
 * for exactly that is `custom`: it is in `OpenAICompatibleBrands()` and
 * `CanonicalType()` maps it to the OpenAI-compatible passthrough, which is the
 * honest default for an unknown protocol family (the endpoint/field mapping is
 * what bends it into shape). Saving the sentinel instead would leave the channel
 * resolving to no adapter at all.
 */
export function normalizeTypeChoice(value: string): string {
  return value === "__custom__" ? "custom" : value;
}
