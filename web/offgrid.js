// Off-grid view of GET /api/status.
//
// The site is off the grid when Core's latch says so (control_held), or
// when the inverter's debounced grid_state is off_grid. Unknown on its own
// is not an outage: that is how a box boots. Unknown after the latch is
// held stays off-grid, which is how a config reload must look.

import {batteryFloorLines} from "./battery-floors.js";

const EPS_PHASES = ["l1", "l2", "l3"];

const COPY = {
  en: {
    kicker: "OFF-GRID",
    text: (name) => `Off-grid: ${name} is controlling the site. FTW only monitors and holds the chargers at 0 W.`,
    forced: (names) => `Charging off the grid on your request: ${names}.`,
    forcedCharge: "Charging off the grid on your request.",
    plan: "Plan paused",
    planDetail: "The plan is suspended while the house is off the grid. FTW is not sending it.",
    mode: "Paused while off-grid",
    forceConfirm: (name, power) => `Force charging ${name} at ${power} while off-grid?\n\n` +
      "FTW does not know the inverter's maximum output while the house is off the grid. " +
      "If you force this charge, you take the risk: it can overload the inverter or drain the battery the house runs on.",
  },
  sv: {
    kicker: "ÖDRIFT",
    text: (name) => `ÖDRIFT (off-grid): ${name} styr anläggningen. FTW övervakar bara och håller laddarna på 0 W.`,
    forced: (names) => `Laddar i ödrift på din begäran: ${names}.`,
    forcedCharge: "Laddar i ödrift på din begäran.",
    plan: "Planen är pausad",
    planDetail: "Planen är avstängd medan huset är i ödrift. FTW skickar den inte.",
    mode: "Pausad under ödrift",
    forceConfirm: (name, power) => `Tvinga laddning av ${name} med ${power} i ödrift?\n\n` +
      "FTW vet inte växelriktarens maxeffekt när huset är i ödrift. " +
      "Om du tvingar laddningen tar du risken: den kan överbelasta växelriktaren eller tömma batteriet som huset går på.",
  },
};

export function offGridLanguage() {
  const lang = (typeof navigator !== "undefined" && navigator.language) || "";
  return /^sv\b/i.test(lang) ? "sv" : "en";
}

export function offGridCopy(lang) {
  return COPY[lang === "sv" ? "sv" : "en"];
}

// offGridForceConfirm is the question asked before a charge is forced off
// the grid (force_off_grid). It is the only place the UI warns about it.
export function offGridForceConfirm(name, power, lang) {
  return offGridCopy(lang || offGridLanguage()).forceConfirm(name, power);
}

function finite(v) {
  return typeof v === "number" && Number.isFinite(v) ? v : null;
}

function metricMap(driver) {
  const out = {};
  const raw = driver && driver.metrics;
  if (Array.isArray(raw)) {
    for (const m of raw) {
      if (m && typeof m.name === "string" && finite(m.value) !== null) out[m.name] = m.value;
    }
  } else if (raw && typeof raw === "object") {
    for (const [name, value] of Object.entries(raw)) {
      if (finite(value) !== null) out[name] = value;
    }
  }
  return out;
}

function inverterName(status) {
  const reports = status && status.grid_state && status.grid_state.reports;
  const off = Array.isArray(reports) && reports.find(r => r && r.state === "off_grid" && r.driver);
  const driver = off && off.driver || (Array.isArray(reports) && reports[0] && reports[0].driver) || "";
  if (/foxess/i.test(driver)) return "FoxESS";
  return driver || "The inverter";
}

export function offGridActive(status) {
  if (!status || typeof status !== "object") return false;
  if (status.control_authority === "inverter") return true;
  if (status.control_suspended_reason === "off_grid" || status.control_held === "off_grid") return true;
  if (status.plan_now && status.plan_now.status === "suspended" && status.plan_now.why === "off_grid") return true;
  return status.grid_state && status.grid_state.state === "off_grid";
}

// offGridView is null when the house is not off the grid. Otherwise it is
// the banner: who is controlling, and the EPS / house / battery readings
// the drivers put on /api/status.
export function offGridView(status, lang) {
  if (!offGridActive(status)) return null;
  const copy = offGridCopy(lang || offGridLanguage());
  const drivers = status.drivers && typeof status.drivers === "object" ? status.drivers : {};
  const metrics = {};
  for (const driver of Object.values(drivers)) Object.assign(metrics, metricMap(driver));
  const phases = [];
  for (const phase of EPS_PHASES) {
    const v = finite(metrics[`eps_${phase}_v`]);
    const a = finite(metrics[`eps_${phase}_a`]);
    const w = finite(metrics[`eps_${phase}_w`]);
    if (v === null && a === null && w === null) continue;
    phases.push({phase: phase.toUpperCase(), v, a, w});
  }
  const name = inverterName(status);
  // off_grid_forced: chargers the operator forced to charge (force_off_grid).
  const forced = Array.isArray(status.off_grid_forced) ? status.off_grid_forced.filter(n => typeof n === "string" && n) : [];
  const houseLoadW = finite(metrics.house_load_w);
  return {
    title: copy.kicker,
    text: copy.text(name),
    forced: forced.length ? copy.forced(forced.join(", ")) : "",
    plan: copy.plan,
    planDetail: copy.planDetail,
    mode: copy.mode,
    inverter: name,
    soc: finite(status.bat_soc),
    houseLoadW,
    // The battery's minimum levels (and where each came from) and the backup
    // time at the house load. Information only: nothing here is controlled.
    floors: batteryFloorLines(status, houseLoadW, lang),
    hz: finite(metrics.eps_hz),
    epsW: finite(metrics.eps_w),
    phases,
  };
}

function fmt(n, digits, unit) {
  if (n === null || n === undefined) return "";
  const text = digits === 0 ? String(Math.round(n)) : String(Math.round(n * 10 ** digits) / 10 ** digits);
  return unit ? `${text} ${unit}` : text;
}

export function offGridLines(view) {
  if (!view) return [];
  const lines = [view.text];
  if (view.forced) lines.push(view.forced);
  for (const line of view.floors || []) lines.push(line);
  for (const p of view.phases) {
    const bits = [fmt(p.v, 0, "V"), fmt(p.a, 1, "A"), fmt(p.w, 0, "W")].filter(Boolean);
    if (bits.length) lines.push(`${p.phase} ${bits.join(" · ")}`);
  }
  const summary = [
    view.epsW !== null ? `EPS ${fmt(view.epsW, 0, "W")}` : "",
    view.houseLoadW !== null ? `House ${fmt(view.houseLoadW, 0, "W")}` : "",
    view.hz !== null ? fmt(view.hz, 2, "Hz") : "",
    view.soc !== null ? `Battery ${Math.round(view.soc * 100)}%` : "",
  ].filter(Boolean);
  if (summary.length) lines.push(summary.join(" · "));
  return lines;
}

if (typeof window !== "undefined") {
  window.ftwOffGridView = offGridView;
  window.ftwOffGridLines = offGridLines;
  window.ftwOffGridCopy = offGridCopy;
  window.ftwOffGridLanguage = offGridLanguage;
  window.ftwOffGridForceConfirm = offGridForceConfirm;
}
