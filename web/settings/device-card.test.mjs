// The device card a homeowner sees in Settings → Devices.
// Developer strings stay inside the advanced disclosure. Grid measurement
// is offered, and pre-selected, when this device can read the house and
// nothing else already does.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../device-flow.js", import.meta.url), "utf8") + "\n" +
  readFileSync(new URL("./tabs/devices.js", import.meta.url), "utf8");

function load() {
  const sandbox = {
    window: {},
    document: { createElement() { return {}; } },
    fetch: () => Promise.resolve({ ok: false, json: async () => ({}) }),
  };
  vm.runInNewContext(source, sandbox);
  return sandbox.window.FTWSettings;
}

function esc(s) {
  return String(s == null ? "" : s)
    .replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

const SOLIS_ENTRY = {
  id: "solis",
  name: "Solis hybrid inverter",
  manufacturer: "Ginlong Solis",
  path: "drivers/solis.lua",
  capabilities: ["meter", "pv", "battery"],
  protocols: ["modbus"],
};

const HUAWEI_ENTRY = {
  id: "huawei",
  name: "Huawei SUN2000 hybrid inverter",
  manufacturer: "Huawei",
  path: "drivers/huawei.lua",
  capabilities: ["meter", "pv", "battery"],
  protocols: ["modbus"],
  read_only: true,
};

function solis(extra) {
  return Object.assign({
    name: "solis",
    lua: "drivers/solis.lua",
    is_site_meter: false,
    observe_only: false,
    battery_capacity_wh: 15000,
    capabilities: { modbus: { host: "192.168.68.120", port: 502, unit_id: 1 } },
  }, extra);
}

function render(drivers, entries) {
  const S = load();
  S.catalogByLua = {};
  (entries || []).forEach(function (entry) { S.catalogByLua[entry.path] = entry; });
  const html = S.tabs.devices.render({
    help: () => "",
    escHtml: esc,
    config: { drivers: drivers },
  });
  return { S, html };
}

function beforeAdvanced(html) {
  const at = html.indexOf('class="device-advanced"');
  assert.ok(at > 0, "the card has an advanced disclosure");
  return html.slice(0, at);
}

describe("device card for a homeowner", () => {
  it("names the inverter once and keeps developer controls collapsed", () => {
    const { html } = render([solis()], [SOLIS_ENTRY]);
    const face = beforeAdvanced(html);
    assert.match(face, /Solis hybrid inverter/);
    assert.doesNotMatch(face, /Ginlong Solis Solis/);
    assert.match(face, /192\.168\.68\.120/);
    assert.match(face, /Measures house grid power/);
    assert.match(face, /CT clamps \/ meter measuring total grid import and export/);
    assert.match(face, /Read-only mode \(do not control battery\)/);
    assert.match(face, /Battery size \(kWh\)/);
    assert.match(face, /value="15"/);
    assert.doesNotMatch(face, /Site meter|Observe only|Driver file|Modbus TCP|lua ·/);
    assert.match(html, /Advanced \/ Developer details/);
    assert.ok(html.indexOf("lua · modbus · drivers/solis.lua") > html.indexOf("Advanced / Developer details"));
    assert.ok(html.indexOf("Driver file") > html.indexOf("Advanced / Developer details"));
    assert.ok(html.indexOf("Unit number") > html.indexOf("Advanced / Developer details"));
    assert.match(html, /No grid meter selected/);
    assert.match(html, /FTW cannot see house consumption or grid power yet/);
  });

  it("hides the grid warning once a meter is selected", () => {
    const { html } = render([solis({ is_site_meter: true })], [SOLIS_ENTRY]);
    assert.match(html, /id="device-meter-callout"[^>]*hidden/);
    assert.match(html, /is_site_meter"[^>]*checked/);
  });

  it("does not offer grid measurement on a charger", () => {
    const charger = {
      name: "garage",
      lua: "drivers/easee.lua",
      capabilities: { http: {} },
      config: { email: "", password: "", serial: "" },
    };
    const entry = { id: "easee", name: "Easee", path: "drivers/easee.lua", capabilities: ["ev"], protocols: ["http"] };
    const { html } = render([charger], [entry]);
    const card = html.slice(html.indexOf('data-device-idx="0"'), html.indexOf('class="device-advanced"'));
    assert.doesNotMatch(card, /device-meter-choice|Measures house grid power|lua ·/);
    assert.match(html, /No grid meter selected/);
  });

  it("says what a live hybrid is reading", () => {
    const { S } = render([], []);
    const line = S.devicePresentation.statusLine({
      src_state: "live", status: "ok", meter_w: 1100, pv_w: 0, bat_w: -200, bat_soc: 0.09,
    });
    assert.equal(line.state, "ok");
    assert.equal(line.text, "Connected · reading grid, solar & battery · 9%");
    assert.equal(S.devicePresentation.statusLine(null).text, "Not read yet");
    assert.equal(S.devicePresentation.statusLine({ src_state: "down" }).text, "Not connected");
    assert.equal(S.devicePresentation.statusLine({ src_state: "stale", meter_w: 0 }).text, "Last reading is old · reading grid");
    assert.equal(S.devicePresentation.statusLine({ src_state: "lagging", meter_w: 0 }).text, "Reading is late · reading grid");
    assert.equal(S.devicePresentation.statusLine({ src_state: "never" }).text, "Not read yet");
    // status: "ok" is the emit flag, not freshness. A stale source must not
    // read Connected just because the last poll succeeded.
    assert.equal(S.devicePresentation.statusLine({ status: "ok", src_state: "stale", meter_w: 0 }).text, "Last reading is old · reading grid");
    assert.equal(S.devicePresentation.statusLine({ status: "ok", meter_w: 1100 }).text, "Not read yet");
    assert.equal(S.devicePresentation.statusLine({ status: "offline" }).text, "Not read yet");
  });

  it("pre-selects grid measurement only when nothing else measures the house", () => {
    const { S } = render([], []);
    const pick = S.devicePresentation;
    assert.equal(pick.defaultSiteMeter(SOLIS_ENTRY, [], false), true);
    assert.equal(pick.defaultSiteMeter(SOLIS_ENTRY, [{ is_site_meter: true }], false), false);
    assert.equal(pick.defaultSiteMeter(HUAWEI_ENTRY, [], false), true);
    assert.equal(pick.defaultSiteMeter({ capabilities: ["ev", "meter"] }, [], false), false);
    assert.equal(pick.defaultSiteMeter(SOLIS_ENTRY, [], true), false, "adding a charger does not claim the house meter");
    assert.equal(pick.displayName(solis(), HUAWEI_ENTRY), "Huawei SUN2000 hybrid inverter");
    assert.equal(pick.displayName(solis(), SOLIS_ENTRY), "Solis hybrid inverter");
  });
});
