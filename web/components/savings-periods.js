// Pure helpers for the compact savings card. The endpoint returns one row per
// local day, so the last row tells us the box's date even when the browser is
// in another time zone.

export const SAVINGS_LOOKBACK_DAYS = 31;

export function buildSavingsPeriods(days, savedKey) {
  const key = savedKey || "saved_ore";
  const rows = (Array.isArray(days) ? days : [])
    .filter((row) => row && /^\d{4}-\d{2}-\d{2}$/.test(String(row.day || "")))
    .slice()
    .sort((a, b) => String(a.day).localeCompare(String(b.day)));

  const latest = rows[rows.length - 1];
  const monthKey = latest ? String(latest.day).slice(0, 7) : "";

  return {
    today: summarize(rows.slice(-1), key),
    week: summarize(rows.slice(-7), key),
    month: summarize(monthKey
      ? rows.filter((row) => String(row.day).startsWith(monthKey + "-"))
      : [], key),
  };
}

function summarize(rows, savedKey) {
  const priced = rows.filter((row) => row.resolution !== "no_prices");
  // The box counts time with known Home use as covered, and covered time
  // with a price as priced. A row without these fields counts by its days.
  const expectedMs = sum(rows, "expected_ms");
  const timed = expectedMs > 0;
  const history = timed ? share(sum(rows, "history_covered_ms"), expectedMs) : 1;
  const pricedShare = timed
    ? share(sum(rows, "priced_covered_ms"), expectedMs)
    : share(priced.length, rows.length);
  const gap = priced.length > 0 ? coverageGap(history, pricedShare) : null;
  return {
    savedMinor: sum(priced, savedKey),
    pricedDays: priced.length,
    totalDays: rows.length,
    available: priced.length > 0,
    complete: rows.length > 0 && gap === null,
    history,
    priced: pricedShare,
    gap,
  };
}

function share(part, whole) {
  if (!(whole > 0)) return 0;
  return Math.min(1, Math.max(0, finite(part) / whole));
}

// The share of the time the box must have priced for a figure to stand
// without a mark, as in the apps.
export const WHOLE_COVERAGE = 0.95;

// Why a figure covers only part of the time: "home" when Home use was
// unknown (or nothing was recorded), "prices" when prices were missing,
// "both", or null when it covers the whole time. About 1 % of a day goes
// unpriced where an interval straddles a price slot, so a price gap must
// reach 5 % to be named.
export function coverageGap(history, priced) {
  if (!(priced < WHOLE_COVERAGE)) return null;
  const home = history < WHOLE_COVERAGE;
  const prices = !home || history - priced >= 1 - WHOLE_COVERAGE;
  if (home && prices) return "both";
  return home ? "home" : "prices";
}

// One sentence for a figure with a gap, empty without one.
export function coverageSentence(period) {
  const pct = (x) => `${Math.round(finite(x) * 100)}%`;
  switch (period && period.gap) {
    case "home": return `The box knew Home use for ${pct(period.history)} of the time.`;
    case "prices": return `The box had prices for ${pct(period.priced)} of the time.`;
    case "both": return `Home use and prices known ${pct(period.priced)} of the time.`;
    default: return "";
  }
}

// The footnote under the three figures, for the gaps among them.
export function coverageNote(gaps) {
  const list = (gaps || []).filter(Boolean);
  const home = list.some((g) => g === "home" || g === "both");
  const prices = list.some((g) => g === "prices" || g === "both");
  if (home && prices) return "* Home use unknown and prices missing at times";
  if (home) return "* Home use unknown at times";
  if (prices) return "* Prices missing at times";
  return "";
}

function sum(rows, key) {
  return rows.reduce((total, row) => total + finite(row[key]), 0);
}

function finite(value) {
  const number = Number(value);
  return Number.isFinite(number) ? number : 0;
}

// What a savings answer is compared against. Self-use (the same solar and
// battery run without prices) only when the owner chose it and the box sent
// it for every day; otherwise the figure against buying all use from the
// grid, named as that, since it counts what the panels bring as savings.
export function savingsBaseline(payload, preferred) {
  const days = (payload && Array.isArray(payload.days)) ? payload.days : [];
  const sent = days.length > 0 && days.every((row) => Number.isFinite(row && row.self_consumption_saved_ore));
  const self = preferred === "self" && sent;
  return self
    ? { self, label: "Compared to self-use", short: "self-use" }
    : { self, label: "Compared to no solar or battery", short: "no solar or battery" };
}

// Minor units in, signed major units out. The currency sits once in the card
// heading, which leaves enough room for all three values on a phone.
export function formatCompactMinor(minor) {
  const major = finite(minor) / 100;
  const absolute = Math.abs(major);
  const digits = absolute >= 100 ? 0 : (absolute >= 10 ? 1 : 2);
  return (major >= 0 ? "+" : "−") + absolute.toFixed(digits);
}
