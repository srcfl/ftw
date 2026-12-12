import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";

import {
  SAVINGS_LOOKBACK_DAYS,
  buildSavingsPeriods,
  coverageGap,
  coverageNote,
  coverageSentence,
  formatCompactMinor,
  savingsBaseline,
} from "./savings-periods.js";

function priced(day, savedMinor) {
  return {
    day,
    saved_ore: savedMinor,
    resolution: "slot",
  };
}

describe("compact monetary savings periods", () => {
  it("uses the box's latest day for today, the last 7 days, and month to date", () => {
    const periods = buildSavingsPeriods([
      priced("2026-01-29", 100),
      priced("2026-01-30", 200),
      priced("2026-01-31", 300),
      priced("2026-02-01", 400),
      priced("2026-02-02", 500),
      priced("2026-02-03", 600),
      priced("2026-02-04", 700),
    ]);

    assert.equal(SAVINGS_LOOKBACK_DAYS, 31);
    assert.deepEqual(
      {
        today: periods.today.savedMinor,
        week: periods.week.savedMinor,
        month: periods.month.savedMinor,
      },
      { today: 700, week: 2800, month: 2200 },
    );
    assert.deepEqual(
      {
        today: periods.today.totalDays,
        week: periods.week.totalDays,
        month: periods.month.totalDays,
      },
      { today: 1, week: 7, month: 4 },
    );
  });

  it("marks a period partial and excludes days with no price data", () => {
    const rows = [
      priced("2026-08-05", 100),
      priced("2026-08-06", 100),
      { ...priced("2026-08-07", 999), resolution: "no_prices" },
      priced("2026-08-08", 100),
      priced("2026-08-09", 100),
      priced("2026-08-10", 100),
      priced("2026-08-11", 100),
    ];

    const week = buildSavingsPeriods(rows).week;
    assert.equal(week.savedMinor, 600);
    assert.equal(week.pricedDays, 6);
    assert.equal(week.totalDays, 7);
    assert.equal(week.available, true);
    assert.equal(week.complete, false);
  });

  it("keeps an unavailable period distinct from a real zero", () => {
    const unavailable = buildSavingsPeriods([
      { ...priced("2026-08-11", 0), resolution: "no_prices" },
    ]).today;
    const zero = buildSavingsPeriods([
      priced("2026-08-11", 0),
    ]).today;

    assert.equal(unavailable.available, false);
    assert.equal(zero.available, true);
    assert.equal(formatCompactMinor(zero.savedMinor), "+0.00");
  });

  it("formats signed major-unit values for the small Overview tile", () => {
    assert.equal(formatCompactMinor(123), "+1.23");
    assert.equal(formatCompactMinor(-1250), "−12.5");
    assert.equal(formatCompactMinor(12500), "+125");
  });
});

// Since srcfl/ftw#2144 a day can be partial because Home use was unknown
// (an EV driver that reported no power) as well as for missing prices. The
// box counts covered time only where Home use is known, and priced time
// only within that. Each gap is named once it reaches 5 % of the time.
describe("why a savings figure covers part of the time", () => {
  const DAY = 86_400_000;
  // The home box, 27 Nov to 3 Dec 2026: Easee reported no power on four days.
  const row = (day, history, priced) => ({
    day,
    saved_ore: 100,
    resolution: "slot",
    expected_ms: DAY,
    history_covered_ms: Math.round(history * DAY),
    priced_covered_ms: Math.round(priced * DAY),
  });
  const week = [
    row("2026-11-27", 0.778, 0.771),
    row("2026-11-28", 0.607, 0.594),
    row("2026-11-29", 0, 0),
    row("2026-11-30", 0.344, 0.344),
    row("2026-12-01", 1, 0.99),
    row("2026-12-02", 1, 0.99),
    row("2026-12-03", 1, 1),
  ];

  it("names unknown Home use, not prices, on the home box's week", () => {
    const periods = buildSavingsPeriods(week);
    assert.equal(periods.today.complete, true);
    assert.equal(periods.today.gap, null);
    assert.equal(periods.week.complete, false);
    assert.equal(periods.week.gap, "home");
    assert.equal(coverageSentence(periods.week), "The box knew Home use for 68% of the time.");
    assert.equal(coverageNote([periods.today.gap, periods.week.gap]), "* Home use unknown at times");
  });

  it("leaves the 1 % that straddles a price slot unnamed", () => {
    assert.equal(coverageGap(1, 0.99), null);
    assert.equal(coverageGap(0.607, 0.594), "home");
  });

  it("names missing prices when Home use was known", () => {
    assert.equal(coverageGap(1, 0.8), "prices");
    assert.equal(coverageSentence({ gap: "prices", history: 1, priced: 0.8 }),
      "The box had prices for 80% of the time.");
    assert.equal(coverageNote(["prices", null]), "* Prices missing at times");
  });

  it("names both when each gap reaches 5 %", () => {
    assert.equal(coverageGap(0.9, 0.6), "both");
    assert.equal(coverageSentence({ gap: "both", history: 0.9, priced: 0.6 }),
      "Home use and prices known 60% of the time.");
    assert.equal(coverageNote(["home", "prices"]), "* Home use unknown and prices missing at times");
    assert.equal(coverageNote([null, null]), "");
  });

  it("counts a day with no prices as unpriced time", () => {
    const rows = [row("2026-12-02", 1, 1), { ...row("2026-12-03", 1, 0), resolution: "no_prices" }];
    const two = buildSavingsPeriods(rows).week;
    assert.equal(two.savedMinor, 100);
    assert.equal(two.gap, "prices");
    assert.equal(two.priced, 0.5);
  });
});

// The no-solar figure counts what the panels bring as savings, so it is
// named for what it is. A box in source-history mode (every box today)
// sends no self-use figure; choosing self-use must not show a false zero.
describe("which baseline the savings number is compared against", () => {
  const legacy = { days: [priced("2026-11-27", 900), priced("2026-11-28", 400)] };
  const ledger = { days: legacy.days.map((row) => ({ ...row, self_consumption_saved_ore: 12 })) };

  it("names the grid-only baseline by default", () => {
    for (const payload of [null, legacy, ledger]) {
      const b = savingsBaseline(payload, "none");
      assert.equal(b.self, false);
      assert.equal(b.label, "Compared to no solar or battery");
    }
  });

  it("compares with self-use only when the box sent it for every day", () => {
    assert.equal(savingsBaseline(ledger, "self").self, true);
    assert.equal(savingsBaseline(ledger, "self").label, "Compared to self-use");
    assert.equal(savingsBaseline(legacy, "self").self, false);
    assert.equal(savingsBaseline(legacy, "self").label, "Compared to no solar or battery");
    const partial = { days: [ledger.days[0], legacy.days[1]] };
    assert.equal(savingsBaseline(partial, "self").self, false);
  });

  it("never names the old \"no system\" baseline", () => {
    const card = readFileSync(new URL("./ftw-savings-card.js", import.meta.url), "utf8");
    assert.doesNotMatch(card, /no system/i);
  });
});
