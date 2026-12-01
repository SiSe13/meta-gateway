import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { I18nProvider } from "../../i18n";
import type { UpdateCheckStatus } from "../../api/types";
import type { ThemeChromeProps } from "../types";
import { MetapiChrome } from "./Chrome";

const update: UpdateCheckStatus = {
  enabled: true,
  current: "v1.0.0",
  latest: "v1.1.0",
  has_update: true,
  release_url: "",
};

function renderChrome(updateInfo?: UpdateCheckStatus) {
  const props: ThemeChromeProps = {
    navigation: null,
    topNavigation: [],
    activeTopNavigation: "",
    showAdminAccount: true,
    showMemberAccount: false,
    onOpenAdminAccount: () => {},
    onOpenPasswordDialog: () => {},
    appearanceHiddenNav: [],
    sections: [],
    version: "v1.0.0",
    theme: "light",
    onThemeChange: () => {},
    onDisconnect: () => {},
    health: { healthy: 0, total: 0, loading: false },
    tone: "idle",
    update: updateInfo,
    collapsed: false,
    onCollapse: () => {},
    onOpenNav: () => {},
    onSelectTopNavigation: () => {},
  };

  return render(
    <I18nProvider>
      <MemoryRouter>
        <MetapiChrome {...props} />
      </MemoryRouter>
    </I18nProvider>,
  );
}

describe("console update notice", () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem("meta-gateway.locale", "zh-CN");
  });
  afterEach(cleanup);

  it("hides the update notice when no update is available", () => {
    renderChrome();

    expect(document.querySelector(".console-update")).toBeNull();
  });

  it("shows the available version in the update notice", () => {
    localStorage.setItem(
      "meta-gateway.topbar-items",
      `{"controls":{"update":false,"theme":true,"language":true},"hiddenNav":[]}`,
    );
    renderChrome(update);

    expect(screen.getByRole("button", { name: "发现新版本 v1.1.0" })).toBeInTheDocument();
  });
});
