// Settings → Price shows Sourceful, a zone and a currency when nothing
// is stored. Save used to skip those selects, because they already
// looked selected, and the box kept price.provider empty through reboot.
//
// This drives the real settings shell and the real Price tab: open
// Settings, open Price, click Save.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const shell = readFileSync(new URL("../settings.js", import.meta.url), "utf8");
const priceTab = readFileSync(new URL("./tabs/price.js", import.meta.url), "utf8");

const IDS = [
  "settings-modal", "settings-btn", "settings-close",
  "settings-save", "settings-status", "settings-tabs", "settings-body",
  "restart-modal", "restart-reasons", "restart-later", "restart-now",
  "restart-progress", "restart-progress-text",
];

function stub(doc) {
  const classes = new Set();
  return {
    textContent: "", className: "", innerHTML: "", dataset: {}, style: {},
    handlers: {}, attributes: {}, isConnected: true, tabIndex: 0, tagName: "",
    classList: {
      add: (n) => classes.add(n), remove: (n) => classes.delete(n),
      contains: (n) => classes.has(n), toggle() {},
    },
    setAttribute(name, value) { this.attributes[name] = value; },
    focus() { doc.activeElement = this; },
    getClientRects() { return [{}]; },
    matches(sel) { return sel === ":disabled" && !!this.disabled; },
    contains() { return false; },
    addEventListener(type, fn) { this.handlers[type] = fn; },
    querySelector() { return null; },
    querySelectorAll: () => [],
    appendChild() {},
  };
}

function selectFrom(html) {
  const found = [];
  for (const match of String(html).matchAll(/<select\b([^>]*)>([\s\S]*?)<\/select>/g)) {
    const path = match[1].match(/data-path="([^"]+)"/);
    if (!path) continue;
    const options = [...match[2].matchAll(/<option\b([^>]*)>/g)];
    const chosen = options.find((o) => /\bselected\b/.test(o[1])) || options[0];
    const value = chosen ? (chosen[1].match(/value="([^"]*)"/) || [])[1] || "" : "";
    found.push({ type: "select-one", tagName: "SELECT", dataset: { path: path[1] }, value, defaultValue: undefined });
  }
  for (const match of String(html).matchAll(/<input\b([^>]*)>/g)) {
    const path = match[1].match(/data-path="([^"]+)"/);
    if (!path) continue;
    const type = (match[1].match(/type="([^"]*)"/) || [])[1] || "text";
    const value = (match[1].match(/value="([^"]*)"/) || [])[1] || "";
    found.push({ type, tagName: "INPUT", dataset: { path: path[1] }, value, defaultValue: value });
  }
  return found;
}

function boot(stored = {}) {
  const elements = {};
  const document = {
    getElementById: (id) => elements[id] || null,
    createElement: () => stub(document),
    body: { children: [] },
  };
  for (const id of IDS) elements[id] = stub(document);
  elements["settings-modal"].classList.add("hidden");
  elements["restart-modal"].classList.add("hidden");
  const dialog = stub(document);
  elements["restart-modal"].querySelector = () => dialog;
  document.body.children = [elements["settings-modal"], elements["restart-modal"]];

  const body = elements["settings-body"];
  let markup = "";
  let fields = [];
  Object.defineProperty(body, "innerHTML", {
    get() { return markup; },
    set(value) {
      markup = String(value);
      fields = selectFrom(markup);
    },
  });
  body.querySelectorAll = (selector) => {
    if (selector === "[data-path]") return fields;
    return [];
  };

  const requests = [];
  const sandbox = {
    window: { FTWSettings: { tabs: {} } },
    document,
    getComputedStyle: () => ({ visibility: "visible" }),
    alert() {},
    fetch(path, opts) {
      requests.push({ path, opts });
      if (path === "/api/config" && opts && opts.method === "POST") {
        const posted = JSON.parse(opts.body);
        const provider = posted.price && posted.price.provider;
        const on = !!provider && provider !== "none";
        return Promise.resolve({
          ok: true, status: 200, headers: { get: () => '"cfg-2"' },
          json: async () => ({
            status: "ok",
            restart_required: on,
            restart_reasons: on
              ? ["price.provider / zone / API key / base_url — spot-price client is constructed at startup"]
              : [],
          }),
        });
      }
      if (path === "/api/config") {
        return Promise.resolve({
          ok: true, status: 200, headers: { get: () => '"cfg-1"' },
          json: async () => ({ price: Object.assign({}, stored) }),
        });
      }
      return Promise.resolve({ ok: true, status: 200, headers: { get: () => null }, json: async () => ({}) });
    },
    setTimeout: () => 0,
    Date, JSON, Array, Object, String, console,
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(shell + "\n" + priceTab, sandbox);
  return { elements, requests };
}

const settled = () => new Promise((resolve) => setImmediate(resolve));

describe("Settings → Price save", () => {
  it("writes the Sourceful choice the form is already showing and restarts", async () => {
    const rig = boot();
    rig.elements["settings-btn"].handlers.click();
    await settled();
    rig.elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab: "price" } } });
    rig.elements["settings-save"].handlers.click();
    await settled();

    const post = rig.requests.find((r) => r.path === "/api/config" && r.opts && r.opts.method === "POST");
    const price = JSON.parse(post.opts.body).price;
    assert.equal(price.provider, "sourceful");
    assert.equal(price.zone, "SE3");
    assert.equal(price.currency, "SEK");
    assert.equal(price.provider === "", false);
    assert.ok(rig.requests.some((r) => r.path === "/api/restart" && r.opts && r.opts.method === "POST"));
    assert.match(rig.elements["settings-status"].textContent, /Restarting FTW/);
  });

  it("does not store the shown Price choice when another tab is saved", async () => {
    const rig = boot();
    rig.elements["settings-btn"].handlers.click();
    await settled();
    rig.elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab: "price" } } });
    rig.elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab: "control" } } });
    rig.elements["settings-save"].handlers.click();
    await settled();

    const post = rig.requests.find((r) => r.path === "/api/config" && r.opts && r.opts.method === "POST");
    const price = JSON.parse(post.opts.body).price || {};
    assert.equal(price.provider || "", "");
    assert.equal(rig.requests.some((r) => r.path === "/api/restart" && r.opts && r.opts.method === "POST"), false);
  });

  async function savePrice(stored, tab = "price") {
    const rig = boot(stored);
    rig.elements["settings-btn"].handlers.click();
    await settled();
    rig.elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab: "price" } } });
    if (tab !== "price") rig.elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab } } });
    rig.elements["settings-save"].handlers.click();
    await settled();
    const post = rig.requests.find((r) => r.path === "/api/config" && r.opts && r.opts.method === "POST");
    return post ? JSON.parse(post.opts.body).price || {} : null;
  }

  it("stores the 60 öre tariff an untouched Swedish form shows, at Save", async () => {
    const price = await savePrice({});
    assert.equal(price.grid_tariff_ore_kwh, 60);
  });

  it("does not store the shown tariff when another tab is saved", async () => {
    const price = await savePrice({}, "control");
    assert.equal(price === null || price.grid_tariff_ore_kwh === undefined, true);
  });

  it("leaves an unset tariff on a saved section alone, since Core drops a stored 0", async () => {
    const price = await savePrice({ provider: "sourceful", zone: "SE3", currency: "SEK" });
    assert.equal(price.grid_tariff_ore_kwh, undefined);
  });

  it("keeps a tariff the owner set", async () => {
    const price = await savePrice({ provider: "sourceful", zone: "SE3", currency: "SEK", grid_tariff_ore_kwh: 85 });
    assert.equal(price.grid_tariff_ore_kwh, 85);
  });

  it("suggests no tariff outside SEK", async () => {
    const price = await savePrice({ zone: "DE-LU", currency: "EUR" });
    assert.equal(price.grid_tariff_ore_kwh, undefined);
  });
});
