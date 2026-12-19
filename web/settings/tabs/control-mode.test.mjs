// Settings → Control → Equipment control. A box that already controls
// must offer the connection check again once the fuse or phases change,
// or Save is refused with nothing on the page to press.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("./control.js", import.meta.url), "utf8");

function el(extra = {}) {
  return Object.assign({
    value: "", textContent: "", hidden: false, checked: false, disabled: false, open: false,
    dataset: {}, handlers: {},
    addEventListener(type, fn) { this.handlers[type] = fn; },
    focus() {},
  }, extra);
}

const settled = () => new Promise((resolve) => setImmediate(resolve));

function mount(setup, fetchConnection) {
  const sandbox = { window: {} };
  vm.runInNewContext(source, sandbox);
  const tab = sandbox.window.FTWSettings.tabs.control;
  const config = { setup: Object.assign({}, setup), fuse: { phases: 3, voltage: 230, max_amps: 20 } };
  // Radios in one group: checking one unchecks the other.
  let picked = setup.measurement_only ? "measure" : "control";
  const radio = (value) => {
    const r = el({ value });
    Object.defineProperty(r, "checked", {
      get: () => picked === value,
      set: (on) => { if (on) picked = value; else if (picked === value) picked = null; },
    });
    return r;
  };
  const control = radio("control");
  const measure = radio("measure");
  const byId = {
    "#fuse-connection": el(), "#fuse-advanced": el(), "#fuse-summary": el(),
    "#setup-confirm-connection": el(), "#setup-connection-note": el(),
    "#setup-control-status": el(), "#setup-control-confirm": el(),
    "#setup-connection-summary": el(), "#setup-refresh-status": el(),
    '[data-path="fuse.phases"]': el({ value: "3" }),
    '[data-path="fuse.voltage"]': el({ value: "230" }),
    '[data-path="fuse.max_amps"]': el({ value: "20" }),
    'input[name="setup-mode"][value="measure"]': measure,
  };
  const root = {
    querySelector(sel) {
      if (sel === 'input[name="setup-mode"]:checked') return control.checked ? control : measure.checked ? measure : null;
      return byId[sel] || null;
    },
    querySelectorAll(sel) { return sel === 'input[name="setup-mode"]' ? [control, measure] : []; },
  };
  const json = (body, ok = true) => Promise.resolve({ ok, json: async () => body });
  tab.after({
    bodyEl: root,
    config,
    captureCurrentTab() {},
    apiFetch(path) {
      if (path === "/api/setup/draft") {
        const m = !!setup.measurement_only;
        return json({ commissioning: { measurement_only: m, configured_measurement_only: m } });
      }
      if (path === "/api/setup/connection") return fetchConnection();
      throw new Error("unexpected " + path);
    },
  });
  return { config, control, measure, byId, confirmBox: byId["#setup-control-confirm"], button: byId["#setup-confirm-connection"] };
}

test("a controlling box offers the check again after the phases change", async () => {
  const ui = mount({ measurement_only: false, connection_confirmed: true }, () => { throw new Error("no check"); });
  await settled();
  assert.equal(ui.confirmBox.hidden, true);
  ui.byId['[data-path="fuse.phases"]'].value = "1";
  ui.byId['[data-path="fuse.phases"]'].handlers.input();
  assert.equal(ui.config.setup.connection_confirmed, false);
  assert.equal(ui.confirmBox.hidden, false);
});

test("a controlling box offers the check again after the fuse changes", async () => {
  const ui = mount({ measurement_only: false, connection_confirmed: true }, () => { throw new Error("no check"); });
  await settled();
  ui.byId['[data-path="fuse.max_amps"]'].value = "25";
  ui.byId['[data-path="fuse.max_amps"]'].handlers.input();
  assert.equal(ui.confirmBox.hidden, false);
});

test("a lost connection during the check puts the choice back on Only measure", async () => {
  const ui = mount({ measurement_only: true, connection_confirmed: false },
    () => Promise.reject(new TypeError("Failed to fetch")));
  await settled();
  ui.control.checked = true;
  ui.control.handlers.change();
  assert.equal(ui.confirmBox.hidden, false);
  ui.button.handlers.click();
  await settled();
  await settled();
  assert.equal(ui.config.setup.measurement_only, true);
  assert.equal(ui.measure.checked, true);
  assert.match(ui.byId["#setup-connection-note"].textContent, /Could not reach FTW/);
  assert.equal(ui.confirmBox.hidden, true);
});
