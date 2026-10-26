import { plannedEVWatts, createChargingTimeline } from "./ev-plan.js";
// plan.js — MPC plan + prices + forecast visualization.
// Renders a stacked canvas chart: price bars on top, battery+grid bars in
// the middle, SoC + PV line on bottom. Refreshes every 30s.

import { derivePlanBrief, unavailablePlannerCopy } from "./plan-brief.js";
import { forecastStillLearning, batteryPresent } from "./plan-brief.js";
import { planCardView, startPlan, restartForPlanner, waitForPlanner } from "./plan-use.js";
import { forecastMargins, evShortfallWh } from "./plan-forecast.js";
import { fillPlanSoC } from "./plan-soc.js";
import { setActiveCurrency, toDisplay, unitFor } from "./components/price-units.js";
import {
  PLAN_STYLES,
  clampSafetyK,
  formatSafetyK,
  styleForK,
  prefsKnown,
  sunWindowLabel,
  sunLine,
  marginSplitLine,
  extraSunLine,
  exportSentence,
  prefsFromStatus,
  prefsQueue,
  batteryHue,
  batterySoldW,
} from "./plan-prefs.js";

(function () {
  'use strict';

  const PLAN_REFRESH_MS = 30000;
  const HINT_REFRESH_MS = 5000;
  // While the planner runs without a plan yet, look again soon, so the
  // first plan shows as soon as the box has one.
  const FIRST_PLAN_REFRESH_MS = 3000;
  // Forecast learning moves over days; a slow read is enough.
  const LEARNING_REFRESH_MS = 10 * 60 * 1000;
  const LEARNING_RETRY_MS = 60 * 1000;

  function apiFetch(path, opts) {
    return fetch(path, opts);
  }

  function canvasColors() {
    return window.ftwThemeColors
      ? window.ftwThemeColors.palette()
      : {
          text: '#eef3ff',
          dim: '#9aa5b8',
          muted: '#727d90',
          line: '#1b2433',
          panel: '#0b111c',
          accent: '#eef3ff',
          solar: '#ffe14d',
          stores: '#18d9ff',
          gives: '#ffb000',
          grid: '#ff5fa8',
          car: '#b69cff',
          live: '#83f52c',
          alarm: '#ff453a',
        };
  }

  // A price is a level of ink, the dearer the stronger, as Theme.price on
  // the phone. The grid tariff and VAT are fixed parts, fainter still.
  const PRICE_INK = { cheap: 0.32, flat: 0.5, dear: 0.8, tariff: 0.35, vat: 0.2 };
  const inkSwatch = (role, alpha) =>
    `color-mix(in srgb, var(${role}) ${Math.round(alpha * 100)}%, transparent)`;
  // A plan's marks take their hue at this strength, weaker than the full
  // one that says live (Theme.plan on the phone).
  const PLAN_INK = 0.75;

  function escapeHTML(value) {
    return String(value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  // Plan JSON SoC is a 0–1 fraction. Multiply only when showing "%".
  function socPercent(frac) {
    if (frac == null || !Number.isFinite(frac)) return null;
    return frac * 100;
  }

  // House load is consumption: a missing value stays missing, and a
  // negative or non-numeric one draws as 0 W.
  function siteLoadW(loadW) {
    if (loadW == null) return loadW;
    var w = Number(loadW);
    if (!(w >= 0) || isNaN(w)) return 0;
    return w;
  }

  // The power axis shows sizes, never a raw minus; POWER_SIDES says what
  // sits above zero and what below.
  const POWER_SIDES = '↑ import / charge   ↓ export / discharge / solar';
  function powerAxisLabel(w) {
    return (Math.abs(w) / 1000).toFixed(1) + 'kW';
  }

  // Horizon controls the x-axis bounds; mirrors the price chart's
  // 3-position pill so operators have a consistent affordance across
  // both charts. Persisted in localStorage so a user who prefers
  // "Today only" doesn't have to re-pick on every reload.
  //
  // Defined ABOVE `state` because state's initializer calls
  // readHorizonPref(); even though function declarations hoist, the
  // const HORIZON_PREF_KEY would be in its temporal dead zone at that
  // point and the module would throw a ReferenceError.
  const HORIZON_PREF_KEY = "ftw.planChart.horizon";
  function readHorizonPref() {
    try {
      const v = localStorage.getItem(HORIZON_PREF_KEY);
      return (v === "today" || v === "all" || v === "tomorrow") ? v : "all";
    } catch (e) { return "all"; }
  }

  const state = {
    prices: null,
    forecast: null,
    plan: null,
    fuse: null,         // { max_amps, phases, voltage } — drives the power y-axis
    currency: 'SEK',    // what price and cost numbers are in; from /api/prices
    lastUpdate: null,
    horizon: readHorizonPref(),  // "today" | "all" | "tomorrow"
  };
  function writeHorizonPref(v) {
    try { localStorage.setItem(HORIZON_PREF_KEY, v); } catch (e) {}
  }
  function localMidnight(offsetDays) {
    const d = new Date();
    d.setHours(0, 0, 0, 0);
    return d.getTime() + (offsetDays || 0) * 24 * 60 * 60 * 1000;
  }
  function horizonBounds(horizon) {
    const now = Date.now();
    if (horizon === "today") {
      return { tMin: Math.max(localMidnight(0), now - 30 * 60 * 1000), tMax: localMidnight(1) };
    }
    if (horizon === "tomorrow") {
      return { tMin: localMidnight(1), tMax: localMidnight(2) };
    }
    // "all" — current default: now-30 min through the end of the published
    // prices the plan runs on, at most 48 h ahead.
    return { tMin: now - 30 * 60 * 1000, tMax: Math.min(pricesEndMs(now), now + 48 * 60 * 60 * 1000) };
  }
  // Where the published prices end: the plan's last slot, or the last price
  // before a plan exists. 48 h ahead when neither has arrived yet.
  function pricesEndMs(now) {
    const slots = (state.plan && state.plan.actions && state.plan.actions.length)
      ? state.plan.actions
      : (state.prices || []);
    let end = 0;
    for (const s of slots) {
      const start = s.slot_start_ms ?? s.slot_ts_ms;
      end = Math.max(end, start + (s.slot_len_min || 15) * 60 * 1000);
    }
    return end > now ? end : now + 48 * 60 * 60 * 1000;
  }
  function chartTickStepMs(tMin, tMax) {
    const span = Math.max(1, tMax - tMin);
    if (span <= 26 * 3600 * 1000) return 6 * 3600 * 1000;
    if (span <= 54 * 3600 * 1000) return 12 * 3600 * 1000;
    return 24 * 3600 * 1000;
  }
  function firstChartTick(tMin, stepMs) {
    const d = new Date(tMin);
    d.setMinutes(0, 0, 0);
    const stepHours = Math.max(1, Math.round(stepMs / 3600000));
    const hour = d.getHours();
    const addHours = (stepHours - (hour % stepHours)) % stepHours;
    if (addHours > 0 || d.getTime() < tMin) d.setHours(hour + addHours, 0, 0, 0);
    return d.getTime();
  }

  let planFetchInFlight = null;
  let planRefreshQueued = false;

  function fetchAll() {
    if (planFetchInFlight) {
      planRefreshQueued = true;
      return planFetchInFlight;
    }
    planFetchInFlight = (async function () {
      do {
        planRefreshQueued = false;
        await fetchPlanData();
      } while (planRefreshQueued && !document.hidden);
    })().finally(function () {
      planFetchInFlight = null;
      planRefreshQueued = false;
    });
    return planFetchInFlight;
  }

  async function fetchPlanData() {
    const [p, f, m, c, s, l] = await Promise.all([
      apiFetch('/api/prices').then(r => r.json()).catch(() => ({})),
      apiFetch('/api/forecast').then(r => r.json()).catch(() => ({})),
      apiFetch('/api/mpc/plan').then(r => r.json()).catch(() => ({})),
      apiFetch('/api/config').then(r => r.json()).catch(() => ({})),
      apiFetch('/api/status').then(r => r.json()).catch(() => ({})),
      apiFetch('/api/loadpoints').then(r => r.ok ? r.json() : null).catch(() => null),
    ]);
    state.prices = (p && p.items) || [];
    // /api/prices says which currency the stored minor units are in, so
    // the labels aren't stuck on Swedish öre.
    state.currency = setActiveCurrency((p && p.currency) || 'SEK');
    state.forecast = (f && f.items) || [];
    const planner = (c && c.planner) || {};
    state.socOpts = {
      chargeEff: planner.charge_efficiency,
      dischargeEff: planner.discharge_efficiency,
    };
    state.plan = fillPlanSoC((m && m.plan) || null, state.socOpts);
    state.planMeta = (m && m.meta) || null;
    state.fuse = (c && c.fuse) || null;
    // Tariff breakdown pulled from /api/config so the price bars can be
    // stacked as spot + grid tariff + VAT instead of one opaque number.
    state.priceCfg = (c && c.price) || null;
    state.status = s || {};
    if (s && typeof s.mode === 'string') state.mode = s.mode;
    // A battery in the settings is still the home's battery while its
    // driver is offline and reports nothing.
    state.batteryConfigured = !!(c && Array.isArray(c.drivers) &&
      c.drivers.some((d) => d && Number(d.battery_capacity_wh) > 0));
    state.loadpoints = l && Array.isArray(l.loadpoints) ? l.loadpoints : null;
    state.prefs = prefsFromStatus(s);
    state.enabled = {
      prices: p && p.enabled,
      forecast: f && f.enabled,
      mpc: m && m.enabled,
      mpcReason: (m && m.reason) || "",
    };
    state.lastUpdate = new Date();
    if (state.enabled.mpc) await refreshLearning();
    window.dispatchEvent(new CustomEvent("ftw-plan-data", {
      detail: { plan: state.plan },
    }));
    applyPlannerModeAvailability();
    render();
    // Right after a start the control loop takes the new plan on its next
    // tick, so a stale mark then is seconds old; look again soon for both.
    const settling = !hasPlan() ||
      (isEarly() && ((state.status && state.status.plan_stale) || !learningSettled));
    if (state.enabled.mpc && settling) watchForFirstPlan();
    else firstPlanSince = 0;
  }

  function hasPlan() {
    return !!(state.plan && Array.isArray(state.plan.actions) && state.plan.actions.length);
  }

  // A few minutes of quick reads at most; the normal poll carries on from
  // there. Right after a start the first try often fails while the drivers
  // report their first readings, and the box retries within seconds, so an
  // error does not end the watch.
  const FIRST_PLAN_WATCH_MS = 3 * 60 * 1000;
  let firstPlanTimer = null;
  let firstPlanSince = 0;
  function watchForFirstPlan() {
    if (!firstPlanSince) firstPlanSince = Date.now();
    if (Date.now() - firstPlanSince > FIRST_PLAN_WATCH_MS) return;
    if (firstPlanTimer !== null || document.hidden) return;
    firstPlanTimer = setTimeout(function () {
      firstPlanTimer = null;
      fetchAll();
    }, FIRST_PLAN_REFRESH_MS);
  }

  // Whether the box still learns this home's use and solar. Read now and
  // then, and only while the planner runs, since only the plan says it.
  // Just after a start a model may not know its stage yet; ask again soon.
  let learningNextAt = 0;
  let learningSettled = false;
  const learningKnown = (model) => !!model && (!model.enabled ||
    ['cold_start', 'learning', 'ready'].includes(model.learning && model.learning.status));
  async function refreshLearning() {
    if (Date.now() < learningNextAt) return;
    learningNextAt = Date.now() + (isEarly() ? FIRST_PLAN_REFRESH_MS : LEARNING_RETRY_MS);
    const read = (path) => apiFetch(path).then(r => r.ok ? r.json() : null).catch(() => null);
    const [pv, load] = await Promise.all([read('/api/pvmodel'), read('/api/loadmodel')]);
    state.learning = forecastStillLearning(pv, load);
    learningSettled = state.learning || (learningKnown(pv) && learningKnown(load));
    if (learningSettled) learningNextAt = Date.now() + LEARNING_REFRESH_MS;
  }

  async function replan() {
    try {
      const r = await apiFetch('/api/mpc/replan', { method: 'POST' });
      const j = await r.json();
      if (j && j.plan) state.plan = fillPlanSoC(j.plan, state.socOpts);
      window.dispatchEvent(new CustomEvent("ftw-plan-data", {
        detail: { plan: state.plan },
      }));
      await fetchAll();
    } catch (e) { /* ignore */ }
  }

  function fmtHHMM(ts) {
    const d = new Date(ts);
    return d.getHours().toString().padStart(2, '0') + ':' +
           d.getMinutes().toString().padStart(2, '0');
  }

  function setText(id, value) {
    const el = document.getElementById(id);
    if (el) el.textContent = value;
  }

  function applyStateBadge(id, planState) {
    const badge = document.getElementById(id);
    if (!badge) return;
    badge.className = `plan-state-badge is-${planState.tone}`;
    badge.dataset.state = planState.key;
    badge.textContent = planState.label;
  }

  function renderPlanWarningDetails(brief) {
    let details = document.getElementById('plan-warning-details');
    if (!brief.warningDetails) {
      if (details) details.remove();
      return;
    }
    if (!details) {
      const constraint = document.getElementById('plan-constraint');
      if (!constraint) return;
      details = document.createElement('details');
      details.id = 'plan-warning-details';
      details.className = 'plan-warning-details';
      const summary = document.createElement('summary');
      summary.textContent = 'Show details';
      details.append(summary, document.createElement('pre'));
      constraint.parentElement.insertAdjacentElement('afterend', details);
    }
    const message = details.querySelector('pre');
    if (message.textContent !== brief.warningDetails) message.textContent = brief.warningDetails;
  }

  function renderOverviewPlanBrief(brief) {
    applyStateBadge('overview-plan-state', brief.state);
    setText('overview-plan-action', brief.next.action);
    setText('overview-plan-time', brief.next.time);
    setText('overview-plan-reason', brief.reason);
    setText('overview-plan-constraint', brief.constraint);
    const soc = document.getElementById('overview-plan-soc');
    if (soc) {
      soc.hidden = !brief.soc;
      soc.textContent = brief.soc ? `Expected charge · ${brief.soc.label}` : '';
    }
  }

  function renderPlanBrief(plan) {
    const brief = derivePlanBrief({
      enabled: !!(state.enabled && state.enabled.mpc),
      unavailableReason: (state.enabled && state.enabled.mpcReason) || "",
      plan,
      status: state.status || {},
      socOpts: state.socOpts,
      planning: state.planMeta || {},
      learning: !!state.learning,
      starting: isStarting(),
    });
    applyStateBadge('plan-state-badge', brief.state);
    setText('plan-next-label', brief.next.label || 'Next');
    setText('plan-next-action', brief.next.action);
    setText('plan-next-time', brief.next.time);
    setText('plan-main-reason', brief.reason);
    setText('plan-constraint', brief.constraint);
    // No reason, no Why row; and no row at all when nothing limits the plan.
    const reasonEl = document.getElementById('plan-main-reason');
    if (reasonEl && reasonEl.parentElement) {
      reasonEl.parentElement.hidden = !brief.reason;
      const row = reasonEl.parentElement.parentElement;
      if (row) row.hidden = !brief.reason && !brief.constraint && !brief.warningDetails;
    }
    renderPlanWarningDetails(brief);
    setText('plan-forecast-state', brief.forecast.label);
    setText('plan-forecast-detail', brief.forecast.detail);
    const learningLine = document.getElementById('plan-forecast-learning');
    if (learningLine) {
      learningLine.hidden = !brief.forecast.learning;
      learningLine.textContent = brief.forecast.learning || '';
    }
    setText('plan-solver-state', brief.planner.label);
    setText('plan-solver-detail', brief.planner.detail);

    const socMeta = document.getElementById('plan-soc-meta');
    if (socMeta) socMeta.hidden = !brief.soc;
    setText('plan-expected-soc', brief.soc ? brief.soc.label : '—');
    setText('plan-soc-detail', brief.soc ? brief.soc.detail : '');
    renderOverviewPlanBrief(brief);
    syncPrefsUI();
  }

  const carPlanViews = new Map();
  function renderCarPlans() {
    for (const id of ['plan-ev-plans', 'overview-ev-plans']) {
      const host = document.getElementById(id);
      if (!host) continue;
      const points = state.loadpoints;
      if (!points) {
        host.hidden = false;
        host.textContent = 'Car charging plan unavailable. Trying again…';
        carPlanViews.delete(id);
        continue;
      }
      const views = carPlanViews.get(id) || new Map();
      if (!carPlanViews.has(id)) host.replaceChildren();
      carPlanViews.set(id, views);
      host.hidden = !points.length;
      for (const [key, view] of views) {
        if (!points.some(lp => lp.id === key)) { view.el.remove(); views.delete(key); }
      }
      const now = Date.now();
      const bounds = id === 'plan-ev-plans' ? horizonBounds(state.horizon) : { tMin: now, tMax: now + 24 * 3600000 };
      for (const lp of points) {
        let view = views.get(lp.id);
        if (!view) { view = createChargingTimeline(); views.set(lp.id, view); host.appendChild(view.el); }
        view.update({ ...lp,
          plan_outdated: lp.plan_outdated || state.planMeta?.outdated || state.status?.plan_stale,
          plan_pending: lp.plan_pending || state.planMeta?.replanning,
        }, { start: Math.max(now, bounds.tMin), end: bounds.tMax,
          label: 'Car charging' + (points.length > 1 ? ' · ' + (lp.vehicle_name || lp.id) : '') });
      }
    }
  }

  function renderOptimizerFallbackAlert(plan) {
    const section = document.getElementById('plan-section');
    if (!section) return;
    let alert = document.getElementById('plan-optimizer-fallback');
    const solver = plan && plan.solver;
    if (!solver || !solver.fallback) {
      if (alert) alert.remove();
      return;
    }
    if (!alert) {
      alert = document.createElement('div');
      alert.id = 'plan-optimizer-fallback';
      alert.setAttribute('role', 'alert');
      alert.style.cssText = 'margin:8px 0;padding:9px 11px;border:1px solid color-mix(in srgb, var(--fg) 30%, transparent);border-radius:6px;background:color-mix(in srgb, var(--fg) 6%, transparent);font-size:12px;line-height:1.45;overflow-wrap:anywhere';
      const chart = section.querySelector('.chart-container');
      section.insertBefore(alert, chart || section.firstChild);
    }
    const reason = solver.fallback_reason ? ' ' + solver.fallback_reason : '';
    const missingWh = evShortfallWh(plan);
    alert.textContent = solver.backend === "ev_reserve"
      ? "FTW is using a reserve plan for the departure target. Price optimisation is unavailable."
        + (missingWh > 1 ? ` The car is ${(missingWh / 1000).toFixed(1)} kWh short at departure. Check charging limits or allow more time.` : "")
        + reason
      : 'Mathematical optimizer unavailable. This plan uses the built-in Go fallback.' + reason;
  }

  function configuredDeviceCount(status) {
    const drivers = status && status.drivers;
    if (!drivers) return 0;
    if (Array.isArray(drivers)) return drivers.length;
    if (typeof drivers === 'object') return Object.keys(drivers).length;
    return 0;
  }

  function render() {
    const canvas = document.getElementById('plan-chart');
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    const cssW = canvas.clientWidth || 800;
    const cssH = 320;
    const dpr = window.devicePixelRatio || 1;
    canvas.width = cssW * dpr;
    canvas.height = cssH * dpr;
    canvas.style.height = cssH + 'px';
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, cssW, cssH);
    const C = canvasColors();

    const pad = { l: 44, r: 44, t: 16, b: 28 };
    const plotW = cssW - pad.l - pad.r;
    const plotH = cssH - pad.t - pad.b;

    // X range — driven by the operator-chosen horizon (today / +tomorrow
    // / tomorrow only). "all" preserves the original now→+48h default.
    const now = Date.now();
    const { tMin, tMax } = horizonBounds(state.horizon);
    const xScale = t => pad.l + (t - tMin) / (tMax - tMin) * plotW;
    const plan = state.plan;
    if (configuredDeviceCount(state.status) === 0) {
      ctx.fillStyle = C.dim;
      ctx.font = '14px sans-serif';
      ctx.fillText('No devices yet. Add one in Settings.', pad.l, pad.t + 28);
      const summary = document.getElementById('plan-summary');
      if (summary) summary.textContent = 'No devices yet — add a device in Settings, and the plan starts once FTW can see your site.';
      return;
    }

    // Layout: price bars (top) | mode band (thin strip) | power bars (middle) | SoC (bottom)
    const modeBandH = 10;

    // Price range.
    //
    // The bars come from the plan's actions whenever a plan exists, and the
    // scale and the tercile thresholds are derived from the SAME set, so no
    // bar is drawn past the top of the price band.
    const prices = (state.prices || []).filter(p => p.slot_ts_ms >= tMin && p.slot_ts_ms <= tMax);
    const barSource = (plan && plan.actions && plan.actions.length) ? plan.actions : prices;
    const priceBars = barSource.filter(b => {
      const ts = b.slot_ts_ms ?? b.slot_start_ms;
      const len = b.slot_len_min;
      if (ts == null || len == null) return false;
      if ((b.total_ore_kwh ?? b.price_ore) == null) return false;
      return ts + len * 60 * 1000 >= tMin && ts <= tMax;
    });
    const totals = priceBars.map(b => b.total_ore_kwh ?? b.price_ore);
    const priceMin = totals.length ? Math.min(0, ...totals) : 0;
    const priceMax = totals.length ? Math.max(...totals, 1) : 200;
    const priceRange = priceMax - priceMin;

    // Price band on top
    const priceY0 = pad.t;
    const priceH = plotH * 0.29;
    const priceY = v => priceY0 + priceH - (v - priceMin) / priceRange * priceH;

    // Mode band — thin strip below price bars showing which EMS mode
    // is active per slot. Color-coded so operators see the schedule at a
    // glance without reading per-slot tooltips.
    const modeBandY0 = priceY0 + priceH + 2;
    // Price bars are clipped to their band as a backstop. The scale above
    // is derived from the bars themselves so nothing should overflow, but
    // a single bad slot must never be able to paint over the mode strip
    // and the power band the way the old known-prices-only scale did.
    const clipPriceBand = () => {
      ctx.beginPath();
      ctx.rect(pad.l, priceY0, plotW, priceH);
      ctx.clip();
    };

    // Power band in middle — covers battery + grid.
    // `plan` is aliased at the top of render() because the price scale
    // needs it too; later sections ("Plan battery bars", "Load forecast")
    // reference it directly.
    renderPlanBrief(plan);
    renderCarPlans();
    renderOptimizerFallbackAlert(plan);
    const powerY0 = modeBandY0 + modeBandH + 4;
    const powerH = plotH * 0.42;
    // Scale off the fuse (what the site can *physically* deliver) plus a
    // 15% headroom so peak transients don't clip. e.g. 16 A × 3 φ × 230 V
    // ≈ 11 kW → y-axis spans ±12.7 kW. A fixed scale makes it easier to
    // eyeball plan magnitudes across runs instead of re-interpreting the
    // axis every time the max sample changes.
    const fuse = state.fuse || {};
    const fuseMaxW = (fuse.max_amps || 16) * (fuse.phases || 3) * (fuse.voltage || 230);
    let pMagMax = fuseMaxW * 1.15;
    const powerYCenter = powerY0 + powerH / 2;
    const powerY = w => powerYCenter - (w / pMagMax) * (powerH / 2);

    // SoC line on bottom band
    const socY0 = powerY0 + powerH + 4;
    const socH = plotH * 0.18;
    const socY = p => socY0 + socH - (p / 100) * socH;

    // ---- Grid ticks (hours) ----
    ctx.strokeStyle = C.line;
    ctx.lineWidth = 1;
    ctx.fillStyle = C.dim;
    ctx.font = '11px system-ui, sans-serif';
    ctx.textAlign = 'center';
    const tickStep = chartTickStepMs(tMin, tMax);
    for (let t = firstChartTick(tMin, tickStep); t <= tMax + 1000; t += tickStep) {
      const x = xScale(t);
      ctx.beginPath();
      ctx.moveTo(x, pad.t);
      ctx.lineTo(x, pad.t + plotH);
      ctx.stroke();
      ctx.fillText(fmtHHMM(t), x, cssH - 10);
    }
    // Now-line
    if (now >= tMin && now <= tMax) {
      const xNow = xScale(now);
      ctx.strokeStyle = C.text;
      ctx.lineWidth = 1.2;
      ctx.setLineDash([3, 3]);
      ctx.beginPath();
      ctx.moveTo(xNow, pad.t);
      ctx.lineTo(xNow, pad.t + plotH);
      ctx.stroke();
      ctx.setLineDash([]);
    }

    // ---- Price bars ----
    // Stacked: spot (bottom, ink by tercile) + grid tariff (middle,
    // faint ink3) + VAT (top, fainter ink3). Reads grid tariff +
    // VAT % from /api/config so the split matches the real tariff
    // engine (prices.Applier). Spot does all the visual work —
    // it's the part that drives the planner's timing decisions —
    // while the fixed portions stay quiet so they don't distract from
    // the cheap/expensive signal. A price is a level, not a state: no
    // red and no green, the dearer the stronger, as on the phone.
    // Falls back to one bar when spot_ore isn't available (legacy
    // price points from before the Action.SpotOre surface, or a tariff
    // engine configured with zero grid tariff + VAT).
    const sortedTotals = [...totals].sort((a, b) => a - b);
    const p25 = sortedTotals[Math.floor(sortedTotals.length * 0.25)] || priceMin;
    const p75 = sortedTotals[Math.floor(sortedTotals.length * 0.75)] || priceMax;
    const gridTariff = (state.priceCfg && state.priceCfg.grid_tariff_ore_kwh) || 0;
    const vatPct     = (state.priceCfg && state.priceCfg.vat_percent) || 0;
    state.priceBarBounds = []; // {x0,x1,yMinPx,yMaxPx, action} for hover hit-test
    ctx.save();
    clipPriceBand();
    for (const bar of priceBars) {
      const ts = bar.slot_ts_ms ?? bar.slot_start_ms;
      const len = bar.slot_len_min;
      const priceVal = bar.total_ore_kwh ?? bar.price_ore;
      const x0 = xScale(ts);
      const x1 = xScale(ts + len * 60 * 1000);
      // Component breakdown. When we have spot_ore AND at least one
      // of the fixed portions is non-zero, stack three segments so
      // the bar reads as a breakdown. Otherwise render a single flat
      // tercile-colored bar (legacy behavior).
      const spotOre = bar.spot_ore ?? bar.spot_ore_kwh ?? null;
      // The tercile sets the SPOT portion only — that's the number the
      // planner is actually deciding against.
      const level = priceVal <= p25 ? PRICE_INK.cheap
        : priceVal >= p75 ? PRICE_INK.dear : PRICE_INK.flat;
      let parts; // [{ore, color, alpha, label}] bottom→top
      if (spotOre != null && (gridTariff > 0 || vatPct > 0)) {
        const vatOre = Math.max(0, (spotOre + gridTariff) * (vatPct / 100));
        parts = [
          { ore: spotOre,    color: C.text,  alpha: level, label: 'spot' },
          { ore: gridTariff, color: C.muted, alpha: PRICE_INK.tariff, label: 'grid' },
          { ore: vatOre,     color: C.muted, alpha: PRICE_INK.vat, label: 'vat' },
        ];
      } else {
        parts = [{ ore: priceVal, color: C.text, alpha: level, label: 'price' }];
      }
      const rectX = x0;
      const rectW = Math.max(1, x1 - x0 - 1);
      // Stack from zero upward. runningOre accumulates in öre/kWh and
      // we re-project each segment's top edge through priceY so the
      // stacked bar lines up pixel-perfect with the axis grid.
      let runningOre = 0;
      for (const part of parts) {
        if (part.ore <= 0) continue;
        const segBottomY = priceY(runningOre);
        const segTopY    = priceY(runningOre + part.ore);
        const segY = Math.min(segBottomY, segTopY);
        const segH = Math.abs(segBottomY - segTopY);
        ctx.globalAlpha = part.alpha;
        ctx.fillStyle = part.color;
        ctx.fillRect(rectX, segY, rectW, segH);
        ctx.globalAlpha = 1;
        runningOre += part.ore;
      }
      // Track for hover hit-test.
      state.priceBarBounds.push({
        x0: x0, x1: x1,
        ts: ts, len: len,
        action: bar, // either PricePoint or Action
      });
    }
    ctx.restore();
    // Price axis labels
    ctx.fillStyle = C.dim;
    ctx.textAlign = 'right';
    const priceUnit = unitFor(state.currency);
    ctx.fillText(toDisplay(priceMax, state.currency).toFixed(0) + ' ' + priceUnit.axis,
                 pad.l - 6, priceY0 + 10);
    ctx.fillText(toDisplay(priceMin, state.currency).toFixed(0), pad.l - 6, priceY0 + priceH);
    ctx.textAlign = 'left';
    ctx.fillText('Price', pad.l + 4, priceY0 + 12);

    // ---- PV line (negative = generation, site sign) ----
    // Prefer the plan's own per-slot pv_w when the optimiser is running
    // — that's the number that drove the charge/idle/discharge
    // decisions, and it's what you want to compare against reality when
    // the battery behaves unexpectedly (e.g. plan says 0.8 kW PV,
    // reality is 4.6 kW, so the battery absorbs the unforecast surplus).
    // Fall back to the raw weather forecast when there's no plan.
    ctx.strokeStyle = C.solar;
    ctx.globalAlpha = PLAN_INK;
    ctx.lineWidth = 2;
    ctx.beginPath();
    let first = true;
    if (plan && plan.actions && plan.actions.length) {
      for (const a of plan.actions) {
        if (a.slot_start_ms > tMax) break;
        if (a.pv_w == null) continue;
        const x = xScale(a.slot_start_ms);
        const y = powerY(a.forecast_pv_w ?? a.pv_w); // site-signed
        if (first) { ctx.moveTo(x, y); first = false; }
        else ctx.lineTo(x, y);
      }
    } else {
      for (const f of state.forecast || []) {
        if (f.slot_ts_ms > tMax || !f.pv_w_estimated) continue;
        const x = xScale(f.slot_ts_ms);
        const y = powerY(-f.pv_w_estimated); // flip to site sign
        if (first) { ctx.moveTo(x, y); first = false; }
        else ctx.lineTo(x, y);
      }
    }
    ctx.stroke();

    // Load forecast from the plan's per-slot predictions (twin-driven).
    // Rendered above the PV curve in ink, the home's colour, so we can
    // see what the optimizer expects the house to consume each slot.
    if (plan && plan.actions && plan.actions.length) {
      ctx.strokeStyle = C.text;
      ctx.lineWidth = 1.8;
      ctx.setLineDash([]);
      ctx.beginPath();
      let f2 = true;
      for (const a of plan.actions) {
        if (a.slot_start_ms > tMax) break;
        if (a.load_w == null) continue;
        const x = xScale(a.slot_start_ms);
        const y = powerY(siteLoadW(a.forecast_load_w ?? a.load_w));
        if (f2) { ctx.moveTo(x, y); f2 = false; }
        else ctx.lineTo(x, y);
      }
      ctx.stroke();
      ctx.setLineDash([]);
    }
    ctx.globalAlpha = 1;

    // The margin the plan holds back is shaded between the forecast line and
    // the value the plan counts on: sun it does not count on, and use it
    // prepares for beyond the forecast. A band reads on a phone where two
    // thin lines of one colour did not.
    const hasPointForecast = Boolean(plan?.actions?.some(a => Number.isFinite(a.forecast_pv_w)));
    if (hasPointForecast) {
      const bands = [
        ["forecast_pv_w", "pv_w", C.solar, (v) => v],
        ["forecast_load_w", "load_w", C.text, siteLoadW],
      ];
      ctx.save();
      ctx.beginPath(); ctx.rect(pad.l, powerY0, plotW, powerH); ctx.clip();
      ctx.globalAlpha = 0.22;
      for (const [forecastField, planField, fill, value] of bands) {
        const points = [];
        for (const a of plan.actions) {
          if (a.slot_start_ms > tMax) break;
          if (!Number.isFinite(a[forecastField]) || !Number.isFinite(a[planField])) continue;
          points.push([xScale(a.slot_start_ms), powerY(value(a[forecastField])), powerY(value(a[planField]))]);
        }
        if (points.length < 2) continue;
        ctx.fillStyle = fill;
        ctx.beginPath();
        points.forEach(([x, y], i) => (i ? ctx.lineTo(x, y) : ctx.moveTo(x, y)));
        for (let i = points.length - 1; i >= 0; i--) ctx.lineTo(points[i][0], points[i][2]);
        ctx.closePath();
        ctx.fill();
      }
      ctx.restore();
    }
    const legend = canvas.parentElement?.nextElementSibling;
    if (legend?.classList.contains("chart-legend")) {
      const pvLegend = legend.querySelector('[title*="solar forecast"]');
      const loadLegend = legend.querySelector('[title*="load twin"]');
      if (pvLegend) pvLegend.innerHTML = '<span class="legend-color" style="background:var(--amber)"></span> ' + (hasPointForecast ? "PV forecast" : "PV the plan counts on");
      if (loadLegend) loadLegend.innerHTML = '<span class="legend-color" style="background:var(--fg)"></span> ' + (hasPointForecast ? "Load forecast" : "Load the plan prepares for");
      let item = legend.querySelector(".planning-margin-legend");
      if (!item) {
        item = document.createElement("span");
        item.className = "legend-item planning-margin-legend";
        item.title = "Sun the plan does not count on, and use it prepares for beyond the forecast";
        item.innerHTML = '<span class="legend-color" style="background:' + inkSwatch('--amber', 0.35) + '"></span> Shaded: margin the plan holds back';
        legend.appendChild(item);
      }
      item.hidden = !hasPointForecast;
    }
    renderStyle();

    // Slot-average EV power, including all configured cars. Draw steps so
    // gaps stay visible rather than connecting two charges across idle time.
    const evActions = plan && plan.actions || [];
    const evLegend = document.getElementById('plan-ev-legend');
    if (evLegend) evLegend.hidden = !evActions.some(a => plannedEVWatts(a) > 0);
    // Named only while the plan sells some of what the battery gives, as
    // the phone's legend.
    const sellLegend = document.getElementById('plan-sell-legend');
    if (sellLegend) sellLegend.hidden = !evActions.some(a => a.slot_start_ms <= tMax && batterySoldW(a) > 0);
    ctx.save();
    ctx.beginPath(); ctx.rect(pad.l, powerY0, plotW, powerH); ctx.clip();
    ctx.strokeStyle = C.car;
    ctx.fillStyle = C.car;
    ctx.lineWidth = 1.8;
    for (const a of evActions) {
      const watts = plannedEVWatts(a);
      const start = Math.max(a.slot_start_ms, a.execution_start_ms || a.slot_start_ms);
      const end = a.slot_start_ms + a.slot_len_min * 60000;
      if (watts <= 0 || end <= tMin || start >= tMax || end <= start) continue;
      const x0 = xScale(Math.max(start, tMin)), x1 = xScale(Math.min(end, tMax));
      const y = powerY(watts);
      ctx.globalAlpha = 0.15;
      ctx.fillRect(x0, y, x1 - x0, powerYCenter - y);
      ctx.globalAlpha = PLAN_INK;
      ctx.beginPath(); ctx.moveTo(x0, powerYCenter); ctx.lineTo(x0, y);
      ctx.lineTo(x1, y); ctx.lineTo(x1, powerYCenter); ctx.stroke();
    }
    ctx.restore();

    // Power zero-line
    ctx.strokeStyle = C.line;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(pad.l, powerYCenter);
    ctx.lineTo(pad.l + plotW, powerYCenter);
    ctx.stroke();
    ctx.fillStyle = C.dim;
    ctx.textAlign = 'right';
    ctx.fillText(powerAxisLabel(pMagMax), pad.l - 6, powerY(pMagMax) + 4);
    ctx.fillText(powerAxisLabel(-pMagMax), pad.l - 6, powerY(-pMagMax) + 4);
    ctx.textAlign = 'left';
    // "Power" heading + tiny legend for the two sides of zero, since the
    // axis labels are sizes. Placed just below the heading at lower
    // opacity to read as a subtitle.
    ctx.fillText('Power', pad.l + 4, powerY0 + 12);
    ctx.fillStyle = C.muted;
    ctx.font = '9px system-ui, sans-serif';
    ctx.fillText(POWER_SIDES, pad.l + 40, powerY0 + 12);
    ctx.font = '11px system-ui, sans-serif';

    // Skip every battery-related draw layer (action band, bars, SoC
    // line + axis labels) when the site has no battery reporter.
    // app.js flips body.no-battery on the same /api/status tick
    // that drives this chart, so the two signals stay in sync.
    const noBattery = document.body.classList.contains('no-battery');

    // ---- Battery action band — colored strip showing charge/discharge/idle per slot ----
    if (!noBattery && plan && plan.actions) {
      for (const a of plan.actions) {
        if (a.slot_start_ms > tMax) break;
        const x0 = xScale(a.slot_start_ms);
        const x1 = xScale(a.slot_start_ms + a.slot_len_min * 60 * 1000);
        // As the phone's strip: cyan stores, gold gives, the grid's
        // magenta where most of what it gives is sold; idle is a trace of
        // ink.
        const hue = batteryHue(a);
        if (hue) { ctx.fillStyle = C[hue]; ctx.globalAlpha = PLAN_INK; }
        else     { ctx.fillStyle = C.text; ctx.globalAlpha = 0.08; }
        ctx.fillRect(x0, modeBandY0, Math.max(1, x1 - x0 - 1), modeBandH);
      }
      ctx.globalAlpha = 1;
      ctx.fillStyle = C.dim;
      ctx.font = '9px system-ui, sans-serif';
      ctx.textAlign = 'left';
      ctx.fillText('Battery', pad.l + 4, modeBandY0 + modeBandH - 2);
    }

    // ---- Plan battery bars ----
    if (!noBattery && plan && plan.actions) {
      for (const a of plan.actions) {
        if (a.slot_start_ms > tMax) break;
        const x0 = xScale(a.slot_start_ms);
        const x1 = xScale(a.slot_start_ms + a.slot_len_min * 60 * 1000);
        const span = (fromW, toW) => {
          const ya = powerY(fromW), yb = powerY(toW);
          ctx.fillRect(x0, Math.min(ya, yb), Math.max(1, x1 - x0 - 1), Math.abs(yb - ya));
        };
        ctx.globalAlpha = PLAN_INK;
        // As the phone's dial: a discharge the home sells in part is two
        // pieces, gold for what the home keeps from the zero line, then
        // the grid's magenta for what leaves it, out to the bar's end.
        const sold = batterySoldW(a);
        ctx.fillStyle = a.battery_w >= 0 ? C.stores : C.gives;
        span(0, a.battery_w + sold);
        if (sold > 0) { ctx.fillStyle = C.grid; span(a.battery_w + sold, a.battery_w); }
      }
      ctx.globalAlpha = 1;
      // SoC line — clip to the SoC band so a reconstructed point past
      // 0–100% cannot paint through the power bars.
      ctx.save();
      ctx.beginPath();
      ctx.rect(pad.l, socY0, plotW, socH);
      ctx.clip();
      // As the phone's level line: each slot's stretch in the colour of
      // what the battery does in it, ink2 where it waits.
      ctx.lineWidth = 2;
      ctx.lineCap = 'round';
      ctx.lineJoin = 'round';
      ctx.globalAlpha = PLAN_INK;
      const levelPaths = new Map();
      // Anchor at start SoC at now. Skip non-finite points: a missing
      // soc used to become canvas y=0 (a fake empty battery).
      const startSoc = socPercent(plan.initial_soc);
      let last = startSoc != null ? [xScale(now), socY(startSoc)] : null;
      for (const a of plan.actions) {
        if (a.slot_start_ms > tMax) break;
        const endSoc = socPercent(a.soc);
        if (endSoc == null) continue;
        const point = [xScale(a.slot_start_ms + a.slot_len_min * 60 * 1000), socY(endSoc)];
        if (last) {
          const role = batteryHue(a) || 'dim';
          if (!levelPaths.has(role)) levelPaths.set(role, []);
          levelPaths.get(role).push([last, point]);
        }
        last = point;
      }
      for (const [role, stretches] of levelPaths) {
        ctx.strokeStyle = C[role];
        ctx.beginPath();
        for (const [[ax, ay], [bx, by]] of stretches) { ctx.moveTo(ax, ay); ctx.lineTo(bx, by); }
        ctx.stroke();
      }
      ctx.restore();
      // SoC axis labels: right-align flush against the plot's right edge
      // so they read as part of the chart frame instead of floating off
      // in whitespace.
      ctx.fillStyle = C.dim;
      ctx.textAlign = 'right';
      ctx.fillText('100%', cssW - pad.r - 4, socY(100) + 4);
      ctx.fillText('0%',   cssW - pad.r - 4, socY(0)   + 4);
      ctx.textAlign = 'left';
      ctx.fillText('SoC', pad.l + 4, socY0 + 12);
    }

    // ---- Summary ----
    // Structured as labeled pieces with `title=` tooltips so every number
    // in the header is self-explanatory on hover. Was a single flat string
    // which left operators guessing what (e.g.) "SoC 17% → 123.09 SEK"
    // meant.
    const summary = document.getElementById('plan-summary');
    if (summary) {
      if (!state.enabled || !state.enabled.mpc) {
        summary.textContent = unavailablePlannerCopy(state.enabled && state.enabled.mpcReason).summary;
      } else if (state.planMeta && state.planMeta.error && !state.planMeta.replanning && !(isStarting() && !plan)) {
        summary.textContent = 'Cannot plan · ' + state.planMeta.error;
      } else if (!plan) {
        const visibleInputs = [];
        if (state.prices && state.prices.length) visibleInputs.push('prices');
        if (state.forecast && state.forecast.length) visibleInputs.push('forecast');
        summary.textContent = visibleInputs.length
          ? 'Showing ' + visibleInputs.join(' + ') + ' · waiting for first plan…'
          : 'Waiting for price data…';
      } else {
        const slotMin = plan.actions[0] ? plan.actions[0].slot_len_min : 15;
        const hh = plan.horizon_slots * slotMin / 60;
        const cost = plan.total_cost_ore / 100;
        const costLabel = cost >= 0 ? 'expected cost' : 'expected earnings';
        // The cost and the age of the plan are for everyone. The planner's
        // workings (mode, horizon, slots, solver, DP shadow, start SoC) show
        // in the Advanced view.
        const parts = [];
        const expert = [];
        // The /api/mpc/plan response carries the INTERNAL mpc.Mode (e.g.
        // "self_consumption", "passive_arbitrage", "arbitrage"). Map to the
        // operator-facing label so the badge matches the Strategy button
        // the operator picked — "self_consumption" alone reads as the
        // manual mode, not the Smart SC (legacy) planner setting that
        // currently drives the plan.
        const PLAN_MODE_LABEL = {
          self_consumption: 'Smart self-consumption (legacy)',
          cheap_charge: 'Cheap charging (legacy)',
          passive_arbitrage: 'Passive arbitrage',
          arbitrage: 'Active arbitrage',
        };
        const modeLabel = PLAN_MODE_LABEL[plan.mode] || plan.mode;
        expert.push(
          `<span title="Active planner strategy — choose from the Mode picker">` +
          `<span class="s-value">${modeLabel}</span></span>`
        );
        expert.push(
          `<span title="How far ahead the planner is optimising">` +
          `<span class="s-value">${hh.toFixed(0)}h horizon</span></span>`
        );
        expert.push(
          `<span title="Number of ${slotMin}-minute slots inside the horizon">` +
          `<span class="s-value">${plan.horizon_slots} slots</span></span>`
        );
        if (plan.solver) {
          const solver = plan.solver;
          const solverLabel = solver.fallback
            ? `${solver.engine} fallback`
            : [solver.engine, solver.backend].filter(Boolean).join(' / ');
          const solverTitle = solver.fallback
            ? `Reserve plan: ${solver.fallback_reason || 'price optimisation unavailable'}`
            : `Solver status: ${solver.status || 'unknown'}; formulation: ${solver.formulation || 'unknown'}; solve: ${(solver.solve_ms || 0).toFixed(1)} ms`;
          expert.push(
            `<span title="${escapeHTML(solverTitle)}"><span class="s-label">solver </span>` +
            `<span class="s-value">${escapeHTML(solverLabel)}</span></span>`
          );
        }
        if (plan.dp_shadow) {
          const shadow = plan.dp_shadow;
          const energyplan = plan.solver?.backend === 'value_curve_rust';
          const deltaSek = ((energyplan ? shadow.active_minus_shadow_terminal_corrected_ore : shadow.active_minus_shadow_ore) || 0) / 100;
          const comparison = shadow.solver?.status === 'rejected' || !shadow.compared_slots
            ? 'unavailable'
            : deltaSek <= 0
            ? `${Math.abs(deltaSek).toFixed(2)} ${state.currency} below DP`
            : `${deltaSek.toFixed(2)} ${state.currency} above DP`;
          const shadowTitle =
            `Core DP shadow over ${shadow.compared_slots || 0} slots; ` +
            (shadow.solver?.fallback_reason ? `${shadow.solver.fallback_reason}; ` : '') +
            (energyplan ? 'cost includes end-of-horizon stored energy value; ' : '') +
            `mean battery difference ${(shadow.mean_abs_battery_delta_w || 0).toFixed(0)} W; ` +
            `direction disagreements ${shadow.direction_disagreements || 0}; ` +
            `basis: ${shadow.forecast_basis || 'unknown'}. DP does not drive dispatch.`;
          expert.push(
            `<span title="${escapeHTML(shadowTitle)}"><span class="s-label">DP shadow </span>` +
            `<span class="s-value">${escapeHTML(comparison)}</span></span>`
          );
        }
        const startSoc = socPercent(plan.initial_soc);
        if (startSoc != null) {
          expert.push(
            `<span title="Battery state of charge right now — the plan starts from here">` +
            `<span class="s-label">start SoC </span>` +
            `<span class="s-value">${startSoc.toFixed(0)}%</span></span>`
          );
        }
        parts.push(
          `<span title="Total grid spend the plan expects over the full ${hh.toFixed(0)} h horizon. Negative means the plan expects to earn money (net export).">` +
          `<span class="s-label">${costLabel} </span>` +
          `<span class="s-value">${cost.toFixed(2)} ${state.currency}</span></span>`
        );
        if (state.planMeta && state.planMeta.last_replan_ms) {
          const age = Math.round((Date.now() - state.planMeta.last_replan_ms) / 1000);
          const reason = escapeHTML(state.planMeta.last_replan_reason || '');
          const ageTxt = age < 60 ? `${age}s` : `${Math.round(age/60)}m`;
          parts.push(
            `<span title="Time since the last optimisation pass. Reason: ${reason}. Click Replan to force a fresh pass.">` +
            `<span class="s-label">replanned </span>` +
            `<span class="s-value">${ageTxt} ago</span>` +
            `<span class="s-label"> (${reason})</span></span>`
          );
        }
        if (replanPending) {
          parts.push(
            `<span class="plan-replanning" title="A new plan was requested and has not come back yet">` +
            `<span class="s-value">Replanning…</span></span>`
          );
        }
        summary.innerHTML =
          expert.map((part) => `<span class="advanced-only">${part}<span class="s-sep">·</span></span>`).join('') +
          parts.join('<span class="s-sep">·</span>');
        summary.classList.toggle('is-replanning', replanPending);
      }
    }

  }

  // Hover tooltip: hit-tests the x-coordinate against the cached
  // priceBarBounds, pops a floating panel with slot details.
  function setupHover() {
    const canvas = document.getElementById('plan-chart');
    let tip = document.getElementById('plan-tip');
    if (!tip) {
      tip = document.createElement('div');
      tip.id = 'plan-tip';
      tip.className = 'plan-tip';
      tip.style.display = 'none';
      document.body.appendChild(tip);
    }
    // Vertical hover line — mirrors the Live chart's drawHoverOverlay
    // line. Implemented as an absolutely-positioned <div> over the
    // canvas instead of a canvas-redraw, so the plan-chart's existing
    // single-pass draw model stays untouched. Parented to the canvas's
    // offset parent so it scrolls/resizes with it.
    let hoverLine = document.getElementById('plan-hover-line');
    if (canvas && !hoverLine) {
      hoverLine = document.createElement('div');
      hoverLine.id = 'plan-hover-line';
      hoverLine.style.cssText =
        'position:absolute;top:0;width:1px;height:100%;' +
        'background:var(--line);' +
        'border-left:1px dashed var(--fg-muted);' +
        'pointer-events:none;display:none;z-index:2';
      const host = canvas.parentElement;
      if (host) {
        if (getComputedStyle(host).position === 'static') host.style.position = 'relative';
        host.appendChild(hoverLine);
      }
    }
    if (!canvas) return;

    // Single render path used by both mouse-hover and touch-scrub.
    // Returns true when a slot was matched (for the touch path so it
    // can decide whether to keep blocking the page scroll).
    function showTipAtClient(clientX, clientY) {
      if (!state.priceBarBounds || state.priceBarBounds.length === 0) {
        hideTipAndLine();
        return false;
      }
      const rect = canvas.getBoundingClientRect();
      const cx = clientX - rect.left;
      // Hover line tracks the pointer continuously across the canvas,
      // even in the gutters between 15-minute bars.
      if (hoverLine) {
        hoverLine.style.left = cx + 'px';
        hoverLine.style.display = 'block';
      }
      let found = null;
      for (const b of state.priceBarBounds) {
        if (cx >= b.x0 && cx <= b.x1) { found = b; break; }
      }
      if (!found) { tip.style.display = 'none'; return false; }
      const a = found.action;
      const d = new Date(found.ts);
      const hh = d.getHours().toString().padStart(2, '0') + ':' + d.getMinutes().toString().padStart(2, '0');
      const dayStr = d.toLocaleDateString(undefined, { weekday: 'short' });
      const price = a.total_ore_kwh ?? a.price_ore;
      // PV is site-signed internally (generation = negative). Flip it for
      // display so the tooltip reads as a positive production number —
      // that's what everyone expects when they see the word "PV".
      const u = unitFor(state.currency);
      const inUnit = (v, d) => toDisplay(v, state.currency).toFixed(d == null ? u.decimals : d);
      const lines = [
        `<div class="tip-head">${dayStr} ${hh}</div>`,
        `<div class="tip-row"><span title="Consumer total: spot + grid tariff + VAT — the actual ${u.perKwh} you pay during this 15-minute slot">Price</span><b>${inUnit(price)} ${u.perKwh}</b></div>`,
      ];
      // Price breakdown: show where the consumer total comes from.
      // Same stacking model the chart uses, so hover numbers match
      // the colored segments one-for-one.
      const tipSpot = a.spot_ore ?? a.spot_ore_kwh ?? null;
      const tipGrid = (state.priceCfg && state.priceCfg.grid_tariff_ore_kwh) || 0;
      const tipVat  = (state.priceCfg && state.priceCfg.vat_percent) || 0;
      if (tipSpot != null && (tipGrid > 0 || tipVat > 0)) {
        const tipVatOre = Math.max(0, (tipSpot + tipGrid) * (tipVat / 100));
        lines.push(
          `<div class="tip-breakdown">` +
            `<div class="tip-break-row"><span class="tip-break-sw" style="background:${inkSwatch('--fg', PRICE_INK.flat)}"></span>` +
              `<span title="Raw Nord Pool wholesale price — the part that varies hour by hour and drives the planner's timing decisions">spot</span>` +
              `<b>${inUnit(tipSpot)} ${u.label}</b></div>` +
            `<div class="tip-break-row"><span class="tip-break-sw" style="background:${inkSwatch('--fg-muted', PRICE_INK.tariff)}"></span>` +
              `<span title="Fixed transport / network fee added by the grid operator — doesn't change hour to hour">grid tariff</span>` +
              `<b>+${inUnit(tipGrid)} ${u.label}</b></div>` +
            `<div class="tip-break-row"><span class="tip-break-sw" style="background:${inkSwatch('--fg-muted', PRICE_INK.vat)}"></span>` +
              `<span title="Value-added tax (moms) applied on spot + grid tariff">VAT ${tipVat.toFixed(0)}%</span>` +
              `<b>+${inUnit(tipVatOre)} ${u.label}</b></div>` +
          `</div>`
        );
      }
      if (Number.isFinite(a.forecast_pv_w)) {
        lines.push(`<div class="tip-row"><span>PV forecast</span><b>${(Math.max(0, -a.forecast_pv_w) / 1000).toFixed(1)} kW</b></div>`);
      }
      if (Number.isFinite(a.forecast_load_w)) {
        lines.push(`<div class="tip-row"><span>Load forecast</span><b>${(a.forecast_load_w / 1000).toFixed(1)} kW</b></div>`);
      }
      if (a.pv_w != null) {
        const pvGen = Math.max(0, -a.pv_w) / 1000;
        lines.push(`<div class="tip-row"><span title="Solar generation the plan counts on after its forecast margin">PV the plan counts on</span><b>${pvGen.toFixed(1)} kW</b></div>`);
      }
      if (a.load_w != null) {
        const loadW = siteLoadW(a.load_w);
        lines.push(`<div class="tip-row"><span title="Household load the plan prepares for after its forecast margin">Load the plan prepares for</span><b>${(loadW / 1000).toFixed(1)} kW</b></div>`);
      }
      const evWatts = plannedEVWatts(a);
      if (evWatts > 0) {
        lines.push(`<div class="tip-row"><span title="Average planned charging power across all cars in this slot">Car charging</span><b>${(evWatts / 1000).toFixed(1)} kW average</b></div>`);
      }
      if (a.battery_w != null) {
        const dir = a.battery_w > 100 ? 'charge' : a.battery_w < -100 ? 'discharge' : 'idle';
        lines.push(`<div class="tip-row"><span title="Planned battery power, and whether it charges or discharges">Battery</span><b>${(Math.abs(a.battery_w) / 1000).toFixed(1)} kW (${dir})</b></div>`);
      }
      if (a.grid_w != null) {
        const gdir = a.grid_w > 0 ? 'import' : 'export';
        lines.push(`<div class="tip-row"><span title="Net grid flow the plan expects. Import = buy from grid, export = sell back">Grid</span><b>${(Math.abs(a.grid_w) / 1000).toFixed(1)} kW ${gdir}</b></div>`);
      }
      const endSoc = socPercent(a.soc);
      if (endSoc != null) lines.push(`<div class="tip-row"><span title="Battery state of charge at the end of this slot">SoC (end)</span><b>${endSoc.toFixed(0)}%</b></div>`);
      if (a.battery_w != null) {
        let action, actionHint;
        if (a.battery_w > 100) { action = 'Charging'; actionHint = 'import to cover load + top up battery'; }
        else if (a.battery_w < -100) { action = 'Discharging'; actionHint = 'battery covers load (and may export)'; }
        else { action = 'Idle'; actionHint = 'battery neither charges nor discharges'; }
        lines.push(`<div class="tip-row"><span title="Battery action this slot">Plan</span><b>${action}</b></div>`);
        lines.push(`<div class="tip-reason">${a.reason ? escapeHTML(a.reason) : `${action.toLowerCase()} — ${actionHint}`}</div>`);
      } else if (a.reason) {
        lines.push(`<div class="tip-reason">${escapeHTML(a.reason)}</div>`);
      }
      tip.innerHTML = lines.join('');
      // Touch scrub on a phone has no cursor, so the tooltip is positioned
      // relative to the canvas (above the touch point) rather than offset
      // from it — fingers occlude the slot otherwise. Mouse path keeps
      // the original "near the cursor" placement.
      if (isTouching) {
        const r = canvas.getBoundingClientRect();
        const left = Math.min(window.innerWidth - 8 - 280, Math.max(8, clientX - 140));
        const top  = Math.max(8, r.top - 8 + window.scrollY - tip.offsetHeight);
        tip.style.left = left + 'px';
        tip.style.top  = top  + 'px';
      } else {
        tip.style.left = (clientX + 14) + 'px';
        tip.style.top  = (clientY + 14) + 'px';
      }
      tip.style.display = 'block';
      return true;
    }

    function hideTipAndLine() {
      tip.style.display = 'none';
      if (hoverLine) hoverLine.style.display = 'none';
    }

    canvas.addEventListener('mousemove', function (e) {
      if (isTouching) return; // touch path owns the tooltip
      showTipAtClient(e.clientX, e.clientY);
    });
    canvas.addEventListener('mouseleave', function () {
      if (!isTouching) hideTipAndLine();
    });

    // Touch — long-press to enter scrub mode, then drag to walk the
    // tooltip across slots. 250 ms threshold lets a vertical
    // swipe-to-scroll pass through unmolested; if the finger moves
    // > 10 px before the timer fires the press is cancelled (gesture
    // is a scroll, not a press). Mirrors ftw-price-chart.js's
    // implementation so phone users get the same affordance on both
    // charts.
    let isTouching = false;
    let pressTimer = null;
    let scrubbing = false;
    let startX = 0, startY = 0;
    const SCRUB_DELAY_MS = 250;
    const SCRUB_TOLERANCE_PX = 10;
    const cancelPress = () => {
      if (pressTimer) { clearTimeout(pressTimer); pressTimer = null; }
    };
    const enterScrub = () => {
      pressTimer = null;
      scrubbing = true;
      if (navigator.vibrate) { try { navigator.vibrate(8); } catch (_) {} }
      showTipAtClient(startX, startY);
    };
    const endTouch = () => {
      cancelPress();
      if (scrubbing) { scrubbing = false; hideTipAndLine(); }
      // Defer clearing isTouching past the synthesized mouse events
      // that fire after touchend on iOS/Android — without this the
      // tooltip flashes back open as the page settles.
      setTimeout(() => { isTouching = false; }, 400);
    };
    canvas.addEventListener('touchstart', function (e) {
      if (e.touches.length !== 1) { cancelPress(); return; }
      const t = e.touches[0];
      startX = t.clientX; startY = t.clientY;
      isTouching = true;
      cancelPress();
      pressTimer = setTimeout(enterScrub, SCRUB_DELAY_MS);
    }, { passive: true });
    canvas.addEventListener('touchmove', function (e) {
      if (e.touches.length !== 1) return;
      const t = e.touches[0];
      if (!scrubbing) {
        if (Math.hypot(t.clientX - startX, t.clientY - startY) > SCRUB_TOLERANCE_PX) cancelPress();
        return;
      }
      // In scrub mode — block page scroll so the chart owns the gesture.
      e.preventDefault();
      showTipAtClient(t.clientX, t.clientY);
    }, { passive: false });
    canvas.addEventListener('touchend', endTouch);
    canvas.addEventListener('touchcancel', endTouch);
  }

  // Household prefs (planning style + battery export) on the Plan card.
  // A style POSTs safety_k only; export is sent unchanged so picking a
  // style never turns on battery export.
  let pickedK = null; // picked here, not yet confirmed by the box
  let prefsPosts = 0; // card writes the box has not answered
  let replanPending = false;
  let statusTimer = null;

  // Settings → Planner fine-tunes the same number. It is a classic script,
  // so it reads the style table and the margin sums from here.
  window.FTWPlanPrefs = {
    PLAN_STYLES, styleForK, formatSafetyK, clampSafetyK, marginSplitLine,
    forecastMargins: (actions, from, until) => forecastMargins(actions, from, until),
    savePlannerPrefs: (change, source) => savePlannerPrefs(change, source),
  };

  function currentPrefs() {
    return state.prefs || prefsFromStatus(state.status);
  }

  // The k the card shows: a fresh pick wins until the box has stored it.
  function shownK() {
    return pickedK != null ? pickedK : clampSafetyK(currentPrefs().safety_k);
  }

  // The replan a prefs POST triggers takes a moment; without a marker the
  // card looks inert between release and the next poll. Appended here rather
  // than left to the next summary render, which is skipped entirely when
  // there is no plan yet — exactly the case the marker has to cover.
  function setReplanPending(on) {
    replanPending = on;
    const summary = document.getElementById("plan-summary");
    if (!summary) return;
    summary.classList.toggle("is-replanning", on);
    const existing = summary.querySelector(".plan-replanning");
    if (on && !existing) {
      const el = document.createElement("span");
      el.className = "plan-replanning";
      el.title = "A new plan was requested and has not come back yet";
      el.innerHTML = '<span class="s-value">Replanning…</span>';
      if (summary.childNodes.length) {
        const sep = document.createElement("span");
        sep.className = "s-sep";
        sep.textContent = "·";
        summary.appendChild(sep);
      }
      summary.appendChild(el);
    } else if (!on && existing) {
      const sep = existing.previousElementSibling;
      if (sep && sep.classList.contains("s-sep")) sep.remove();
      existing.remove();
    }
  }

  function showLine(id, text) {
    const el = document.getElementById(id);
    if (!el) return;
    el.hidden = !text;
    el.textContent = text || "";
  }

  function showStyleStatus(text) {
    clearTimeout(statusTimer);
    showLine("plan-style-status", text);
    if (text) statusTimer = setTimeout(function () { showLine("plan-style-status", ""); }, 8000);
  }

  // One step is checked; a stored k between two steps checks the nearest
  // and says it was fine-tuned. The two plan lines describe the window the
  // chart shows.
  function renderStyle() {
    const root = document.getElementById("plan-style");
    if (!root) return;
    const known = pickedK != null || prefsKnown(state.status);
    const k = shownK();
    const { style, exact } = styleForK(k);
    root.querySelectorAll("[data-style]").forEach(function (btn) {
      const on = known && btn.dataset.style === style.key;
      btn.setAttribute("aria-checked", on ? "true" : "false");
      btn.tabIndex = on || !known ? 0 : -1;
    });
    showLine("plan-style-text", known ? style.text : "");
    showLine("plan-style-fine", known && !exact ? "Fine-tuned in Settings: k " + formatSafetyK(k) + "." : "");
    const bounds = horizonBounds(state.horizon);
    const actions = (state.plan && state.plan.actions) || [];
    const margins = forecastMargins(actions, bounds.tMin, bounds.tMax);
    showLine("plan-style-sun", sunLine(margins, sunWindowLabel(state.horizon, bounds.tMax, localMidnight(1))));
    // Where extra sun goes follows the household planner modes' dispatch
    // rules; other modes keep their own, so say nothing there.
    const mode = String((state.status && state.status.mode) || "");
    const household = mode === "planner_arbitrage" || mode === "planner_passive_arbitrage";
    showLine("plan-style-extra", household
      ? extraSunLine(actions, bounds.tMin, bounds.tMax, state.status && state.status.pv_surplus_absorb_soc_cap)
      : null);
    root.classList.toggle("is-replanning", replanPending || pickedK != null);
  }

  function syncPrefsUI() {
    renderStyle();
    const p = currentPrefs();
    const unknown = p.battery_export === "unknown";
    const banner = document.getElementById("plan-export-banner");
    const row = document.getElementById("plan-export-row");
    const unknownHelp = document.getElementById("plan-export-unknown");
    const check = document.getElementById("plan-export-check");
    if (banner) banner.hidden = !unknown;
    if (row) row.hidden = unknown;
    if (unknownHelp) unknownHelp.hidden = !unknown;
    if (check && !unknown) check.checked = p.battery_export === "allowed";

    const sentence = document.getElementById("plan-export-sentence");
    if (sentence) {
      const actions = (state.plan && state.plan.actions) || [];
      sentence.textContent = exportSentence({
        actions,
        exportPermission: p.battery_export,
      });
      const view = cardView();
      sentence.hidden = !(view && view.exportVisible) || !sentence.textContent;
    }
  }

  // Every preference write on the page goes through one queue, from the card
  // and from Settings, so the box applies them in the order they were made.
  // Each change carries only what it changes; the box keeps the rest. A
  // confirmed write is announced as "ftw-planner-prefs" with the box's answer.
  const savePlannerPrefs = prefsQueue(async function (change) {
    const r = await apiFetch("/api/planner/prefs", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(change),
    });
    if (!r.ok) throw new Error("HTTP " + r.status);
    return r.json();
  }, function (answer, source) {
    window.dispatchEvent(new CustomEvent("ftw-planner-prefs", { detail: Object.assign({}, answer, { source }) }));
  });

  // postPlannerPrefs sends one change from the card and says whether the box
  // took it.
  async function postPlannerPrefs(change) {
    prefsPosts++;
    setReplanPending(true);
    try {
      const j = await savePlannerPrefs(change, "card");
      state.prefs = {
        forecast_trust: j.forecast_trust,
        battery_export: j.battery_export,
        safety_k: clampSafetyK(typeof j.safety_k === "number" ? j.safety_k : j.mapped_k),
      };
      return true;
    } catch (e) {
      return false;
    } finally {
      prefsPosts--;
      if (prefsPosts === 0) setReplanPending(false);
    }
  }

  // A pick goes straight into the page's write queue, so it keeps its place
  // among choices made in Settings. Picks made while one is on its way
  // collapse into one write, and the latest wins.
  function pickStyle(key) {
    const style = PLAN_STYLES.find(function (s) { return s.key === key; });
    if (!style) return;
    pickedK = style.k;
    showStyleStatus("");
    renderStyle();
    sendPickedStyle(style.k);
  }

  async function sendPickedStyle(k) {
    const ok = await postPlannerPrefs({ safety_k: clampSafetyK(k) });
    if (pickedK === k) {
      pickedK = null;
      if (!ok) showStyleStatus("Not saved: the box did not answer. Try again.");
    }
    syncPrefsUI();
    if (ok) await fetchAll();
  }

  async function setExport(exportPerm) {
    const ok = await postPlannerPrefs({ battery_export: exportPerm });
    syncPrefsUI();
    if (ok) await fetchAll();
  }

  function initPrefs() {
    const steps = document.getElementById("plan-style-steps");
    if (steps) {
      steps.addEventListener("click", function (e) {
        const btn = e.target.closest("[data-style]");
        if (btn) pickStyle(btn.dataset.style);
      });
      // Radio-group keys: arrows move from the focused style and pick, Home
      // and End jump to an end. Before the box answers no style is checked,
      // so the focused one is the only honest origin.
      steps.addEventListener("keydown", function (e) {
        const moves = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 };
        const focused = e.target.closest("[data-style]");
        let i = focused
          ? PLAN_STYLES.findIndex(function (s) { return s.key === focused.dataset.style; })
          : PLAN_STYLES.indexOf(styleForK(shownK()).style);
        if (e.key in moves) i = Math.min(PLAN_STYLES.length - 1, Math.max(0, i + moves[e.key]));
        else if (e.key === "Home") i = 0;
        else if (e.key === "End") i = PLAN_STYLES.length - 1;
        else return;
        e.preventDefault();
        pickStyle(PLAN_STYLES[i].key);
        const btn = steps.querySelector('[data-style="' + PLAN_STYLES[i].key + '"]');
        if (btn) btn.focus();
      });
    }
    const settingsBtn = document.getElementById("plan-style-settings");
    if (settingsBtn) {
      settingsBtn.addEventListener("click", function () {
        const settings = window.FTWSettings;
        if (settings && typeof settings.open === "function") settings.open("planner");
      });
    }
    // A fine-tune in Settings → Planner changes the same number.
    window.addEventListener("ftw-planner-prefs", function (e) {
      if (e.detail && e.detail.source !== "card") fetchAll();
    });
    const check = document.getElementById("plan-export-check");
    if (check) {
      check.addEventListener("change", function () {
        setExport(check.checked ? "allowed" : "not_allowed");
      });
    }
    const allow = document.getElementById("plan-export-allow");
    if (allow) {
      allow.addEventListener("click", function () { setExport("allowed"); });
    }
    const deny = document.getElementById("plan-export-deny");
    if (deny) {
      deny.addEventListener("click", function () { setExport("not_allowed"); });
    }
  }

  // Strategy explanation — surfaces one-sentence logic for the current mode.
  const STRATEGY_DESC = {
    planner_passive_arbitrage: 'Passive arbitrage. Charges the battery from the cheapest available energy each slot — PV when sunny, grid during cheap night hours — for your own use. Never exports from the battery. Subsumes smart self-consumption (summer behavior) and cheap charging (winter behavior); the planner picks per slot.',
    planner_arbitrage: 'Active arbitrage. Full freedom: charges in the cheapest slots, discharges into the most expensive slots including export to grid. Biggest savings on volatile days; respects battery efficiency + SoC bounds.',
    planner_self: 'Legacy: smart self-consumption. Forecast-aware grid-zero control with no grid-charge. Superseded by Passive arbitrage as of v0.82.',
    planner_cheap: 'Legacy: cheap charging. Imports during cheap hours; never exports via battery. Superseded by Passive arbitrage as of v0.82.',
    self_consumption: 'Self (manual). Simple grid-zero controller with no planner; charges surplus and discharges to cover local import.',
    peak_shaving: 'Manual peak shaving. Limits grid import to the peak-limit setting.',
    charge: 'Manual full charge — forces the battery to charge regardless of price.',
    idle: 'Stop batteries. Every battery is held at 0 W while this mode is on, so none drifts back to the inverter\'s own behaviour. Fuse protection still applies. EV charging and PV curtailment carry on.',
  };
  function applyPlannerModeAvailability() {
    const enabled = !!(state.enabled && state.enabled.mpc);
    const copy = unavailablePlannerCopy(state.enabled && state.enabled.mpcReason);
    const buttons = document.querySelectorAll('#mode-buttons-primary button, #mode-buttons button');
    buttons.forEach(function (btn) {
      const plannerMode = String(btn.dataset.mode || '').indexOf('planner_') === 0;
      if (!btn.dataset.catalogTitle && btn.title) btn.dataset.catalogTitle = btn.title;
      if (!plannerMode) {
        btn.disabled = false;
        return;
      }
      btn.disabled = !enabled;
      btn.title = enabled ? (btn.dataset.catalogTitle || '') : copy.detail;
    });
    const replan = document.getElementById('plan-replan');
    if (replan) {
      replan.disabled = !enabled;
      replan.title = enabled ? 'Force a fresh plan' : copy.summary;
    }
    applyCardView();
  }

  // What the card offers for the box's state (planCardView). The mode comes
  // from the plan read and from the quicker hint read, whichever is newer.
  let useBusy = false;
  // A restart failed after the planner setting and mode were saved.
  let restartRetry = false;
  // When this page handed the house to the plan. For a short while after,
  // a planning error is the box's first try at a start, not a failure.
  let startedAt = 0;
  const STARTING_MS = 2 * 60 * 1000;
  function isStarting() {
    return startedAt > 0 && Date.now() - startedAt < STARTING_MS;
  }
  // The first minutes on this page, or after a start from it. A new box
  // that started its planner by itself is often opened in this time, so the
  // card looks again soon for the plan to be taken and the learning stage.
  const pageLoadedAt = Date.now();
  function isEarly() {
    return isStarting() || Date.now() - pageLoadedAt < STARTING_MS;
  }
  function cardMode() {
    return state.mode || (state.status && state.status.mode) || '';
  }

  function cardView() {
    if (!state.enabled) return null;
    return planCardView({
      mode: cardMode(),
      running: !!state.enabled.mpc,
      reason: state.enabled.mpcReason || '',
      hasPlan: hasPlan(),
      hasBattery: !!state.batteryConfigured || batteryPresent(state.status, state.plan),
    });
  }

  function applyCardView() {
    const view = cardView();
    if (!view) return;
    // Restarted another way (Settings, a power cut): nothing left to retry.
    if (restartRetry && state.enabled.mpc) {
      restartRetry = false;
      const row = document.getElementById('plan-restart-row');
      if (row) row.hidden = true;
      sayUse('');
    }
    const show = (id, on) => {
      const el = document.getElementById(id);
      if (el) el.hidden = !on;
    };
    show('plan-style-label', view.styleVisible);
    show('plan-style', view.styleVisible);
    show('plan-export', view.exportVisible);
    // The dashboard opens the manual drawer for a manual mode, also while
    // it waits hidden here. When the plan has taken over by the time it
    // shows, nobody saw it open, so it shows closed.
    const manual = document.getElementById('plan-manual');
    if (manual && manual.hidden && view.manualVisible && cardMode().indexOf('planner_') === 0) {
      const drawer = document.getElementById('mode-buttons');
      const toggle = document.getElementById('mode-advanced-btn');
      if (drawer) drawer.style.display = 'none';
      if (toggle) toggle.textContent = 'Manual…';
    }
    show('plan-manual', view.manualVisible);
    // A tap in progress keeps its button on screen until it has an answer.
    // After a failed restart, "Restart FTW" is the one thing left to do.
    show('plan-use-row', (view.useVisible || useBusy) && !restartRetry);
    // "Use the plan" carries no data-mode, so the mode-button loop never
    // sees it. It stays off where a tap cannot help: no prices or battery.
    const usePlan = document.getElementById('plan-use-btn');
    if (usePlan) {
      usePlan.disabled = useBusy || !view.useEnabled;
      usePlan.title = view.useEnabled
        ? 'Hand the house to the plan'
        : unavailablePlannerCopy(state.enabled && state.enabled.mpcReason).detail;
    }
    showStrategyBox();
  }

  function sayUse(text, isError) {
    const el = document.getElementById('plan-use-status');
    if (!el) return;
    el.hidden = !text;
    el.textContent = text || '';
    el.classList.toggle('is-error', !!(text && isError));
    showStrategyBox();
  }

  // The bordered box under the briefing goes when everything in it waits
  // or has nothing to say, rather than stay as an empty strip.
  function showStrategyBox() {
    const box = document.getElementById('plan-strategy');
    if (!box) return;
    const shown = Array.from(box.children).some(function (el) {
      return !el.hidden && el.style.display !== 'none' && el.textContent.trim() !== '';
    });
    box.hidden = !shown;
  }

  function blockedWords(reason) {
    const copy = unavailablePlannerCopy(reason);
    return copy.action + '. ' + copy.nextStep + '.';
  }

  function showRestartRetry(on) {
    restartRetry = on;
    const row = document.getElementById('plan-restart-row');
    if (row) row.hidden = !on;
    applyCardView();
  }

  // Runs one way into the plan: the step resolves to "restart" when FTW
  // restarted, and the card then waits for the planner. Any error shows in
  // place; a failed restart also offers to restart again.
  async function runStart(step) {
    if (useBusy) return;
    useBusy = true;
    sayUse('');
    showRestartRetry(false);
    applyCardView();
    try {
      if (await step() === 'restart') {
        const back = await waitForPlanner({
          api: apiFetch,
          sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
        });
        if (!back.running) throw Object.assign(new Error(''), { reason: back.reason });
      }
      sayUse('');
      learningNextAt = 0;
      learningSettled = false;
      startedAt = Date.now();
      await fetchAll();
    } catch (e) {
      const message = e && e.message ? e.message : String(e);
      sayUse(e && e.reason ? blockedWords(e.reason)
        : e && e.restart ? message
          : 'Could not start the plan: ' + message, true);
      showRestartRetry(!!(e && e.restart));
      fetchAll();
    } finally {
      useBusy = false;
      applyCardView();
    }
  }

  // One tap: the planner on (and FTW restarted when it has to start), the
  // house handed to it, and the plan shown as soon as the box has one.
  function usePlan() {
    const running = !!(state.enabled && state.enabled.mpc);
    const reason = (state.enabled && state.enabled.mpcReason) || '';
    return runStart(() => startPlan({ api: apiFetch, say: sayUse, running, reason }));
  }

  // The planner setting and the mode are saved; only the restart is left.
  function restartAgain() {
    return runStart(async () => {
      await restartForPlanner({ api: apiFetch, say: sayUse });
      return 'restart';
    });
  }

  function renderStrategyHint() {
    applyPlannerModeAvailability();
    apiFetch('/api/status')
      .then(function (r) { return r.json(); })
      .then(function (d) {
        if (d && typeof d.mode === 'string') state.mode = d.mode;
        applyCardView();
        const el = document.getElementById('strategy-hint');
        if (!el) return;
        // The status read can finish before the first plan batch.
        if (!state.enabled) { el.textContent = ''; return; }
        const enabled = !!(state.enabled && state.enabled.mpc);
        const plannerMode = String(d.mode || '').indexOf('planner_') === 0;
        if (!enabled && plannerMode) {
          el.textContent = blockedWords(state.enabled && state.enabled.mpcReason);
          showStrategyBox();
          return;
        }
        // The manual description belongs with the manual buttons, so it
        // waits with them for the first plan.
        const view = cardView();
        if (plannerMode || (view && !view.manualVisible)) {
          el.textContent = '';
        } else {
          el.textContent = STRATEGY_DESC[d.mode] || '';
        }
        showStrategyBox();
      })
      .catch(function () {});
  }

  var planPollTimer = null;
  var hintPollTimer = null;

  function pollPlan() {
    if (document.hidden) return;
    fetchAll();
  }

  function pollHint() {
    if (document.hidden) return;
    renderStrategyHint();
  }

  function syncPlanPolling() {
    if (document.hidden) {
      if (planPollTimer !== null) {
        clearInterval(planPollTimer);
        planPollTimer = null;
      }
      if (hintPollTimer !== null) {
        clearInterval(hintPollTimer);
        hintPollTimer = null;
      }
      return;
    }
    pollPlan();
    pollHint();
    if (planPollTimer === null) {
      planPollTimer = setInterval(pollPlan, PLAN_REFRESH_MS);
    }
    if (hintPollTimer === null) {
      hintPollTimer = setInterval(pollHint, HINT_REFRESH_MS);
    }
  }

  function init() {
    setupHover();
    initPrefs();
    document.addEventListener('visibilitychange', syncPlanPolling);
    syncPlanPolling();
    window.addEventListener('resize', render);
    window.addEventListener('ftw-theme-change', render);
    const btn = document.getElementById('plan-replan');
    if (btn) btn.addEventListener('click', replan);
    const useBtn = document.getElementById('plan-use-btn');
    if (useBtn) useBtn.addEventListener('click', usePlan);
    const restartBtn = document.getElementById('plan-restart-btn');
    if (restartBtn) restartBtn.addEventListener('click', restartAgain);
    // Horizon toggle wiring. Each click flips state.horizon, persists
    // the choice, marks the right button active, and re-renders. The
    // visual style (.toggle .active) is shared with the VAT pill.
    const horizonRoot = document.getElementById('plan-horizon');
    if (horizonRoot) {
      // Reflect the persisted preference on first paint.
      horizonRoot.setAttribute('data-horizon', state.horizon);
      horizonRoot.querySelectorAll('button[data-horizon]').forEach(b => {
        const isActive = b.dataset.horizon === state.horizon;
        b.classList.toggle('active', isActive);
        b.setAttribute('aria-selected', isActive ? 'true' : 'false');
      });
      horizonRoot.addEventListener('click', function (e) {
        const target = e.target.closest('button[data-horizon]');
        if (!target) return;
        const next = target.dataset.horizon;
        if (next !== 'today' && next !== 'all' && next !== 'tomorrow') return;
        if (next === state.horizon) return;
        state.horizon = next;
        writeHorizonPref(next);
        horizonRoot.setAttribute('data-horizon', next);
        horizonRoot.querySelectorAll('button[data-horizon]').forEach(b => {
          const isActive = b.dataset.horizon === next;
          b.classList.toggle('active', isActive);
          b.setAttribute('aria-selected', isActive ? 'true' : 'false');
        });
        render();
      });
    }
    const helpBtn = document.getElementById('plan-help-btn');
    const helpModal = document.getElementById('plan-help-modal');
    if (helpBtn && helpModal) {
      helpBtn.addEventListener('click', function () {
        if (typeof helpModal.open === 'function') helpModal.open();
        else helpModal.setAttribute('open', '');
      });
    }
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
