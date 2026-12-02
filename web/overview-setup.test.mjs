import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

// overview-setup.js runs itself only where document and fetch both exist.
const { assistantName, paintOverviewSetup, mountOverviewSetup } = await import("./overview-setup.js");

const webRoot = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(webRoot, "index.html"), "utf8");
const overview = html.match(/<main id="view-overview"[\s\S]*?<\/main>/)?.[0] || "";

function fakeElement(tag) {
  const el = {
    tag, hidden: false, textContent: "", className: "", href: "", children: [],
    append(...kids) { el.children = [...el.children, ...kids]; },
    replaceChildren(...kids) { el.children = kids; },
    all() { return el.children.flatMap((k) => [k, ...k.all()]); },
  };
  return el;
}

function fakeDocument() {
  const card = fakeElement("section");
  card.hidden = true;
  return { card, getElementById: (id) => (id === "overview-setup" ? card : null), createElement: (t) => fakeElement(t) };
}

const links = (card) => card.all().filter((k) => k.tag === "a").map((a) => [a.textContent, a.href]);
const text = (card) => card.all().filter((k) => k.tag === "p").map((p) => p.textContent).join(" ");

function agentsFetch(agents, seen = []) {
  return async (url) => {
    seen.push(url);
    return { ok: true, json: async () => ({ agents }) };
  };
}

describe("set up your box on the Overview", () => {
  it("sits first on the Overview, not in the hidden Values tab", () => {
    // The old prompt sat beside the summary cards in Values, which the Flow
    // view hides: an owner back from the assistant saw an empty home.
    assert.ok(overview.indexOf('id="overview-setup"') > 0);
    assert.ok(overview.indexOf('id="overview-setup"') < overview.indexOf('id="power-now"'));
    assert.match(html, /<script type="module" src="\/overview-setup\.js[^"]*"><\/script>/);
  });

  it("offers the assistant and the step-by-step guide on a box with no devices", () => {
    const doc = fakeDocument();
    paintOverviewSetup(doc, doc.card, { devices: 0, assistant: "" });
    assert.equal(doc.card.hidden, false);
    assert.deepEqual(links(doc.card), [
      ["Set up with ChatGPT or Claude", "connect"],
      ["Set up step by step", "setup?step=3"],
    ]);
  });

  it("names a connected assistant and offers only the guide beside it", () => {
    const doc = fakeDocument();
    paintOverviewSetup(doc, doc.card, { devices: 0, assistant: "Claude" });
    assert.match(text(doc.card), /^Claude is connected\./);
    assert.deepEqual(links(doc.card), [["Set up step by step", "setup?step=3"]]);
  });

  it("goes away once the box has a device", () => {
    const doc = fakeDocument();
    paintOverviewSetup(doc, doc.card, { devices: 0, assistant: "" });
    paintOverviewSetup(doc, doc.card, { devices: 1, assistant: "" });
    assert.equal(doc.card.hidden, true);
    assert.deepEqual(doc.card.children, []);
  });

  it("reads the assistant's name from the box's agent list", () => {
    assert.equal(assistantName([{ principal: { client: " ChatGPT " } }]), "ChatGPT");
    assert.equal(assistantName([{ principal: {} }]), "Your assistant");
    assert.equal(assistantName([]), "");
    assert.equal(assistantName(undefined), "");
  });

  it("asks the box about assistants at most every 30 seconds", async () => {
    const doc = fakeDocument();
    const seen = [];
    let t = 0;
    const update = mountOverviewSetup(doc, agentsFetch([], seen), () => t);
    await update({});
    t = 10_000;
    await update({});
    assert.equal(seen.length, 1);
    t = 31_000;
    await update(null);
    assert.deepEqual(seen, ["/api/agents", "/api/agents"]);
  });

  it("never asks about assistants once the box has devices", async () => {
    const doc = fakeDocument();
    const seen = [];
    const update = mountOverviewSetup(doc, agentsFetch([{ principal: { client: "Claude" } }], seen));
    await update({ inverter: {} });
    assert.equal(doc.card.hidden, true);
    assert.deepEqual(seen, []);
  });

  it("offers both ways when the agent list cannot be read", async () => {
    const doc = fakeDocument();
    const update = mountOverviewSetup(doc, async () => { throw new Error("offline"); });
    await update({});
    assert.equal(links(doc.card).length, 2);
  });
});
