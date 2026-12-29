import { describe, expect, it } from "vitest";
import { checkinNeedsPlatformUserID, siteSupportsCheckin } from "./helpers";

describe("site check-in platform rules", () => {
  it.each(["new-api", "NewAPI", "anyrouter", "super_api", "rixapi", "wong-gongyi"])(
    "requires a platform user id for New-API family site %s",
    (platform) => {
      expect(siteSupportsCheckin(platform)).toBe(true);
      expect(checkinNeedsPlatformUserID(platform)).toBe(true);
    },
  );

  it.each(["one-api", "oneapi", "sub2api", "modelscope", "external-checkin"])(
    "supports check-in without a platform user id for %s",
    (platform) => {
      expect(siteSupportsCheckin(platform)).toBe(true);
      expect(checkinNeedsPlatformUserID(platform)).toBe(false);
    },
  );

  it.each(["openai-compatible", "custom", "unknown", ""])(
    "does not offer check-in credentials for %s",
    (platform) => {
      expect(siteSupportsCheckin(platform)).toBe(false);
      expect(checkinNeedsPlatformUserID(platform)).toBe(false);
    },
  );
});
