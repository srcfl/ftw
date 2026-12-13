import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

// The research panel says whether this box shares and how far it has come,
// and its button must match: on shows "Stop sharing…" ("Stop and delete…"
// for a box that began sharing when stopping deleted), off shows "Share with
// research". research.js is a plain IIFE, loaded under a shim.

const source = readFileSync(new URL("./settings/tabs/research.js", import.meta.url), "utf8");

function loadTab() {
  const win = { FTWSettings: { tabs: {} } };
  const sandbox = {
    window: win,
    setTimeout: () => 0,
    document: { getElementById: () => null },
    fetch: () => new Promise(() => {}),
    JSON, Object, String, Math, Date, isNaN, console,
  };
  vm.runInNewContext(source, sandbox);
  return win.FTWSettings.research;
}

describe("research panel", () => {
  const panel = loadTab();
  const { stateLine, previewRows } = panel._pure;

  it("says off, and why when a partner controls the site", () => {
    assert.equal(stateLine({ sharing: false, allowed: true }), "Off.");
    assert.equal(stateLine({ sharing: false, allowed: false }), "Off. A partner controls this site.");
    assert.equal(stateLine({ sharing: false, allowed: true, deletes_pending: 1 }), "Off. Deleting what was sent…");
  });

  it("counts days sent and says whether the backlog is in", () => {
    const going = stateLine({ sharing: true, allowed: true, sent_episodes: 1, backfill_done: false });
    assert.match(going, /^On\. 1 day sent\. Older days are still going\.$/);
    const done = stateLine({ sharing: true, allowed: true, sent_episodes: 300, backfill_done: true, last_error: "research: x answered 503" });
    assert.match(done, /300 days sent\. All older days are in\. Last try failed: research: x answered 503$/);
    assert.equal(stateLine({ sharing: true, allowed: false }), "Paused: a partner controls this site.");
  });

  it("sums up an episode", () => {
    const rows = previewRows({
      start_ms: Date.UTC(2026, 10, 19, 23), episode_id: "ftw-abababab-d20261120",
      coverage: { load: 0.98 }, forecast_issues: { 0: {}, 4: {} }, plans: { 0: {} },
      site: { battery: { capacity_wh: 10240 }, drivers: ["sungrow", "easee"], weather_cell: { south_deg: 55.5, west_deg: 13, height_deg: 0.5, width_deg: 1 } },
    });
    const byLabel = Object.fromEntries(rows);
    assert.equal(byLabel.Forecasts, "2 of 24 hours");
    assert.equal(byLabel.Plans, "1 of 24 hours");
    assert.equal(byLabel.Battery, "10.2 kWh");
    assert.equal(byLabel.Drivers, "sungrow, easee");
    assert.equal(byLabel["Weather square"], "55.5–56° N, 13–14° E");
    assert.match(byLabel.Slots, /98 % with load/);
  });

  it("renders the button hidden until the box answers", () => {
    const html = panel.render();
    assert.match(html, /<legend>Research<\/legend>/);
    assert.match(html, /id="research-toggle"[^>]*hidden/);
    assert.match(html, /Stopping ends the uploads\./);
    assert.match(html, /id="research-id"[^>]*hidden/);
  });

  it("keeps the old promise only where the box says stopping deletes", () => {
    const { stopWords } = panel._pure;
    const id = "0123456789abcdef0123456789abcdef";
    assert.equal(stopWords({ sharing: true, stop_deletes: true, research_id: id }).button, "Stop and delete…");
    assert.equal(stopWords({ sharing: true, research_id: id }).button, "Stop and delete…", "an older box deletes");
    const keeps = stopWords({ sharing: true, stop_deletes: false, research_id: id });
    assert.equal(keeps.button, "Stop sharing…");
    assert.match(keeps.confirm, /Days already sent stay with research\./);
    assert.match(keeps.confirm, new RegExp("support@sourceful\\.energy: " + id + "\\."));
    assert.doesNotMatch(stopWords({ sharing: true, stop_deletes: false }).confirm, /support@/);
  });
});
