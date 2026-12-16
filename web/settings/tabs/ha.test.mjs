// node --test web/settings/tabs/ha.test.mjs

import { describe, it } from "node:test";
import assert from "node:assert/strict";

globalThis.window = {};
await import("./ha.js");
const haTab = globalThis.window.FTWSettings.tabs.ha;
const { statusView } = haTab._pure;

describe("Home Assistant status", () => {
  it("shows disabled only when saved config is disabled", () => {
    assert.deepEqual(statusView({ enabled: false }, false), {
      className: "ha-status-indicator ha-off",
      text: "○  disabled in config",
    });
  });

  it("shows a failed bridge as enabled but not connected", () => {
    assert.deepEqual(statusView({
      enabled: true,
      connected: false,
      broker: "192.168.1.65:1883",
    }, true), {
      className: "ha-status-indicator ha-warn",
      text: "⚠  enabled but not connected to 192.168.1.65:1883  —  check broker + credentials",
    });
  });

  it("says FTW waits when no broker is known yet", () => {
    for (const broker of [undefined, ""]) {
      assert.deepEqual(statusView({ enabled: true, connected: false, broker }, true), {
        className: "ha-status-indicator ha-pending",
        text: "○  Waiting for an MQTT broker. Install the Mosquitto broker app in Home Assistant, or set a broker host below. FTW connects by itself.",
      });
    }
  });

  it("marks a checked but unsaved form without calling it disabled", () => {
    assert.deepEqual(statusView({ enabled: false }, true), {
      className: "ha-status-indicator ha-pending",
      text: "○  unsaved change — Save to enable",
    });
  });

  it("keeps the connected status details", () => {
    assert.deepEqual(statusView({
      enabled: true,
      connected: true,
      broker: "192.168.1.65:1883",
      sensors_announced: 12,
      last_publish_ms: 9_000,
    }, true, 10_000), {
      className: "ha-status-indicator ha-ok",
      text: "● connected to 192.168.1.65:1883  ·  12 sensors  ·  last publish 1s ago",
    });
  });
});

describe("Modbus proxy settings", () => {
  it("keeps an unused proxy absent and explains the write owner", () => {
    const config = {};
    const html = haTab.render({field: () => "", config});
    assert.equal(config.modbus_proxy, undefined);
    assert.match(html, /only read and FTW keeps control/);
    assert.match(html, /External control — FTW only reads/);
    assert.match(html, /Control stays external until you turn this off and restart/);
  });
  it("renders the proxy fieldset on the Integrations tab", () => {
    const html = haTab.render({
      field: function (label, path) { return "<span data-path=\"" + path + "\">" + label + "</span>"; },
      config: {},
    });
    assert.match(html, /Modbus TCP proxy/);
    assert.match(html, /modbus_proxy.enabled/);
    assert.match(html, /data-path="modbus_proxy.listen"/);
    assert.match(html, /modbus_proxy.allow_write/);
  });
});

describe("Home Assistant status polling", () => {
  // The status line is only worth asking for while someone can see it.
  function rig() {
    const indicator = { isConnected: true, className: "", textContent: "" };
    const modalClasses = new Set();
    const timers = new Map();
    const requests = [];
    const saved = {};
    for (const name of ["document", "fetch", "setInterval", "clearInterval"]) saved[name] = globalThis[name];
    globalThis.document = {
      hidden: false,
      getElementById: id => ({
        "ha-status-indicator": indicator,
        "settings-modal": { classList: { contains: name => modalClasses.has(name) } },
      })[id] || null,
      querySelector: () => null,
    };
    globalThis.fetch = path => {
      requests.push(path);
      return Promise.resolve({ ok: true, json: () => Promise.resolve({ enabled: false }) });
    };
    globalThis.setInterval = fn => { timers.set(timers.size + 1, fn); return timers.size; };
    globalThis.clearInterval = id => { timers.delete(id); };
    const restore = () => Object.assign(globalThis, saved);
    const tick = () => [...timers.values()].forEach(fn => fn());
    return { indicator, modalClasses, timers, requests, tick, restore };
  }

  it("stops when Settings closes", () => {
    const r = rig();
    try {
      haTab.after();
      assert.equal(r.timers.size, 1);
      r.modalClasses.add("hidden");
      r.tick();
      assert.equal(r.timers.size, 0, "the poll kept running after Settings closed");
      assert.deepEqual(r.requests, ["/api/ha/status"]);
    } finally { r.restore(); }
  });

  it("stops when another tab replaces the status line", () => {
    const r = rig();
    try {
      haTab.after();
      r.indicator.isConnected = false;
      r.tick();
      assert.equal(r.timers.size, 0);
    } finally { r.restore(); }
  });

  it("skips a hidden page and asks again when it shows", () => {
    const r = rig();
    try {
      haTab.after();
      globalThis.document.hidden = true;
      r.tick();
      assert.deepEqual(r.requests, ["/api/ha/status"]);
      globalThis.document.hidden = false;
      r.tick();
      assert.deepEqual(r.requests, ["/api/ha/status", "/api/ha/status"]);
    } finally { r.restore(); }
  });
});
