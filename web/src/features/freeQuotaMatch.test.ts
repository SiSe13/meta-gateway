import { describe, expect, it } from "vitest";
import type { Channel, FreeQuotaOffer, Site } from "../api/types";
import { matchFreeQuotaConnections, sortFreeQuotaOffers } from "./freeQuotaMatch";

const offer: FreeQuotaOffer = {
  index: 1,
  section: "每日福利",
  title: "示例每日额度",
  provider: "Example Cloud",
  amount: "10 元",
  how: "",
  usable_for: "",
  threshold: "",
  expiry: "",
  deadline: "",
  verified_at: "",
  url: "https://www.example.com/pricing",
  coverage: "quota_or_free_api",
  coverage_target: "无独立签到动作",
};

function site(overrides: Partial<Site>): Site {
  return {
    id: 1,
    name: "示例站点",
    base_url: "https://example.com/v1",
    platform: "openai-compatible",
    status: "enabled",
    created_at: "2026-12-28T00:00:00Z",
    updated_at: "2026-12-28T00:00:00Z",
    probe_source_enabled: false,
    ...overrides,
  };
}

function channel(overrides: Partial<Channel>): Channel {
  return {
    id: 1,
    site_id: 1,
    name: "示例渠道",
    base_url: "https://example.com/v1",
    models_csv: "",
    group_name: "default",
    priority: 0,
    weight: 1,
    status: "enabled",
    created_at: "2026-12-28T00:00:00Z",
    updated_at: "2026-12-28T00:00:00Z",
    ...overrides,
  };
}

describe("free quota connections", () => {
  it("matches explicit subdomains and includes all channels under the site", () => {
    const result = matchFreeQuotaConnections(
      offer,
      [site({ name: "Example API", base_url: "https://api.example.com/v1" })],
      [
        channel({ id: 1 }),
        channel({ id: 2, name: "Second account", base_url: "https://api.example.com/v2" }),
        channel({ id: 3, site_id: 2, name: "Unrelated", base_url: "https://other.test/v1" }),
      ],
    );

    expect(result.sites.map((item) => item.id)).toEqual([1]);
    expect(result.channels.map((item) => item.id)).toEqual([1, 2]);
    expect(result.confidence).toBe("exact");
  });

  it("does not link unrelated sibling products on a shared cloud domain", () => {
    const productOffer = {
      ...offer,
      provider: "Different Product",
      url: "https://www.offer.example.com/pricing",
    };
    const result = matchFreeQuotaConnections(
      productOffer,
      [site({ name: "Other service", base_url: "https://docs.example.com" })],
      [channel({ name: "Other channel", base_url: "https://support.example.com" })],
    );

    expect(result.sites).toEqual([]);
    expect(result.channels).toEqual([]);
  });

  it("matches a provider brand in the site host even when the site name is customized", () => {
    const result = matchFreeQuotaConnections(
      offer,
      [site({ name: "国内主线路", base_url: "https://api.example.net/v1" })],
      [],
    );

    expect(result.sites.map((item) => item.id)).toEqual([1]);
  });

  it("allows a long provider name to match a descriptive site or channel name", () => {
    const namedOffer = { ...offer, provider: "Example Cloud", coverage_target: "Example-Daily" };
    const result = matchFreeQuotaConnections(
      namedOffer,
      [site({ name: "Example Cloud 主站", base_url: "https://unrelated.test" })],
      [channel({ site_id: undefined, name: "Example Cloud 备用", base_url: "https://other.test" })],
    );

    expect(result.sites.map((item) => item.name)).toEqual(["Example Cloud 主站"]);
    expect(result.channels.map((item) => item.name)).toEqual(["Example Cloud 备用"]);
    expect(result.confidence).toBe("likely");
  });
});

describe("free quota verification ordering", () => {
  it("orders annotated verification times newest first and keeps missing values last", () => {
    const offers = [
      { ...offer, index: 1, title: "old", verified_at: "2026-11-24 12:04（北京时间）；官方页面" },
      { ...offer, index: 2, title: "missing", verified_at: "" },
      { ...offer, index: 3, title: "new", verified_at: "2026-11-26 22:08（北京时间）；官方页面" },
      { ...offer, index: 4, title: "invalid", verified_at: "未知" },
      { ...offer, index: 5, title: "same-old", verified_at: "2026-11-24 12:04" },
    ];

    expect(sortFreeQuotaOffers(offers).map((item) => item.title)).toEqual([
      "new",
      "old",
      "same-old",
      "missing",
      "invalid",
    ]);
  });
});
