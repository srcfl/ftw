const ENERGY_FIELDS = {
  "e-import": "import_wh",
  "e-export": "export_wh",
  "e-pv": "pv_wh",
  "e-charged": "bat_charged_wh",
  "e-discharged": "bat_discharged_wh",
  "e-load": "load_wh",
  "overview-e-import": "import_wh",
  "overview-e-export": "export_wh",
  "overview-e-pv": "pv_wh",
};

function knownWh(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0;
}

export function energyTodayReading(today, key) {
  const total = today?.[key];
  if (knownWh(total)) return key === "load_wh" && today?.history_quality === "estimated"
    ? {wh: total, partial: false, estimated: true} : {wh: total, partial: false};
  const measured = today?.measured?.[key];
  if (knownWh(measured)) return {wh: measured, partial: true};
  return {wh: null, partial: false};
}

export function formatEnergyToday(today, key, withUnit = true) {
  const {wh, partial, estimated} = energyTodayReading(today, key);
  if (wh === null) return "Unknown";
  const kwh = wh / 1000;
  const digits = kwh >= 100 ? 0 : kwh >= 10 ? 1 : 2;
  return `${estimated ? "≈ " : partial ? "≥ " : ""}${kwh.toFixed(digits)}${withUnit ? " kWh" : ""}`;
}

// asOf says up to when totals count that Core could not read anew, as while
// the card fails: the last ones of today, not now's.
export function asOfNote(today) {
  const at = Number(today?.as_of_ms);
  if (!Number.isFinite(at) || at <= 0) return "";
  const clock = new Date(at).toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"});
  return `Up to ${clock}. FTW cannot read its saved history right now.`;
}

export function updateEnergyToday(today, root = document) {
  const asOf = asOfNote(today);
  for (const [id, key] of Object.entries(ENERGY_FIELDS)) {
    const el = root.getElementById(id);
    if (!el) continue;
    const {wh, partial, estimated} = energyTodayReading(today, key);
    el.textContent = formatEnergyToday(today, key);
    el.classList.toggle("is-unknown", wh === null);
    el.title = asOf || (estimated ? "Estimated from source energy during brief balance failures."
      : partial ? "Recorded energy only; missing readings are excluded." : "");
  }
  const overview = root.getElementById("overview-today");
  if (overview) {
    let note = root.getElementById("overview-today-as-of");
    if (!note && asOf) {
      note = root.createElement("p");
      note.id = "overview-today-as-of";
      note.className = "card-sub";
      overview.append(note);
    }
    if (note) {
      note.hidden = !asOf;
      note.textContent = asOf;
    }
  }
  const group = root.getElementById("e-pv")?.closest(".energy-group");
  if (!group) return;
  let note = root.getElementById("energy-today-quality");
  if (!note) {
    note = root.createElement("p");
    note.id = "energy-today-quality";
    note.className = "card-sub";
    group.append(note);
  }
  const keys = new Set(Object.values(ENERGY_FIELDS));
  const incomplete = [...keys].some(key => !knownWh(today?.[key]));
  const estimated = today?.history_quality === "estimated";
  note.hidden = !incomplete && !estimated && !asOf;
  note.textContent = today
    ? "Gaps in today's readings. ≥ shows recorded energy only."
    : "Today's energy is not available yet.";
  if (estimated) note.textContent = (incomplete ? note.textContent + " " : "") + "Home use includes estimates.";
  if (asOf) note.textContent = asOf + (incomplete || estimated ? " " + note.textContent : "");
}
