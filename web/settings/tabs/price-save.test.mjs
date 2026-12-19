// Opening Settings → Price shows Sourceful even when the box has no
// provider stored. Drawing the tab must not write that choice; Save on
// the Price tab is what stores it.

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

test("drawing an empty price form does not store the Sourceful choice it shows", () => {
  const price = render({});
  assert.equal(price.provider, undefined);
  assert.equal(price.zone, undefined);
  assert.equal(price.currency, undefined);
});

test("keeps an explicit none", () => {
  const price = render({ provider: "none" });
  assert.equal(price.provider, "none");
});

test("leaves a chosen zone alone when the provider is still empty", () => {
  const price = render({ zone: "SE4", currency: "SEK" });
  assert.equal(price.provider, undefined);
  assert.equal(price.zone, "SE4");
  assert.equal(price.currency, "SEK");
});

test("drawing the form does not store the tariff it shows", () => {
  assert.equal(render({}).grid_tariff_ore_kwh, undefined);
  assert.equal(render({ grid_tariff_ore_kwh: 85 }).grid_tariff_ore_kwh, 85);
});
