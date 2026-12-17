// node --test web/price-tariff-warning.test.mjs
//
// The price tab is a DOM-coupled script, so this reads its source, as
// price-zone-picker.test.mjs does. A household in northern Sweden with the
// reduced energy tax and no transfer fee per kWh pays about 30 öre on top of
// spot, excl. VAT. The old 60 öre floor warned them for a correct number.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const webRoot = dirname(fileURLToPath(import.meta.url));
const priceTab = readFileSync(join(webRoot, "settings", "tabs", "price.js"), "utf8");

function floorOre() {
  const m = priceTab.match(/SE_TARIFF_WARN_BELOW_ORE = (\d+(?:\.\d+)?);/);
  assert.ok(m, "price.js names the warning floor");
  return Number(m[1]);
}

describe("grid tariff warning", () => {
  it("stays quiet for a northern total of energy tax plus mark-up", () => {
    // 26.4 öre reduced energy tax + about 4 öre mark-up, no transfer fee.
    assert.ok(30.47 >= floorOre());
  });

  it("still warns when the energy tax is left out", () => {
    // The lowest Swedish energy tax alone is 26.4 öre excl. VAT (2026).
    assert.ok(floorOre() <= 26.4);
    assert.ok(20 < floorOre());
  });

  it("compares against the named floor, for SEK only", () => {
    assert.match(priceTab, /currency === "SEK" && !isNaN\(v\) && v < SE_TARIFF_WARN_BELOW_ORE/);
    assert.doesNotMatch(priceTab, /v < 60/);
  });

  it("says what the field holds", () => {
    assert.match(priceTab, /transfer fee, energy tax and your retailer's mark-up/);
  });
});
