import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { maintenanceHTML, updateOldHistoryNotice } from "./history-maintenance.js";

test("maintenance shows saved progress, write freshness and failures without a false percentage", () => {
  const status = { state: "pending", work: { sample_archive: { file: "2026-06-04", operation: "copy_samples", rows_done: 10240 } } };
  const html = maintenanceHTML(status, { last_commit_ms: 99000 }, { now: 100000 });
  assert.match(html, /History work will continue automatically/);
  assert.match(html, /saved readings in the background/);
  assert.match(html, /You do not need to do anything/);
  assert.doesNotMatch(html, /import|Older history will continue/);
  assert.match(html, /10,240 records processed/);
  assert.match(html, /saved the latest measurements 1 s ago/);
  assert.doesNotMatch(html, /%|<progress/);
  assert.match(maintenanceHTML({ ...status, last_error: "disk <failed>" }), /disk &lt;failed&gt;/);
  assert.match(maintenanceHTML(status, null, { connected: false }), /status unavailable/);
  assert.equal(maintenanceHTML({ state: "complete" }), "");
});
test("a routine pending pass with no reported backlog stays quiet after restart", () => {
  const status = { state: "pending", started_ms: 1000, runs: 1, failures: 0, rows_done: 0 };
  assert.equal(maintenanceHTML(status, { last_commit_ms: 99000 }, { now: 100000 }), "");
  assert.equal(maintenanceHTML({ ...status, work: {} }), "");
});
test("pending work retains a known total even before the first row finishes", () => {
  const html = maintenanceHTML({ state: "pending", rows_done: 0, rows_total: 100 });
  assert.match(html, /0 of 100 records processed/);
  assert.match(html, /continue automatically/);
});
test("history errors and failed writes bypass quiet pending and short running passes", () => {
  for (const state of ["pending", "running"]) {
    const status = { state, started_ms: 99000, rows_done: 0 };
    const options = { now: 100000 };
    assert.match(maintenanceHTML({ ...status, last_error: "disk <failed>" }, null, options), /Saved history needs attention/);
    const html = maintenanceHTML(status, { last_error: "disk <full>", last_commit_ms: 99000 }, options);
    assert.match(html, /FTW cannot save new readings/);
    assert.match(html, /disk &lt;full&gt;/);
    assert.doesNotMatch(html, /You do not need to do anything|FTW saved the latest/);
  }
  assert.match(maintenanceHTML({ state: "failed" }), /Saved history needs attention/);
  const both = maintenanceHTML({ state: "pending", last_error: "summary unavailable" }, { last_error: "disk full" });
  assert.match(both, /New readings: disk full/);
  assert.match(both, /Saved history: summary unavailable/);
  for (const state of ["complete", "not_started"]) {
    assert.match(maintenanceHTML({ state }, { last_error: "disk full" }), /FTW cannot save new readings/);
  }
});
test("lost contact shows the last report without claiming fresh writes", () => {
  for (const state of ["pending", "running"]) {
    const html = maintenanceHTML({ state, started_ms: 99000 }, { last_commit_ms: 99000 }, { now: 100000, connected: false });
    assert.match(html, /History status unavailable/);
    assert.match(html, /last history report/);
    assert.doesNotMatch(html, /You do not need to do anything|FTW saved the latest/);
  }
});
test("backup and long running passes explain the task and user action", () => {
  assert.match(maintenanceHTML({ state: "paused" }), /after the backup.*You do not need to do anything/);
  assert.equal(maintenanceHTML({ state: "running", started_ms: 99000 }, null, { now: 100000 }), "");
  const html = maintenanceHTML({ state: "running", started_ms: 1000 }, { last_commit_ms: 99000 }, { now: 100000 });
  assert.match(html, /Organizing saved history/);
  assert.match(html, /keep charts fast and storage within its limits/);
  assert.match(html, /FTW saved the latest measurements 1 s ago/);
});

// A page with the little of the DOM the notice touches, and storage that
// outlives a reload.
function dashboard(stored = new Map()) {
  let notice = null;
  globalThis.localStorage = {
    getItem: key => stored.get(key) ?? null,
    setItem: (key, value) => stored.set(key, value),
    removeItem: key => stored.delete(key),
  };
  globalThis.document = {
    getElementById: () => notice,
    querySelector: () => ({ parentNode: { insertBefore(el) { notice = el; } } }),
    createElement: () => {
      const button = { addEventListener(_, fn) { button.click = fn; } };
      return { setAttribute() {}, querySelector: () => button, remove() { notice = null; } };
    },
  };
  return { text: () => notice?.innerHTML ?? "", close: () => notice.querySelector("button").click() };
}
const history = state => ({ status: "ok", history_storage: { migration: { state: "complete" }, series_hour: { state } } });

test("the old history notice shows only on a box with history left to import", () => {
  const page = dashboard();
  for (const health of [history("complete"), history("unavailable"), { status: "ok", history_storage: {} }, { status: "starting" }, null]) {
    updateOldHistoryNotice(health);
    assert.equal(page.text(), "");
  }
  updateOldHistoryNotice(history("not_imported"));
  assert.match(page.text(), /Some older device charts are missing/);
  assert.match(page.text(), /Site charts, energy and cost are complete/);
  assert.match(page.text(), /the old files are still on the box/);
  assert.match(page.text(), /Go back to v0\.198/);
  updateOldHistoryNotice(null);
  assert.notEqual(page.text(), "", "a lost connection says nothing about the history");
  updateOldHistoryNotice(history("complete"));
  assert.equal(page.text(), "");
});
test("a closed old history notice stays closed over a reload, until the import is complete", async () => {
  const stored = new Map();
  let page = dashboard(stored);
  updateOldHistoryNotice(history("not_imported"));
  page.close();
  assert.equal(page.text(), "");
  updateOldHistoryNotice(history("not_imported"));
  assert.equal(page.text(), "");
  page = dashboard(stored);
  const reloaded = await import("./history-maintenance.js?reloaded");
  reloaded.updateOldHistoryNotice(history("not_imported"));
  assert.equal(page.text(), "");
  reloaded.updateOldHistoryNotice(history("complete"));
  reloaded.updateOldHistoryNotice(history("not_imported"));
  assert.notEqual(page.text(), "");
});
test("the dashboard passes each health answer to both history banners", () => {
  const app = readFileSync(new URL("./app.js", import.meta.url), "utf8");
  assert.match(app, /ui\.updateMaintenanceBanner\(health\); ui\.updateOldHistoryNotice\(health\);/);
});
test("a card that refuses writes is told plainly, with what to do", () => {
  const html = maintenanceHTML({ state: "complete" }, { last_error: "open /app/data/history.journal: input/output error disk I/O error (4618)" });
  assert.match(html, /FTW cannot save new readings/);
  assert.match(html, /memory card may be failing/);
  assert.match(html, /Control keeps running/);
  assert.match(html, /replace the card/);
  assert.match(html, /href="https:\/\/github\.com\/srcfl\/ftw\/blob\/master\/docs\/backup-and-restore\.md#when-ftw-reports-damage-on-the-disk"/);
  assert.doesNotMatch(html, /report it/);
  // The card's own words stay out of the owner's sight, for support.
  assert.match(html, /<details><summary>Details for support<\/summary><p class="err">New readings: open \/app\/data\/history\.journal/);
});
test("the old history notice gives way while the card refuses writes", async () => {
  const page = dashboard();
  const { updateOldHistoryNotice } = await import("./history-maintenance.js?card");
  const failing = history("not_imported");
  failing.history_storage.writer = { last_error: "disk I/O error (4618)" };
  updateOldHistoryNotice(failing);
  assert.equal(page.text(), "");
  updateOldHistoryNotice(history("not_imported"));
  assert.match(page.text(), /Some older device charts are missing/);
  updateOldHistoryNotice(failing);
  assert.equal(page.text(), "");
});
