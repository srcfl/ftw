// Settings → Devices has one way to add a device: the guide's flow (scan the
// network or find the driver, then add), with adding by hand inside it as the
// fallback. No second button sends the owner to the guide, and no separate
// by-hand section sits under the list.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const tabSource = readFileSync(new URL("./tabs/devices.js", import.meta.url), "utf8");
const flowSource = readFileSync(new URL("../device-flow.js", import.meta.url), "utf8");

function renderDevices(drivers = []) {
  const sandbox = { window: {} };
  vm.runInNewContext(flowSource, sandbox);
  vm.runInNewContext(tabSource, sandbox);
  return sandbox.window.FTWSettings.tabs.devices.render({
    config: { drivers },
    help: () => "",
    escHtml: (s) => String(s == null ? "" : s),
    getByPath: () => undefined,
    field: () => "",
    selectField: () => "",
  });
}

function addSection(html) {
  const start = html.indexOf('<fieldset id="device-add">');
  assert.ok(start >= 0, "one Add a device section");
  let depth = 0;
  const re = /<\/?fieldset\b/g;
  re.lastIndex = start;
  for (let m; (m = re.exec(html));) {
    depth += m[0] === "<fieldset" ? 1 : -1;
    if (depth === 0) return { inside: html.slice(start, m.index), outside: html.slice(0, start) + html.slice(m.index) };
  }
  throw new Error("unclosed fieldset");
}

test("scan, catalog and by hand all sit in the one Add a device section", () => {
  const html = renderDevices();
  const { inside, outside } = addSection(html);
  for (const id of ["device-scan", "driver-catalog-search", "driver-catalog-add", "add-mqtt", "add-modbus"]) {
    assert.match(inside, new RegExp('id="' + id + '"'), id + " is in the add section");
    assert.doesNotMatch(outside, new RegExp('id="' + id + '"'), id + " appears once");
  }
  assert.ok(inside.indexOf('id="device-scan"') < inside.indexOf('id="driver-catalog-search"'), "scan comes first");
  assert.ok(inside.indexOf('id="driver-catalog-add"') < inside.indexOf('id="add-mqtt"'), "by hand is the fallback");
  assert.match(inside, /<details class="[^"]*device-add-manual"><summary>Not listed\? Add it by hand<\/summary>/);
});

test("no second entry point sends the owner to the guide", () => {
  const html = renderDevices([{ name: "inv", lua: "drivers/x.lua", modbus: { host: "", port: 502 } }]);
  assert.doesNotMatch(html, /setup\?step=3/);
  assert.doesNotMatch(html, /Add a device from the guide/);
  assert.equal((html.match(/id="add-mqtt"/g) || []).length, 1);
});

test("the shared scan puts recognised devices first and finds their driver", async () => {
  const sandbox = { window: {} };
  vm.runInNewContext(flowSource, sandbox);
  const flow = sandbox.window.FTWDeviceFlow;
  const devices = [
    { ip: "192.168.1.9", port: 1883, matches: [] },
    { ip: "192.168.1.10", hostname: "inverter.local", port: 502, matches: [{ driver: "sungrow.lua", name: "Sungrow SH" }] },
  ];
  let asked = "";
  const found = await flow.scan(async (url) => { asked = url; return { json: async () => ({ devices }) }; });
  assert.equal(asked, "/api/scan?fingerprint=1");
  assert.equal(found[0].ip, "192.168.1.10");
  assert.equal(flow.scanLabel(found[0]), "Sungrow SH · inverter.local:502");
  assert.equal(flow.scanLabel(found[1]), "Unknown device · 192.168.1.9:1883");
  assert.equal(flow.scanEntry([{ filename: "other.lua" }, { filename: "sungrow.lua", path: "drivers/sungrow.lua" }], found[0]).path, "drivers/sungrow.lua");
  assert.equal(flow.scanEntry([{ filename: "sungrow.lua" }], found[1]), null);
  assert.equal(flow.scanHost(found[0]), "inverter.local");
  assert.equal(flow.scanHost({ ip: "10.0.0.2", hostname: "nas.lan" }), "10.0.0.2");
});

test("Add selected gives a scanned device the address it answered on", () => {
  assert.match(tabSource, /if \(S\.scanPick\) \{\s*flow\(\)\.setAddress\(driver, entry, \{ host: flow\(\)\.scanHost\(S\.scanPick\), port: S\.scanPick\.port \}\);/);
});
