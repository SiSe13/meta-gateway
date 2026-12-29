import type { Channel, FreeQuotaOffer, Site } from "../api/types";

const MIN_NAME_MATCH_LENGTH = 4;
const GENERIC_HOST_LABELS = new Set([
  "www",
  "api",
  "openapi",
  "gateway",
  "docs",
  "doc",
  "help",
  "support",
  "developers",
  "developer",
  "console",
  "platform",
  "activity",
  "wiki",
  "pages",
  "agent",
  "maas",
  "open",
  "cloud",
]);

export interface FreeQuotaConnections {
  sites: Site[];
  channels: Channel[];
  confidence: "exact" | "likely" | "none";
  reason?: string;
}

/**
 * 从第三方清单的验证时间文本中提取可比较的 UTC 毫秒值。
 * 来源会附加“北京时间；官方页面”等说明，因此只取开头日期时间。
 */
function verifiedAtScore(value: string): number | null {
  const match = value.trim().match(/^(\d{4})-(\d{2})-(\d{2})(?:[ T](\d{2}):(\d{2})(?::(\d{2}))?)?/);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4] ?? 0);
  const minute = Number(match[5] ?? 0);
  const second = Number(match[6] ?? 0);
  const score = Date.UTC(year, month - 1, day, hour, minute, second);
  if (!Number.isFinite(score)) return null;
  const date = new Date(score);
  if (
    date.getUTCFullYear() !== year ||
    date.getUTCMonth() !== month - 1 ||
    date.getUTCDate() !== day ||
    date.getUTCHours() !== hour ||
    date.getUTCMinutes() !== minute ||
    date.getUTCSeconds() !== second
  ) {
    return null;
  }
  return score;
}

/**
 * 按验证时间倒序排列清单；缺少或无法解析验证时间的条目保持在末尾。
 */
export function sortFreeQuotaOffers(offers: FreeQuotaOffer[]): FreeQuotaOffer[] {
  return offers
    .map((offer, position) => ({ offer, position, score: verifiedAtScore(offer.verified_at) }))
    .sort((left, right) => {
      if (left.score === null || right.score === null) {
        if (left.score === right.score) return left.position - right.position;
        return left.score === null ? 1 : -1;
      }
      if (left.score !== right.score) return right.score - left.score;
      return left.position - right.position;
    })
    .map(({ offer }) => offer);
}

/**
 * 把 URL 归一成可比较的主机名，忽略协议、端口、大小写和常见 www 前缀。
 */
function normalizedHost(value: string): string {
  if (!value.trim()) return "";
  try {
    const url = new URL(/^[a-z][a-z\d+.-]*:\/\//i.test(value) ? value : `https://${value}`);
    return url.hostname
      .toLocaleLowerCase()
      .replace(/^www\./, "")
      .replace(/\.$/, "");
  } catch {
    return "";
  }
}

/**
 * 去掉名称里的空白和标点，供完整名称或足够长的品牌名匹配。
 */
function normalizedName(value: string): string {
  return value
    .normalize("NFKC")
    .toLocaleLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, "");
}

/**
 * 提取地址里的品牌标签，作为站点自定义名称之外的补充匹配依据。
 */
function hostNameCandidates(value: string): string[] {
  return normalizedHost(value)
    .split(".")
    .filter((label) => label.length >= 3 && !GENERIC_HOST_LABELS.has(label));
}

/**
 * 只接受主机相同或明确的父子域关系，避免同一云厂商的不同产品互相误关联。
 */
function hostsMatch(left: string, right: string): boolean {
  if (!left || !right) return false;
  return left === right || left.endsWith(`.${right}`) || right.endsWith(`.${left}`);
}

/**
 * 名称只做完整匹配或足够长的包含匹配，短中文和通用缩写不参与。
 */
function namesMatch(candidate: string, actual: string): boolean {
  const normalizedCandidate = normalizedName(candidate);
  const normalizedActual = normalizedName(actual);
  if (!normalizedCandidate || !normalizedActual) return false;
  if (normalizedCandidate === normalizedActual) return true;
  return (
    Math.min(normalizedCandidate.length, normalizedActual.length) >= MIN_NAME_MATCH_LENGTH &&
    (normalizedCandidate.includes(normalizedActual) ||
      normalizedActual.includes(normalizedCandidate))
  );
}

/**
 * 判断一个站点或渠道是否与免费额度来源存在可解释的域名或名称关系。
 */
function connectionMatch(
  offer: FreeQuotaOffer,
  name: string,
  baseUrl: string,
): { matched: boolean; confidence?: "exact" | "likely"; reason?: string } {
  if (hostsMatch(normalizedHost(baseUrl), normalizedHost(offer.url))) {
    return { matched: true, confidence: "exact", reason: "domain" };
  }
  const hostNames = hostNameCandidates(baseUrl);
  const candidates = [offer.provider, offer.coverage_target];
  if (candidates.some((candidate) => namesMatch(candidate, name))) {
    return { matched: true, confidence: "likely", reason: "name" };
  }
  if (
    candidates.some((candidate) => hostNames.some((hostName) => namesMatch(candidate, hostName)))
  ) {
    return { matched: true, confidence: "likely", reason: "host" };
  }
  return { matched: false };
}

/**
 * 汇总某一项免费额度对应的已接入站点和渠道；关联只用于展示，不改变任何记录。
 */
export function matchFreeQuotaConnections(
  offer: FreeQuotaOffer,
  sites: Site[],
  channels: Channel[],
): FreeQuotaConnections {
  const sitesById = new Map(sites.map((site) => [site.id, site]));
  const matchedSiteIds = new Set<number>();
  const matchedChannelIds = new Set<number>();
  let matchedConfidence: "exact" | "likely" | "none" = "none";
  let matchedReason: string | undefined;
  const remember = (match: ReturnType<typeof connectionMatch>) => {
    if (!match.matched) return;
    if (match.confidence === "exact") {
      matchedConfidence = "exact";
      matchedReason = match.reason;
    } else if (matchedConfidence !== "exact") {
      matchedConfidence = "likely";
      matchedReason ??= match.reason;
    }
  };

  for (const site of sites) {
    const match = connectionMatch(offer, site.name, site.base_url);
    if (match.matched) {
      matchedSiteIds.add(site.id);
      remember(match);
    }
  }

  for (const channel of channels) {
    const siteId = channel.site_id;
    const matchesSite = siteId !== undefined && matchedSiteIds.has(siteId);
    const match = connectionMatch(offer, channel.name, channel.base_url);
    if (matchesSite || match.matched) {
      matchedChannelIds.add(channel.id);
      if (siteId !== undefined && sitesById.has(siteId)) matchedSiteIds.add(siteId);
      if (!matchesSite) remember(match);
    }
  }

  // 站点命中后，把该站点下的全部渠道也计入，便于页面显示完整连接数量。
  for (const channel of channels) {
    if (channel.site_id !== undefined && matchedSiteIds.has(channel.site_id)) {
      matchedChannelIds.add(channel.id);
    }
  }

  return {
    sites: sites.filter((site) => matchedSiteIds.has(site.id)),
    channels: channels.filter((channel) => matchedChannelIds.has(channel.id)),
    confidence: matchedConfidence,
    reason: matchedReason,
  };
}
