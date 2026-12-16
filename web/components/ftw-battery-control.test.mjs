import assert from "node:assert/strict";
import { it } from "node:test";

// Drive the real status poll of the manual hold panel without a DOM. The box
// is the record: an error answer says nothing about the hold, so the panel
// keeps what the box last said.
let BatteryControl;
globalThis.HTMLElement = class {};
globalThis.CSSStyleSheet = class { replaceSync() {} };
globalThis.customElements = { define(name, component) {
  if (name === "ftw-battery-control") BatteryControl = component;
} };
globalThis.document = { createElement: () => ({ style: {} }), querySelector: () => null,
  addEventListener() {}, adoptedStyleSheets: [] };
let answer;
globalThis.fetch = async () => answer;
await import("./ftw-battery-control.js");

function panel() {
  const classes = new Set(["hidden"]);
  const banner = {
    classList: { add: n => classes.add(n), remove: n => classes.delete(n),
      toggle: (n, on) => on ? classes.add(n) : classes.delete(n) },
    querySelector: () => ({ textContent: "" }),
  };
  const stop = { disabled: true };
  const install = { disabled: false };
  const parts = { "[data-active]": banner, "[data-stop]": stop, "[data-install]": install,
    "[data-calibration]": { textContent: "", classList: { toggle() {} } } };
  const control = Object.assign(Object.create(BatteryControl.prototype), {
    _calibratingDrivers: [],
    _installing: false,
    _formState: { direction: "charge", holdS: 900, scopeMode: "driver", scopeDriver: "sungrow" },
    shadowRoot: { querySelector: selector => parts[selector] },
  });
  return { control, bannerHidden: () => classes.has("hidden"), stop, install };
}

const settled = () => new Promise(resolve => setImmediate(resolve));

it("keeps the active hold and the calibration lock through an error answer", async () => {
  const { control, bannerHidden, stop, install } = panel();
  answer = { ok: true, status: 200, json: async () => ({
    active: true, direction: "charge", power_w: 2000, driver: "sungrow",
    calibrating_drivers: ["sungrow"], expires_at_ms: Date.now() + 600000 }) };
  control._refresh();
  await settled();
  assert.equal(bannerHidden(), false);
  assert.equal(install.disabled, true);

  answer = { ok: false, status: 503, json: async () => ({ error: "unavailable" }) };
  control._refresh();
  await settled();
  assert.equal(bannerHidden(), false, "an error answer hid the hold banner");
  assert.equal(stop.disabled, false, "an error answer disabled Stop");
  assert.equal(install.disabled, true, "an error answer dropped the calibration lock");
});
