// <ftw-savings-card> — historical savings, labelled with their baseline:
// self-use when the box sends it and the owner chose it, otherwise buying
// all use from the grid ("no solar or battery").
//
// Fetches /api/savings/daily and renders:
//   - a headline "+247 SEK saved (+23%)" sized for scanning, color by sign
//   - a diverging per-day sparkline (positive days green, negative red)
//     anchored on a zero baseline.
//   - a Week/Month toggle matching ftw-history-card's pill style
//   - in compact mode, Today/7 days/Month-to-date monetary totals
//
// Attributes:
//   default-range — "week" (default, 7 days) | "month" (so far)
//   range         — when set externally, drives the toggle state
//   poll-ms       — refresh interval (default 300000 = 5 min; 0 disables)
//
// Empty-state handling: when /api/savings/daily returns no days, the card
// collapses to a muted line and hides the sparkline.

import { FtwElement, ftwDebugDelay } from "./ftw-element.js";
import { apiFetch } from "./api-fetch.js";
import { activeCurrency } from "./price-units.js";
import {
  SAVINGS_LOOKBACK_DAYS,
  buildSavingsPeriods,
  coverageNote,
  coverageSentence,
  formatCompactMinor,
  savingsBaseline,
} from "./savings-periods.js";

const SAVINGS_BASELINE_KEY = "ftw.savings.baseline";

function readSavingsBaseline() {
  try {
    return localStorage.getItem(SAVINGS_BASELINE_KEY) === "self" ? "self" : "none";
  } catch {
    return "none";
  }
}

class FtwSavingsCard extends FtwElement {
  static styles = `
    :host { display: block; }
    .card-inner {
      display: flex;
      flex-direction: column;
      gap: 10px;
      background: var(--ink-raised);
      border: 1px solid var(--line);
      border-radius: var(--radius-md, 10px);
      padding: var(--card-pad, 14px 16px);
    }
    .head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
    }
    .label {
      font-family: var(--mono);
      font-size: 10px;
      color: var(--fg-label);
      letter-spacing: 0.1em;
      text-transform: uppercase;
    }
    .toggle {
      position: relative;
      display: inline-grid;
      grid-auto-flow: column;
      grid-auto-columns: minmax(0, 1fr);
      border: 1px solid var(--line);
      border-radius: 999px;
      background: var(--ink-sunken);
      padding: 2px;
      isolation: isolate;
    }
    .toggle::before {
      content: '';
      position: absolute;
      top: 2px; bottom: 2px; left: 2px;
      width: calc(50% - 2px);
      background: var(--accent-e);
      border-radius: 999px;
      transform: translateX(0);
      transition: transform 260ms cubic-bezier(0.4, 0, 0.2, 1);
      z-index: 0;
    }
    .toggle[data-active="month"]::before { transform: translateX(100%); }
    .compare {
      color: var(--fg-muted);
      font-family: var(--sans);
      font-size: 0.75rem;
      line-height: 1.3;
    }
    .toggle button {
      position: relative;
      z-index: 1;
      background: transparent;
      border: 0;
      color: var(--fg-label);
      font-family: var(--mono);
      font-size: 10px;
      font-weight: 500;
      letter-spacing: 0.18em;
      text-transform: uppercase;
      padding: 4px 12px;
      cursor: pointer;
      transition: color 220ms ease;
    }
    .toggle button.active { color: var(--on-accent, #0a0a0a); }
    .toggle button:not(.active):hover { color: var(--fg); }
    .toggle button:focus-visible {
      outline: 1px solid var(--accent-e);
      outline-offset: 2px;
      border-radius: 999px;
    }

    /* Headline — mono tabular, sized to compete with the kWh totals on
       sibling cards. Color is set per-render via --ftw-savings-color so
       sign flips don't require a re-render of the whole tree. */
    .headline {
      display: flex;
      align-items: baseline;
      gap: 10px;
      flex-wrap: wrap;
    }
    .total {
      font-family: var(--mono);
      font-size: 1.4rem;
      font-weight: 700;
      font-variant-numeric: tabular-nums;
      letter-spacing: -0.01em;
      color: var(--ftw-savings-color, var(--fg));
    }
    .pct {
      font-family: var(--mono);
      font-size: 0.9rem;
      font-weight: 500;
      font-variant-numeric: tabular-nums;
      color: var(--ftw-savings-color, var(--fg-dim));
      opacity: 0.85;
    }
    .sub {
      font-family: var(--sans);
      font-size: 0.78rem;
      color: var(--fg-muted);
    }
    .sub b {
      font-family: var(--mono);
      font-weight: 500;
      color: var(--fg-dim);
    }
    .compact-periods,
    .compact-coverage-note,
    .compact-status {
      display: none;
    }

    /* Sparkline — pure SVG. Bars above the zero line are green, below
       are red, both pulled from theme tokens so light-mode flips
       cleanly. The baseline is a 1 px var(--line) hairline. */
    .spark-wrap {
      display: grid;
      gap: 6px;
      position: relative;
    }
    .spark-grid,
    .labels-grid {
      display: grid;
      grid-template-columns: 44px 1fr;
      gap: 8px;
      align-items: stretch;
    }
    .spark-stage {
      position: relative;
      min-width: 0;
    }
    .spark-scale {
      height: 72px;
      display: grid;
      grid-template-rows: 1fr auto 1fr;
      align-items: center;
      justify-items: end;
      font-family: var(--mono);
      font-size: 9px;
      color: var(--fg-muted);
      font-variant-numeric: tabular-nums;
    }
    svg.spark {
      width: 100%;
      height: 72px;
      display: block;
      overflow: visible;
    }
    svg.spark .bar-pos { fill: var(--fg-dim); }
    svg.spark .bar-neg { fill: var(--fg-muted); }
    svg.spark .baseline {
      stroke: var(--line);
      stroke-width: 1;
    }
    .day-labels {
      display: grid;
      grid-auto-flow: column;
      grid-auto-columns: 1fr;
      font-family: var(--mono);
      font-size: 9px;
      letter-spacing: 0.08em;
      color: var(--fg-muted);
      text-transform: uppercase;
      text-align: center;
    }
    .spark-tip {
      position: absolute;
      display: none;
      min-width: 170px;
      max-width: 220px;
      z-index: 5;
      pointer-events: none;
      background: var(--ink-elevated);
      border: 1px solid var(--line);
      border-radius: 6px;
      padding: 7px 9px;
      color: var(--fg);
      font-family: var(--sans);
      font-size: 11px;
      line-height: 1.35;
      box-shadow: 0 8px 24px rgba(0,0,0,0.35);
    }
    .spark-tip b {
      color: var(--fg);
      font-family: var(--mono);
      font-weight: 600;
    }
    .spark-tip .muted {
      color: var(--fg-muted, #858585);
      margin-top: 2px;
    }
    .day-labels span {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    /* Empty / loading / error states — collapse the chart area entirely
       so the card doesn't reserve dead pixels when there's nothing to
       show. */
    .empty {
      font-family: var(--sans);
      font-size: 0.85rem;
      color: var(--fg-muted);
      padding: 8px 0;
    }

    :host([compact]) {
      container-type: inline-size;
    }
    :host([compact]) .card-inner {
      height: 100%;
      box-sizing: border-box;
      justify-content: center;
      gap: 5px;
      background: var(--ink-sunken);
      border-radius: var(--radius-md, 10px);
      padding: 12px 14px;
    }
    :host([compact]) .range-toggle,
    :host([compact]) .headline,
    :host([compact]) .pct,
    :host([compact]) .sub,
    :host([compact]) .spark-wrap {
      display: none !important;
    }
    :host([compact]) .head {
      flex-direction: column;
      align-items: stretch;
      gap: 2px;
    }
    :host([compact]) .label {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 6px;
    }
    :host([compact]) .compare {
      font-size: 0.72rem;
    }
    :host([compact]) .compact-currency {
      color: var(--fg-muted);
      letter-spacing: 0.06em;
    }
    :host([compact]) .compact-periods {
      display: grid;
      grid-template-columns: repeat(3, minmax(0, 1fr));
      align-items: end;
      gap: 0;
    }
    :host([compact]) .compact-periods[hidden] {
      display: none;
    }
    :host([compact]) .compact-period {
      display: grid;
      min-width: 0;
      gap: 3px;
    }
    :host([compact]) .compact-period + .compact-period {
      margin-left: 6px;
      padding-left: 6px;
      border-left: 1px solid var(--line);
    }
    :host([compact]) .compact-period-label {
      overflow: hidden;
      color: var(--fg-muted);
      font-family: var(--mono);
      font-size: 8px;
      letter-spacing: 0.06em;
      text-overflow: ellipsis;
      text-transform: uppercase;
      white-space: nowrap;
    }
    :host([compact]) .compact-value {
      overflow: hidden;
      color: var(--fg-dim);
      font-family: var(--mono);
      font-size: clamp(0.7rem, 6cqi, 0.92rem);
      font-variant-numeric: tabular-nums;
      font-weight: 700;
      letter-spacing: -0.02em;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    :host([compact]) .compact-value.is-positive,
    :host([compact]) .compact-value.is-negative { color: var(--fg); }
    :host([compact]) .compact-coverage-note:not([hidden]) {
      display: block;
      color: var(--fg-muted);
      font-family: var(--mono);
      font-size: 7px;
      line-height: 1.2;
    }
    :host([compact]) .compact-status:not([hidden]) {
      display: block;
      overflow: hidden;
      color: var(--fg-muted);
      font-family: var(--sans);
      font-size: 0.76rem;
      line-height: 1.25;
      text-overflow: ellipsis;
    }

    @container (max-width: 190px) {
      :host([compact]) .card-inner {
        padding: 10px 8px;
      }
      :host([compact]) .compact-period + .compact-period {
        margin-left: 3px;
        padding-left: 3px;
      }
      :host([compact]) .compact-period-label {
        font-size: 7px;
      }
      :host([compact]) .compact-value {
        font-size: 0.68rem;
      }
    }

    @media (max-width: 900px) {
      .card-inner { padding: var(--card-pad-tight, 12px 14px); }
      .total { font-size: 1.2rem; }
    }
  `;

  static get observedAttributes() {
    return ["default-range", "range", "poll-ms", "compact"];
  }

  constructor() {
    super();
    this._range = null;
    this._baseline = readSavingsBaseline();
    this._timer = null;
    this._reqSeq = 0;
    this._abort = null;
    this._state = "loading"; // "loading" | "ready" | "empty" | "error"
    this._payload = null;
  }

  connectedCallback() {
    super.connectedCallback();
    if (!this._onVisibility) {
      this._onVisibility = () => this._syncPolling();
      document.addEventListener("visibilitychange", this._onVisibility);
    }
    if (!this._onBaseline) {
      this._onBaseline = (event) => {
        const next = event.detail && event.detail.baseline === "self" ? "self" : "none";
        if (next === this._baseline) return;
        this._baseline = next;
        this.update();
        this._paint();
      };
      window.addEventListener("ftw-savings-baseline", this._onBaseline);
    }
    this._syncPolling();
  }
  disconnectedCallback() {
    if (this._timer) { clearInterval(this._timer); this._timer = null; }
    if (this._abort) { this._abort.abort(); this._abort = null; }
    if (this._onVisibility) {
      document.removeEventListener("visibilitychange", this._onVisibility);
      this._onVisibility = null;
    }
    if (this._onBaseline) {
      window.removeEventListener("ftw-savings-baseline", this._onBaseline);
      this._onBaseline = null;
    }
  }

  attributeChangedCallback(name) {
    let rangeChanged = false;
    if (name === "range") {
      const next = this.getAttribute("range");
      if (next && next !== this._range) {
        this._range = next;
        rangeChanged = true;
      }
    }
    this.update();
    if (name === "poll-ms") {
      this._syncPolling();
    }
    if (rangeChanged) this._refresh();
  }

  _syncPolling() {
    if (this._timer) { clearInterval(this._timer); this._timer = null; }
    if (!this.isConnected || document.hidden) return;
    this._refresh();
    const raw = this.getAttribute("poll-ms");
    const ms = Number(raw ?? 300000);
    if (ms > 0) this._timer = setInterval(() => this._refresh(), ms);
  }

  _daysFor(range) {
    if (this.hasAttribute("compact")) return SAVINGS_LOOKBACK_DAYS;
    if (range === "month") {
      const now = new Date();
      return now.getDate();
    }
    return 7;
  }

  render() {
    const rangeAttr = this.getAttribute("range");
    if (rangeAttr && rangeAttr !== this._range) this._range = rangeAttr;
    if (this._range == null) {
      this._range = this.getAttribute("default-range") || "week";
    }
    const wk = this._range === "week";
    const compact = this.hasAttribute("compact");
    const compare = savingsBaseline(this._payload, this._baseline).label;
    return `
      <div class="card-inner">
        <div class="head">
          <div>
            <div class="label" title="No solar or battery buys the recorded house use from the grid, and a car's energy at the day's average price. Self-use is the same solar and battery run blind: it stores surplus, covers the house, wastes a little on conversion, keeps a small reserve, and keeps exporting when that export costs money.">${compact ? `Savings <span class="compact-currency" data-role="compact-currency">${escapeHtml(activeCurrency())}</span>` : "Savings"}</div>
            <div class="compare" data-role="compare">${compare}</div>
          </div>
          <div class="toggle range-toggle" role="tablist" data-active="${wk ? "week" : "month"}">
            <button type="button" role="tab" data-range="week"  aria-selected="${wk ? "true" : "false"}"${wk ? ' class="active"' : ""}>Week</button>
            <button type="button" role="tab" data-range="month" aria-selected="${!wk ? "true" : "false"}"${!wk ? ' class="active"' : ""}>Month</button>
          </div>
        </div>
        <div class="compact-periods" data-role="compact-periods" role="list" aria-label="Savings by period" aria-live="polite">
          <div class="compact-period" role="listitem">
            <span class="compact-period-label">Today</span>
            <strong class="compact-value" data-role="compact-today">—</strong>
          </div>
          <div class="compact-period" role="listitem">
            <span class="compact-period-label">7 days</span>
            <strong class="compact-value" data-role="compact-week">—</strong>
          </div>
          <div class="compact-period" role="listitem">
            <span class="compact-period-label">Month</span>
            <strong class="compact-value" data-role="compact-month">—</strong>
          </div>
        </div>
        <div class="compact-coverage-note" data-role="compact-coverage" hidden></div>
        <div class="compact-status" data-role="compact-status" aria-live="polite" hidden></div>
        <div class="headline">
          <span class="total" data-role="total">—</span>
          <span class="pct"   data-role="pct"></span>
        </div>
        <div class="sub" data-role="sub"></div>
        <div class="spark-wrap" data-role="spark-wrap">
          <div class="spark-grid">
            <div class="spark-scale" aria-hidden="true">
              <span data-role="axis-max"></span>
              <span>0</span>
              <span data-role="axis-min"></span>
            </div>
            <div class="spark-stage">
              <svg class="spark" data-role="spark" viewBox="0 0 100 72" preserveAspectRatio="none"></svg>
              <div class="spark-tip" data-role="spark-tip"></div>
            </div>
          </div>
          <div class="labels-grid">
            <span aria-hidden="true"></span>
            <div class="day-labels" data-role="labels"></div>
          </div>
        </div>
      </div>
    `;
  }

  afterRender() {
    const toggle = this.shadowRoot.querySelector('.range-toggle');
    if (toggle) {
      toggle.addEventListener('click', (e) => {
        const btn = e.target.closest('button[data-range]');
        if (!btn) return;
        const next = btn.getAttribute('data-range');
        if (!next || next === this._range) return;
        this._range = next;
        this.update();
        this._refresh();
        this.dispatchEvent(new CustomEvent('ftw-savings-range', {
          detail: { range: next },
          bubbles: true, composed: true,
        }));
      });
    }
    const spark = this.shadowRoot.querySelector('[data-role="spark"]');
    if (spark) {
      spark.addEventListener('mousemove', (e) => this._showSparkTip(e));
      spark.addEventListener('mouseleave', () => this._hideSparkTip());
    }
    this._paint();
  }

  _refresh() {
    const days = this._daysFor(this._range);
    if (this._abort) this._abort.abort();
    this._abort = new AbortController();
    const seq = ++this._reqSeq;
    const signal = this._abort.signal;

    apiFetch("/api/savings/daily?days=" + days, { signal })
      .then((r) => r.json())
      .then((resp) => {
        if (seq !== this._reqSeq) return;
        const buckets = (resp && resp.days) || [];
        const totals = (resp && resp.totals) || null;
        // Three terminal states from the API:
        //   - days array empty       → no zone configured
        //   - every day no_prices    → zone configured but the prices table
        //                              has no slot covering the window yet
        //                              (fresh boot, awaiting first fetch)
        //   - some day has prices    → render normally
        if (!buckets.length) {
          this._state = "empty";
        } else if (buckets.every((d) => d.resolution === "no_prices")) {
          this._state = "awaiting_prices";
        } else {
          this._state = "ready";
          this._payload = { days: buckets, totals };
        }
        const apply = () => { if (seq === this._reqSeq) this._paint(); };
        const delay = ftwDebugDelay();
        if (delay > 0) setTimeout(apply, delay);
        else apply();
      })
      .catch((err) => {
        if (err && err.name === "AbortError") return;
        if (seq !== this._reqSeq) return;
        this._state = "error";
        this._paint();
      });
  }

  // _paint redraws the dynamic parts of the card from this._payload
  // without re-rendering the whole shadow DOM. Cheap on every fetch tick
  // — no toggle blip, no event listener re-bind.
  _showSparkTip(e) {
    if (this._state !== "ready" || !this._payload || !Array.isArray(this._payload.days)) return;
    const days = this._payload.days;
    if (!days.length) return;
    const root = this.shadowRoot;
    const tip = root.querySelector('[data-role="spark-tip"]');
    const stage = root.querySelector('.spark-stage');
    if (!tip || !stage) return;

    const rect = e.currentTarget.getBoundingClientRect();
    if (rect.width <= 0) return;
    const idx = Math.max(0, Math.min(days.length - 1,
      Math.floor(((e.clientX - rect.left) / rect.width) * days.length)));
    const d = days[idx];
    const savedOre = Number(d.saved_ore) || 0;
    const actualOre = comparedBill(d);
    const baselineOre = Number(d.baseline_cost_ore ?? d.flat_cost_ore) || 0;
    tip.innerHTML =
      `<div><b>${escapeHtml(fmtDayShort(d.day))}</b> ${escapeHtml(fmtSavedSekOre(savedOre))}</div>` +
      `<div class="muted">Actual ${escapeHtml(fmtSekOre(actualOre))} · baseline ${escapeHtml(fmtSekOre(baselineOre))}</div>`;
    tip.style.display = 'block';

    const stageRect = stage.getBoundingClientRect();
    const tipW = tip.offsetWidth || 190;
    const tipH = tip.offsetHeight || 44;
    const maxLeft = Math.max(4, stageRect.width - tipW - 4);
    const maxTop = Math.max(4, stageRect.height - tipH - 4);
    const left = Math.min(maxLeft, Math.max(4, e.clientX - stageRect.left + 10));
    const top = Math.min(maxTop, Math.max(4, e.clientY - stageRect.top + 10));
    tip.style.left = left + 'px';
    tip.style.top = top + 'px';
  }

  _hideSparkTip() {
    const tip = this.shadowRoot && this.shadowRoot.querySelector('[data-role="spark-tip"]');
    if (tip) tip.style.display = 'none';
  }

  _showCompactStatus(message) {
    if (!this.hasAttribute("compact") || !this.shadowRoot) return;
    const periods = this.shadowRoot.querySelector('[data-role="compact-periods"]');
    const coverage = this.shadowRoot.querySelector('[data-role="compact-coverage"]');
    const status = this.shadowRoot.querySelector('[data-role="compact-status"]');
    if (!periods || !status) return;
    periods.hidden = true;
    if (coverage) coverage.hidden = true;
    status.hidden = false;
    status.textContent = message;
  }

  _paintCompact(days) {
    if (!this.hasAttribute("compact") || !this.shadowRoot) return;
    const periodsEl = this.shadowRoot.querySelector('[data-role="compact-periods"]');
    const statusEl = this.shadowRoot.querySelector('[data-role="compact-status"]');
    const coverageEl = this.shadowRoot.querySelector('[data-role="compact-coverage"]');
    const currencyEl = this.shadowRoot.querySelector('[data-role="compact-currency"]');
    if (!periodsEl || !statusEl) return;

    const currency = activeCurrency();
    if (currencyEl) currencyEl.textContent = currency;
    periodsEl.hidden = false;
    statusEl.hidden = true;
    statusEl.textContent = "";

    // days already carry the chosen baseline in saved_ore (see _paint).
    const periods = buildSavingsPeriods(days, "saved_ore");
    const specs = [
      ["today", "Today", periods.today],
      ["week", "Last 7 days", periods.week],
      ["month", "Month to date", periods.month],
    ];
    const gaps = [];

    for (const [key, label, period] of specs) {
      const valueEl = this.shadowRoot.querySelector(`[data-role="compact-${key}"]`);
      if (!valueEl) continue;
      if (!period.available) {
        valueEl.textContent = "—";
        valueEl.className = "compact-value";
        valueEl.title = `${label}: no price data`;
        valueEl.setAttribute("aria-label", valueEl.title);
        continue;
      }

      const partial = !period.complete;
      gaps.push(period.gap);
      valueEl.textContent = formatCompactMinor(period.savedMinor) + (partial ? "*" : "");
      const tone = Math.abs(period.savedMinor) < 50
        ? ""
        : (period.savedMinor > 0 ? " is-positive" : " is-negative");
      valueEl.className = "compact-value" + tone;
      valueEl.title = `${label}: ${fmtSavedSekOre(period.savedMinor)}` +
        (partial ? `. ${coverageSentence(period)}` : "");
      valueEl.setAttribute("aria-label", valueEl.title);
    }
    if (coverageEl) {
      coverageEl.textContent = coverageNote(gaps);
      coverageEl.hidden = !coverageEl.textContent;
    }
  }

  _paint() {
    const root = this.shadowRoot;
    if (!root) return;
    const compact = this.hasAttribute("compact");
    const totalEl  = root.querySelector('[data-role="total"]');
    const pctEl    = root.querySelector('[data-role="pct"]');
    const subEl    = root.querySelector('[data-role="sub"]');
    const sparkWrap = root.querySelector('[data-role="spark-wrap"]');
    const sparkEl  = root.querySelector('[data-role="spark"]');
    const labelsEl = root.querySelector('[data-role="labels"]');
    const axisMaxEl = root.querySelector('[data-role="axis-max"]');
    const axisMinEl = root.querySelector('[data-role="axis-min"]');
    if (!totalEl || !pctEl || !subEl || !sparkEl || !labelsEl || !sparkWrap) return;

    if (this._state === "loading") {
      if (compact) this._showCompactStatus("Loading savings…");
      totalEl.textContent = "—";
      pctEl.textContent = "";
      subEl.textContent = "";
      sparkWrap.style.display = "none";
      if (axisMaxEl) axisMaxEl.textContent = "";
      if (axisMinEl) axisMinEl.textContent = "";
      return;
    }
    if (this._state === "error") {
      if (compact) this._showCompactStatus("Savings unavailable");
      totalEl.textContent = "failed to load";
      pctEl.textContent = "";
      subEl.textContent = "";
      sparkWrap.style.display = "none";
      if (axisMaxEl) axisMaxEl.textContent = "";
      if (axisMinEl) axisMinEl.textContent = "";
      this.style.setProperty('--ftw-savings-color', 'var(--fg-muted)');
      return;
    }
    if (this._state === "empty" || !this._payload) {
      if (compact) this._showCompactStatus("Set a price zone to calculate savings");
      totalEl.textContent = "—";
      pctEl.textContent = "";
      subEl.innerHTML = 'No price provider configured — set <b>price.zone</b> to calculate historical savings.';
      sparkWrap.style.display = "none";
      if (axisMaxEl) axisMaxEl.textContent = "";
      if (axisMinEl) axisMinEl.textContent = "";
      this.style.setProperty('--ftw-savings-color', 'var(--fg-muted)');
      return;
    }
    if (this._state === "awaiting_prices") {
      if (compact) this._showCompactStatus("Waiting for price data");
      totalEl.textContent = "—";
      pctEl.textContent = "";
      subEl.innerHTML = 'Awaiting price data for the selected range.';
      sparkWrap.style.display = "none";
      if (axisMaxEl) axisMaxEl.textContent = "";
      if (axisMinEl) axisMinEl.textContent = "";
      this.style.setProperty('--ftw-savings-color', 'var(--fg-muted)');
      return;
    }

    const rawDays = this._payload.days;
    const rawTotals = this._payload.totals;
    const baseline = savingsBaseline(this._payload, this._baseline);
    const self = baseline.self;
    const compareEl = root.querySelector('[data-role="compare"]');
    if (compareEl) compareEl.textContent = baseline.label;
    const days = self ? rawDays.map((d) => ({
      ...d,
      saved_ore: d.self_consumption_saved_ore,
      baseline_cost_ore: d.self_consumption_cost_ore,
    })) : rawDays;
    const totals = self && rawTotals ? {
      ...rawTotals,
      saved_ore: rawTotals.self_consumption_saved_ore,
      baseline_cost_ore: rawTotals.self_consumption_cost_ore,
    } : rawTotals;
    if (compact) {
      this._paintCompact(days);
      return;
    }

    sparkWrap.style.display = "";
    const savedOre = Number(totals && totals.saved_ore) || 0;
    const baselineOre  = Number(totals && (totals.baseline_cost_ore ?? totals.flat_cost_ore)) || 0;
    const actualOre = comparedBill(totals);
    const savedSek = savedOre / 100;
    // Percentage anchors on absolute baseline cost so a zero baseline
    // doesn't divide-by-zero. When the baseline is tiny, we suppress the pct
    // entirely — the absolute SEK number tells the story alone.
    const denomOre = Math.abs(baselineOre);
    const pct = denomOre > 1 ? (savedOre / denomOre) * 100 : 0;

    const sign = (v) => (v >= 0 ? "+" : "−");
    const fmtSek = (sek) => {
      const v = Math.abs(sek);
      if (v >= 100) return v.toFixed(0);
      if (v >= 10)  return v.toFixed(1);
      return v.toFixed(2);
    };

    // Savings are the same minor units the prices are in, so the headline
    // carries the household's currency rather than a hardcoded SEK.
    const cur = activeCurrency();
    totalEl.textContent = `${sign(savedSek)}${fmtSek(savedSek)} ${cur} ${savedSek >= 0 ? "saved" : "lost"}`;
    if (Math.abs(pct) >= 0.5) {
      pctEl.textContent = `(${sign(pct)}${Math.abs(pct).toFixed(0)}%)`;
    } else {
      pctEl.textContent = "";
    }

    // Money is ink, not a state: full ink when saved or lost, dim within a
    // tiny dead zone (avoids flicker when the running total bobs across 0).
    const deadZoneSek = 0.5;
    const color = Math.abs(savedSek) < deadZoneSek
      ? "var(--fg-dim)"
      : "var(--fg)";
    this.style.setProperty('--ftw-savings-color', color);

    // Sub-line: actual + the baseline in the household's currency. Gives
    // the operator the two numbers the delta is derived from.
    const actualSek = actualOre / 100;
    const baselineSek = baselineOre / 100;
    const compared = baseline.short;
    subEl.innerHTML =
      `Actual <b>${fmtSek(actualSek)} ${cur}</b>, ${compared} <b>${fmtSek(baselineSek)} ${cur}</b>`;

    // ---- Sparkline -----------------------------------------------------
    // Bars on a zero baseline, full height split 50/50 above/below.
    // Width is filled (viewBox 0..100); each bar is allocated 100/N
    // worth, with a small gutter. Heights are normalized to the
    // largest absolute saved_ore in the window so even a near-zero
    // total still produces a readable shape.
    const n = days.length;
    if (!n) { sparkEl.innerHTML = ""; labelsEl.innerHTML = ""; return; }

    const viewW = 100;
    const viewH = 72;
    const baselineY = viewH / 2;
    const slot = viewW / n;
    const gutter = Math.min(2.5, slot * 0.18);
    const barW = Math.max(1, slot - gutter);

    let maxAbs = 0;
    let hasNegative = false;
    for (const d of days) {
      const v = Math.abs(Number(d.saved_ore) || 0);
      if (v > maxAbs) maxAbs = v;
      if ((Number(d.saved_ore) || 0) < 0) hasNegative = true;
    }
    const axisAbs = maxAbs;
    if (maxAbs === 0) maxAbs = 1;
    if (axisMaxEl) axisMaxEl.textContent = axisAbs > 0 ? '+' + fmtSekOre(axisAbs) : '0 ' + activeCurrency();
    if (axisMinEl) axisMinEl.textContent = hasNegative ? '−' + fmtSekOre(axisAbs) : '';
    const maxBarH = baselineY - 4; // 4 px headroom

    const parts = [];
    parts.push(`<line class="baseline" x1="0" x2="${viewW}" y1="${baselineY}" y2="${baselineY}"/>`);
    days.forEach((d, i) => {
      const v = Number(d.saved_ore) || 0;
      const h = (Math.abs(v) / maxAbs) * maxBarH;
      const x = i * slot + gutter / 2;
      let y, hh, cls;
      if (v >= 0) {
        y = baselineY - h;
        hh = h;
        cls = "bar-pos";
      } else {
        y = baselineY;
        hh = h;
        cls = "bar-neg";
      }
      const title = `${d.day}: ${sign(v / 100)}${fmtSek(Math.abs(v) / 100)} ${cur}`;
      parts.push(
        `<rect class="${cls}" x="${x.toFixed(2)}" y="${y.toFixed(2)}" ` +
        `width="${barW.toFixed(2)}" height="${Math.max(0.5, hh).toFixed(2)}">` +
        `<title>${escapeHtml(title)}</title></rect>`
      );
    });
    sparkEl.innerHTML = parts.join("");

    // Labels: show day-of-week shorthand under each bar; if the range
    // exceeds 14 days, thin them out to every other one so the row
    // doesn't wrap or collide.
    const step = n > 14 ? 2 : 1;
    const labels = days.map((d, i) =>
      `<span>${(i % step === 0) ? escapeHtml(fmtDayShort(d.day)) : ""}</span>`
    ).join("");
    labelsEl.innerHTML = labels;
  }
}

// The bill over the time the saving compares: where Home use was unknown,
// the bill has no baseline to set against it. An older box sends only the
// whole bill.
function comparedBill(row) {
  if (!row) return 0;
  const compared = Number(row.compared_actual_cost_ore);
  return Number.isFinite(compared) ? compared : (Number(row.actual_cost_ore) || 0);
}

function fmtDayShort(iso) {
  const parts = String(iso || "").split("-");
  if (parts.length !== 3) return iso || "";
  const d = new Date(+parts[0], +parts[1] - 1, +parts[2]);
  return d.toLocaleDateString(undefined, { weekday: "short", day: "numeric" });
}
// Minor units in, major units out, labelled with the household's currency.
function fmtSekOre(ore) {
  const cur = activeCurrency();
  const sek = Math.abs(Number(ore) || 0) / 100;
  if (sek >= 100) return sek.toFixed(0) + " " + cur;
  if (sek >= 10) return sek.toFixed(1) + " " + cur;
  return sek.toFixed(2) + " " + cur;
}
function fmtSavedSekOre(ore) {
  const v = Number(ore) || 0;
  return (v >= 0 ? "+" : "−") + fmtSekOre(v) + (v >= 0 ? " saved" : " lost");
}
function escapeHtml(s) {
  return String(s).replace(/[<>&"']/g, (c) =>
    ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", '"': "&quot;", "'": "&#39;" }[c]));
}

customElements.define("ftw-savings-card", FtwSavingsCard);
