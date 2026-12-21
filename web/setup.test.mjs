// node --test web/setup.test.mjs
//
// What the guide and Settings share when a device is added. The guide's own
// behaviour runs in setup-connection.test.mjs against the real page; these
// run the shared new-device code in device-flow.js and check the few
// promises that live in the markup.

import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import vm from "node:vm";

const __dirname = dirname(fileURLToPath(import.meta.url));
const JS = readFileSync(join(__dirname, "setup.js"), "utf8");
const HTML = readFileSync(join(__dirname, "setup.html"), "utf8");
const DEVICES_JS = readFileSync(join(__dirname, "settings", "tabs", "devices.js"), "utf8");
const PRICE_JS = readFileSync(join(__dirname, "settings", "tabs", "price.js"), "utf8");
const FLOW_JS = readFileSync(join(__dirname, "device-flow.js"), "utf8");

function deviceFlow() {
  const window = {};
  vm.runInNewContext(FLOW_JS, { window, document: { createElement: () => ({}) } });
  return window.FTWDeviceFlow;
}
const plain = (v) => JSON.parse(JSON.stringify(v));

describe("setup wizard — devices step", () => {
  // The list reads as every charger FTW supports; an OCPP charger is added
  // elsewhere (#1315).
  it("says an OCPP charger is added in Settings → Chargers", () => {
    const step = HTML.slice(HTML.indexOf('id="step-3"'), HTML.indexOf('id="device-find"'));
    assert.match(step, /OCPP charger[^<]*Settings → Chargers/);
  });
});

describe("setup wizard — ?step=N deep-link (Job 4)", () => {
  it("reads the step param from the URL on init", () => {
    assert.match(JS, /URLSearchParams\(window\.location\.search\)/,
      "init must parse ?step=N from the query string");
    assert.match(JS, /\.get\(['"]step['"]\)/);
  });

  it("clamps the step into the valid 1..TOTAL_STEPS range", () => {
    // Out-of-range or junk params must not goStep() to a non-existent step.
    assert.match(JS, /n\s*>\s*TOTAL_STEPS/,
      "the upper bound must clamp to TOTAL_STEPS");
    assert.match(JS, /goStep\(initialStep\(\)\)/,
      "init must drive goStep with the clamped value, not a hard-coded 1");
  });
});

describe("new devices — the driver block Settings and the guide both add", () => {
  it("never turns a read-only gateway into a controllable battery", () => {
    const flow = deviceFlow();
    const zap = { id: "zap", filename: "zap.lua", path: "drivers/zap.lua", protocols: ["http"],
      capabilities: ["meter", "pv", "battery"], read_only: true, connection_defaults: { host: "zap.local", port: 80 } };
    const driver = plain(flow.newDriver(zap, { name: "zap" }));
    assert.equal(driver.battery_telemetry_only, true, "the battery reading is admitted, not dispatched");
    assert.equal(driver.battery_capacity_wh, undefined);
    assert.deepEqual(driver.config, { host: "zap.local", read_pv: false, read_battery: false });
  });

  it("admits a read-only hybrid's battery reading too, whatever its protocol", () => {
    const flow = deviceFlow();
    const huawei = { id: "huawei", path: "drivers/huawei.lua", protocols: ["modbus"],
      capabilities: ["meter", "pv", "battery"], read_only: true };
    assert.equal(flow.newDriver(huawei).battery_telemetry_only, true);
    const sungrow = { id: "sungrow", path: "drivers/sungrow.lua", protocols: ["modbus"], capabilities: ["meter", "pv", "battery"] };
    assert.equal(flow.newDriver(sungrow).battery_telemetry_only, undefined, "a driver that controls stays in the pool");
  });

  it("gives each kind of device the fields it needs", () => {
    const flow = deviceFlow();
    const kind = (entry) => flow.addressKind(flow.newDriver(entry));
    assert.equal(kind({ protocols: ["modbus"] }), "modbus");
    assert.equal(kind({ protocols: ["mqtt"] }), "mqtt");
    // Tesla Wall Connector: ev, local, no catalog http_hosts.
    assert.equal(kind({ protocols: ["http"], capabilities: ["ev"] }), "host");
    assert.equal(kind({ protocols: ["http"], capabilities: ["ev"], http_hosts: ["api.easee.com"] }), "account");
    assert.equal(kind({ protocols: ["http"], capabilities: ["vehicle"] }), "", "a car is set up in Settings");
    assert.equal(kind({ protocols: ["http"], capabilities: ["apicreds"] }), "", "an OAuth sign-in is set up in Settings");
  });

  it("takes the port and Unit ID from the driver unless the owner sets them", () => {
    const flow = deviceFlow();
    const sma = { id: "sma_pv", path: "drivers/sma_pv.lua", protocols: ["modbus"], connection_defaults: { port: 502, unit_id: 3 } };
    const driver = flow.setAddress(flow.newDriver(sma), sma, { host: "192.168.1.9" });
    assert.deepEqual(plain(driver.capabilities.modbus), { host: "192.168.1.9", port: 502, unit_id: 3 });
    flow.setAddress(driver, sma, { host: "192.168.1.9", port: "1502", unitId: "1" });
    assert.deepEqual(plain(driver.capabilities.modbus), { host: "192.168.1.9", port: 1502, unit_id: 1 });
  });

  it("takes a port written with the address, as the box shows it", () => {
    const flow = deviceFlow();
    const sungrow = { id: "sungrow", path: "drivers/sungrow.lua", protocols: ["modbus"], connection_defaults: { port: 502, unit_id: 1 } };
    const driver = flow.setAddress(flow.newDriver(sungrow), sungrow, { host: "192.168.1.20:1502", port: "502" });
    assert.deepEqual(plain(driver.capabilities.modbus), { host: "192.168.1.20", port: 1502, unit_id: 1 });
    const hub = { id: "ferroamp", path: "drivers/ferroamp.lua", protocols: ["mqtt"] };
    const mqtt = flow.setAddress(flow.newDriver(hub), hub, { host: "hub.local:1884" });
    assert.deepEqual(plain(mqtt.capabilities.mqtt), { host: "hub.local", port: 1884 });
    flow.setAddress(driver, sungrow, { host: "inverter.local" });
    assert.equal(driver.capabilities.modbus.host, "inverter.local", "a plain name stays as typed");
    assert.equal(driver.capabilities.modbus.port, 502);
  });

  // Core uses its own answer for a .local name only for a driver that has
  // capabilities.allow_unverified_local. A box's system resolver knows no
  // .local name, so without it a device given by name was never reached.
  it("lets FTW find a device by the .local name it is given, for that driver alone", () => {
    const flow = deviceFlow();
    const sungrow = { id: "sungrow", path: "drivers/sungrow.lua", protocols: ["modbus"], connection_defaults: { port: 502, unit_id: 1 } };
    const byName = flow.setAddress(flow.newDriver(sungrow), sungrow, { host: "inverter.local" });
    assert.equal(byName.capabilities.allow_unverified_local, true);
    assert.equal(flow.setAddress(flow.newDriver(sungrow), sungrow, { host: "Inverter.LOCAL.:1502" }).capabilities.allow_unverified_local, true,
      "whatever its case, with a port or the closing dot");
    const hub = { id: "ferroamp", path: "drivers/ferroamp.lua", protocols: ["mqtt"] };
    assert.equal(flow.setAddress(flow.newDriver(hub), hub, { host: "hub.local:1884" }).capabilities.allow_unverified_local, true);
    const wall = { id: "wall", path: "drivers/wall.lua", protocols: ["http"], capabilities: ["ev"] };
    assert.equal(flow.setAddress(flow.newDriver(wall), wall, { host: "wallbox.local" }).capabilities.allow_unverified_local, true);

    // An address in numbers, and a name the router answers for, ask for nothing.
    for (const host of ["192.168.1.20", "inverter.lan", "local", "notlocal"]) {
      const driver = flow.setAddress(flow.newDriver(sungrow), sungrow, { host });
      assert.equal("allow_unverified_local" in driver.capabilities, false, host);
    }
    // Typed again as numbers, the name's permission goes with the name.
    flow.setAddress(byName, sungrow, { host: "192.168.1.20" });
    assert.equal("allow_unverified_local" in byName.capabilities, false);
  });

  it("gives a driver whose own address is a .local name the same, as Zap's is", () => {
    const flow = deviceFlow();
    const zap = { id: "zap", filename: "zap.lua", path: "drivers/zap.lua", protocols: ["http"], http_hosts: ["zap.local"],
      capabilities: ["meter", "pv", "battery"], read_only: true, connection_defaults: { host: "zap.local" } };
    const driver = flow.newDriver(zap);
    assert.equal(driver.config.host, "zap.local");
    assert.equal(driver.capabilities.allow_unverified_local, true);
    flow.setAddress(driver, zap, { host: "192.168.1.42" });
    assert.equal("allow_unverified_local" in driver.capabilities, false);
  });

  it("never takes the permission from a driver that already has it", () => {
    const flow = deviceFlow();
    const byHand = { name: "meter", capabilities: { allow_unverified_local: true, modbus: { host: "192.168.1.30", port: 502 } } };
    assert.equal(flow.trustLocalName(byHand), false, "no .local name here");
    assert.equal(byHand.capabilities.allow_unverified_local, true, "an operator may have set it for a name this page does not show");
    const saved = { name: "inverter", capabilities: { modbus: { host: "inverter.local", port: 502 } } };
    assert.equal(flow.trustLocalName(saved), true);
    assert.equal(saved.capabilities.allow_unverified_local, true);
    assert.equal(flow.trustLocalName(null), false);
    assert.equal(flow.trustLocalName({ name: "cloud", config: { email: "a@b.c" } }), false);
  });

  it("tests a device by its .local name as it will be saved", async () => {
    const flow = deviceFlow();
    // As Settings hands it over: typed into the field, never through setAddress.
    const typed = { name: "inverter", lua: "drivers/sungrow.lua", capabilities: { modbus: { host: "inverter.local", port: 502, unit_id: 1 } } };
    let sent;
    const reply = await flow.test(typed, async (path, opts) => { sent = JSON.parse(opts.body); return { ok: true, json: async () => ({ ok: true }) }; });
    assert.equal(reply.ok, true);
    assert.equal(sent.capabilities.allow_unverified_local, true);
    assert.equal(typed.capabilities.allow_unverified_local, true, "and it is saved so");
  });

  it("fills the MQTT host from the one address when a driver has Modbus and MQTT", () => {
    // CTEK hybrid: the charger runs the broker it publishes to. Without this
    // the MQTT host stays empty and the test says "mqtt host: missing host".
    const flow = deviceFlow();
    const ctek = { id: "ctek_hybrid", path: "drivers/ctek_hybrid.lua", protocols: ["modbus", "mqtt"],
      capabilities: ["ev"], connection_defaults: { port: 502, unit_id: 1 } };
    const driver = flow.newDriver(ctek);
    assert.equal(flow.addressKind(driver), "modbus", "one address field, asked as Modbus");
    flow.setAddress(driver, ctek, { host: "192.168.1.190" });
    assert.deepEqual(plain(driver.capabilities), {
      mqtt: { host: "192.168.1.190", port: 1883 },
      modbus: { host: "192.168.1.190", port: 502, unit_id: 1 },
    });
    flow.setAddress(driver, ctek, { host: "192.168.1.191", port: "5020" });
    assert.equal(driver.capabilities.mqtt.host, "192.168.1.191", "a changed address moves both");
    assert.equal(driver.capabilities.mqtt.port, 1883, "the Modbus port is not the broker's");
    assert.equal(driver.capabilities.modbus.port, 5020);
    driver.capabilities.mqtt.host = "192.168.1.50";
    flow.setAddress(driver, ctek, { host: "192.168.1.192" });
    assert.equal(driver.capabilities.mqtt.host, "192.168.1.50", "the owner's own broker stays");
    assert.equal(driver.capabilities.modbus.host, "192.168.1.192");
  });

  it("names the device itself or the broker it publishes to in the MQTT host help", () => {
    assert.match(DEVICES_JS, /the device itself, or the broker it publishes to/);
    assert.doesNotMatch(DEVICES_JS, /e\.g\. the Ferroamp EnergyHub/);
  });

  it("says reads only for a read-only driver with a battery or solar, never a guess", () => {
    const flow = deviceFlow();
    assert.equal(flow.readsOnly({ read_only: true, capabilities: ["meter", "pv", "battery"] }), true, "Huawei");
    assert.equal(flow.readsOnly({ read_only: true, capabilities: ["pv"] }), true);
    assert.equal(flow.readsOnly({ read_only: true, capabilities: ["meter"] }), false, "a meter is only ever read");
    assert.equal(flow.readsOnly({ capabilities: ["meter", "pv", "battery"] }), false, "unstated is unknown");
  });

  it("Settings adds devices through the same code", () => {
    assert.match(DEVICES_JS, /flow\(\)\.newDriver\(entry, \{ name: name, profile:/);
    assert.match(DEVICES_JS, /flow\(\)\.test\(driver, apiFetch\)/);
    assert.match(DEVICES_JS, />reads only</,
      "operators should see why Zap has no battery-capacity control field");
  });

  it("lets a gateway battery source be disabled when a native driver owns the same battery", () => {
    assert.match(DEVICES_JS, /class="drv-disable-battery"/);
    assert.match(DEVICES_JS, /drivers\.' \+ idx \+ '\.config\.disable_battery/);
    assert.match(DEVICES_JS, /caps\.indexOf\("meter"\) >= 0 && caps\.indexOf\("battery"\) >= 0/);
    assert.match(DEVICES_JS, /prevents Combined from counting its power twice/);
  });

  it("tells the operator that Zap is the P1/HAN meter by default", () => {
    assert.match(JS, /P1\/HAN site meter by default/,
      "setup must say Zap is the meter unless the operator opts in");
    assert.match(DEVICES_JS, /class="zap-p1-note"/);
    assert.match(DEVICES_JS, /Zap never writes/);
  });

  it("offers opt-in Zap PV and battery reads in Devices", () => {
    assert.match(DEVICES_JS, /class="drv-read-pv"/);
    assert.match(DEVICES_JS, /drivers\.' \+ idx \+ '\.config\.read_pv/);
    assert.match(DEVICES_JS, /class="drv-read-battery"/);
    assert.match(DEVICES_JS, /drivers\.' \+ idx \+ '\.config\.read_battery/);
    assert.match(DEVICES_JS, /Read PV from devices on this Zap/);
  });

  it("saves an unchecked Zap read as false instead of leaving the key out", () => {
    // Core counts a missing read_pv as PV that may report and waits for it.
    assert.match(DEVICES_JS, /if \(d\.config\.read_pv == null\) d\.config\.read_pv = false;/);
    assert.match(DEVICES_JS, /if \(d\.config\.read_battery == null\) d\.config\.read_battery = false;/);
  });
});

describe("setup wizard — devices step", () => {
  it("scans with fingerprints and offers the device list Settings uses", () => {
    assert.match(JS, /flow\(\)\.scan\(\)/, "the guide scans through the shared flow");
    assert.match(HTML, /id="catalog-search"/);
    assert.match(HTML, /<script src="\/device-flow\.js[^"]*"><\/script>\s*<script src="\/setup\.js/,
      "the shared flow loads before the guide");
  });

  it("lets the owner ask for a missing driver and go on without it", () => {
    assert.match(HTML, /device-drivers\/issues/);
    assert.match(HTML, /continue without it/);
    assert.match(JS, /Continue without devices/);
  });
});

describe("price provider defaults", () => {
  it("offers Sourceful first and selects it for new setup configs", () => {
    assert.match(HTML, /<select id=["']price-provider["']>\s*<option value=["']sourceful["']>/,
      "the first option is the browser-selected default");
  });

  it("uses Sourceful as the Settings default while retaining alternatives", () => {
    assert.match(PRICE_JS, /\[\["sourceful", "Sourceful"\], \["elprisetjustnu", [^\]]+\], \["entsoe", [^\]]+\], \["none", "None"\]\], "sourceful"/);
  });
});

describe("setup wizard — the house password on a new box", () => {
  it("asks for it on the last step and sends it with the settings", () => {
    assert.match(HTML, /id=["']house-password-step["'][^>]*hidden/,
      "the step starts hidden until the wizard knows it claims a new box");
    assert.match(HTML, /id=["']house-password["']/);
    assert.match(HTML, /id=["']house-password-confirm["']/);
    assert.match(JS, /cfg\.house_password\s*=\s*password/,
      "the wizard sends the password with the settings it saves");
  });

  it("asks only on a new box, never through Home Assistant", () => {
    assert.match(JS, /firstRun\s*=\s*r\.status\s*===\s*404/,
      "a box that already runs answers /api/auth/status and keeps its password");
    // A box that waits for its owner on FTW Cloud (ADR 0014) has started
    // empty, with no owner: it is new too.
    assert.match(JS, /waiting\s*=\s*!!\(info\s*&&\s*!info\.owner\)/);
    assert.match(JS, /\(firstRun\s*\|\|\s*waiting\)\s*&&\s*!window\.FTWHomeAssistant/);
  });

  it("refuses only an empty or mistyped password; a short one gets a warning", () => {
    assert.match(JS, /!password\s*\|\|\s*password\s*!==\s*document\.getElementById\(['"]house-password-confirm['"]\)\.value/);
    assert.doesNotMatch(JS + HTML, /at least 10|minlength="10"|length\s*<\s*10/);
    assert.match(JS, /Short passwords are easy to guess/);
  });
});

describe("setup wizard — household clock", () => {
  it("stores the browser's zone as site.time_zone", () => {
    assert.match(JS, /time_zone:\s*browserTimeZone\(\)/,
      "a Docker box runs on UTC; the home's zone comes from the browser that sets it up");
    assert.match(JS, /resolvedOptions\(\)\.timeZone/);
  });

  it("names the clock on the review screen", () => {
    assert.match(JS, /' · clock ' \+ esc\(clock\)/);
  });
});
