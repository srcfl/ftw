import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const plan = readFileSync(new URL("./plan.js", import.meta.url), "utf8");
const diagnose = readFileSync(new URL("./diagnose.js", import.meta.url), "utf8");
const index = readFileSync(new URL("./index.html", import.meta.url), "utf8");
const diagnostics = readFileSync(new URL("./diagnostics-modal.js", import.meta.url), "utf8");

function section(html, id) {
  const start = html.indexOf(`id="${id}"`);
  assert.notEqual(start, -1, `${id} is missing`);
  const end = html.indexOf("</main>", start);
  return html.slice(start, end);
}

// Asking for help is about the whole box, so the file sits under More's
// Help, not under one view such as the plan.
test("the help report lives under More, not under Plan", () => {
  const more = section(index, "view-more");
  assert.match(more, /id="more-help-btn"/);
  assert.match(more, /<strong>Help file<\/strong>/);
  // The plan card is moved into the Plan view at run time, so check the
  // whole page: the old button under the chart is gone.
  assert.doesNotMatch(index, /plan-help-report|Download a help report/);
  assert.doesNotMatch(plan, /support\/dump|downloadHelpReport/);
});

// One button, one file. The archive leads with the readable report and
// carries the logs behind it, so a user asking for help never has to work
// out which of two downloads we meant.
test("the help button downloads the bundle, not just the text", () => {
  assert.match(diagnose, /getElementById\('more-help-btn'\)/);
  assert.match(diagnose, /apiFetch\('\/api\/support\/dump'\)/);
  assert.match(diagnose, /a\.download = 'ftw-help-' \+ stamp \+ '\.zip'/);
});

test("the help button reports failure instead of failing silently", () => {
  assert.match(diagnose, /restore\('Failed: '/);
  assert.match(diagnose, /btn\.disabled = true/);
});

test("the driver diagnose modal also links the report", () => {
  assert.match(diagnostics, /data-role="report"/);
  assert.match(diagnostics, /"\/api\/support\/report"/);
});

// Fredrik, 1 Dec 2026: support is community support and nothing else. Help
// asks the owner's own assistant first, then the community on Discord, as
// the apps do, and the file is what goes with the question.
test("Help asks the assistant first, then Discord, then offers the file", () => {
  const more = section(index, "view-more");
  const help = more.slice(more.indexOf('<h3 id="more-help-title"'));
  assert.match(help, /<h3 id="more-help-title"[^>]*>Help<\/h3>/);
  const order = ["Ask your AI assistant", "Ask the community on Discord", "Help file"].map(label => help.indexOf(`<strong>${label}</strong>`));
  assert.ok(order.every(i => i > 0), "every Help row is there");
  assert.deepEqual([...order].sort((a, b) => a - b), order, "in the apps' order");
  assert.match(diagnose, /getElementById\('more-assistant-btn'\)/);
  assert.match(diagnose, /FTWSettings\.open\('access'\)/);
});

// ftw.energy/discord redirects to the current invite, so a new invite needs
// no new release. No screen links an invite itself.
test("every Discord link on the box's page goes through ftw.energy", () => {
  const system = readFileSync(new URL("./settings/tabs/system.js", import.meta.url), "utf8");
  for (const [name, text] of [["index.html", index], ["settings/tabs/system.js", system]]) {
    assert.doesNotMatch(text, /discord\.gg|discord\.com\/invite/, `${name} links an invite`);
  }
  assert.match(index, /href="https:\/\/ftw\.energy\/discord"/);
  assert.match(system, /href="https:\/\/ftw\.energy\/discord"/);
});
