// Settings → Notifications names each rule in words, not by its code.

import assert from "node:assert/strict";
import test from "node:test";

globalThis.window = {};
globalThis.fetch = async () => ({ ok: false });
await import("../../notif-event-names.js");
await import("./notifications.js");
const tab = globalThis.window.FTWSettings.tabs.notifications;

test("rule headings read as words", () => {
  window._notifDefaults = {};
  const html = tab.render({
    field: () => "", help: () => "",
    config: { notifications: { events: [
      { type: "driver_offline" }, { type: "fuse_over_limit" }, { type: "storage_failing" },
    ] } },
  });
  assert.match(html, /<legend>A device goes offline<\/legend>/);
  assert.match(html, /<legend>Over the main fuse<\/legend>/);
  assert.match(html, /<legend>Storage failing<\/legend>/);
  assert.doesNotMatch(html, /<legend>[a-z]+_[a-z_]+<\/legend>/);
});
