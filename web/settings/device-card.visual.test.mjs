// Drives the real Settings device card and the setup guide in headless
// Chrome, at a phone size and a desktop size. Skips when playwright-core
// is not installed; the wording is covered by device-card.test.mjs either way.
//
//   NODE_PATH=/tmp/pw/node_modules node --test web/settings/device-card.visual.test.mjs

import assert from "node:assert/strict";
import { createServer } from "node:http";
import { readFileSync, mkdirSync } from "node:fs";
import { extname, join, normalize } from "node:path";
import { after, before, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const webRoot = fileURLToPath(new URL("..", import.meta.url));
const shots = "/opt/cursor/artifacts";

let chromium = null;
try {
  const loaded = await import(process.env.PLAYWRIGHT_CORE || "playwright-core");
  chromium = loaded.chromium || (loaded.default && loaded.default.chromium) || null;
} catch {
  chromium = null;
}

const TYPES = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".mjs": "text/javascript; charset=utf-8",
  ".json": "application/json",
  ".woff2": "font/woff2",
};

const config = {
  site: { name: "My Home" },
  drivers: [{
    name: "solis",
    lua: "drivers/solis.lua",
    is_site_meter: false,
    observe_only: false,
    battery_capacity_wh: 15000,
    capabilities: { modbus: { host: "192.168.68.120", port: 502, unit_id: 1 } },
  }],
};

const catalog = {
  entries: [{
    id: "solis",
    name: "Solis hybrid inverter",
    manufacturer: "Ginlong Solis",
    path: "drivers/solis.lua",
    filename: "solis.lua",
    capabilities: ["meter", "pv", "battery"],
    protocols: ["modbus"],
    version: "1.2.0",
    source: "bundled",
  }],
};

const status = {
  drivers: {
    solis: { status: "ok", src_state: "live", meter_w: 1100, pv_w: 0, bat_w: -200, bat_soc: 0.09 },
  },
};

function listen() {
  const server = createServer((req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const path = url.pathname;
    if (path.startsWith("/api/")) {
      const body = path === "/api/config" ? config
        : path === "/api/status" ? status
        : path === "/api/drivers/catalog" ? catalog
        : path === "/api/auth/status" ? { lan_auth: false, sign_in: "open", configured: true }
        : path === "/api/prices/zones" ? { zones: [
            { country: "Sweden", code: "SE4", currency: "SEK", name: "SE4 — Malmö" }] }
        : {};
      res.writeHead(200, { "content-type": "application/json", etag: '"cfg"' });
      res.end(JSON.stringify(body));
      return;
    }
    const clean = path === "/" ? "/index.html" : path === "/setup" ? "/setup.html" : path;
    const file = normalize(join(webRoot, clean));
    if (!file.startsWith(webRoot)) {
      res.writeHead(403); res.end(); return;
    }
    try {
      const data = readFileSync(file);
      res.writeHead(200, { "content-type": TYPES[extname(file)] || "application/octet-stream" });
      res.end(data);
    } catch {
      res.writeHead(404); res.end("missing " + path);
    }
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => resolve(server));
  });
}

async function overlaps(page, rootSelector) {
  return page.locator(rootSelector).evaluate((root) => {
    const nodes = [...root.querySelectorAll("strong, span, p, button, label, h2, h3, legend, summary, a")]
      .filter((el) => {
        const r = el.getBoundingClientRect();
        const s = getComputedStyle(el);
        if (el.closest("details") && !el.closest("details").open && !el.closest("summary")) return false;
        return r.width > 2 && r.height > 2 && s.visibility !== "hidden" && s.display !== "none" &&
          (el.checkVisibility ? el.checkVisibility() : true);
      });
    const hits = [];
    for (let i = 0; i < nodes.length; i++) {
      for (let j = i + 1; j < nodes.length; j++) {
        const a = nodes[i], b = nodes[j];
        if (a.contains(b) || b.contains(a)) continue;
        const ra = a.getBoundingClientRect(), rb = b.getBoundingClientRect();
        const ix = Math.min(ra.right, rb.right) - Math.max(ra.left, rb.left);
        const iy = Math.min(ra.bottom, rb.bottom) - Math.max(ra.top, rb.top);
        if (ix > 6 && iy > 6) {
          hits.push([(a.innerText || a.textContent || "").trim().slice(0, 48),
            (b.innerText || b.textContent || "").trim().slice(0, 48)]);
        }
      }
    }
    return hits;
  });
}

async function overflow(page) {
  return page.evaluate(() => ({
    page: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    modal: (() => {
      const el = document.querySelector("#settings-modal .modal-content") || document.querySelector(".wizard");
      if (!el) return 0;
      return el.scrollWidth - el.clientWidth;
    })(),
  }));
}

describe("settings and setup on a phone and a desktop", { skip: chromium ? false : "playwright-core is not installed" }, () => {
  let server, browser, base;

  before(async () => {
    mkdirSync(shots, { recursive: true });
    server = await listen();
    base = "http://127.0.0.1:" + server.address().port;
    browser = await chromium.launch({
      executablePath: process.env.CHROME || "/usr/local/bin/google-chrome",
      args: ["--no-sandbox", "--disable-dev-shm-usage"],
    });
  });

  after(async () => {
    if (browser) await browser.close();
    if (server) await new Promise((resolve) => server.close(resolve));
  });

  for (const viewport of [
    { name: "mobile", width: 390, height: 844 },
    { name: "desktop", width: 1280, height: 800 },
  ]) {
    it("device card and settings tabs at " + viewport.name, async () => {
      const page = await browser.newPage({ viewport, deviceScaleFactor: 2, colorScheme: "dark" });
      const errors = [];
      page.on("pageerror", (err) => errors.push(String(err)));
      await page.goto(base + "/", { waitUntil: "domcontentloaded" });
      if (viewport.name === "mobile") await page.click("#mobile-menu-btn");
      await page.click("#settings-btn");
      await page.waitForSelector("#settings-modal:not(.hidden)");
      await page.click('#settings-tabs button[data-tab="devices"]');
      await page.waitForSelector(".device-display-name");
      await page.waitForFunction(() => {
        const pill = document.querySelector(".device-status-pill");
        return pill && /Connected/.test(pill.textContent);
      });

      const settingsTitle = await page.locator("#settings-modal h2").boundingBox();
      assert.ok(settingsTitle.y >= 12, "Settings title is clipped at y=" + settingsTitle.y);
      const title = await page.locator(".device-display-name").innerText();
      assert.equal(title, "Solis hybrid inverter");
      const pill = await page.locator(".device-status-pill").innerText();
      assert.match(pill, /Connected · reading grid, solar & battery · 9%/);
      assert.match(await page.locator(".device-item").innerText(), /Measures house grid power/);
      assert.equal(await page.locator('[data-path="drivers.0.capabilities.modbus.host"]').inputValue(), "192.168.68.120");
      assert.equal(await page.locator('[data-path="drivers.0.capabilities.modbus.port"]').inputValue(), "502");
      const face = await page.locator(".device-item").innerText();
      assert.doesNotMatch(face, /lua ·|Driver file|Modbus TCP|Observe only|Site meter/);
      assert.match(await page.locator("#device-meter-callout").innerText(), /No grid meter selected/);

      const tabBox = await page.locator("#settings-tabs").boundingBox();
      if (viewport.name === "mobile") {
        assert.ok(tabBox.height < 64, "settings tabs are one row, got height " + tabBox.height);
      }
      const removed = await page.locator(".btn-remove").boundingBox();
      assert.ok(removed.height >= 44, "Remove is a thumb target, got " + removed.height);

      const over = await overflow(page);
      assert.ok(over.page <= 1, "page overflows by " + over.page);
      assert.ok(over.modal <= 1, "settings modal overflows by " + over.modal);
      const hits = await overlaps(page, ".device-item");
      assert.deepEqual(hits, [], "overlapping text: " + JSON.stringify(hits));
      const tabHits = await overlaps(page, "#settings-tabs");
      assert.deepEqual(tabHits, [], "overlapping tabs: " + JSON.stringify(tabHits));

      await page.screenshot({ path: join(shots, "settings-nav-" + viewport.name + ".png"), fullPage: false });
      await page.locator(".device-item").scrollIntoViewIfNeeded();
      await page.screenshot({ path: join(shots, "settings-devices-" + viewport.name + ".png"), fullPage: false });

      await page.locator(".device-advanced summary").first().click();
      await page.waitForFunction(() => /lua · modbus/.test(document.body.innerText));
      const advancedHits = await overlaps(page, ".device-item");
      assert.deepEqual(advancedHits, [], "overlapping advanced text: " + JSON.stringify(advancedHits));
      await page.screenshot({ path: join(shots, "settings-devices-advanced-" + viewport.name + ".png") });

      await page.click("#device-meter-use");
      await page.waitForFunction(() => document.querySelector("#device-meter-callout").hidden);
      assert.equal(await page.locator('.device-meter-choice input').isChecked(), true);

      assert.deepEqual(errors.filter((e) => !/ResizeObserver|maplibre|Failed to fetch|ftw-update/.test(e)), []);
      await page.close();
    });
  }

  for (const viewport of [
    { name: "mobile", width: 390, height: 844 },
    { name: "desktop", width: 1280, height: 800 },
  ]) {
    it("system restart control at " + viewport.name, async () => {
      const page = await browser.newPage({ viewport, deviceScaleFactor: 2, colorScheme: "dark" });
      await page.goto(base + "/", { waitUntil: "domcontentloaded" });
      if (viewport.width < 720) await page.click("#mobile-menu-btn");
      await page.click("#settings-btn");
      await page.waitForSelector("#settings-modal:not(.hidden)");
      await page.click('#settings-tabs button[data-tab="system"]');
      const restart = page.locator("#sys-restart");
      await restart.waitFor();
      assert.equal(await restart.innerText(), "Restart FTW");
      const box = await restart.boundingBox();
      assert.ok(box.height >= 44, "Restart is a thumb target, got " + box.height);
      await restart.scrollIntoViewIfNeeded();
      await page.screenshot({ path: join(shots, "settings-system-" + viewport.name + ".png") });
      await page.close();
    });
  }

  it("setup review hides an empty Home Assistant broker", async () => {
    const page = await browser.newPage({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, colorScheme: "dark" });
    await page.goto(base + "/setup?step=2", { waitUntil: "domcontentloaded" });
    await page.fill("#fuse-amps", "16");
    await page.locator("#step-2 button.btn-primary").click();
    await page.waitForSelector("#catalog-search");
    await page.screenshot({ path: join(shots, "setup-devices-mobile.png") });
    await page.click("#devices-next");
    await page.locator("#step-4 button.btn-primary").click();
    await page.waitForSelector("#review-content");
    const review = await page.locator("#review-content").innerText();
    assert.doesNotMatch(review, /1883|Home Assistant/);
    assert.match(await page.locator("#setup-progress-label").innerText(), /Step 5 of 5/);
    const over = await overflow(page);
    assert.ok(over.page <= 1, "setup overflows by " + over.page);
    const hits = await overlaps(page, ".wizard");
    assert.deepEqual(hits, [], "overlapping setup text: " + JSON.stringify(hits));
    await page.screenshot({ path: join(shots, "setup-review-mobile.png"), fullPage: true });

    await page.close();

    const desk = await browser.newPage({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 2, colorScheme: "dark" });
    await desk.goto(base + "/setup?step=5", { waitUntil: "domcontentloaded" });
    await desk.screenshot({ path: join(shots, "setup-review-desktop.png"), fullPage: true });
    await desk.close();
  });
});
