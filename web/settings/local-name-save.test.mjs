// Settings → Devices lets an owner type a device's address into a plain
// field, and a .local name is offered there ("zap.local"). Core uses its own
// answer for such a name only for a driver that has
// capabilities.allow_unverified_local; a box's system resolver knows no
// .local name, so a device saved by name alone was never reached.
//
// This drives the real settings shell with the real device flow, and a
// Devices tab that draws only the address fields: open Settings, open
// Devices, press Save.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const source = ["../settings.js", "../driver-control.js", "../device-flow.js"]
  .map((file) => readFileSync(new URL(file, import.meta.url), "utf8")).join("\n");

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

// The inputs of the markup a tab drew, as the shell reads them at Save.
function inputsOf(html) {
  return [...String(html).matchAll(/<input\b([^>]*)>/g)].map((match) => {
    const path = match[1].match(/data-path="([^"]+)"/)[1];
    const value = (match[1].match(/value="([^"]*)"/) || [])[1] || "";
    return { type: "text", tagName: "INPUT", dataset: { path }, value, defaultValue: value };
  });
}

function boot(stored) {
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
    set(value) { markup = String(value); fields = inputsOf(markup); },
  });
  body.querySelectorAll = (selector) => (selector === "[data-path]" ? fields : []);

  const requests = [];
  const sandbox = {
    document,
    getComputedStyle: () => ({ visibility: "visible" }),
    alert() {},
    fetch(path, opts) {
      requests.push({ path, opts });
      const json = path === "/api/config" && !(opts && opts.method === "POST")
        ? JSON.parse(JSON.stringify(stored)) : { status: "ok" };
      return Promise.resolve({ ok: true, status: 200, headers: { get: () => '"cfg-1"' }, json: async () => json });
    },
    setTimeout: () => 0,
    Date, JSON, Array, Object, String, console,
  };
  sandbox.window = sandbox;
  sandbox.globalThis = sandbox;
  sandbox.FTWSettings = { tabs: {} };
  vm.createContext(sandbox);
  vm.runInContext(source, sandbox);
  // The Devices tab, as far as an address goes: one field for each driver.
  sandbox.FTWSettings.tabs.devices = {
    render: (ctx) => (ctx.config.drivers || []).map((driver, i) =>
      '<input type="text" data-path="drivers.' + i + '.capabilities.modbus.host" value="' + driver.capabilities.modbus.host + '">').join(""),
  };
  return {
    elements, requests,
    field: (i) => fields[i],
    async open(tab) {
      elements["settings-btn"].handlers.click();
      await settled();
      elements["settings-tabs"].handlers.click({ target: { tagName: "BUTTON", dataset: { tab } } });
    },
    async save() {
      elements["settings-save"].handlers.click();
      await settled();
      const post = requests.find((r) => r.path === "/api/config" && r.opts && r.opts.method === "POST");
      return post ? JSON.parse(post.opts.body).drivers : null;
    },
  };
}

const settled = () => new Promise((resolve) => setImmediate(resolve));
const modbus = (name, host, more = {}) => ({ name, lua: "drivers/" + name + ".lua", capabilities: { modbus: { host, port: 502, unit_id: 1 }, ...more } });

describe("Settings → Devices save, with a .local name", () => {
  it("lets FTW find each device that is given by its .local name, and only those", async () => {
    const rig = boot({ drivers: [modbus("inverter", "inverter.local"), modbus("meter", "192.168.1.30")] });
    await rig.open("devices");
    const [inverter, meter] = await rig.save();
    assert.equal(inverter.capabilities.modbus.host, "inverter.local");
    assert.equal(inverter.capabilities.allow_unverified_local, true);
    assert.equal("allow_unverified_local" in meter.capabilities, false);
  });

  it("does so for a name the owner has just typed", async () => {
    const rig = boot({ drivers: [modbus("inverter", "192.168.1.20")] });
    await rig.open("devices");
    rig.field(0).value = "inverter.local";
    const [inverter] = await rig.save();
    assert.equal(inverter.capabilities.modbus.host, "inverter.local");
    assert.equal(inverter.capabilities.allow_unverified_local, true);
  });

  it("leaves a permission the driver already has when its name becomes an address", async () => {
    const rig = boot({ drivers: [modbus("inverter", "inverter.local", { allow_unverified_local: true })] });
    await rig.open("devices");
    rig.field(0).value = "192.168.1.20";
    const [inverter] = await rig.save();
    assert.equal(inverter.capabilities.modbus.host, "192.168.1.20");
    assert.equal(inverter.capabilities.allow_unverified_local, true);
  });

  it("changes nothing about how a device is found when another tab is saved", async () => {
    const rig = boot({ drivers: [modbus("inverter", "inverter.local")] });
    await rig.open("control");
    const [inverter] = await rig.save();
    assert.equal("allow_unverified_local" in inverter.capabilities, false);
  });
});
