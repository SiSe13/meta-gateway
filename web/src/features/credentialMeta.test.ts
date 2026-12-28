import { describe, expect, it } from "vitest";
import { checkinCredentialReady } from "./credentialMeta";

describe("checkinCredentialReady", () => {
  it("requires a bearer access token for Sub2API", () => {
    expect(
      checkinCredentialReady("sub2api", {
        kind: "access_token",
        has_secret: true,
        auth_mode: "access_token",
      }),
    ).toBe(true);
    expect(
      checkinCredentialReady("Sub2API", {
        kind: "session",
        has_cookie: true,
        auth_mode: "cookie",
      }),
    ).toBe(false);
  });

  it("accepts legacy auth mode casing used by imported credentials", () => {
    expect(
      checkinCredentialReady("sub2api", {
        kind: "access_token",
        has_secret: true,
        auth_mode: "ACCESS_TOKEN",
      }),
    ).toBe(true);
  });

  it("keeps cookie credentials for New-API family sites", () => {
    expect(
      checkinCredentialReady("new-api", {
        kind: "session",
        has_cookie: true,
        auth_mode: "cookie",
      }),
    ).toBe(true);
  });
});
