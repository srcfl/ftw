// node --test web/settings/tabs/batteries.test.mjs
//
// Settings → Batteries shows, per battery, which minimum charge level FTW
// works with and where it came from, read live from /api/status. The tab is
// a classic script; stub window, document and fetch and drive render/after.

import { describe, it } from "node:test";
import assert from "node:assert/strict";

globalThis.window = {};
await import("../../battery-floors.js");
await import("./batteries.js");
const tab = globalThis.window.FTWSettings.tabs.batteries;

function host(name) {
  const children = [];
  return {
    children,
    textContent: "x",
    getAttribute: () => name,
    appendChild(c) { children.push(c.textContent); },
  };
}

function setup(status, ok = true) {
  const hosts = [host("inv")];
  globalThis.document = { createElement: () => ({ textContent: "" }) };
  globalThis.fetch = async (path) => {
    assert.equal(path, "/api/status");
    return { ok, json: async () => status };
  };
  const ctx = { bodyEl: { querySelectorAll: () => hosts } };
  return { hosts, ctx };
}

const floors = (on, off) => ({ battery_floors: { inv: { on_grid: on, off_grid: off } } });

describe("Settings → Batteries live floor source", () => {
  it("renders a placeholder per battery with its name escaped", () => {
    const html = tab.render({
      field: () => "", escHtml: (s) => "[" + s + "]",
      config: { batteries: {}, drivers: [{ name: "inv", battery_capacity_wh: 10000 }] },
    });
    assert.match(html, /battery-floor-source" data-battery="\[inv\]"/);
  });

  it("asks charge levels in percent", () => {
    const types = {};
    const html = tab.render({
      field: (label, path, type) => { types[path[2]] = type; return label; }, escHtml: String,
      config: { batteries: {}, drivers: [{ name: "inv", battery_capacity_wh: 10000 }] },
    });
    assert.deepEqual([types.soc_min, types.soc_max, types.soc_min_off_grid], ["percent", "percent", "percent"]);
    assert.doesNotMatch(html, /0–1/);
  });

  it("asks the idle tolerance in watts, per battery", () => {
    const fields = [];
    tab.render({
      field: (label, path, type, dflt, help) => { fields.push({ label, path, type, dflt, help }); return label; },
      escHtml: String,
      config: { batteries: {}, drivers: [
        { name: "inv", battery_capacity_wh: 10000 },
        { name: "second", battery_capacity_wh: 5000 },
        { name: "watched", battery_capacity_wh: 5000, observe_only: true },
      ] },
    });
    const idle = fields.filter((f) => f.path[2] === "idle_tolerance_w");
    assert.deepEqual(idle.map((f) => f.path), [
      ["batteries", "inv", "idle_tolerance_w"], ["batteries", "second", "idle_tolerance_w"]]);
    for (const f of idle) {
      assert.equal(f.label, "Idle tolerance (W)");
      assert.equal(f.type, "number");
      assert.equal(f.dflt, "", "an unset tolerance shows blank");
      assert.match(f.help, /Leave blank to use 100 W/);
      assert.match(f.help, /inverter runs on the battery/);
    }
  });

  for (const [on, off] of [[0.27, 0.06], [0.41, 0.12]]) {
    it(`shows the inverter's ${on}/${off} with its source`, async () => {
      const { hosts, ctx } = setup(floors(
        { source: "inverter", fract: on, config_fract: 0.15, mismatch: true },
        { source: "inverter", fract: off, config_fract: null, mismatch: false }));
      tab.after(ctx);
      await new Promise((r) => setTimeout(r, 0));
      const lines = hosts[0].children;
      assert.ok(lines[0].includes(`${Math.round(on * 100)} %`) && lines[0].includes("from the inverter"), lines.join("|"));
      assert.ok(lines.some((l) => l.startsWith("Config says 15 %")), lines.join("|"));
      assert.ok(lines.some((l) => l.includes(`${Math.round(off * 100)} %`)), lines.join("|"));
    });
  }

  it("says config or unknown when the inverter gives nothing", async () => {
    const { hosts, ctx } = setup(floors(
      { source: "config", fract: 0.18, config_fract: 0.18, mismatch: false },
      { source: "unknown", fract: null }));
    tab.after(ctx);
    await new Promise((r) => setTimeout(r, 0));
    assert.ok(hosts[0].children[0].endsWith("from config"));
    assert.ok(hosts[0].children[1].endsWith("unknown"));
  });

  it("leaves the placeholder alone when the status cannot be read", async () => {
    const { hosts, ctx } = setup(null, false);
    tab.after(ctx);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(hosts[0].textContent, "x");
  });
});
