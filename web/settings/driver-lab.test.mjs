import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const script = readFileSync(new URL("./driver-lab.js", import.meta.url), "utf8");
const source = '-- <img src=x onerror="alert(1)">\n';
const draft = { id: "charger-draft", sha256: "a".repeat(64), size_bytes: source.length, received_bytes: source.length, state: "ready" };
const target = { name: "Garage charger", topic: "charger/garage/state" };
const flush = () => new Promise(resolve => setImmediate(resolve));

function harness(respond, editorForProbe, settingsForProbe) {
  const elements = [];
  const calls = [];
  const timers = new Map();
  const downloads = [];
  let nextTimer = 0;
  const document = {
    hidden: false,
    createElement(tag) {
      const el = {
        tag, children: [], events: {}, textContent: "", hidden: false, disabled: false, checked: false,
        open: false, isConnected: true, value: "",
      appendChild(child) { child.parentElement = this; this.children.push(child); },
        replaceChildren() { this.children = []; },
        get options() { return this.children; },
        setAttribute(name, value) { this[name] = value; },
        closest() { return this.closed ? this : null; },
        addEventListener(event, callback) { this.events[event] = callback; },
        click() {
          if (this.download) downloads.push(this.download);
          if (!this.disabled) this.events.click?.();
        },
        fire(event) { this.events[event]?.(); },
      };
      elements.push(el);
      return el;
    },
  };
  const window = {
    confirm: () => true,
    setTimeout(callback) { timers.set(++nextTimer, callback); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
  };
  vm.runInNewContext(script, {
    window, document, Blob,
    URL: { createObjectURL: () => "blob:ftw-test", revokeObjectURL() {} },
  });
  const panel = document.createElement("div");
  panel.hidden = true;
  window.FTWSettings.mountDriverLab(panel, async (path, request) => {
    assert.equal(path, "/api/driver-lab/review");
    assert.equal(request.method, "POST");
    const body = JSON.parse(request.body);
    calls.push(body);
    const reply = respond(body);
    return { status: reply.status || 200, ok: !reply.status, json: async () => reply };
  }, editorForProbe, settingsForProbe);
  return {
    panel, calls, timers, downloads,
    details: panel.children[0],
    byID: id => elements.find(el => el.id === id),
    byText: text => elements.find(el => el.textContent === text),
    byLabel: label => elements.find(el => el["aria-label"] === label),
    byType: type => elements.find(el => el.type === type),
    fireTimer() {
      const [id, callback] = timers.entries().next().value;
      timers.delete(id);
      callback();
    },
  };
}

test("the fixture shows where Lua ran and cannot open the live driver editor", async () => {
  const observation = {
    ...draft, state: "passed", fixture_result: {
      input: "synthetic_http", runtime: "ftw_lua",
      result: { metrics: [{ name: "hp_indoor_temp_c", value: -5, unit: "°C" }] },
    },
  };
  const rig = harness(body => {
    assert.equal(body.action, "list");
    return { drafts: [observation], targets: [] };
  }, () => { throw new Error("opened a live editor for synthetic evidence"); });
  await flush();
  rig.details.open = true;
  rig.details.fire("toggle");
  await flush();
  rig.byID("driver-lab-draft").value = "0";
  rig.byID("driver-lab-draft").fire("change");
  assert.ok(rig.byText("Read-only test passed · Executed in FTW on this box using synthetic MyUplink HTTP responses"));
  assert.ok(rig.byText("hp_indoor_temp_c · -5 °C"));
  assert.equal(rig.byText("Open reviewed Lua in editor").hidden, true);
});

test("the owner reviews exact source, selects one MQTT topic, then can download the passed draft", async () => {
  let current = draft;
  const rig = harness(body => {
    if (body.action === "list") return { drafts: [current], targets: [target] };
    if (body.action === "read" || body.action === "handoff") return { draft: { ...current, source } };
    assert.equal(body.action, "test");
    current = { ...draft, state: "testing" };
    return { draft: current };
  });
  await flush();
  assert.equal(rig.panel.hidden, false);
  rig.details.open = true;
  rig.details.fire("toggle");
  await flush();
  const picker = rig.byID("driver-lab-draft");
  picker.value = "0";
  picker.fire("change");
  const run = rig.byText("Run read-only test");
  assert.equal(run.disabled, true);
  rig.byText("Review Lua source").click();
  await flush();
  assert.equal(rig.byLabel("Reviewed Lua source").textContent, source);
  assert.ok(rig.byText("The test reads one fresh MQTT message. The assistant receives the readings and diagnostics that the Lua draft produces from that message. Choose a topic you want to share."));
  assert.equal(run.disabled, true);
  const topic = rig.byID("driver-lab-target");
  topic.value = "0";
  topic.fire("change");
  assert.equal(run.disabled, false);
  run.click();
  await flush();
  const exact = { id: draft.id, sha256: draft.sha256 };
  assert.deepEqual(rig.calls.slice(-2), [
    { action: "read", ...exact },
    { action: "test", ...exact, target: target.name, topic: target.topic },
  ]);
  assert.equal(rig.byText("Download reviewed Lua").hidden, true);
  current = {
    ...draft, state: "passed", probe: { target: target.name, topic: target.topic, observed_at_ms: 1796730000000, readings: [{ power_w: 22 }] },
  };
  rig.fireTimer();
  await flush();
  assert.match(rig.byLabel("Read-only test readings").children[0].textContent, /22 W reported by draft/);
  assert.equal(rig.timers.size, 0);
  const handoff = rig.byText("Download reviewed Lua");
  assert.equal(handoff.hidden, false);
  handoff.click();
  await flush();
  assert.deepEqual(rig.calls.at(-1), { action: "handoff", ...exact });
  assert.deepEqual(rig.downloads, ["ftw-assistant-aaaaaaaaaaaa.lua"]);
});

test("the draft section stays hidden if the owner endpoint refuses access", async () => {
  const rig = harness(() => ({ status: 403 }));
  await flush();
  assert.equal(rig.panel.hidden, true);
  assert.equal(rig.timers.size, 0);
});

test("follow-up tests need a separate choice and the owner can stop them", async () => {
  let current = draft;
  let authorized = false;
  const rig = harness(body => {
    if (body.action === "list") return { drafts: [current], targets: [{ ...target, topic: "" }], authorized };
    if (body.action === "read") return { draft: { ...current, source } };
    if (body.action === "revoke") {
      authorized = false;
      return { revoked: true };
    }
    assert.equal(body.action, "test");
    authorized = body.allow_followups;
    current = { ...draft, state: "testing" };
    return { draft: current };
  });
  await flush();
  rig.details.open = true;
  rig.details.fire("toggle");
  await flush();
  rig.byID("driver-lab-draft").value = "0";
  rig.byID("driver-lab-draft").fire("change");
  rig.byText("Review Lua source").click();
  await flush();
  rig.byID("driver-lab-target").value = "0";
  rig.byID("driver-lab-target").fire("change");
  const run = rig.byText("Run read-only test");
  const followup = rig.byType("checkbox");
  const topic = rig.byID("driver-lab-topic");
  assert.equal(followup.checked, false);
  topic.value = "charger/+/state";
  topic.fire("input");
  assert.equal(run.disabled, true);
  topic.value = target.topic;
  topic.fire("input");
  followup.checked = true;
  run.click();
  await flush();
  assert.equal(rig.calls.at(-1).allow_followups, true);
  assert.equal(rig.calls.at(-1).topic, target.topic);
  rig.fireTimer();
  await flush();
  const revoke = rig.byText("Stop assistant follow-up tests");
  assert.equal(revoke.parentElement.hidden, false);
  revoke.click();
  await flush();
  assert.deepEqual(rig.calls.at(-1), { action: "revoke" });
  assert.equal(revoke.parentElement.hidden, true);
});

test("editor review rechecks the handoff receipt and opens the returned source", async () => {
  const observed = { target: target.name, topic: target.topic, observed_at_ms: 1796730000000, readings: [{ power_w: 22 }] };
  const passed = { ...draft, state: "passed", probe: observed };
  const previews = [];
  const rig = harness(
    body => body.action === "list" ? { drafts: [passed], targets: [target] } : { draft: { ...passed, source } },
    probe => probe?.target === target.name ? reviewed => previews.push(reviewed.source) : null,
  );
  await flush();
  rig.byID("driver-lab-draft").value = "0";
  rig.byID("driver-lab-draft").fire("change");
  assert.equal(rig.byText("Open reviewed Lua in editor").disabled, true);
  rig.byText("Review Lua source").click();
  await flush();
  rig.byText("Open reviewed Lua in editor").click();
  await flush();
  assert.deepEqual(rig.calls.at(-1), { action: "handoff", id: draft.id, sha256: draft.sha256 });
  assert.deepEqual(previews, [source]);
});

test("the passed result can open matching regular charger settings without a request", async () => {
  const observed = { target: target.name, topic: target.topic, observed_at_ms: 1796730000000, readings: [{ power_w: 22 }] };
  const passed = { ...draft, state: "passed", probe: observed };
  let opened = 0;
  const rig = harness(
    () => ({ drafts: [passed, { ...passed, id: "another-draft", probe: { ...observed, topic: "charger/other/state" } }], targets: [target] }),
    null,
    probe => probe.topic === target.topic ? () => { opened++; } : null,
  );
  await flush();
  const picker = rig.byID("driver-lab-draft");
  picker.value = "0";
  picker.fire("change");
  const settings = rig.byText("Open charger settings");
  assert.equal(settings.hidden, false);
  settings.click();
  assert.equal(opened, 1);
  assert.deepEqual(rig.calls, [{ action: "list" }]);
  picker.value = "1";
  picker.fire("change");
  assert.equal(settings.hidden, true);
});

test("a poll due after closing Settings performs no request", async () => {
  const rig = harness(() => ({ drafts: [{ ...draft, state: "testing" }], targets: [target] }));
  await flush();
  rig.details.open = true;
  rig.details.fire("toggle");
  await flush();
  const calls = rig.calls.length;
  assert.equal(rig.timers.size, 1);
  rig.panel.closed = true;
  rig.fireTimer();
  await flush();
  assert.equal(rig.calls.length, calls);
  assert.equal(rig.timers.size, 0);
});
