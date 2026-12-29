const { chromium } = require("playwright-core");

(async () => {
  const browser = await chromium.connectOverCDP("http://127.0.0.1:9223");
  const context = browser.contexts()[0];
  const page = await context.newPage();
  await page.setViewportSize({ width: 1440, height: 980 });
  await page.goto("http://127.0.0.1:4199/console/free-quota", { waitUntil: "domcontentloaded" });
  await page.bringToFront();
})();
