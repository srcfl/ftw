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

// An idle tolerance input as Settings renders it: data-path is the JSON path.
function idleInput(name) {
  return { dataset: { path: JSON.stringify(["batteries", name, "idle_tolerance_w"]) }, placeholder: "" };
}

function setup(status, ok = true, names = ["inv"]) {
  const hosts = names.map(host);
  const idleHosts = names.map((name) => Object.assign(host(name), { textContent: "" }));
  const inputs = [{ dataset: { path: JSON.stringify(["batteries", "inv", "soc_min"]) }, placeholder: "" },
    ...names.map(idleInput)];
  globalThis.document = { createElement: () => ({ textContent: "" }) };
  globalThis.fetch = async (path) => {
    assert.equal(path, "/api/status");
    return { ok, json: async () => status };
  };
  const bySelector = { ".battery-floor-source": hosts, ".battery-idle-source": idleHosts, "[data-path]": inputs };
  const ctx = { bodyEl: { querySelectorAll: (sel) => bySelector[sel] || [] } };
  return { hosts, idleHosts, inputs, ctx };
}

const settle = () => new Promise((r) => setTimeout(r, 0));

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
      assert.match(f.help, /Leave blank to use the driver's value, or 100 W if it gives none/);
      assert.match(f.help, /inverter runs on the battery/);
    }
  });

  it("renders an idle tolerance line per battery with its name escaped", () => {
    const html = tab.render({
      field: () => "", escHtml: (s) => "[" + s + "]",
      config: { batteries: {}, drivers: [{ name: "inv", battery_capacity_wh: 10000 }] },
    });
    assert.match(html, /battery-idle-source" data-battery="\[inv\]"/);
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
    const { hosts, idleHosts, inputs, ctx } = setup(null, false);
    tab.after(ctx);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(hosts[0].textContent, "x");
    assert.equal(idleHosts[0].textContent, "");
    assert.ok(inputs.every((i) => i.placeholder === ""));
  });
});

describe("Settings → Batteries idle tolerance source", () => {
  const idle = (rows) => ({ battery_idle_tolerance: rows });

  it("shows the driver's value and puts it in the blank field", async () => {
    const { idleHosts, inputs, ctx } = setup(idle({ inv: { w: 150, source: "driver", driver_w: 150 } }));
    tab.after(ctx);
    await settle();
    assert.equal(idleHosts[0].textContent, "Idle tolerance: 150 W · from the driver");
    assert.equal(inputs[1].placeholder, "150");
    assert.equal(inputs[0].placeholder, "", "only the idle tolerance field");
  });

  it("names the owner's value and what a cleared field falls back to", async () => {
    const { idleHosts, inputs, ctx } = setup(idle({ inv: { w: 200, source: "config", driver_w: 150 } }));
    tab.after(ctx);
    await settle();
    assert.equal(idleHosts[0].textContent, "Idle tolerance: 200 W · from config · the driver gives 150 W");
    assert.equal(inputs[1].placeholder, "150");
  });

  it("says FTW's default when neither the owner nor the driver gives one", async () => {
    const { idleHosts, inputs, ctx } = setup(idle({ inv: { w: 100, source: "default", driver_w: null } }));
    tab.after(ctx);
    await settle();
    assert.equal(idleHosts[0].textContent, "Idle tolerance: 100 W · FTW's default");
    assert.equal(inputs[1].placeholder, "100");
  });

  it("keeps each battery's own value", async () => {
    const { idleHosts, inputs, ctx } = setup(idle({
      inv: { w: 150, source: "driver", driver_w: 150 },
      second: { w: 300, source: "config", driver_w: null },
    }), true, ["inv", "second"]);
    tab.after(ctx);
    await settle();
    assert.deepEqual(idleHosts.map((h) => h.textContent), [
      "Idle tolerance: 150 W · from the driver", "Idle tolerance: 300 W · from config"]);
    // A cleared field on "second" means FTW's default, which the help names.
    assert.deepEqual(inputs.slice(1).map((i) => i.placeholder), ["150", ""]);
  });

  it("changes nothing when an older Core omits it", async () => {
    const { hosts, idleHosts, inputs, ctx } = setup(floors(
      { source: "config", fract: 0.18, config_fract: 0.18, mismatch: false },
      { source: "unknown", fract: null }));
    tab.after(ctx);
    await settle();
    assert.ok(hosts[0].children[0].endsWith("from config"), "the floor lines still show");
    assert.equal(idleHosts[0].textContent, "");
    assert.ok(inputs.every((i) => i.placeholder === ""));
  });

  it("shows nothing for a battery the status does not list or a row it cannot read", async () => {
    for (const row of [undefined, { w: "150", source: "driver" }, { w: 150, source: "guess" }]) {
      const { idleHosts, inputs, ctx } = setup(idle(row ? { inv: row } : { other: { w: 150, source: "driver", driver_w: 150 } }));
      tab.after(ctx);
      await settle();
      assert.equal(idleHosts[0].textContent, "", JSON.stringify(row));
      assert.equal(inputs[1].placeholder, "", JSON.stringify(row));
    }
  });
});
