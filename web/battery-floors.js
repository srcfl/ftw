// Minimum charge levels and backup time, from GET /api/status.
//
// FTW works with the minimum charge levels its inverter holds and enforces:
// the on-grid one is the floor the planner and dispatch use, the off-grid
// one is the level at which the inverter cuts the backup output. Core says
// where each number came from (battery_floors[driver].on_grid / .off_grid:
// source inverter | config | unknown) and this file only shows it. It holds
// no level of its own: a missing value reads "okänt" / "unknown", never a
// number.
//
// Off the grid FTW observes only. The backup figures are information:
// energy above the off-grid minimum, and how long it lasts at the current
// load. Solar is not counted.

const COPY = {
  en: {
    onGrid: "Min charge on grid",
    offGrid: "Min charge off grid",
    source: { inverter: "from the inverter", config: "from config", unknown: "unknown" },
    mismatch: (cfg) => `Config says ${cfg}; the inverter's value is used.`,
    unknownInUse: (used) => `FTW keeps working to ${used}, as before`,
    backup: (kwh) => `Backup down to the off-grid minimum: ${kwh}`,
    backupFor: (dur, load) => `about ${dur} at ${load}`,
    backupUnknown: "Backup: unknown (off-grid minimum missing)",
    noSolar: "solar not counted",
    h: "h", min: "min", d: "d",
    bandFloor: (pct) => `Planning floor: ${pct}`,
    bandCeiling: (pct) => `Planning ceiling: ${pct}`,
    bandRange: (min, max) => `SoC band: ${min}–${max}`,
    bandTarget: (pct) => `SoC target: ${pct}`,
    bandReleased: "SoC band released while off grid",
    bandShort: (kwh) => `The plan is ${kwh} short`,
    full: {
      planned: (from, until) => `Full charge planned ${from}–${until}`,
      charging: "Charging to full now",
      holding: (until) => `Kept full until ${until}`,
      retry: (pct, day) => `Full charge stopped at ${pct}. New try ${day}`,
      looking: "Full charge due. Choosing the hours",
      no_hours: "Full charge due. The plan has no hours for it yet",
      no_plan: "Full charge due. It needs a mode that follows the plan",
      last: (day) => `Last full ${day}`,
      next: (day) => `next by ${day}`,
    },
  },
  sv: {
    onGrid: "Min-SoC på nät",
    offGrid: "Min-SoC i ödrift",
    source: { inverter: "från växelriktaren", config: "från config", unknown: "okänt" },
    mismatch: (cfg) => `Config säger ${cfg}; växelriktarens värde gäller.`,
    unknownInUse: (used) => `FTW räknar med ${used}, som förut`,
    backup: (kwh) => `Backup ner till min-SoC i ödrift: ${kwh}`,
    backupFor: (dur, load) => `ca ${dur} vid ${load}`,
    backupUnknown: "Backup: okänt (min-SoC i ödrift saknas)",
    noSolar: "utan sol",
    h: "h", min: "min", d: "d",
    bandFloor: (pct) => `Planens min-SoC: ${pct}`,
    bandCeiling: (pct) => `Planens max-SoC: ${pct}`,
    bandRange: (min, max) => `SoC-band: ${min}–${max}`,
    bandTarget: (pct) => `SoC-mål: ${pct}`,
    bandReleased: "SoC-banden är släppt i ödrift",
    bandShort: (kwh) => `Planen saknar ${kwh}`,
    full: {
      planned: (from, until) => `Fulladdning planerad ${from}–${until}`,
      charging: "Laddar till fullt nu",
      holding: (until) => `Hålls full till ${until}`,
      retry: (pct, day) => `Fulladdningen stannade på ${pct}. Nytt försök ${day}`,
      looking: "Dags för fulladdning. Väljer timmar",
      no_hours: "Dags för fulladdning. Planen har inga timmar för den än",
      no_plan: "Dags för fulladdning. Den kräver ett läge som följer planen",
      last: (day) => `Senast full ${day}`,
      next: (day) => `nästa senast ${day}`,
    },
  },
};

export function floorsLanguage() {
  const lang = (typeof navigator !== "undefined" && navigator.language) || "";
  return /^sv\b/i.test(lang) ? "sv" : "en";
}

export function floorsCopy(lang) {
  return COPY[lang === "sv" ? "sv" : "en"];
}

function finite(v) {
  return typeof v === "number" && Number.isFinite(v) ? v : null;
}

// A fraction as a percentage, to one decimal only when it has one.
export function fmtPct(fract) {
  const f = finite(fract);
  if (f === null) return "";
  return `${Math.round(f * 1000) / 10} %`;
}

function fmtKwh(wh) {
  return `${Math.round(wh / 100) / 10} kWh`;
}

function fmtW(w) {
  return `${Math.round(w)} W`;
}

// fmtDuration renders hours as "7 h 30 min", or "2 d 3 h" from two days up.
export function fmtDuration(hours, lang) {
  const c = floorsCopy(lang);
  const h = finite(hours);
  if (h === null || h < 0) return "";
  const totalMin = Math.round(h * 60);
  if (totalMin >= 48 * 60) {
    const days = Math.floor(totalMin / (24 * 60));
    const rest = Math.round((totalMin - days * 24 * 60) / 60);
    return rest ? `${days} ${c.d} ${rest} ${c.h}` : `${days} ${c.d}`;
  }
  const hh = Math.floor(totalMin / 60);
  const mm = totalMin % 60;
  if (hh === 0) return `${mm} ${c.min}`;
  return mm ? `${hh} ${c.h} ${mm} ${c.min}` : `${hh} ${c.h}`;
}

function oneFloor(raw, label, c) {
  const f = raw && typeof raw === "object" ? raw : {};
  const source = ["inverter", "config"].includes(f.source) && finite(f.fract) !== null ? f.source : "unknown";
  const value = source === "unknown" ? c.source.unknown : fmtPct(f.fract);
  return {
    label,
    source,
    fract: source === "unknown" ? null : f.fract,
    text: source === "unknown" ? `${label}: ${value}` : `${label}: ${value} · ${c.source[source]}`,
    mismatch: source === "inverter" && f.mismatch === true && finite(f.config_fract) !== null,
    mismatchText: f.mismatch === true && finite(f.config_fract) !== null ? c.mismatch(fmtPct(f.config_fract)) : "",
    inUse: finite(f.in_use_fract),
  };
}

// batteryFloorsView lists each battery's two levels. null when the status
// carries none (an older Core, or no battery).
export function batteryFloorsView(status, lang) {
  const floors = status && status.battery_floors;
  if (!floors || typeof floors !== "object") return null;
  const c = floorsCopy(lang || floorsLanguage());
  const names = Object.keys(floors).sort();
  if (!names.length) return null;
  return names.map((name) => {
    const onGrid = oneFloor(floors[name] && floors[name].on_grid, c.onGrid, c);
    const offGrid = oneFloor(floors[name] && floors[name].off_grid, c.offGrid, c);
    if (onGrid.source === "unknown" && onGrid.inUse !== null) {
      onGrid.text += ` (${c.unknownInUse(fmtPct(onGrid.inUse))})`;
    }
    return { driver: name, onGrid, offGrid };
  });
}

// backupHours is the time the energy above the off-grid minimum lasts at a
// load: usable energy times the discharge efficiency Core reports, over the
// load. null unless every battery's minimum is known and the load is real.
export function backupHours(backup, loadW) {
  const load = finite(loadW);
  if (!backup || backup.complete !== true || load === null || load <= 0) return null;
  const wh = finite(backup.usable_wh);
  const eff = finite(backup.discharge_efficiency);
  if (wh === null || eff === null || eff <= 0) return null;
  return (wh * eff) / load;
}

// backupLine is the one sentence about backup, or "" when the status has no
// backup block.
export function backupLine(status, loadW, lang) {
  const backup = status && status.backup;
  if (!backup || typeof backup !== "object") return "";
  const l = lang || floorsLanguage();
  const c = floorsCopy(l);
  if (backup.complete !== true) return c.backupUnknown;
  const base = c.backup(fmtKwh(finite(backup.usable_wh) || 0));
  const hours = backupHours(backup, loadW);
  if (hours === null) return base;
  return `${base} · ${c.backupFor(fmtDuration(hours, l), fmtW(loadW))}, ${c.noSolar}`;
}

function driverLines(b, prefix) {
  const lines = [prefix + b.onGrid.text];
  if (b.onGrid.mismatch) lines.push(b.onGrid.mismatchText);
  lines.push(prefix + b.offGrid.text);
  if (b.offGrid.mismatch) lines.push(b.offGrid.mismatchText);
  return lines;
}

// batteryFloorLinesFor is one battery's levels with their sources, and a note
// when its config differs from the inverter. [] when the status has no entry
// for that driver. Settings → Batteries shows these next to the config fields.
export function batteryFloorLinesFor(status, driver, lang) {
  const view = batteryFloorsView(status, lang);
  const b = view && view.find((v) => v.driver === driver);
  const lines = b ? driverLines(b, "") : [];
  const full = fullChargeOf(status, driver);
  if (full) {
    const line = fullChargeLine(full, lang);
    if (line) lines.push(line);
    const dates = fullChargeDates(full, lang);
    if (dates) lines.push(dates);
  }
  return lines;
}

function fullChargeOf(status, driver) {
  const all = status && Array.isArray(status.full_charge) ? status.full_charge : [];
  return all.find((f) => f && f.driver === driver) || null;
}

function clockText(ms, lang) {
  return new Date(ms).toLocaleTimeString(lang === "sv" ? "sv" : "en-GB", { hour: "2-digit", minute: "2-digit" });
}

function dayText(ms, lang) {
  return new Date(ms).toLocaleDateString(lang === "sv" ? "sv" : "en-GB", { day: "numeric", month: "short" });
}

// fullChargeLine is what a battery's full charge does or waits for. Empty
// until the next one is due.
export function fullChargeLine(full, lang, nowMs = Date.now()) {
  const l = lang || floorsLanguage();
  const c = floorsCopy(l).full;
  switch (full.state) {
    case "planned":
      return c.planned((dayText(full.from_ms, l) === dayText(nowMs, l) ? "" : `${dayText(full.from_ms, l)} `) +
        clockText(full.from_ms, l), clockText(full.until_ms, l));
    case "holding":
      return c.holding(clockText(nowMs + Math.max(0, full.hold_ms - (finite(full.held_ms) || 0)), l));
    case "retry":
      return c.retry(fmtPct(finite(full.reached_soc) || 0), dayText(full.retry_ms, l));
    case "charging": case "looking": case "no_hours": case "no_plan":
      return c[full.state];
    default:
      return "";
  }
}

function fullChargeDates(full, lang) {
  const l = lang || floorsLanguage();
  const c = floorsCopy(l).full;
  const parts = [];
  if (finite(full.last_full_ms) !== null) parts.push(c.last(dayText(full.last_full_ms, l)));
  if (full.state === "not_due" && finite(full.due_ms) !== null) parts.push(c.next(dayText(full.due_ms, l)));
  return parts.join(" · ");
}

// batteryFloorLines is what the battery card shows: each level with its
// source, a note when the config differs from the inverter, and the backup.
export function batteryFloorLines(status, loadW, lang) {
  const view = batteryFloorsView(status, lang);
  if (!view) return [];
  const many = view.length > 1;
  const lines = [];
  for (const b of view) lines.push(...driverLines(b, many ? `${b.driver}: ` : ""));
  const backup = backupLine(status, loadW, lang);
  if (backup) lines.push(backup);
  const band = socBandLine(status, lang);
  if (band) lines.push(band);
  for (const full of Array.isArray(status.full_charge) ? status.full_charge : []) {
    const line = fullChargeLine(full, lang);
    if (line) lines.push((many ? `${full.driver}: ` : "") + line);
  }
  return lines;
}

// socBandLine is the charge band an external system asked for. Empty when
// the status carries none. Off the grid the whole band is released.
export function socBandLine(status, lang) {
  const block = status && status.soc_bands;
  if (!block || typeof block !== "object") return "";
  const bands = Array.isArray(block.bands) ? block.bands : [];
  const floor = finite(block.effective_floor_soc);
  const ceiling = finite(block.effective_ceiling_soc);
  if (!bands.length && !(floor > 0) && ceiling === null) return "";
  const c = floorsCopy(lang || floorsLanguage());
  if (block.released === true) return c.bandReleased;
  const parts = [];
  if (floor !== null && floor > 0 && ceiling !== null && Math.abs(floor - ceiling) < 0.005) {
    parts.push(c.bandTarget(fmtPct(floor)));
  } else if (floor !== null && floor > 0 && ceiling !== null) {
    parts.push(c.bandRange(fmtPct(floor), fmtPct(ceiling)));
  } else if (floor !== null && floor > 0) {
    parts.push(c.bandFloor(fmtPct(floor)));
  } else if (ceiling !== null) {
    parts.push(c.bandCeiling(fmtPct(ceiling)));
  }
  const short = finite(block.short_wh);
  if (short !== null && short > 0) parts.push(c.bandShort(fmtKwh(short)));
  return parts.join(" · ");
}

if (typeof window !== "undefined") {
  window.ftwBatteryFloorLines = batteryFloorLines;
  window.ftwBatteryFloorLinesFor = batteryFloorLinesFor;
}
