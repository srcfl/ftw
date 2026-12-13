// loadpoints.js — advanced-mode panel: per-loadpoint configuration
// summary + the planner's per-slot charging schedule. Refreshes every
// 10 s only while advanced mode is visible.
//
// Data sources:
//   GET /api/loadpoints  — array of LP states (id, driver, surplus_only,
//                          plugged_in, max_charge_w, allowed_steps_w,
//                          current_soc, target_soc, target_time,
//                          vehicle_*, soc_source).
//   GET /api/mpc/plan    — current plan; actions[] include optional
//                          loadpoint_w + loadpoint_soc (0–1) when an LP
//                          is part of the DP. Only one LP at a time
//                          today (mpc/service.go: "One loadpoint at a
//                          time — multi-LP support is on the roadmap").

(function () {
  'use strict';

  const REFRESH_MS = 10000;
  let refreshTimer = null;
  // How many forward slots of the schedule to render. The plan is
  // 193 slots × 15 min = 48 h. 4 h was too narrow — operators looking
  // at "why does the plan chart show grid burst at 13:00 but my schedule
  // table doesn't list it?" were confused. 96 slots = 24 h covers the
  // typical overnight charging window plus the next afternoon.
  const SCHEDULE_SLOTS = 96;

  function apiFetch(path, opts) {
    return fetch(path, opts);
  }

  async function fetchAll() {
    const [lps, plan] = await Promise.all([
      apiFetch('/api/loadpoints').then(r => r.json()).catch(() => ({ loadpoints: [] })),
      apiFetch('/api/mpc/plan').then(r => r.json()).catch(() => null),
    ]);
    render(lps && lps.loadpoints ? lps.loadpoints : [], plan);
  }

  function fmtW(w) {
    if (w == null || !isFinite(w)) return '—';
    if (Math.abs(w) >= 1000) return (w / 1000).toFixed(2) + ' kW';
    return Math.round(w) + ' W';
  }

  // The plan's battery power as a size and its word ("1.2 kW discharge"),
  // never a raw minus; signed, as before, only if power-words.js is missing.
  function batteryW(w) {
    const words = globalThis.ftwPowerWords;
    if (w == null || !isFinite(w)) return '—';
    return words ? words.formatPower(w, 'battery') : fmtW(w);
  }

  function fmtPct(frac) {
    if (frac == null || !isFinite(frac)) return '—';
    return (frac * 100).toFixed(1) + '%';
  }

  // Bare number — the column header carries the unit.
  function fmtPriceOre(o) {
    if (o == null || !isFinite(o)) return '—';
    const u = typeof window !== 'undefined' && window.FTWUnits;
    if (!u) return o.toFixed(0);
    const cur = u.activeCurrency();
    const unit = u.unitFor(cur);
    return u.toDisplay(o, cur).toFixed(unit.scale === 1 ? 0 : 2);
  }

  // "Price (öre)" only holds for a Swedish install; the header follows the
  // configured currency like every other price surface.
  function priceColumnHeader() {
    const u = typeof window !== 'undefined' && window.FTWUnits;
    return 'Price (' + (u ? u.unitLabel(u.activeCurrency()) : 'öre') + ')';
  }

  function fmtSlotTime(ms) {
    if (!ms) return '—';
    const d = new Date(ms);
    const hh = String(d.getHours()).padStart(2, '0');
    const mm = String(d.getMinutes()).padStart(2, '0');
    return `${hh}:${mm}`;
  }

  function fmtDeadline(iso) {
    if (!iso || iso.startsWith('0001-')) return null;
    const d = new Date(iso);
    if (isNaN(d.getTime())) return null;
    const hh = String(d.getHours()).padStart(2, '0');
    const mm = String(d.getMinutes()).padStart(2, '0');
    return `${d.toLocaleDateString()} ${hh}:${mm}`;
  }

  function fmtRemaining(ms) {
    const leftS = Math.max(0, Math.ceil((ms - Date.now()) / 1000));
    const h = Math.floor(leftS / 3600);
    const m = Math.ceil((leftS % 3600) / 60);
    return h > 0 ? `${h} h ${m} min` : `${m} min`;
  }

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }

  const BOOST_STOP_LABELS = {
    cancelled: 'Cancelled by operator',
    expired: 'Time limit reached',
    vehicle_unplugged: 'Vehicle unplugged',
    ev_target_reached: 'EV target reached',
    departure_reached: 'Departure time reached',
    surplus_only: 'Surplus-only policy took priority',
    site_safety_block: 'Site meter safety stopped boost',
    loadpoint_driver_unavailable: 'Charger driver unavailable',
    battery_unavailable: 'Home battery unavailable',
    battery_reserve_reached: 'Home battery reserve reached',
    battery_hold: 'Battery hold took priority',
    core_mode: 'Core mode does not allow boost',
    fuse_safety_block: 'Fuse protection stopped boost',
    import_limit_block: 'Hourly import limit stopped boost',
    restart_lease_invalid: 'Saved lease was no longer safe',
  };

  // Battery boost is started and stopped in the EV modal (the plug
  // icon). The Devices card only reports it, so there is one place that
  // writes the lease.
  function batteryBoostBlock(lp) {
    const boost = lp.battery_boost || { state: 'inactive', active: false };
    if (boost.active) {
      return '<div class="lp-boost lp-boost-active">' +
        '<div class="lp-boost-title">Battery boost ' + badge('ACTIVE', true) + '</div>' +
        `<div class="lp-boost-copy">${fmtRemaining(boost.expires_at_ms)} left · home reserve ${fmtPct(boost.min_battery_soc)} · stop it from the EV modal</div>` +
        '</div>';
    }
    if (boost.stop_reason) {
      return `<div class="lp-boost"><div class="lp-boost-reason">Last boost stop: ${BOOST_STOP_LABELS[boost.stop_reason] || escapeHtml(boost.stop_reason)}</div></div>`;
    }
    return '';
  }

  // Badge: small pill matching the existing .ftw-badge convention from
  // ftw-badge.js / app.css. Uses theme tokens so light mode flips
  // correctly. Two variants: "on" = amber accent (matches .accent-e
  // affordance), "off" = muted hairline.
  function badge(label, on) {
    const cls = on ? 'lp-badge lp-badge-on' : 'lp-badge';
    return `<span class="${cls}">${label}</span>`;
  }

  // soc_source in operator words. Unknown values fall back to
  // "estimated" so an internal token never reaches the screen.
  const SOC_SOURCE_LABELS = {
    inferred: 'estimated',
    vehicle: 'from the car',
    completed: 'pinned after the car stopped asking',
    assumed: 'not confirmed by the car',
  };
  function socSourceLabel(src) {
    return SOC_SOURCE_LABELS[src] || SOC_SOURCE_LABELS.inferred;
  }

  function configBlock(lp) {
    const d = fmtDeadline(lp.target_time);
    const vehicleLimit = lp.finish_at_vehicle_limit === true || lp.schedule?.finish_at_vehicle_limit === true;
    const target = vehicleLimit
      ? `Car's charge limit${lp.goal_complete === true ? ' · completed' : d ? ' by ' + d : ''}`
      : (lp.target_soc > 0) ? `${fmtPct(lp.target_soc)}${d ? ' by ' + d : ''}` : 'opportunistic';
    const vehicle = (lp.vehicle_driver)
      ? `${escapeHtml(lp.vehicle_driver)}${lp.vehicle_charging_state ? ' · ' + escapeHtml(lp.vehicle_charging_state) : ''}${lp.vehicle_stale ? ' · stale' : ''}`
      : '—';
    // One number — current_soc, the same value the EV modal's slider
    // follows — with its source in words. The modal owns corrections
    // (its slider is only shown while a car is plugged in); this card
    // reads.
    let soc = '—';
    if (lp.current_soc != null) {
      soc = `${fmtPct(lp.current_soc)} · ${socSourceLabel(lp.soc_source)}`;
      if (lp.plugged_in) soc += '<span class="lp-cfg-hint">Set in the EV card on the dashboard.</span>';
    }
    const rows = [
      ['Driver',       lp.driver_name ? escapeHtml(lp.driver_name) +
        (lp.driver_read_only ? ' · reads only, FTW cannot control it' : '') : '—'],
      ['Plugged in',   badge(lp.plugged_in ? 'YES' : 'NO', lp.plugged_in)],
      ['Surplus only', badge(lp.surplus_only ? 'ON' : 'OFF', lp.surplus_only)],
      ['Live power',   fmtW(lp.current_power_w)],
      ['Max',          fmtW(lp.max_charge_w)],
      ['Min',          fmtW(lp.min_charge_w)],
      ['Target',       target],
      ['Vehicle',      vehicle],
      ['SoC',          soc],
    ];
    const html = rows.map(([k, v]) =>
      `<div class="lp-cfg-row"><span class="lp-cfg-key">${k}</span><span class="lp-cfg-val">${v}</span></div>`
    ).join('');
    return `<div class="lp-cfg">${html}</div>`;
  }

  function scheduleTable(lp, plan) {
    if (!plan || !plan.plan || !Array.isArray(plan.plan.actions)) {
      return '<div class="lp-empty">No active plan.</div>';
    }
    // Plan only carries one LP today. Match by checking whether *any*
    // action has a loadpoint_w / loadpoint_soc field — if it does,
    // assume those refer to this LP. Once multi-LP support lands the
    // plan will need to namespace these by LP id; for now the comment
    // in mpc/service.go is the source of truth.
    const planLpId = plan.plan.loadpoint_id || null;
    const isOurs = !planLpId || planLpId === lp.id;
    if (!isOurs) {
      return `<div class="lp-empty">Plan is scheduling <code>${escapeHtml(planLpId)}</code>, not this charger.</div>`;
    }
    const slots = plan.plan.actions
      .filter(a => a.loadpoint_w != null || a.loadpoint_soc != null)
      .slice(0, SCHEDULE_SLOTS);
    if (slots.length === 0) {
      return '<div class="lp-empty">Planner did not allocate this charger in the current horizon ' +
             '(no target SoC + no surplus_only opportunistic slots).</div>';
    }
    const rows = slots.map(a => {
      const charging = a.loadpoint_w && a.loadpoint_w > 50;
      const cls = charging ? 'lp-row-charging' : '';
      return `<tr class="${cls}">` +
        `<td>${fmtSlotTime(a.slot_start_ms)}</td>` +
        `<td>${fmtPriceOre(a.price_ore)}</td>` +
        `<td>${fmtW(a.loadpoint_w || 0)}</td>` +
        `<td>${fmtPct(a.loadpoint_soc)}</td>` +
        `<td>${batteryW(a.battery_w)}</td>` +
        `<td>${escapeHtml(a.reason || '')}</td>` +
        '</tr>';
    }).join('');
    return '<div class="lp-schedule-wrap">' +
      '<table class="diag-table lp-schedule">' +
      '<thead><tr>' +
        '<th>Slot</th>' +
        '<th>' + priceColumnHeader() + '</th>' +
        '<th>EV W</th>' +
        '<th>EV SoC</th>' +
        '<th>Battery W</th>' +
        '<th>Reason</th>' +
      '</tr></thead>' +
      `<tbody>${rows}</tbody>` +
      '</table></div>';
  }

  function loadpointCard(lp, plan) {
    return `<div class="lp-card" data-lp-id="${escapeHtml(lp.id)}">` +
      `<div class="lp-card-header"><h3>${escapeHtml(lp.id)}</h3></div>` +
      '<div class="lp-card-body">' +
      '<div>' + configBlock(lp) + batteryBoostBlock(lp) + '</div>' +
      scheduleTable(lp, plan) +
      '</div></div>';
  }

  function render(lps, plan) {
    const grid = document.getElementById('loadpoints-grid');
    if (!grid) return;

    // Capture scroll positions BEFORE swapping innerHTML — otherwise the
    // 5 s auto-refresh yanks the page (and any per-card schedule scroll)
    // back to the top mid-read. Page scroll comes from the document's
    // scrolling element; per-LP scrolls come from each `.lp-schedule-wrap`
    // keyed by the card's data-lp-id so we restore to the right card even
    // if LP order or count changes.
    const scroller = document.scrollingElement || document.documentElement;
    const pageScroll = { top: scroller.scrollTop, left: scroller.scrollLeft };
    const wrapScrolls = {};
    grid.querySelectorAll('.lp-card[data-lp-id]').forEach(card => {
      const id = card.getAttribute('data-lp-id');
      const wrap = card.querySelector('.lp-schedule-wrap');
      if (id && wrap) {
        wrapScrolls[id] = { top: wrap.scrollTop, left: wrap.scrollLeft };
      }
    });

    if (!lps || lps.length === 0) {
      grid.innerHTML = '<div class="lp-empty">No chargers configured.</div>';
    } else {
      grid.innerHTML = lps.map(lp => loadpointCard(lp, plan)).join('');
    }

    // Restore per-LP wrap scrolls first, then the page. Restoring the
    // page last avoids browsers re-anchoring the page scroll to the
    // freshly-laid-out content height.
    grid.querySelectorAll('.lp-card[data-lp-id]').forEach(card => {
      const id = card.getAttribute('data-lp-id');
      const prev = wrapScrolls[id];
      const wrap = card.querySelector('.lp-schedule-wrap');
      if (prev && wrap) {
        wrap.scrollTop = prev.top;
        wrap.scrollLeft = prev.left;
      }
    });
    scroller.scrollTop = pageScroll.top;
    scroller.scrollLeft = pageScroll.left;

    const sub = document.getElementById('loadpoints-subtitle');
    if (sub) {
      const planMode = plan && plan.plan ? plan.plan.mode : 'no plan';
      sub.textContent = `${lps.length} charger${lps.length === 1 ? '' : 's'} · planner: ${planMode}`;
    }
  }

  function init() {
    const grid = document.getElementById('loadpoints-grid');
    function advancedVisible() {
      return !!(document.body && document.body.classList.contains('advanced'));
    }
    function startPolling() {
      if (refreshTimer) return;
      fetchAll();
      refreshTimer = setInterval(fetchAll, REFRESH_MS);
    }
    function stopPolling() {
      if (!refreshTimer) return;
      clearInterval(refreshTimer);
      refreshTimer = null;
    }
    function syncPolling() {
      if (advancedVisible() && !document.hidden) startPolling();
      else stopPolling();
    }
    document.addEventListener('ftw-ui-mode-change', syncPolling);
    document.addEventListener('visibilitychange', syncPolling);
    syncPolling();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
