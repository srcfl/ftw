// Known loads on the Plan page: the parts of the home's load that report
// what they draw (GET /api/consumers), what the plan expects of each, how
// the rest of the home splits across the phases and how the forecast with
// the parts scores against the one without them. partsView is pure, so
// tests drive it without a browser; renderParts builds the DOM with text
// only, since a part's name comes from whoever reported it.

const KIND = {
  heat_pump: "Heat pump", sauna: "Sauna", ev_charger: "Charger", stove: "Stove",
  water_heater: "Water heater", other: "Load",
};

const LEADS = { "0-1h": "Next hour", "1-3h": "1–3 h", "3-6h": "3–6 h", "6-12h": "6–12 h", "12-24h": "12–24 h", "24h+": "Over 24 h" };

function clock(ms) {
  const d = new Date(ms);
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

function watts(w) {
  if (!Number.isFinite(w)) return "—";
  return Math.abs(w) >= 1000 ? `${(w / 1000).toFixed(1)} kW` : `${Math.round(w)} W`;
}

// expected sums what the plan expects of a part from now over the next day:
// its energy and its busiest window.
function expected(next, now) {
  let wh = 0;
  let peak = null;
  for (const w of next || []) {
    const start = Math.max(w.start_ms, now);
    const end = Math.min(w.end_ms, now + 24 * 3600000);
    if (!(end > start) || !(w.w >= 0)) continue;
    wh += (w.w * (end - start)) / 3600000;
    if (!peak || w.w > peak.w) peak = { w: w.w, start: start };
  }
  return { kwh: wh / 1000, peak };
}

// partsView is what the card shows, or null when there are no known parts.
//   reply  GET /api/consumers
//   plan   the plan from /api/mpc/plan, for the source it used
export function partsView(reply, plan, now = Date.now()) {
  const list = (reply && Array.isArray(reply.consumers)) ? reply.consumers : [];
  if (!list.length) return null;
  const parts = list.map((c) => {
    const live = c.live || null;
    const learned = c.learned || null;
    const exp = expected(c.next, now);
    let state = "No reading";
    if (live) state = live.running ? `${watts(live.power_w)} · running since ${clock(live.since_ms)}` : watts(live.power_w);
    else if (c.own_forecast) state = "Sends its own forecast";
    let next = "Nothing expected";
    if (exp.kwh >= 0.05) next = `${exp.kwh.toFixed(1)} kWh in 24 h` + (exp.peak && exp.peak.w >= 100 ? ` · most ${watts(exp.peak.w)} at ${clock(exp.peak.start)}` : "");
    let known = "";
    if (learned) {
      const bits = [];
      if (learned.runs > 0) bits.push(`${learned.runs} ${learned.runs === 1 ? "run" : "runs"}`);
      if (Number.isFinite(learned.typical_minutes)) bits.push(`usually ${Math.round(learned.typical_minutes)} min`);
      if (Number.isFinite(learned.typical_w)) bits.push(`at ${watts(learned.typical_w)}`);
      known = bits.join(" · ");
    }
    return {
      name: c.name,
      kind: KIND[c.kind] || KIND.other,
      phases: Array.isArray(c.phases) && c.phases.length ? c.phases.map((p) => `L${p}`).join("+") : "",
      state,
      next,
      known,
    };
  });
  let rest = "";
  const rp = reply.rest_phases;
  if (rp && Array.isArray(rp.share) && rp.quarters > 0) {
    rest = "Rest of the home: " + rp.share.map((s, i) => `L${i + 1} ${Math.round(s * 100)}%`).join(" · ");
  }
  const score = (Array.isArray(reply.score) ? reply.score : []).map((s) => ({
    lead: LEADS[s.lead] || s.lead,
    withParts: watts(s.parts_mae_w),
    without: watts(s.house_mae_w),
    used: s.source === "core" ? "Without" : "With",
    hours: s.hours,
  }));
  // Something is off only when the plan does not use the learned forecast.
  let notice = "";
  const source = plan && plan.consumer_source;
  if (source === "core") notice = "The plan counts only what each load says it will draw: the Energyplan forecast of the loads is not available.";
  const worse = score.filter((s) => s.used === "Without").map((s) => s.lead);
  if (worse.length) notice = (notice ? notice + " " : "") + `Where the forecast with the loads scored worse (${worse.join(", ")}), the plan counts only what each load says it will draw.`;
  return { parts, rest, score, notice };
}

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// renderParts fills host with the card for view, or hides it.
export function renderParts(host, view) {
  if (!host) return;
  if (!view) { host.hidden = true; host.replaceChildren(); return; }
  const card = el("div", "parts-card");
  const head = el("div", "parts-heading");
  head.append(el("strong", "", "Known loads"), el("span", "", "Read only"));
  card.append(head);
  if (view.notice) card.append(el("p", "parts-notice", view.notice));
  const rows = el("div", "parts-list");
  for (const p of view.parts) {
    const row = el("div", "parts-row");
    const title = el("div", "parts-name");
    title.append(el("strong", "", p.name), el("span", "", [p.kind, p.phases].filter(Boolean).join(" · ")));
    row.append(title, el("span", "parts-state", p.state), el("span", "parts-next", p.next));
    if (p.known) row.append(el("span", "parts-known", "Learned: " + p.known));
    rows.append(row);
  }
  card.append(rows);
  if (view.rest) card.append(el("p", "parts-rest", view.rest));
  if (view.score.length) {
    const more = el("details", "parts-score");
    more.append(el("summary", "", "Forecast error with and without the loads, last week"));
    const table = el("table");
    const hr = el("tr");
    for (const h of ["Ahead", "With", "Without", "Plan uses"]) hr.append(el("th", "", h));
    table.append(hr);
    for (const s of view.score) {
      const tr = el("tr");
      for (const v of [s.lead, s.withParts, s.without, s.used]) tr.append(el("td", "", v));
      table.append(tr);
    }
    more.append(table);
    card.append(more);
  }
  host.replaceChildren(card);
  host.hidden = false;
}
