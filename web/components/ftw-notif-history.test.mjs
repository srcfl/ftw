import assert from "node:assert/strict";
import { it } from "node:test";

// Exercise the real row renderer and bell count without a DOM or network.
let History;
globalThis.HTMLElement = class {};
globalThis.customElements = { define(name, component) {
  if (name === "ftw-notif-history") History = component;
} };
await import("./ftw-notif-history.js");
delete globalThis.HTMLElement;
delete globalThis.customElements;

function history(rows) {
  return Object.assign(Object.create(History.prototype), {
    _fetchRows: async () => rows,
    _failHours: () => 24,
    _updateDot() {},
  });
}

const row = (status, error = "") => ({
  ts_ms: Date.now(), event_type: "owner.added", title: "A new owner", body: "", status, error,
});

// FTW Cloud holds the notice and the box cannot see it leave (#1785): the
// row must not claim it was sent, nor count as a failure on the bell.
it("shows a notice FTW Cloud holds as queued, not sent", async () => {
  const h = history([row("queued")]);
  const html = h._row(row("queued"));
  assert.match(html, /<tr class="queued">/);
  assert.match(html, /queued/);
  assert.doesNotMatch(html, /sent|failed/);
  await h._refreshBadge();
  assert.equal(h._failCount, 0);
});

it("keeps sent and failed rows as they were", async () => {
  const h = history([row("sent"), row("failed", "no phone or service to send to")]);
  assert.match(h._row(row("sent")), /✓ sent/);
  assert.match(h._row(row("failed", "boom")), /✗ failed[\s\S]*boom/);
  await h._refreshBadge();
  assert.equal(h._failCount, 1);
});

// A card that refuses writes is a fault of now: the bell counts it however
// old it is, and the row does not claim it was sent.
it("shows a fault that lasts now on the bell", async () => {
  const card = { ...row("ongoing"), ts_ms: Date.now() - 3 * 86400000, event_type: "storage_failing", title: "FTW cannot save new readings" };
  const h = history([card]);
  const html = h._row(card);
  assert.match(html, /<tr class="ongoing">/);
  assert.match(html, /● now/);
  assert.doesNotMatch(html, /sent|failed/);
  await h._refreshBadge();
  assert.equal(h._failCount, 1);
});

// The bell names the event in words, not its code.
it("names the event in words", () => {
  const h = history([]);
  const html = h._row(row("sent"));
  assert.match(html, /<td>Owner added<\/td>/);
  assert.doesNotMatch(html, /owner\.added/);
  assert.match(h._row({ ...row("sent"), event_type: "driver_offline", driver: "inv" }), /<td>A device goes offline · inv<\/td>/);
});
