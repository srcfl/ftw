import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const script = readFileSync(new URL("./driver-lab.js", import.meta.url), "utf8");
const source = '-- <img src=x onerror="alert(1)">\n';
const draft = {
  id: "charger-draft", sha256: "a".repeat(64), size_bytes: source.length, received_bytes: source.length,
  state: "ready", assistant: "agent:claude",
};
const running = {
  ...draft,
  temporary_trial: {
    device: "Garage charger", state: "observed", started_at_ms: Date.now(), expires_at_ms: Date.now() + 300000,
    metrics: [{ name: "reading_w", value: 731, unit: "W" }],
  },
};
const flush = () => new Promise(resolve => setImmediate(resolve));

function harness(respond, confirm = () => true) {
  const elements = [];
  const calls = [];
  const timers = new Map();
  let nextTimer = 0;
  const document = {
    hidden: false,
    createElement(tag) {
      const el = {
        tag, children: [], events: {}, textContent: "", hidden: false, open: false, isConnected: true,
        appendChild(child) { child.parentElement = this; this.children.push(child); },
        replaceChildren() { this.children.forEach(child => { child.isConnected = false; }); this.children = []; },
        setAttribute(name, value) { this[name] = value; },
        closest(selector) {
          for (let el = this; el; el = el.parentElement) {
            if (el.closed || (selector.includes("[hidden]") && el.hidden)) return el;
          }
          return null;
        },
        addEventListener(event, callback) { this.events[event] = callback; },
        click() { this.events.click?.(); },
        fire(event) { this.events[event]?.(); },
      };
      elements.push(el);
      return el;
    },
  };
  const listeners = {};
  const window = {
    confirm,
    addEventListener(event, callback) { (listeners[event] ||= []).push(callback); },
    setTimeout(callback) { timers.set(++nextTimer, callback); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
  };
  vm.runInNewContext(script, { window, document });
  const panel = document.createElement("div");
  panel.hidden = true;
  window.FTWSettings.mountDriverLab(panel, async (path, request) => {
    assert.equal(path, "/api/driver-lab/review");
    assert.equal(request.method, "POST");
    const body = JSON.parse(request.body);
    calls.push(body);
    const reply = body.action === "source" ? { id: body.id, sha256: body.sha256, source } : respond(body);
    return { status: reply.status || 200, ok: !reply.status, json: async () => reply };
  });
  const visible = el => el.isConnected && (!el.parentElement || visible(el.parentElement));
  return {
    panel, calls, timers,
    raise(event) { (listeners[event] || []).forEach(callback => callback()); },
    details: panel.children[0],
    byText: text => elements.filter(visible).findLast(el => el.textContent === text),
    matching: pattern => elements.filter(visible).findLast(el => pattern.test(el.textContent)),
    fireTimer() {
      const [id, callback] = timers.entries().next().value;
      timers.delete(id);
      callback();
    },
  };
}

test("the panel stays hidden when the owner endpoint refuses access", async () => {
  const rig = harness(() => ({ status: 403 }));
  await flush();
  assert.equal(rig.panel.hidden, true);
  assert.equal(rig.timers.size, 0);
});

test("a refused list stops every later request", async () => {
  const rig = harness(() => ({ status: 404 }));
  await flush();
  rig.details.open = true;
  rig.details.fire("toggle");
  await flush();
  assert.deepEqual(rig.calls, [{ action: "list" }]);
  assert.equal(rig.timers.size, 0);
});

test("signing in lifts a 401, but not a 403", async () => {
  let status = 401;
  const rig = harness(() => (status ? { status } : { drafts: [running] }));
  await flush();
  assert.equal(rig.panel.hidden, true);
  status = 0;
  rig.raise("ftw-owner-ready");
  await flush();
  assert.equal(rig.calls.length, 2);
  assert.equal(rig.panel.hidden, false, "the owner sees the trial after signing in");

  status = 403;
  const refused = harness(() => (status ? { status } : { drafts: [running] }));
  await flush();
  status = 0;
  refused.raise("ftw-owner-ready");
  await flush();
  assert.deepEqual(refused.calls, [{ action: "list" }]);
  assert.equal(refused.panel.hidden, true);
});

test("the panel stays hidden when no assistant staged a draft", async () => {
  const rig = harness(() => ({ drafts: [] }));
  await flush();
  assert.equal(rig.panel.hidden, true);
});

test("the owner sees the running trial, and the exact source as text once opened", async () => {
  const rig = harness(() => ({ drafts: [running] }));
  await flush();
  assert.equal(rig.panel.hidden, false);
  assert.equal(rig.details.open, true, "a running trial opens the section");
  assert.equal(rig.byText(source), undefined, "the list carries no source");
  const code = rig.byText("Lua source").parentElement;
  code.open = true;
  code.fire("toggle");
  await flush();
  assert.deepEqual(rig.calls.at(-1), { action: "source", id: draft.id, sha256: draft.sha256 });
  assert.ok(rig.byText(source), "source shown as plain text");
  assert.ok(rig.matching(/^Garage charger · Running with fresh readings · reverts in [45]:\d\d$/));
  assert.ok(rig.byText("reading_w · 731 W"));
  assert.ok(rig.byText("Revert now"));
  assert.equal(rig.byText("Discard"), undefined);
});

test("a source the owner opened stays open across polls", async () => {
  const rig = harness(() => ({ drafts: [running] }));
  await flush();
  const code = rig.byText("Lua source").parentElement;
  code.open = true;
  code.fire("toggle");
  rig.fireTimer();
  await flush();
  const redrawn = rig.byText("Lua source").parentElement;
  assert.notEqual(redrawn, code);
  assert.equal(redrawn.open, true);
  assert.ok(rig.byText(source));
  assert.equal(rig.calls.filter(call => call.action === "source").length, 1, "the source is read once");
});

test("a draft without a trial leaves the section closed", async () => {
  const rig = harness(() => ({ drafts: [draft] }));
  await flush();
  assert.equal(rig.panel.hidden, false);
  assert.equal(rig.details.open, false);
  assert.equal(rig.timers.size, 0);
});

test("revert, keep and discard name the exact draft", async () => {
  let current = running;
  const rig = harness(body => {
    if (body.action === "list") return { drafts: [current] };
    current = { ...draft, temporary_trial: { ...running.temporary_trial, state: body.action === "keep" ? "kept" : "ended" } };
    return body.action === "discard" ? { discarded: true } : { ...current };
  });
  await flush();
  rig.byText("Revert now").click();
  await flush();
  await flush();
  const exact = { id: draft.id, sha256: draft.sha256 };
  assert.deepEqual(rig.calls.slice(-2), [{ action: "revert", ...exact }, { action: "list" }]);
  assert.ok(rig.matching(/^Garage charger · Ended$/));
  rig.byText("Discard").click();
  await flush();
  assert.deepEqual(rig.calls.at(-2), { action: "discard", ...exact });
});

test("keep asks the owner first", async () => {
  let asked = "";
  const rig = harness(body => body.action === "list" ? { drafts: [running] } : { ...running },
    question => { asked = question; return false; });
  await flush();
  rig.byText("Keep").click();
  await flush();
  assert.match(asked, /Garage charger/);
  assert.match(asked, /can write to the device/);
  assert.deepEqual(rig.calls, [{ action: "list" }]);
});

test("a poll due after closing Settings performs no request", async () => {
  const rig = harness(() => ({ drafts: [running] }));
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

test("a poll under a hidden ancestor performs no request", async () => {
  const rig = harness(() => ({ drafts: [running] }));
  await flush();
  const calls = rig.calls.length;
  rig.panel.parentElement = { hidden: true };
  rig.fireTimer();
  await flush();
  assert.equal(rig.calls.length, calls);
});
