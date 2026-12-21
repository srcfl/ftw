// A home with no device yet is told so on the overview, with the way to the
// guide. The prompt stood after the value cards, which are in the Values
// panel of Power now, and Flow is the panel that opens: the prompt was in
// the page and never seen. It stands over Power now.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const read = (file) => readFileSync(new URL(file, import.meta.url), "utf8");
const html = read("./index.html");
const app = read("./app.js");
const css = read("./app.css");

// The function as the page runs it, on a document that holds what it asks for.
function prompter() {
  const source = app.match(/  function updateNoDevicesPrompt\(drivers\) \{[\s\S]*?\n  \}\n/);
  assert.ok(source, "app.js has updateNoDevicesPrompt");
  const overview = { children: [], insertBefore(node, before) {
    node.parent = this;
    this.children.splice(this.children.indexOf(before), 0, node);
  } };
  const power = { id: "power-now", parentNode: overview };
  overview.children.push({ id: "charging-notices" }, power, { id: "overview-price" });
  const document = {
    getElementById: (id) => overview.children.find((child) => child.id === id) || null,
    createElement: () => ({ remove() { overview.children.splice(overview.children.indexOf(this), 1); } }),
    // The value cards are in a panel that is not shown.
    querySelector: () => { throw new Error("the prompt must not be placed by the value cards"); },
  };
  const sandbox = { document };
  vm.runInNewContext(source[0] + "\nthis.update = updateNoDevicesPrompt;", sandbox);
  return { update: sandbox.update, ids: () => overview.children.map((child) => child.id), prompt: () => document.getElementById("no-devices-prompt") };
}

describe("the overview of a home with no device", () => {
  it("shows the way to the guide over Power now, whichever panel is open", () => {
    const page = prompter();
    page.update({});
    assert.deepEqual(page.ids(), ["charging-notices", "no-devices-prompt", "power-now", "overview-price"]);
    assert.match(page.prompt().innerHTML, /No devices connected\. <a href="\/setup\?step=3">Run setup wizard/);
    assert.equal(page.prompt().className, "no-devices-prompt");
  });

  it("shows it once, and takes it away when the box reads a device", () => {
    const page = prompter();
    page.update({});
    page.update(null);
    assert.equal(page.ids().filter((id) => id === "no-devices-prompt").length, 1);
    page.update({ sungrow: { Status: 0 } });
    assert.deepEqual(page.ids(), ["charging-notices", "power-now", "overview-price"]);
  });

  // Why it could not stay where it was.
  it("keeps the value cards in the panel that is closed when the page opens", () => {
    const values = html.match(/<div id="power-now-values"[^>]*>/)?.[0] || "";
    assert.match(values, /\bhidden\b/, "Values is the closed panel");
    assert.ok(html.indexOf('class="summary-cards"') > html.indexOf('id="power-now-values"'), "the value cards are in it");
    assert.doesNotMatch(html.match(/<div id="power-now-flow"[^>]*>/)?.[0] || "hidden", /\bhidden\b/, "Flow is the open one");
  });

  it("gives the prompt the page's whole width in the overview's grid", () => {
    assert.match(css, /#view-overview > \.no-devices-prompt \{\s*grid-column: 1 \/ -1;/);
  });
});
