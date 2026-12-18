// Opening Settings → Price shows Sourceful even when the box has no
// provider stored. Save has to send that choice, or the plan keeps saying
// no price source is configured.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("./price.js", import.meta.url), "utf8");

function render(price) {
  const sandbox = { window: {}, document: {} };
  vm.runInNewContext(source, sandbox);
  const config = { price: Object.assign({}, price) };
  sandbox.window.FTWSettings.tabs.price.render({
    config,
    escHtml: (s) => String(s == null ? "" : s),
    field: () => "",
    selectField: () => "",
    setByPath() {},
  });
  return config.price;
}

test("an empty price form stores the Sourceful choice it shows", () => {
  const price = render({});
  assert.equal(price.provider, "sourceful");
  assert.equal(price.zone, "SE3");
  assert.equal(price.currency, "SEK");
});

test("keeps an explicit none", () => {
  const price = render({ provider: "none" });
  assert.equal(price.provider, "none");
});

test("fills only the missing provider when the zone was already chosen", () => {
  const price = render({ zone: "SE4", currency: "SEK" });
  assert.equal(price.provider, "sourceful");
  assert.equal(price.zone, "SE4");
  assert.equal(price.currency, "SEK");
});
