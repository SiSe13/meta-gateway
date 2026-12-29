const { chromium } = require("playwright-core");

(async () => {
  const browser = await chromium.connectOverCDP("http://127.0.0.1:9223");
  const context = browser.contexts()[0];
  await context.addInitScript(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem("balbo.admin-token", "preview-admin-token");
    localStorage.setItem("balbo.locale", "zh-CN");
    localStorage.setItem("mg.setup-wizard.done", "1");
    localStorage.setItem("balbo.guided-tour.done", "1");
    localStorage.setItem(
      "balbo.ui",
      JSON.stringify({
        theme: "light",
        palette: "default",
        background: "paper",
        cardStyle: "raised",
        density: "standard",
      }),
    );
  });
  const page = await context.newPage();
  await page.setViewportSize({ width: 1440, height: 980 });
  await page.goto("http://127.0.0.1:4199/console/free-quota", { waitUntil: "networkidle" });
  await page.getByText("免费额度情报").waitFor();
  await page.keyboard.press("Escape");
  await page.waitForTimeout(250);
  const skip = page.getByRole("button", { name: "跳过向导" });
  if (await skip.isVisible()) {
    await skip.click();
    await page.waitForTimeout(250);
  }
  await page.screenshot({ path: "freequota-desktop.png", fullPage: true });
  console.log(
    JSON.stringify(
      await page.evaluate(() => {
        const q = (selector) => {
          const el = document.querySelector(selector);
          if (!el) return null;
          const r = el.getBoundingClientRect();
          return { x: r.x, y: r.y, width: r.width, height: r.height, text: el.textContent.trim().slice(0, 80) };
        };
        return {
          title: q(".free-quota-page h1"),
          filter: q(".free-quota-filter-surface"),
          search: q(".free-quota-search"),
          select: q(".free-quota-filter-controls .searchable-select"),
          refresh: q(".free-quota-refresh"),
          meta: q(".free-quota-toolbar-meta"),
          overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
        };
      }),
      null,
      2,
    ),
  );
  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({ path: "freequota-mobile.png", fullPage: true });
  console.log(
    JSON.stringify(
      await page.evaluate(() => {
        const q = (selector) => {
          const el = document.querySelector(selector);
          if (!el) return null;
          const r = el.getBoundingClientRect();
          return { x: r.x, y: r.y, width: r.width, height: r.height };
        };
        return {
          title: q(".free-quota-page h1"),
          filter: q(".free-quota-filter-surface"),
          search: q(".free-quota-search"),
          refresh: q(".free-quota-refresh"),
          overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
        };
      }),
      null,
      2,
    ),
  );
  await browser.close();
})();
