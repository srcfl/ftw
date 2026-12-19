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

test("an untouched Swedish form stores the 60 öre tariff it shows", () => {
  const price = render({});
  assert.equal(price.grid_tariff_ore_kwh, 60);
});

test("keeps a tariff the owner set, and an unset one on a saved section", () => {
  assert.equal(render({ grid_tariff_ore_kwh: 85 }).grid_tariff_ore_kwh, 85);
  // Core drops a stored 0, so a saved section without one may mean 0.
  assert.equal(render({ provider: "sourceful", zone: "SE3", currency: "SEK" }).grid_tariff_ore_kwh, undefined);
});

test("suggests no tariff outside SEK", () => {
  const price = render({ provider: "entsoe", zone: "DE-LU", currency: "EUR" });
  assert.equal(price.grid_tariff_ore_kwh, undefined);
});
