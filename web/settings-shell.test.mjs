import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

// The settings shell owns save, and render() runs only when a tab is opened or
// switched to. So a tab that shows what the BOX says about itself — rather
// than what the form holds — keeps showing the pre-save answer unless the
// shell calls it back. The fleet ping tab is the one that does, and the line
// it prints is a claim about whether anything is being sent.
//
// settings.js is a plain IIFE over a handful of elements, so it loads under a
// small DOM shim and this test drives the real save handler.

const source = readFileSync(new URL("./settings.js", import.meta.url), "utf8");

const ELEMENT_IDS = [
  "settings-modal", "settings-btn", "settings-close",
  "settings-save", "settings-status", "settings-tabs", "settings-body",
];

function stubElement(ownerDocument = {}) {
  const classes = new Set();
  return {
    textContent: "",
    className: "",
    innerHTML: "",
    dataset: {},
    style: {},
    handlers: {},
    attributes: {},
    isConnected: true,
    tabIndex: 0,
    classList: {
      add: name => classes.add(name), remove: name => classes.delete(name),
      contains: name => classes.has(name), toggle() {},
    },
    setAttribute(name, value) { this.attributes[name] = value; },
    focus() { ownerDocument.activeElement = this; },
    getClientRects() { return this.hidden ? [] : [{}]; },
    matches(selector) { return selector === ":disabled" && !!this.disabled; },
    contains(el) {
      for (; el; el = el.parentElement) if (el === this) return true;
      return false;
    },
    addEventListener(type, fn) { this.handlers[type] = fn; },
    querySelectorAll: () => [],
    appendChild() {},
  };
}

function loadShell(saveResponse, ok = true) {
  const elements = {};
  const document = {
    getElementById: id => elements[id] || null,
    createElement: () => stubElement(document),
  };
  for (const id of ELEMENT_IDS) elements[id] = stubElement(document);
  elements["settings-modal"].classList.add("hidden");

  const requests = [];
  const responses = {};
  const alerts = [];
  const timers = [];
  const sandbox = {
    window: { FTWSettings: { tabs: {} } },
    document,
    getComputedStyle: element => ({ visibility: element.visibility || "visible" }),
    alert: message => alerts.push(message),
    fetch(path, opts) {
      requests.push({ path, opts });
      if (typeof responses[path] === "function") return responses[path](opts);
      return Promise.resolve({ ok, status: ok ? 200 : 400, headers: { get: () => '"config-7"' }, json: () => Promise.resolve(responses[path] ?? saveResponse) });
    },
    // The shell only uses timers to clear the "Saved" status and to poll after
    // a restart; neither is what these tests are about.
    setTimeout: fn => { timers.push(fn); return timers.length; },
    Date, JSON, Array, Object, String, console,
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(source, sandbox);
  return { elements, document, requests, responses, alerts, timers, tabs: sandbox.window.FTWSettings.tabs, settings: sandbox.window.FTWSettings,
    loadTab: file => vm.runInContext(readFileSync(new URL(file, import.meta.url), "utf8"), sandbox) };
}

// One turn of the event loop, which is all the save chain needs to settle.
const settled = () => new Promise((resolve) => setImmediate(resolve));

describe("Settings dialog keyboard access", () => {
  async function open(rig, opener = rig.elements["settings-btn"]) {
    opener.focus();
    rig.elements["settings-btn"].handlers.click();
    await settled();
  }

  function key(rig, name, properties = {}) {
    const event = { key: name, preventDefault() { this.defaultPrevented = true; },
      stopPropagation() { this.stopped = true; }, ...properties };
    rig.elements["settings-modal"].handlers.keydown?.(event);
    return event;
  }

  it("focuses the dialog after loading and Escape returns to the actual opener", async () => {
    const rig = loadShell({});
    const more = stubElement(rig.document);
    more.focus();
    rig.elements["settings-btn"].handlers.click();
    assert.equal(rig.document.activeElement, more, "loading does not focus the hidden dialog");
    stubElement(rig.document).focus();
    await settled();
    assert.equal(rig.document.activeElement, rig.elements["settings-close"]);
    assert.deepEqual(rig.elements["settings-modal"].attributes,
      { role: "dialog", "aria-modal": "true", "aria-label": "Settings" });
    const event = key(rig, "Escape");
    assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), true);
    assert.equal(rig.document.activeElement, more, "More delegates a click to the hidden header button");
    assert.ok(event.defaultPrevented && event.stopped);
  });

  it("returns focus after close or backdrop click and keeps inside clicks open", async () => {
    const rig = loadShell({});
    const modal = rig.elements["settings-modal"];
    await open(rig);
    modal.handlers.click({ target: rig.elements["settings-body"] });
    assert.equal(modal.classList.contains("hidden"), false);
    rig.elements["settings-close"].handlers.click();
    assert.equal(rig.document.activeElement, rig.elements["settings-btn"]);
    const nextOpener = stubElement(rig.document);
    await open(rig, nextOpener);
    modal.handlers.click({ target: modal });
    assert.equal(modal.classList.contains("hidden"), true);
    assert.equal(rig.document.activeElement, nextOpener);
  });

  it("wraps Tab in both directions and skips hidden, disabled and untabbable controls", async () => {
    const rig = loadShell({});
    const first = rig.elements["settings-close"], last = stubElement(rig.document);
    const unavailable = [{ hidden: true }, { disabled: true }, { tabIndex: -1 }, { visibility: "hidden" }]
      .map(properties => Object.assign(stubElement(rig.document), properties));
    rig.elements["settings-modal"].querySelectorAll = () => [first, last, ...unavailable];
    await open(rig);
    assert.ok(key(rig, "Tab", { shiftKey: true }).defaultPrevented);
    assert.equal(rig.document.activeElement, last);
    assert.ok(key(rig, "Tab").defaultPrevented);
    assert.equal(rig.document.activeElement, first);
    assert.equal(key(rig, "Tab").defaultPrevented, undefined, "ordinary Tab stays native");
    assert.equal(key(rig, "Enter").defaultPrevented, undefined);
  });

  it("leaves a handled Escape alone and stops handling keys when closed", async () => {
    const rig = loadShell({});
    await open(rig);
    key(rig, "Escape", { defaultPrevented: true });
    assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), false);
    rig.elements["settings-close"].handlers.click();
    assert.equal(key(rig, "Tab").defaultPrevented, undefined);
  });

  it("uses summaries of closed details and includes their controls after opening", async () => {
    const rig = loadShell({}), modal = rig.elements["settings-modal"], first = rig.elements["settings-close"];
    const summary = stubElement(rig.document), innerSummary = stubElement(rig.document), field = stubElement(rig.document);
    const details = { tagName: "DETAILS", open: false, parentElement: modal, querySelector: () => summary };
    const nested = { tagName: "DETAILS", open: false, parentElement: details, querySelector: () => innerSummary };
    summary.parentElement = details;
    summary.contains = el => el === summary;
    innerSummary.parentElement = nested;
    innerSummary.contains = el => el === innerSummary;
    field.parentElement = details;
    modal.querySelectorAll = () => [first, summary, innerSummary, field];
    await open(rig);
    key(rig, "Tab", { shiftKey: true });
    assert.equal(rig.document.activeElement, summary);
    key(rig, "Tab");
    assert.equal(rig.document.activeElement, first);
    details.open = true;
    key(rig, "Tab", { shiftKey: true });
    assert.equal(rig.document.activeElement, field, "recompute controls on each keypress");
    key(rig, "Tab");
    assert.equal(rig.document.activeElement, first);
  });

  it("does not focus an opener that was removed or hidden", async () => {
    for (const properties of [{ isConnected: false }, { hidden: true }]) {
      const rig = loadShell({}), opener = stubElement(rig.document);
      await open(rig, opener);
      Object.assign(opener, properties);
      key(rig, "Escape");
      assert.notEqual(rig.document.activeElement, opener);
      assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), true);
    }
  });

  it("keeps focus in Settings when an in-tab action replaces its own button", async () => {
    const rig = loadShell({}), body = rig.elements["settings-body"], button = stubElement(rig.document);
    const selectedTab = stubElement(rig.document);
    body.parentElement = selectedTab.parentElement = rig.elements["settings-modal"];
    button.parentElement = body;
    let context;
    rig.tabs.control = { render: ctx => { context = ctx; return ""; } };
    rig.tabs.devices = { render: () => "" };
    rig.elements["settings-tabs"].querySelector = () => selectedTab;
    Object.defineProperty(body, "innerHTML", { set() {
      if (body.contains(rig.document.activeElement)) rig.document.activeElement = null;
    } });
    await open(rig);
    button.focus();
    context.navigateTab("devices");
    assert.equal(rig.document.activeElement, selectedTab);
    rig.tabs.devices.after = () => button.focus();
    button.focus();
    context.renderTab("devices");
    assert.equal(rig.document.activeElement, button, "keep explicit focus from the new tab's hook");
  });

  async function restartShell(extra) {
    const rig = loadShell(Object.assign({ restart_required: true }, extra));
    for (const id of ["restart-modal", "restart-reasons", "restart-later", "restart-now", "restart-progress", "restart-progress-text"])
      rig.elements[id] = stubElement(rig.document);
    rig.elements["restart-modal"].classList.add("hidden");
    const dialog = stubElement(rig.document), background = stubElement(rig.document), alreadyInert = stubElement(rig.document);
    alreadyInert.inert = true;
    rig.elements["restart-modal"].querySelector = () => dialog;
    rig.document.body = { children: [rig.elements["settings-modal"], background, alreadyInert, rig.elements["restart-modal"]] };
    await open(rig);
    rig.elements["settings-save"].focus();
    rig.elements["settings-save"].handlers.click();
    await settled();
    return { ...rig, dialog, background, alreadyInert };
  }

  function restartKey(rig, name, properties = {}) {
    const event = { key: name, preventDefault() { this.defaultPrevented = true; },
      stopPropagation() { this.stopped = true; }, ...properties };
    rig.elements["restart-modal"].onkeydown?.(event);
    return event;
  }

  it("restarts by itself when the saved price needs a new planner", async () => {
    const rig = await restartShell({
      restart_reasons: ["price.provider / zone / API key / base_url — spot-price client is constructed at startup"],
    });
    assert.match(rig.elements["settings-status"].textContent, /Restarting FTW/);
    assert.doesNotMatch(rig.elements["settings-status"].textContent, /Saved ✓/);
    assert.equal(rig.elements["restart-modal"].classList.contains("hidden"), false);
    assert.equal(rig.elements["restart-progress"].classList.contains("hidden"), false);
    assert.ok(rig.requests.some((request) => request.path === "/api/restart" && request.opts && request.opts.method === "POST"));
  });

  it("hands focus to Restart later and returns it to Save when that dialog closes", async () => {
    const rig = await restartShell();
    assert.match(rig.elements["settings-status"].textContent, /Restart FTW to apply it/);
    assert.doesNotMatch(rig.elements["settings-status"].textContent, /Saved ✓/);
    assert.equal(rig.document.activeElement, rig.elements["restart-later"]);
    rig.elements["restart-later"].onclick();
    assert.equal(rig.document.activeElement, rig.elements["settings-save"]);
    assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), false);
    assert.equal(rig.requests.some(request => request.path === "/api/restart"), false);
  });

  it("keeps the restart prompt modal and wraps focus until Escape chooses Later", async () => {
    const rig = await restartShell();
    assert.equal(rig.dialog.attributes.role, "dialog");
    assert.equal(rig.dialog.attributes["aria-modal"], "true");
    assert.equal(rig.dialog.attributes["aria-label"], "Restart required");
    assert.equal(rig.background.inert, true);
    assert.equal(rig.elements["settings-modal"].inert, true);
    assert.notEqual(rig.elements["restart-modal"].inert, true);
    rig.elements["settings-save"].handlers.click();
    await settled();
    assert.equal(rig.document.activeElement, rig.elements["restart-later"]);
    for (const shiftKey of [false, true]) {
      assert.ok(restartKey(rig, "Tab", { shiftKey }).defaultPrevented);
      assert.equal(rig.document.activeElement, rig.elements["restart-now"]);
      restartKey(rig, "Tab", { shiftKey });
      assert.equal(rig.document.activeElement, rig.elements["restart-later"]);
    }
    restartKey(rig, "Escape", { defaultPrevented: true });
    assert.equal(rig.elements["restart-modal"].classList.contains("hidden"), false);
    assert.ok(restartKey(rig, "Escape").stopped);
    assert.equal(rig.elements["restart-modal"].classList.contains("hidden"), true);
    assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), false);
    assert.equal(rig.document.activeElement, rig.elements["settings-save"]);
    assert.equal(rig.background.inert, false);
    assert.equal(rig.elements["settings-modal"].inert, false);
    assert.equal(rig.alreadyInert.inert, true, "leave pre-existing inert state alone");
    assert.equal(rig.elements["restart-modal"].onkeydown, null);
  });

  it("keeps pending restart focus in the prompt and permits Later after a failure", async () => {
    const rig = await restartShell();
    let finish;
    rig.responses["/api/restart"] = () => new Promise(resolve => { finish = resolve; });
    rig.elements["restart-now"].onclick();
    assert.equal(rig.document.activeElement, rig.dialog);
    assert.equal(rig.elements["restart-later"].disabled, true);
    assert.equal(rig.elements["restart-now"].disabled, true);
    assert.equal(rig.elements["restart-progress"].classList.contains("hidden"), false);
    rig.elements["settings-save"].handlers.click();
    await settled();
    assert.equal(rig.elements["restart-later"].disabled, true, "a late save response must not unlock the pending prompt");
    assert.equal(rig.document.activeElement, rig.dialog);
    for (const shiftKey of [false, true]) {
      assert.ok(restartKey(rig, "Tab", { shiftKey }).defaultPrevented);
      assert.equal(rig.document.activeElement, rig.dialog);
    }
    restartKey(rig, "Escape");
    rig.elements["restart-later"].onclick();
    assert.equal(rig.elements["restart-modal"].classList.contains("hidden"), false);
    assert.equal(rig.background.inert, true);
    finish({ ok: false, status: 500, json: async () => ({ error: "offline" }) });
    await settled();
    assert.deepEqual(rig.alerts, ["Restart failed: offline"]);
    assert.equal(rig.document.activeElement, rig.elements["restart-later"]);
    assert.equal(rig.elements["restart-progress"].classList.contains("hidden"), true);
    restartKey(rig, "Escape");
    assert.equal(rig.document.activeElement, rig.elements["settings-save"]);
    assert.equal(rig.background.inert, false);
    assert.equal(rig.requests.filter(request => request.path === "/api/restart").length, 1);
  });
});

async function formShell(original = { site: { name: "Home" }, planner: { enabled: true }, hidden: { keep: 17 } }) {
  const rig = loadShell(structuredClone(original));
  const field = (path, type, value) => Object.assign(stubElement(), { dataset: { path }, type, value });
  const fields = {
    min: field("planner.soc_min", "number", "0.1"),
    max: field("planner.soc_max", "number", "0.95"),
    engine: field("planner.engine", "select-one", ""),
    checkbox: Object.assign(stubElement(), { dataset: { checkboxPath: "optional.enabled" }, checked: false }),
    name: field("site.name", "text", "Home"),
  };
  let visible = [], context;
  rig.elements["settings-body"].querySelectorAll = selector => visible.filter(input =>
    selector === "[data-path]" ? input.dataset.path : selector === "[data-checkbox-path]" && input.dataset.checkboxPath);
  rig.tabs.control = { render: ctx => { context = ctx; visible = [fields.name]; return ""; } };
  rig.tabs.planner = { render: () => { visible = [fields.min, fields.max, fields.engine, fields.checkbox]; return ""; } };
  rig.elements["settings-btn"].handlers.click();
  await settled();
  return { ...rig, original, fields, context, addField: input => visible.push(input), saved: () => JSON.parse(rig.requests.filter(r => r.opts?.method === "POST").at(-1).opts.body) };
}

describe("unchanged settings fields", () => {
  for (const visitPlanner of [false, true]) {
    it("preserves absent values on save, visit Planner=" + visitPlanner, async () => {
      const rig = await formShell();
      if (visitPlanner) rig.context.navigateTab("planner");
      await rig.context.saveConfig();
      assert.deepEqual(rig.saved(), rig.original);
      assert.equal(rig.requests.at(-1).opts.headers["If-Match"], '"config-7"');
    });
  }

  it("keeps Planner defaults absent after visiting it and saving another tab", async () => {
    const rig = await formShell();
    rig.context.navigateTab("planner");
    rig.context.navigateTab("control");
    rig.fields.name.value = "New name";
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved(), { ...rig.original, site: { name: "New name" } });
  });

  it("saves explicit number, select and checkbox edits and a later return to the rendered value", async () => {
    const rig = await formShell();
    rig.context.navigateTab("planner");
    rig.fields.max.value = "0.8";
    rig.fields.engine.value = "core";
    rig.fields.checkbox.checked = true;
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved().planner, { enabled: true, soc_max: 0.8, engine: "core" });
    assert.deepEqual(rig.saved().optional, { enabled: true });
    rig.fields.max.value = "0.95";
    await rig.context.saveConfig();
    assert.equal(rig.saved().planner.soc_max, 0.95);
  });

  // A blank Max SoC saved as 0 became a 0 % charge ceiling in Core.
  it("saves a cleared number as unset, not 0", async () => {
    const rig = await formShell({ site: { name: "Home" }, batteries: { pixii: { soc_max: 0, max_charge_w: 7.5 } } });
    const number = (path, value, unitScale) => Object.assign(stubElement(), {
      dataset: unitScale ? { path, unitScale } : { path }, type: "number", defaultValue: value, value });
    const max = number("batteries.pixii.soc_max", "0");
    const charge = number("batteries.pixii.max_charge_w", "7.5", "1000");
    rig.addField(max);
    rig.addField(charge);
    max.value = "";
    charge.value = "";
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved().batteries, { pixii: { soc_max: null, max_charge_w: null } });
  });

  // A car's target is typed in percent and stored as Core's 0–1.
  it("saves a percent field as a clean fraction", async () => {
    const rig = await formShell({ site: { name: "Home" }, vehicles: [{ id: "leaf", target_soc: 0.8 }] });
    const target = Object.assign(stubElement(), {
      dataset: { path: "vehicles.0.target_soc", unitScale: "0.01" }, type: "number", defaultValue: "80", value: "80" });
    rig.addField(target);
    await rig.context.saveConfig();
    assert.equal(rig.saved().vehicles[0].target_soc, 0.8, "untouched keeps what is stored");
    target.value = "57";
    await rig.context.saveConfig();
    assert.equal(rig.saved().vehicles[0].target_soc, 0.57);
  });

  // Core stores a charge level as 0–1; the owner reads and types percent.
  it("shows a percent field as percent and saves it as a fraction", async () => {
    const rig = await formShell({ site: { name: "Home" }, batteries: { pixii: { soc_max: 0.95, soc_min: 0.29 } } });
    const html = rig.context.field("Max charge (%)", ["batteries", "pixii", "soc_max"], "percent", "");
    assert.match(html, /type="number"/);
    assert.match(html, /data-unit-scale="0\.01"/);
    assert.match(html, /value="95"/);
    assert.match(rig.context.field("Min", ["batteries", "pixii", "soc_min"], "percent", ""), /value="29"/);
    assert.match(rig.context.field("Unset", ["batteries", "pixii", "soc_min_off_grid"], "percent", ""), /value=""/);
    const max = Object.assign(stubElement(), {
      dataset: { path: "batteries.pixii.soc_max", unitScale: "0.01" }, type: "number", defaultValue: "95", value: "95" });
    rig.addField(max);
    await rig.context.saveConfig();
    assert.equal(rig.saved().batteries.pixii.soc_max, 0.95, "an untouched percent keeps what is stored");
    max.value = "57";
    await rig.context.saveConfig();
    assert.equal(rig.saved().batteries.pixii.soc_max, 0.57);
  });

  // A select shows the first option when the stored value is none of them,
  // and an unchanged save then never stores what the form showed (#1436).
  it("shows a select's default when the stored value is not an option", async () => {
    const rig = await formShell({ site: { name: "Home" }, weather: { provider: "", latitude: 55.9, longitude: 13.4 } });
    const html = rig.context.selectField("Provider", "weather.provider", ["met_no", "open_meteo", "none"], "none");
    assert.match(html, /<option value="none" selected>/);
    assert.doesNotMatch(html, /<option value="met_no" selected>/);
  });

  it("shows an option's words and keeps its stored value", async () => {
    const rig = await formShell({ site: { name: "Home" }, weather: { provider: "open_meteo" } });
    const html = rig.context.selectField("Provider", "weather.provider", [["met_no", "MET Norway"], ["open_meteo", "Open-Meteo"]], "met_no");
    assert.match(html, /<option value="open_meteo" selected>Open-Meteo<\/option>/);
    assert.match(html, /<option value="met_no">MET Norway<\/option>/);
  });

  it("names every price and weather provider in words", () => {
    for (const file of ["price.js", "weather.js"]) {
      const src = readFileSync(new URL("./settings/tabs/" + file, import.meta.url), "utf8");
      const call = src.match(/selectField\("Provider", "(?:price|weather)\.provider",\s*(\[[\s\S]*?\]\]),/);
      assert.ok(call, file + " lists its providers with words");
    }
  });

  it("preserves a late secret input until its value changes", async () => {
    const rig = await formShell();
    const secret = Object.assign(stubElement(), { dataset: { path: "device.secret" }, type: "password", defaultValue: "", value: "" });
    rig.addField(secret);
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved(), rig.original);
    secret.value = "local-test-value";
    await rig.context.saveConfig();
    assert.equal(rig.saved().device.secret, "local-test-value");
  });
});

// Run the real asynchronous Devices catalog callback. The shim parses the
// select it inserts; like HTMLSelectElement, it has no defaultValue property.
async function profileShell() {
  const original = { site: { name: "Home" }, drivers: [{ name: "GoodWe", lua: "drivers/goodwe.lua",
    capabilities: { modbus: { unit_id: 1 } }, config: {} }] };
  const rig = await formShell(original);
  rig.loadTab("./device-flow.js");
  rig.loadTab("./settings/tabs/devices.js");
  rig.responses["/api/drivers/catalog"] = { entries: [{ id: "goodwe", path: "drivers/goodwe.lua", version: "1.0.2" }] };
  const unit = Object.assign(stubElement(), { dataset: { path: "drivers.0.capabilities.modbus.unit_id" },
    type: "number", defaultValue: "1", value: "1" });
  rig.addField(unit);
  let select;
  const slot = {
    getAttribute: () => "0",
    set innerHTML(html) {
      const options = [...html.matchAll(/<option value="([^"]*)"([^>]*)>/g)]
        .map(([, value, attrs]) => ({ value, defaultSelected: /\bselected\b/.test(attrs) }));
      select = Object.assign(stubElement(), { type: "select-one", options,
        dataset: { path: html.match(/data-path="([^"]*)"/)[1] },
        value: (options.find(option => option.defaultSelected) || options[0]).value });
      rig.addField(select);
    },
    querySelector: () => select,
  };
  const body = rig.elements["settings-body"];
  const fields = body.querySelectorAll;
  body.querySelectorAll = selector => selector === ".drv-profile-slot" ? [slot] : fields(selector);
  body.querySelector = selector => selector === '[data-path="drivers.0.capabilities.modbus.unit_id"]' ? unit : null;
  rig.tabs.devices.after({ ...rig.context, escHtml: String, help: () => "" });
  assert.equal(select, undefined, "the catalog has not arrived during render");
  await settled();
  assert.equal("defaultValue" in select, false);
  return { ...rig, select, unit };
}

describe("late driver profile fields", () => {
  for (const switchTab of [false, true]) {
    it("keeps an untouched profile absent, switch tab=" + switchTab, async () => {
      const rig = await profileShell();
      if (switchTab) rig.context.navigateTab("control");
      await rig.context.saveConfig();
      assert.deepEqual(rig.saved(), rig.original);
    });
  }

  it("saves an explicit profile and its programmatic Unit ID, including a later return", async () => {
    const rig = await profileShell();
    for (const [profile, unitID] of [["gw8kn-et-hk3000", 247], ["community-v1", 1]]) {
      rig.select.value = profile;
      rig.select.handlers.change();
      assert.equal(rig.unit.value, String(unitID));
      await rig.context.saveConfig();
      assert.deepEqual(rig.saved().drivers[0], { ...rig.original.drivers[0],
        capabilities: { modbus: { unit_id: unitID } }, config: { profile } });
    }
  });
});

describe("opening Settings", () => {
  it("stays closed when the box answers the config request with an error", async () => {
    // The error body is not a config. Opening on it shows empty tabs, and a
    // Save would send that body back as the whole config.
    const rig = loadShell({ error: "internal error" }, false);
    rig.elements["settings-btn"].handlers.click();
    await settled();
    assert.equal(rig.elements["settings-modal"].classList.contains("hidden"), true);
    assert.deepEqual(rig.alerts, ["Could not open Settings: internal error"]);
  });
});

describe("the settings shell after a save", () => {
  it("keeps charger warnings visible after a successful save", async () => {
    const rig = loadShell({warnings: ["Missing charger connection: select a configured charger."]});
    rig.elements["settings-save"].handlers.click();
    await settled();
    const status = rig.elements["settings-status"];
    assert.match(status.textContent, /Saved.*Missing charger connection/);
    assert.equal(status.className, "settings-status warning");
    assert.equal(status.attributes.role, "alert");
    assert.equal(rig.timers.length, 0, "a warning must not disappear on a timer");
  });
  it("does not let an earlier success timer clear a later warning", async () => {
    const rig = loadShell({});
    rig.elements["settings-save"].handlers.click();
    await settled();
    rig.responses["/api/config"] = {warnings: ["Missing charger connection."]};
    rig.elements["settings-save"].handlers.click();
    await settled();
    rig.timers.forEach(fn => fn());
    assert.match(rig.elements["settings-status"].textContent, /Missing charger connection/);
  });
  it("calls the tab back so it can ask the box again", async () => {
    const { elements, tabs } = loadShell({ restart_required: false, restart_reasons: [] });
    let called = 0;
    // "control" is the tab the shell opens on.
    tabs.control = { render: () => "", afterSave: () => { called += 1; } };

    elements["settings-save"].handlers.click();
    await settled();

    assert.equal(called, 1, "the tab was never told the save landed");
  });

  it("survives a tab that has no post-save hook", async () => {
    const { elements, tabs, requests } = loadShell({ restart_required: false, restart_reasons: [] });
    tabs.control = { render: () => "" };

    elements["settings-save"].handlers.click();
    await settled();

    assert.equal(requests.length, 1);
    assert.equal(requests[0].path, "/api/config");
  });

  it("does not call the hook when the save was rejected", async () => {
    // Refreshing after a rejected save would put the box's unchanged answer
    // under a "Save failed" banner, which reads as though it went through.
    const { elements, tabs } = loadShell({ error: "validation: nope" }, false);
    let called = 0;
    tabs.control = { render: () => "", afterSave: () => { called += 1; } };

    elements["settings-save"].handlers.click();
    await settled();

    assert.equal(called, 0, "a rejected save told the tab it landed");
  });
});


describe("charger setup navigation and saves", () => {
  it("keeps the selected tab, hides global Save only there and still exposes explicit saves", async () => {
    const { elements, requests, tabs } = loadShell({ drivers: [], loadpoints: [] });
    let context;
    tabs.control = { render: ctx => { context = ctx; return ''; } };
    tabs.loadpoints = { render: ctx => { context = ctx; return ''; } };
    elements['settings-btn'].handlers.click();
    await settled();
    context.navigateTab('loadpoints');
    assert.equal(elements['settings-save'].hidden, true);
    assert.equal(elements['settings-save'].style.display, 'none');
    await context.saveConfig();
    assert.equal(requests.filter(r => r.opts?.method === 'POST').length, 1);
    context.navigateTab('control');
    assert.equal(elements['settings-save'].hidden, false);
  });

  it("sends the revision of the Chargers tab's own write with the next Save", async () => {
    // The Chargers tab writes the config itself, and each accepted write moves
    // the revision. A Save that still names the opening revision gets 409.
    const rig = loadShell({ loadpoints: [] });
    let context;
    rig.tabs.control = { render: ctx => { context = ctx; return ''; } };
    rig.elements['settings-btn'].handlers.click();
    await settled();
    rig.responses['/api/config'] = () => Promise.resolve({ ok: true, status: 200,
      headers: { get: () => '"config-8"' }, json: () => Promise.resolve({ loadpoints: [] }) });
    await context.apiFetch('/api/config', { method: 'POST', headers: { 'If-Match': '"config-7"' }, body: '{}' });
    await context.saveConfig();
    assert.equal(rig.requests.at(-1).opts.headers['If-Match'], '"config-8"');
  });

  it("keeps its own revision when a charger write built on someone else's change", async () => {
    // The charger write started from config-8, which this dialog never read.
    // Naming the result, config-9, would let Save undo the other change.
    const rig = loadShell({ loadpoints: [] });
    let context;
    rig.tabs.control = { render: ctx => { context = ctx; return ''; } };
    rig.elements['settings-btn'].handlers.click();
    await settled();
    rig.responses['/api/config'] = () => Promise.resolve({ ok: true, status: 200,
      headers: { get: () => '"config-9"' }, json: () => Promise.resolve({ loadpoints: [] }) });
    await context.apiFetch('/api/config', { method: 'POST', headers: { 'If-Match': '"config-8"' }, body: '{}' });
    await context.saveConfig();
    assert.equal(rig.requests.at(-1).opts.headers['If-Match'], '"config-7"');
  });
});

async function electricalShell(fuse) {
  const original = { site: { name: 'Home' }, fuse, hidden: { keep: 17 } };
  const rig = loadShell(structuredClone(original));
  rig.loadTab('./settings/tabs/control.js');
  const fields = {};
  for (const [key, fallback] of Object.entries({ phases: 3, voltage: 230, max_amps: 16, safety_margin_a: 0 })) {
    fields[key] = Object.assign(stubElement(), {
      dataset: { path: 'fuse.' + key }, type: 'number', value: String(fuse[key] ?? fallback),
    });
  }
  const connection = stubElement(), advanced = stubElement(), summary = stubElement();
  const body = rig.elements['settings-body'];
  body.querySelectorAll = selector => selector === '[data-path]' ? Object.values(fields) : [];
  body.querySelector = selector => ({ '#fuse-connection': connection, '#fuse-advanced': advanced,
    '#fuse-summary': summary })[selector] ?? Object.values(fields).find(f => selector === `[data-path="${f.dataset.path}"]`);
  rig.elements['settings-btn'].handlers.click();
  await settled();
  return { ...rig, original, fields, connection, advanced, summary,
    async save() {
      rig.elements['settings-save'].handlers.click();
      await settled();
      return JSON.parse(rig.requests.filter(r => r.opts?.method === 'POST').at(-1).opts.body);
    } };
}

describe('electricity connection settings', () => {
  for (const fuse of [
    { phases: 3, voltage: 230, max_amps: 20, safety_margin_a: 0 },
    { phases: 1, voltage: 230, max_amps: 25, safety_margin_a: 1.2 },
    { phases: 3, voltage: 400, max_amps: 16, safety_margin_a: 0 },
    { phases: 2, voltage: 240, max_amps: 32, safety_margin_a: 0.5 },
    {},
  ]) {
    it('preserves the saved config on an untouched form: ' + JSON.stringify(fuse), async () => {
      const rig = await electricalShell(fuse);
      const custom = fuse.voltage != null && (fuse.voltage !== 230 || fuse.phases === 2);
      assert.equal(rig.connection.value, custom ? 'custom' : String(fuse.phases ?? 3));
      if (custom) {
        assert.equal(rig.advanced.open, true);
        assert.match(rig.summary.textContent, /Custom connection/);
        assert.ok(rig.summary.textContent.includes(String(fuse.voltage)));
      }
      assert.deepEqual(await rig.save(), rig.original);
    });
  }

  it('shows an unset safety margin as 0 and offers a margin as opt-in', () => {
    const rig = loadShell({});
    rig.loadTab('./settings/tabs/control.js');
    const config = { site: {}, fuse: { max_amps: 16 } };
    const getByPath = (obj, path, dflt) => path.split('.').reduce((node, key) => node?.[key], obj) ?? dflt;
    const html = rig.tabs.control.render({
      config, getByPath, escHtml: s => String(s ?? ''),
      help: text => '<span data-help="' + text + '">?</span>',
      field: (label, path, type, dflt) => '<input data-path="' + path + '" value="' + getByPath(config, path, dflt) + '">',
    });
    assert.match(html, /data-path="fuse\.safety_margin_a" value="0"/);
    assert.match(html, /Optional\. Amps to keep below the fuse rating[^"]*0 works to the rating\./);
    assert.doesNotMatch(html, /Defaults to 0\.5 A/);
  });

  it('only replaces custom voltage when the user picks a standard connection', async () => {
    const rig = await electricalShell({ phases: 2, voltage: 240, max_amps: 20, safety_margin_a: 0 });
    rig.connection.value = '3';
    rig.connection.handlers.change();
    assert.deepEqual((await rig.save()).fuse, { phases: 3, voltage: 230, max_amps: 20, safety_margin_a: 0 });
    rig.connection.value = '1';
    rig.connection.handlers.change();
    assert.equal((await rig.save()).fuse.phases, 1);
    rig.fields.voltage.value = '240';
    rig.fields.voltage.handlers.input();
    assert.equal(rig.connection.value, 'custom');
    assert.equal((await rig.save()).fuse.voltage, 240);
  });

  it('opening Custom does not change stored values', async () => {
    const rig = await electricalShell({ phases: 3, voltage: 230, max_amps: 20 });
    rig.connection.value = 'custom';
    rig.connection.handlers.change();
    assert.equal(rig.advanced.open, true);
    assert.deepEqual(await rig.save(), rig.original);
  });
});

// A driver name is a free-text key. A dot in it once split the battery path,
// and a quote ended the data-path attribute.
describe("Batteries tab with names that hold a dot or a quote", () => {
  const names = ["Sungrow 1.5kW", 'x" onfocus="alert(1)'];
  const decode = s => s.replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");

  async function batteriesShell() {
    const rig = loadShell({
      drivers: names.map(name => ({ name, battery_capacity_wh: 10000 })),
      batteries: { [names[0]]: { soc_min: 0.1 }, [names[1]]: { soc_min: 0.2 } },
    });
    rig.loadTab("./settings/tabs/batteries.js");
    const inputs = [];
    const body = rig.elements["settings-body"];
    body.querySelectorAll = selector => selector === "[data-path]" ? inputs : [];
    let context;
    rig.tabs.control = { render: ctx => { context = ctx; return ""; } };
    rig.elements["settings-btn"].handlers.click();
    await settled();
    context.navigateTab("batteries");
    for (const m of body.innerHTML.matchAll(/<input ([^>]*)>/g)) {
      const attrs = [...m[1].matchAll(/([\w-]+)="([^"]*)"/g)];
      const get = name => decode(attrs.find(a => a[1] === name)?.[2] ?? "");
      const input = Object.assign(stubElement(), { attrs: attrs.map(a => a[1]), type: get("type"), value: get("value"), defaultValue: get("value"), dataset: Object.assign({ path: get("data-path") }, get("data-unit-scale") ? { unitScale: get("data-unit-scale") } : {}) });
      inputs.push(input);
    }
    return { ...rig, inputs, context, saved: () => JSON.parse(rig.requests.filter(r => r.opts?.method === "POST").at(-1).opts.body) };
  }

  it("shows and saves each battery's own limits", async () => {
    const rig = await batteriesShell();
    assert.equal(rig.inputs.length, 12);
    for (const input of rig.inputs) for (const attr of ["type", "data-path", "value"]) assert.ok(input.attrs.includes(attr));
    const mins = rig.inputs.filter(input => input.dataset.path.includes("soc_min") && !input.dataset.path.includes("off_grid"));
    // Shown as percent, saved as the fraction Core stores.
    assert.deepEqual(mins.map(input => input.value), ["10", "20"]);
    mins[0].value = "25";
    mins[1].value = "30";
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved().batteries, { [names[0]]: { soc_min: 0.25 }, [names[1]]: { soc_min: 0.3 } });
  });

  // The idle tolerance is plain watts; a cleared field goes back to Core's
  // default, and the other battery keeps its own.
  it("saves one battery's idle tolerance in watts and clears it to unset", async () => {
    const rig = await batteriesShell();
    const idle = rig.inputs.filter(input => input.dataset.path.includes("idle_tolerance_w"));
    assert.deepEqual(idle.map(input => [input.type, input.value]), [["number", ""], ["number", ""]]);
    idle[0].value = "150";
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved().batteries, { [names[0]]: { soc_min: 0.1, idle_tolerance_w: 150 }, [names[1]]: { soc_min: 0.2 } });
    idle[0].value = "";
    await rig.context.saveConfig();
    assert.deepEqual(rig.saved().batteries, { [names[0]]: { soc_min: 0.1, idle_tolerance_w: null }, [names[1]]: { soc_min: 0.2 } });
  });
});

describe("Settings labels name their fields", () => {
  // Each label as Settings → Devices writes it: words, then the field.
  function form(...pairs) {
    const labels = pairs.map(([words, field, inner]) => {
      const label = { tag: "LABEL", text: words, htmlFor: "", inner: inner || null, nextElementSibling: field,
        querySelector: () => inner || null };
      return label;
    });
    return { labels, root: { querySelectorAll: sel => (sel === "label:not([for])" ? labels : []) } };
  }

  it("ties a label to the field that follows it, keeping an id the field already has", () => {
    const { settings } = loadShell({});
    const address = { tagName: "INPUT", type: "text", id: "" };
    const port = { tagName: "INPUT", type: "number", id: "modbus-port" };
    const profile = { tagName: "SELECT", id: "" };
    const heading = { tagName: "DIV", id: "" };
    const checkbox = { tagName: "INPUT", type: "checkbox", id: "" };
    const { labels, root } = form(["Network address", address], ["Port", port], ["Register profile", profile],
      ["Find your device", heading], ["Read only", null, checkbox]);
    settings.tieLabels(root);
    assert.ok(address.id, "the address field gets an id");
    assert.equal(labels[0].htmlFor, address.id);
    assert.equal(labels[1].htmlFor, "modbus-port");
    assert.equal(labels[2].htmlFor, profile.id);
    assert.notEqual(address.id, profile.id);
    assert.equal(labels[3].htmlFor, "", "a label before something that is not a field stays as it is");
    assert.equal(labels[4].htmlFor, "", "a label that holds its control needs no for");
  });
});
