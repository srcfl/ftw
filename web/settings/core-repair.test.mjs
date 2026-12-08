import assert from "node:assert/strict";
import test from "node:test";
import {mount} from "./core-repair.mjs";

const base_commit = "1".repeat(40);
const sha256 = "2".repeat(64);
const patch = "+// Lägg till <img src=x onerror=alert(1)>\n";
const draft = {id: "test-draft", base_commit, suite: "api", sha256,
  size_bytes: Buffer.byteLength(patch), state: "awaiting_approval"};
const exact = {id: draft.id, sha256};
const flush = () => new Promise(resolve => setImmediate(resolve));

async function harness(t, respond) {
  const calls = [];
  const elements = [];
  const timers = new Map();
  const blobs = [];
  const downloads = [];
  const navigations = [];
  let nextTimer = 0;
  let focused;
  const old = {document: globalThis.document, window: globalThis.window, URL: globalThis.URL};
  t.after(() => Object.assign(globalThis, old));
  globalThis.document = {
    hidden: false,
    createElement(tag) {
      const element = {
        tag, children: [], style: {}, attrs: {}, textContent: "", hidden: false,
        disabled: false, isConnected: true, open: false, value: "",
        appendChild(child) { this.children.push(child); },
        replaceChildren() { this.children = []; },
        get options() { return this.children; },
        setAttribute(name, value) { this.attrs[name] = value; },
        get innerHTML() { throw new Error("Untrusted strings must use textContent"); },
        set innerHTML(_) { throw new Error("Untrusted strings must use textContent"); },
        closest() { return this.inHiddenModal ? {} : null; },
        click() {
          if (this.download) downloads.push(this.download);
          if (!this.hidden && !this.disabled) this.onclick?.();
        },
        focus() { focused = this; },
      };
      elements.push(element);
      return element;
    },
  };
  globalThis.window = {
    confirm: () => true,
    location: {assign(url) { navigations.push(url); }},
    clearTimeout(id) { timers.delete(id); },
    setTimeout(callback) { timers.set(++nextTimer, callback); return nextTimer; },
  };
  globalThis.URL = {
    createObjectURL(blob) { blobs.push(blob); return "blob:local"; },
    revokeObjectURL() {},
  };
  const panel = document.createElement("fieldset");
  await mount(panel, async (path, request) => {
    assert.equal(path, "/api/core-repair/review");
    assert.equal(request.method, "POST");
    const payload = JSON.parse(request.body);
    calls.push(payload);
    const reply = respond(payload);
    return {status: reply.http || 200, ok: !reply.http, json: async () => reply};
  });
  return {
    calls, timers, blobs, downloads, navigations, panel,
    get focused() { return focused; },
    button: text => elements.find(el => el.tag === "button" && el.textContent === text),
    byText: text => elements.find(el => el.textContent === text),
    preview: label => elements.find(el => el.attrs["aria-label"] === label),
    tick() {
      const [id, callback] = timers.entries().next().value;
      timers.delete(id);
      callback();
    },
  };
}

test("the owner reviews exact patch, base and suite before starting a test and can save the passing proof", async t => {
  let selected = draft;
  const report = {result: "passed", diagnostic: "<script>should stay text</script>"};
  const community_draft_id = "4".repeat(32);
  const rig = await harness(t, request => {
    if (request.action === "list") return {available: true, community_available: true, base_commit, drafts: [selected]};
    if (request.action === "read") return {draft: {...selected, patch}};
    if (request.action === "test") {
      selected = {...draft, state: "testing"};
      return {};
    }
    if (request.action === "prepare_case") return {community_draft_id};
    throw new Error("Unexpected request");
  });
  const approve = rig.button("Approve and start test");
  assert.equal(approve.disabled, true);
  approve.click();
  assert.deepEqual(rig.calls, [{action:"list"}]);
  assert.ok(rig.byText("Core " + base_commit + " · api suite"));
  assert.ok(rig.byText("Patch SHA-256 " + sha256));
  rig.button("Review exact patch").click();
  await flush();
  assert.equal(rig.preview("Core patch").textContent, patch);
  assert.equal(rig.focused, rig.preview("Core patch"));
  assert.equal(approve.disabled, false);
  approve.click();
  await flush();
  assert.deepEqual(rig.calls.slice(1), [{action:"read", ...exact}, {action:"test", ...exact}, {action:"list"}]);
  assert.equal(approve.hidden, true);
  assert.equal(rig.button("Cancel test").hidden, false);
  assert.equal(rig.button("Discard draft").hidden, true);

  selected = {...draft, state: "passed", receipt: report};
  rig.tick();
  await flush();
  assert.equal(rig.preview("Core test receipt").textContent, JSON.stringify(report, null, 2));
  rig.button("Download patch").click();
  rig.button("Download receipt").click();
  assert.deepEqual(rig.downloads, ["ftw-core-repair.patch", "ftw-core-repair-receipt.json"]);
  assert.equal(await rig.blobs[0].text(), patch);
  assert.deepEqual(JSON.parse(await rig.blobs[1].text()), report);
  rig.button("Prepare a private FTW case").click();
  await flush();
  assert.deepEqual(rig.calls.at(-1), {action:"prepare_case", ...exact});
  assert.deepEqual(rig.navigations, ["community-report.html#draft=" + community_draft_id]);
});

test("a missing or mismatched runner can show the draft without granting approval", async t => {
  let available = false;
  const rig = await harness(t, request => request.action === "list" ?
    {available, base_commit:"3".repeat(40), drafts:[draft]} : {draft:{...draft, patch}});
  assert.ok(rig.byText("No test runner or matching Core build is available for this box."));
  rig.button("Review exact patch").click();
  await flush();
  assert.equal(rig.button("Approve and start test").disabled, true);
  available = true;
  rig.button("Refresh drafts").click();
  await flush();
  assert.equal(rig.button("Approve and start test").disabled, true);
  assert.deepEqual(rig.calls.map(x => x.action), ["list", "read", "list"]);
});

test("a conflicting patch response and a changed digest both require a new review", async t => {
  let selected = draft;
  let wrongBase = true;
  const rig = await harness(t, request => request.action === "list" ?
    {available:true, base_commit, drafts:[selected]} :
    {draft:{...selected, base_commit: wrongBase ? "3".repeat(40) : base_commit, patch}});
  const review = rig.button("Review exact patch");
  const approve = rig.button("Approve and start test");
  review.click();
  await flush();
  assert.equal(approve.disabled, true);
  assert.equal(rig.preview("Core patch").textContent, "");
  assert.ok(rig.byText("The patch has changed. Refresh and review it again."));
  wrongBase = false;
  review.click();
  await flush();
  assert.equal(approve.disabled, false);
  selected = {...draft, sha256: "4".repeat(64)};
  rig.button("Refresh drafts").click();
  await flush();
  assert.equal(approve.disabled, true);
  assert.equal(rig.preview("Core patch").textContent, "");
  assert.equal(review.hidden, false);
});

test("the exact active test can be canceled and the inactive draft discarded", async t => {
  let selected = {...draft, state: "testing"};
  const rig = await harness(t, request => {
    if (request.action === "list") return {available: true, base_commit, drafts: selected ? [selected] : []};
    if (request.action === "cancel") selected = {...draft, state: "stopped"};
    if (request.action === "discard") selected = null;
    return {};
  });
  assert.equal(rig.button("Discard draft").hidden, true);
  rig.button("Cancel test").click();
  await flush();
  assert.equal(rig.button("Cancel test").hidden, true);
  rig.button("Discard draft").click();
  await flush();
  assert.deepEqual(rig.calls, [
    {action:"list"}, {action:"cancel", ...exact}, {action:"list"}, {action:"discard", ...exact}, {action:"list"},
  ]);
  assert.ok(rig.byText("Test connection configured. Ask your assistant to propose a fix."));
  assert.equal(rig.preview("Core patch").textContent, "");
});

test("closing the system modal stops background requests", async t => {
  const rig = await harness(t, () => ({available:true, base_commit,drafts:[]}));
  rig.panel.inHiddenModal = true;
  rig.tick();
  await flush();
  assert.deepEqual(rig.calls, [{action:"list"}]);
});
