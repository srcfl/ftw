import assert from "node:assert/strict";
import { describe, it } from "node:test";

// research-ask.js runs itself only where document and fetch both exist.
const { shouldAsk, paintResearchAsk, mountResearchAsk, SIGN_IN_FIRST } = await import("./research-ask.js");

// The research question is asked once, on equal terms: two answers of the
// same weight, and either one ends it.

function fakeElement(tag) {
  const listeners = {};
  const el = {
    tag, hidden: false, textContent: "", className: "", disabled: false, children: [],
    append(...kids) { el.children = [...el.children, ...kids]; },
    replaceChildren(...kids) { el.children = kids; },
    addEventListener(type, fn) { listeners[type] = fn; },
    click() { listeners.click && listeners.click(); },
    querySelectorAll(sel) { return sel === "button" ? el.all().filter((k) => k.tag === "button") : []; },
    all() { return el.children.flatMap((k) => [k, ...k.all()]); },
  };
  return el;
}

function fakeDocument() {
  const card = fakeElement("section");
  card.hidden = true;
  return { card, getElementById: (id) => (id === "research-ask" ? card : null), createElement: (t) => fakeElement(t) };
}

const ASK = { sharing: false, allowed: true, asked: false };

describe("research question", () => {
  it("asks only an unanswered, allowed box that shares nothing", () => {
    assert.equal(shouldAsk(ASK), true);
    assert.equal(shouldAsk({ ...ASK, asked: true }), false);
    assert.equal(shouldAsk({ ...ASK, sharing: true }), false);
    assert.equal(shouldAsk({ ...ASK, allowed: false }), false);
    assert.equal(shouldAsk(null), false);
    assert.equal(shouldAsk({}), false);
  });

  it("shows two answers of equal weight and a link to what goes", () => {
    const doc = fakeDocument();
    paintResearchAsk(doc, doc.card, ASK, () => Promise.resolve(ASK));
    assert.equal(doc.card.hidden, false);
    const buttons = doc.card.all().filter((k) => k.tag === "button");
    assert.deepEqual(buttons.map((b) => b.textContent), ["Share", "Not now"]);
    assert.equal(buttons[0].className, buttons[1].className);
    const link = doc.card.all().find((k) => k.tag === "a");
    assert.equal(link.href, "https://ftw.energy/privacy#research");
  });

  for (const [label, sharing] of [["Share", true], ["Not now", false]]) {
    it(`${label} sends sharing ${sharing} and the question goes away`, async () => {
      const doc = fakeDocument();
      const sent = [];
      const answer = (v) => { sent.push(v); return Promise.resolve({ ...ASK, sharing: v, asked: true }); };
      paintResearchAsk(doc, doc.card, ASK, answer);
      doc.card.all().find((k) => k.tag === "button" && k.textContent === label).click();
      await new Promise((r) => setTimeout(r, 0));
      assert.deepEqual(sent, [sharing]);
      assert.equal(doc.card.hidden, true);
    });
  }

  it("keeps the question and says why when the box refuses", async () => {
    const doc = fakeDocument();
    paintResearchAsk(doc, doc.card, ASK, () => Promise.reject(new Error("house password needed")));
    doc.card.all().find((k) => k.textContent === "Share").click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(doc.card.hidden, false);
    const error = doc.card.all().find((k) => k.className === "research-ask-error");
    assert.equal(error.hidden, false);
    assert.equal(error.textContent, "house password needed");
  });

  // Viktor, 18 December 2026: Share on a box set up through the app, with
  // no house password, put the box's sign-in refusal in red on the card.
  it("says where to answer, not an error, when the page is not signed in", async () => {
    const doc = fakeDocument();
    const box = (url, init) => Promise.resolve(init && init.method === "POST" ?
      { ok: false, status: 401, json: () => Promise.resolve({ error: "Sign in first: with the house password, or with the claim code on the box's label if you have not set a password." }) } :
      { ok: true, status: 200, json: () => Promise.resolve(ASK) });
    await mountResearchAsk(doc, box);
    doc.card.all().find((k) => k.textContent === "Share").click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(doc.card.hidden, false);
    assert.equal(doc.card.all().find((k) => k.className === "research-ask-error").hidden, true);
    assert.ok(doc.card.all().some((k) => k.tag === "p" && k.textContent === SIGN_IN_FIRST));
    assert.match(SIGN_IN_FIRST, /FTW app/);
    const buttons = doc.card.all().filter((k) => k.tag === "button");
    assert.ok(buttons.every((b) => !b.disabled));
  });

  it("shows nothing on a box without the route", async () => {
    const doc = fakeDocument();
    await mountResearchAsk(doc, () => Promise.resolve({ ok: false, status: 404 }));
    assert.equal(doc.card.hidden, true);
  });
});
