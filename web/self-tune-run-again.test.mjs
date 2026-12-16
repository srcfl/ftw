import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("./models.js", import.meta.url), "utf8");

function element() {
  const listeners = new Map();
  return {
    className: "",
    classList: { add() {}, contains() { return false; }, remove() {} },
    innerHTML: "",
    style: {},
    textContent: "",
    addEventListener(name, handler) { listeners.set(name, handler); },
    click() { listeners.get("click")?.({ target: this }); },
    querySelectorAll() { return []; },
  };
}

async function loadSelfTune({ observeOnly = false, active = false, answer = () => null } = {}) {
  const elements = new Map([
    ["models-grid", element()],
    ["self-tune-btn", element()],
    ["self-tune-modal", element()],
    ["self-tune-close", element()],
    ["self-tune-start", element()],
    ["self-tune-cancel", element()],
    ["self-tune-body", element()],
    ["self-tune-status", element()],
  ]);
  const requests = [];
  const document = {
    body: element(),
    addEventListener() {},
    createElement() { return element(); },
    getElementById(id) { return elements.get(id) || null; },
  };
  const intervals = new Map();
  const fetch = async (path, options = {}) => {
    requests.push({ path, options });
    const override = answer(path, options);
    if (override) return override;
    const payload = path === "/api/battery_models"
      ? { bat_a: {} }
      : path === "/api/self_tune/status"
        ? {
            active,
            current_battery: "bat_a", battery_index: 0, battery_total: 1,
            current_step: "stabilize", step_elapsed_s: 0, total_elapsed_s: 0,
            before: { bat_a: { tau_s: 1, gain: 1 } },
            after: { bat_a: { tau_s: 2, gain: 2 } },
          }
        : path === "/api/status"
          ? { drivers: { bat_a: { bat_w: 0, observe_only: observeOnly } } }
          : {};
    return { ok: true, json: async () => payload };
  };

  vm.runInNewContext(source, {
    clearInterval(id) { intervals.delete(id); },
    document,
    fetch,
    setInterval(fn) { intervals.set(intervals.size + 1, fn); return intervals.size; },
    window: {},
  });
  elements.get("self-tune-btn").click();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  return { elements, requests, intervals };
}

test("Run again reuses the completed battery selection", async () => {
  const { elements, requests } = await loadSelfTune();
  elements.get("self-tune-start").click();
  await new Promise((resolve) => setImmediate(resolve));

  const start = requests.find((request) => request.path === "/api/self_tune/start");
  assert.ok(start);
  assert.deepEqual(JSON.parse(start.options.body), { batteries: ["bat_a"] });
});

test("Run again does not select an observe-only battery", async () => {
  const { elements, requests } = await loadSelfTune({ observeOnly: true });
  elements.get("self-tune-start").click();
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(requests.some((request) => request.path === "/api/self_tune/start"), false);
  assert.equal(elements.get("self-tune-status").textContent, "Select at least one battery");
});

const unauthorized = { ok: false, status: 401, json: async () => ({ error: "unauthorized" }) };
const settle = async () => {
  for (let i = 0; i < 4; i += 1) await new Promise((resolve) => setImmediate(resolve));
};

// The calibration steps the battery until the box ends it. The page must not
// report an end the box did not confirm, and must keep showing progress.
test("a failed Cancel keeps the calibration on screen", async () => {
  let failCancel = true;
  const { elements, intervals } = await loadSelfTune({
    active: true,
    answer: (path) => (path === "/api/self_tune/cancel" && failCancel ? unauthorized : null),
  });
  assert.equal(intervals.size, 1, "polling started for an active calibration");

  elements.get("self-tune-cancel").click();
  await settle();
  assert.equal(elements.get("self-tune-status").textContent, "Cancel failed: unauthorized");
  assert.equal(intervals.size, 1, "polling stopped although the box did not cancel");
  assert.equal(elements.get("self-tune-cancel").style.display, "inline-block");

  failCancel = false;
  elements.get("self-tune-cancel").click();
  await settle();
  assert.equal(elements.get("self-tune-status").textContent, "Cancelled");
  assert.equal(intervals.size, 0);
});

test("a failed status poll keeps polling and shows the error", async () => {
  let failStatus = false;
  const { elements, intervals } = await loadSelfTune({
    active: true,
    answer: (path) => (path === "/api/self_tune/status" && failStatus ? unauthorized : null),
  });
  failStatus = true;
  [...intervals.values()][0]();
  await settle();
  assert.equal(intervals.size, 1, "polling stopped on an error answer");
  assert.equal(elements.get("self-tune-status").textContent, "Status unavailable: unauthorized");
  assert.equal(elements.get("self-tune-cancel").style.display, "inline-block");
});

test("a good status check clears the status error and nothing else", async () => {
  let failing = null;
  const { elements, intervals } = await loadSelfTune({
    active: true,
    answer: (path) => (path === failing ? unauthorized : null),
  });
  const status = elements.get("self-tune-status");
  const poll = async () => { [...intervals.values()][0](); await settle(); };
  failing = "/api/self_tune/status";
  await poll();
  assert.equal(status.textContent, "Status unavailable: unauthorized");

  failing = "/api/self_tune/cancel";
  await poll();
  assert.equal(status.textContent, "");

  elements.get("self-tune-cancel").click();
  await settle();
  await poll();
  assert.equal(status.textContent, "Cancel failed: unauthorized");
});
