// node --test web/claim-code.test.mjs
//
// A new box waits for its owner on FTW Cloud (ADR 0014). The welcome page
// and Settings → Access show its claim code, and nothing of it once the box
// has an owner.

import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import assert from "node:assert/strict";

// A small stand-in for the DOM: enough for the block claim-code.js draws.
function node(tag) {
  return {
    tag, children: [], attrs: {}, hidden: false, className: "", checked: false, disabled: false,
    listeners: {},
    set textContent(v) { this._text = v; if (v === "") this.children = []; },
    get textContent() { return (this._text || "") + this.children.map((c) => c.textContent).join(""); },
    appendChild(c) { this.children.push(c); return c; },
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(k, f) { this.listeners[k] = f; },
  };
}

let answers = [];
const calls = [];
globalThis.document = {
  createElement: node,
  createTextNode: (text) => ({ textContent: text }),
};
globalThis.window = {
  confirm: () => true,
  fetch: (path, init) => {
    calls.push([path, init && init.method, init && init.body]);
    const [status, body] = answers.shift();
    return Promise.resolve({ ok: status < 300, status, json: () => Promise.resolve(body) });
  },
};
await import("./claim-code.js");
const C = globalThis.window.FTWClaim;
const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

const waiting = { code: "7K2PQ-9XM4D", fromLabel: true, link: true, waiting: true, reachable: true };

describe("claim view", () => {
  it("shows the code and the line while the box waits", () => {
    const v = C.view(waiting, 0);
    assert.equal(v.code, "7K2PQ-9XM4D");
    assert.equal(v.say, "The box waits for its owner on FTW Cloud. Type this code when your assistant asks.");
    assert.equal(v.link, true);
    assert.equal(v.canSwitch, true);
  });

  it("shows an owner's box its code only when the box names it", () => {
    const guest = C.view({ owner: "device" }, 0);
    assert.equal(guest.code, "");
    assert.match(guest.say, /has an owner/);
    assert.match(C.view({ owner: "password" }, 0).say, /house password/);
    // Signed in, or on the box: the code, and why to keep it.
    const owner = C.view({ owner: "password", code: "7K2PQ-9XM4D" }, 0);
    assert.equal(owner.code, "7K2PQ-9XM4D");
    assert.match(owner.say, /proves the box is yours/);
  });

  it("says when the label's code no longer works", () => {
    assert.equal(C.view({ ...waiting, fromLabel: false, labelRetired: true }, 0).retired, C.RETIRED);
    assert.equal(C.view(waiting, 0).retired, "");
  });

  it("says why a box takes no claim", () => {
    assert.match(C.view({ ...waiting, link: false, waiting: false }, 0).say, /claim link is off/);
    const off = C.view({ ...waiting, reachable: false, waiting: false }, 0);
    assert.match(off.say, /cannot take a claim now/);
    assert.equal(off.canSwitch, false);
    const now = Date.UTC(2026, 11, 9, 10, 0);
    assert.match(C.view({ ...waiting, waiting: false, lockedUntilMs: now + 3_600_000 }, now).say, /Five wrong codes/);
    assert.equal(C.view({ ...waiting, lockedUntilMs: now - 1 }, now).say, C.WAITING);
  });
});

describe("claim block", () => {
  it("stays hidden on a box without the route", async () => {
    const slot = node("div");
    answers = [[404, {}]];
    assert.equal(await C.mount(slot), null);
    assert.equal(slot.hidden, true);
  });

  it("the welcome page shows nothing of a box with an owner", async () => {
    const slot = node("div");
    answers = [[200, { owner: "password", link: true, reachable: true }]];
    await C.mount(slot, { onlyCode: true });
    assert.equal(slot.hidden, true);
    answers = [[200, { owner: "password", code: "7K2PQ-9XM4D", link: true, reachable: true }]];
    await C.mount(slot, { onlyCode: true });
    assert.equal(slot.hidden, true);
  });

  // The page's one sign-in (lan-auth.js) answers the box's refusal and
  // tries again, so the block has no field of its own.
  it("leaves a guest at an owner's box to the one sign-in", async () => {
    const slot = node("div");
    calls.length = 0;
    answers = [[200, { owner: "device", labelRetired: false, reachable: true }]];
    await C.mount(slot, { reset: true });
    assert.equal(slot.hidden, false);
    assert.doesNotMatch(slot.textContent, /7K2PQ/);
    assert.equal(slot.children.some((c) => c.tag === "input"), false, "the block has a field of its own");
    const reset = slot.children.find((c) => c.tag === "button");
    answers = [[200, { owner: "device", code: "ABCDE-FGHJK", labelRetired: true, reachable: true }]];
    reset.listeners.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(calls.at(-1), ["/api/claim/reset", "POST", "{}"]);
    // The new code shows, with the label's retired, though a phone keeps
    // the box owned.
    assert.match(slot.textContent, /ABCDE-FGHJK/);
    assert.match(slot.textContent, /label no longer works/);
  });

  it("draws the code, turns the link off and resets", async () => {
    const slot = node("div");
    calls.length = 0;
    answers = [[200, waiting]];
    await C.mount(slot, { reset: true });
    assert.equal(slot.hidden, false);
    assert.match(slot.textContent, /7K2PQ-9XM4D/);
    assert.match(slot.textContent, /waits for its owner on FTW Cloud/);

    const label = slot.children.find((c) => c.className === "claim-switch");
    const box = label.children[0];
    assert.equal(box.checked, true);
    box.checked = false;
    answers = [[200, { ...waiting, link: false, waiting: false }]];
    box.listeners.change();
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(calls.at(-1), ["/api/claim/link", "PUT", JSON.stringify({ on: false })]);
    assert.match(slot.textContent, /claim link is off/);

    const reset = slot.children.find((c) => c.tag === "button");
    answers = [[200, { ...waiting, code: "ABCDE-FGHJK" }]];
    reset.listeners.click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(calls.at(-1)[0], "/api/claim/reset");
    assert.match(slot.textContent, /ABCDE-FGHJK/);
  });
});

describe("pages", () => {
  it("load the claim script before the code that mounts it", () => {
    const setup = read("./setup.html");
    assert.ok(setup.indexOf("/claim-code.js") > 0 && setup.indexOf("/claim-code.js") < setup.indexOf("/setup.js"));
    assert.match(setup, /id="claim"/);
    const index = read("./index.html");
    assert.ok(index.indexOf("/claim-code.js") > 0 && index.indexOf("/claim-code.js") < index.indexOf("/settings/tabs/access.js"));
    assert.match(read("./settings/tabs/access.js"), /id="access-claim"/);
  });

  // Two codes go opposite ways on Access: the field takes FTW Cloud's code,
  // and the box's claim code goes to FTW Cloud. They stand apart, and each
  // says whose it is.
  it("Access keeps the box's claim code apart from the field for FTW Cloud's code", () => {
    const access = read("./settings/tabs/access.js");
    const field = access.indexOf('id="access-code"');
    const claim = access.indexOf('id="access-claim-section"');
    const shared = access.indexOf("Share access with a code");
    assert.ok(field > 0 && shared > field && claim > shared, "the claim code must come last, after the code field");
    assert.match(access, /Code from FTW Cloud\\'s page/);
    assert.match(access, /<legend>This box\\'s claim code<\/legend>/);
  });

  it("the wizard asks a waiting box for its house password", () => {
    const setup = read("./setup.js");
    assert.match(setup, /\(firstRun \|\| waiting\) && !window\.FTWHomeAssistant/);
    assert.match(setup, /\/api\/auth\/password/);
  });
});
