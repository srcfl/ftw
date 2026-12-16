// FTW dashboard — plain JS, no framework

(function () {
  "use strict";
  var controlFeedbackExpiry;

  const evPlanUI = import("/ev-plan.js").catch(function () { return null; });
  const POLL_INTERVAL = 2000;        // status poll cadence — snappier cards
  const historyMigrationUI = import("/history-migration.js").catch(function () { return null; });
  const energyTodayUI = import("/energy-today.js").catch(function () { return null; });
  const overviewFreshnessUI = import("/overview-freshness.js").catch(function () { return null; });
  const carsUI = import("/cars.js").catch(function () { return null; });
  function updateHistoryMigration(health) {
    historyMigrationUI.then(function (ui) { if (ui) ui.updateMigrationBanner(health); }).catch(function () {});
    if (updateBadge && typeof updateBadge.setBootHealth === "function") updateBadge.setBootHealth(health);
  }

  // Prices arrive as minor units per kWh; what to call them depends on the
  // configured currency. window.FTWUnits is set when
  // components/price-units.js loads — same read-at-use-time pattern as
  // the energy-flow idle threshold, with öre as the no-modules fallback.
  function fmtPricePerKwh(minorPerKwh) {
    const u = typeof window !== "undefined" && window.FTWUnits;
    if (!u) return minorPerKwh.toFixed(0) + " öre/kWh";
    return u.formatPricePerKwh(minorPerKwh, u.activeCurrency());
  }
  const CHART_POINTS = 360;          // up to 30 min of points (server pushes every ~5s)
  const CHART_RANGE_MS = {           // visible time window per range option
    "5m": 5 * 60 * 1000,
    "15m": 15 * 60 * 1000,
    "1h": 60 * 60 * 1000,
    "6h": 6 * 60 * 60 * 1000,
    "24h": 24 * 60 * 60 * 1000,
    "3d": 3 * 24 * 60 * 60 * 1000,
  };
  const CHART_SMOOTH_MS = {
    "5m": 10 * 1000,
    "15m": 20 * 1000,
    "1h": 60 * 1000,
    "6h": 5 * 60 * 1000,
    "24h": 15 * 60 * 1000,
    "3d": 30 * 60 * 1000,
  };
  const STATUS_DISPLAY_TAU_MS = 8 * 1000;
  let chartRange = "5m";             // current selected range
  let currentMode = null;
  let lastRevealedMode = null;       // last mode the manual drawer auto-opened for
  let pendingMode = null;            // mode tapped here, not yet confirmed by the server
  let pendingModeUntil = 0;          // browser-clock deadline for that optimistic paint
  let animating = !document.hidden;  // 30fps redraw loop flag
  let lastDataTs = 0;                // browser-clock timestamp of newest pushed point
  let lastPushAt = 0;                // browser-clock timestamp of last push attempt — for dedupe (NEVER mix with server ts)
  let lastFlashAt = 0;               // browser-clock timestamp of last "new data" flash

  // Kept as a named helper because components share the same local API surface.
  function apiFetch(path, opts) {
    return fetch(path, opts || {});
  }

  // A single-flight read must always settle. Without a deadline, one half-open
  // request would keep its lock or cache entry forever and every later timer
  // would reuse work that can no longer finish. Keep the deadline through JSON
  // decoding too: receiving headers does not mean the response body arrived.
  const API_READ_TIMEOUT_MS = 15_000;
  function boundedApiRead(path, decode) {
    var controller = new AbortController();
    var timer = setTimeout(function () { controller.abort(); }, API_READ_TIMEOUT_MS);
    var request;
    try {
      request = apiFetch(path, { signal: controller.signal });
    } catch (err) {
      clearTimeout(timer);
      return Promise.reject(err);
    }
    return request.then(decode).finally(function () { clearTimeout(timer); });
  }

  function evWrite(path, options) {
    var controller = new AbortController();
    var timer = setTimeout(function () { controller.abort(); }, 30000);
    return apiFetch(path, Object.assign({}, options, { signal: controller.signal }))
      .then(function (response) {
        // Keep the deadline until the body arrives, including an error body.
        return response.arrayBuffer().then(function (body) {
          return new Response(response.status === 204 ? null : body, { status: response.status, statusText: response.statusText, headers: response.headers });
        });
      })
      .catch(function (e) {
        if (e && e.name === "AbortError") throw new Error("FTW has not confirmed the request. Check its current state before trying again");
        throw e;
      }).finally(function () { clearTimeout(timer); });
  }

  // ---- Chart data ----
  var chartHistory = {
    grid: [],
    pv: [],
    load: [],
    timestamps: [],
    // Energy counters (cumulative Wh, today-scoped)
    quality: [],
    e_import: [],
    e_export: [],
    e_pv: [],
    e_charged: [],
    e_discharged: [],
    e_load: [],
  };

  // Per-battery-driver chart series. Discovered dynamically from the
  // /api/status drivers map (any driver exposing bat_w is treated as a
  // battery source). Shape: { [driverName]: { bat: [...], target: [...] } }.
  // Kept separate from chartHistory so the Object.keys(...).shift() loops
  // below don't stumble over a nested object.
  var chartBatteries = {};

  // Per-EV-charger chart series. Same discovery pattern as batteries,
  // triggered by any driver exposing `ev_w` (EV charge power in W,
  // positive = charging). One series per charger so multi-charger
  // homes see each car separately. Shape: { [driverName]: { ev: [...] } }.
  var chartEVs = {};
  var statusDisplayState = {};

  // Colour is energy: every battery takes the storing hue and every car the
  // car's. A site with several draws each one a step fainter, in name order,
  // so their lines still read apart; the legend names them. Canvas strokes
  // read the resolved role; legend swatches keep var() so they follow the
  // theme.
  var SERIES_STEPS = [1, 0.72, 0.5, 0.34];
  function seriesStep(group, name) {
    var i = Object.keys(group).sort().indexOf(name);
    return SERIES_STEPS[Math.max(0, i) % SERIES_STEPS.length];
  }
  function stepSwatch(role, step) {
    return "color-mix(in srgb, var(" + role + ") " + Math.round(step * 100) + "%, transparent)";
  }
  function batteryColor(name) {
    return hexAlpha(chartColors().stores, seriesStep(chartBatteries, name));
  }
  function batterySwatch(name) {
    return stepSwatch("--cyan", seriesStep(chartBatteries, name));
  }
  // A driver name → presentation label. Capitalize first letter so
  // "pixii" → "Pixii"; everything else passes through as-is.
  function batteryLabel(name) {
    if (!name) return name;
    return name.charAt(0).toUpperCase() + name.slice(1);
  }

  // Ensure a battery-driver slot exists. Backfills bat/target arrays
  // with unknowns up to the preceding timestamp so row indices align
  // with the other chartHistory series.
  function ensureBatteryDriver(name) {
    if (chartBatteries[name]) return chartBatteries[name];
    var pad = Math.max(0, chartHistory.timestamps.length - 1);
    var slot = { bat: new Array(pad).fill(null), target: new Array(pad).fill(null) };
    chartBatteries[name] = slot;
    syncBatteryLegend();
    return slot;
  }

  // Append a legend item for any newly-discovered battery driver. Uses
  // the same markup as the static legend entries so the click handler
  // (delegated on #chart-legend) picks them up automatically. A new name
  // can shift the others' steps, so every swatch is set again.
  function syncSeriesLegend(group, prefix, swatchFor, labelFor) {
    var host = document.getElementById("chart-legend");
    if (!host) return;
    Object.keys(group).forEach(function (name) {
      var key = prefix + name;
      var span = host.querySelector('[data-toggle="' + cssEscape(key) + '"]');
      if (!span) {
        span = document.createElement("span");
        span.className = "legend-item";
        span.dataset.toggle = key;
        if (legendHidden[key]) span.classList.add("legend-off");
        var swatch = document.createElement("span");
        swatch.className = "legend-color";
        span.appendChild(swatch);
        span.appendChild(document.createTextNode(" " + labelFor(name)));
        host.appendChild(span);
      }
      span.querySelector(".legend-color").style.background = swatchFor(name);
    });
  }
  function syncBatteryLegend() {
    syncSeriesLegend(chartBatteries, "bat:", batterySwatch, batteryLabel);
  }

  function evColor(name) {
    return hexAlpha(chartColors().car, seriesStep(chartEVs, name));
  }
  function evSwatch(name) {
    return stepSwatch("--violet", seriesStep(chartEVs, name));
  }
  function evLabel(name) {
    if (!name) return name;
    return name.charAt(0).toUpperCase() + name.slice(1) + " EV";
  }
  function ensureEVDriver(name) {
    if (chartEVs[name]) return chartEVs[name];
    var pad = Math.max(0, chartHistory.timestamps.length - 1);
    var slot = { ev: new Array(pad).fill(null) };
    chartEVs[name] = slot;
    syncEVLegend();
    return slot;
  }
  function syncEVLegend() {
    syncSeriesLegend(chartEVs, "ev:", evSwatch, evLabel);
  }
  // Minimal CSS.escape polyfill (legend keys contain ':').
  function cssEscape(s) { return String(s).replace(/[^a-zA-Z0-9_-]/g, function(c) { return "\\" + c; }); }

  // Latest MPC plan for the live chart's forward-looking dashed PV +
  // Load forecast. plan.js owns the sole plan poll and publishes each
  // result in-page so the chart and both briefing surfaces stay aligned.
  var chartPlan = null;
  window.addEventListener("ftw-plan-data", function (event) {
    chartPlan = event && event.detail ? event.detail.plan : null;
  });
  var chartLayout = null;
  var hoverIndex = -1;
  var hoverForecast = null; // { ts, action } when hovering in future region
  // Per-series visibility toggled by clicking legend items. Persisted
  // to localStorage so reload keeps the operator's view.
  var legendHidden = {};
  try { legendHidden = JSON.parse(localStorage.getItem("legend-hidden") || "{}") || {}; } catch (e) { legendHidden = {}; }
  var chartView = "power"; // "power" or "energy"

  // ---- DOM refs ----
  const $ = (id) => document.getElementById(id);
  const gridW = $("grid-w");
  const gridDir = $("grid-dir");
  const loadW = $("load-w");
  const cardGrid = $("card-grid");
  const pvW = $("pv-w");
  const batW = $("bat-w");
  const batDir = $("bat-dir");
  const batSoc = $("bat-soc");
  // The header's status light lives inside <ftw-update-badge> so one slot
  // decides what the corner says — connection, updates and optimizer
  // health used to be separate elements hiding each other with CSS.
  const updateBadge = document.querySelector("ftw-update-badge");
  const overviewHealth = $("overview-health");
  const overviewHealthLabel = $("overview-health-label");
  const driversGrid = $("drivers-grid");
  const dispatchList = $("dispatch-list");
  const modeButtons = $("mode-buttons");
  const gridTargetSlider = $("grid-target-slider");
  const gridTargetValue = $("grid-target-value");
  const gridTargetSend = $("grid-target-send");
  const peakLimitSlider = $("peak-limit-slider");
  const peakLimitValue = $("peak-limit-value");
  const peakLimitSend = $("peak-limit-send");
  const peakLimitEnableToggle = $("peak-limit-enabled-toggle");
  const peakLimitEnableLabel = $("peak-limit-enabled-label");
  // Dirty-tracking for sliders that POST on click. The poll handler
  // skips overwrite while dirty so the user's pending edit isn't
  // silently reverted; the Save button mirrors `dirty` so users get a
  // visual cue that there's work to commit. Cleared on successful POST.
  let peakLimitDirty = false;
  let gridTargetDirty = false;
  // The last peak ceiling that was on, as the box serves it: what switching
  // the toggle back on applies. A copy kept in the browser once applied an
  // old test value (#1674), so only the box keeps it.
  let peakLimitLastW = null;
  const fuseUse = $("fuse-use");
  const fuseFill = $("fuse-fill");
  const fusePhases = $("fuse-phases");
  const eImport = $("e-import");
  const eExport = $("e-export");
  const ePv = $("e-pv");
  const eCharged = $("e-charged");
  const eDischarged = $("e-discharged");
  const eLoad = $("e-load");
  const overviewEImport = $("overview-e-import");
  const overviewEExport = $("overview-e-export");
  const overviewEPv = $("overview-e-pv");
  const lastUpdate = $("last-update");
  const versionEl = $("version");
  // ---- Formatting ----
  // The UI never shows a raw minus. power-words.js, loaded before this file,
  // gives a size and the word for its direction; it is read when used. If
  // that file failed to load, the page still draws, with sizes and no words.
  function powerWords() { return globalThis.ftwPowerWords || SIZES_ONLY; }
  var SIZES_ONLY = (function () {
    function size(w) {
      if (w == null || !isFinite(w)) return "—";
      var abs = Math.abs(w);
      return abs >= 1000 ? (abs / 1000).toFixed(1) + " kW" : Math.round(abs) + " W";
    }
    var none = { above: "", below: "" };
    return {
      formatW: size, formatSignedW: size, formatPower: size,
      formatTarget: function (w) { return "→ " + size(w); },
      directionWord: function () { return ""; },
      trackingGap: function (a, t) { return (Number(a) || 0) - (Number(t) || 0); },
      trackingText: function () { return ""; },
      SIDES: { live: none, battery: none, plan: none, diagnose: none },
      drawSides: function () {},
    };
  })();
  function formatW(w) { return powerWords().formatW(w); }
  function formatPower(w, kind) { return powerWords().formatPower(w, kind); }

  // Fuse bar color. The bar is grid power, so it takes the grid colour, as
  // on the phone; from 90 % it takes the alarm, because operators just need
  // to see "DANGER" there.
  function fuseFillColor(pct) {
    return pct >= 90 ? "var(--alarm)" : "var(--red-e)";
  }

  // Snap an axis range to "nice" round numbers. Returns { min, max, step }
  // where step is a 1/2/5 × 10^k value chosen so the axis spans `count`
  // ticks across roughly the original range. Guarantees that 0 lands on
  // a gridline when the input range crosses zero.
  function niceAxis(min, max, count) {
    if (!(max > min)) { max = min + 1; }
    var rough = (max - min) / count;
    var mag = Math.pow(10, Math.floor(Math.log10(rough)));
    var norm = rough / mag;
    var step = (norm < 1.5 ? 1 : norm < 3 ? 2 : norm < 7 ? 5 : 10) * mag;
    return {
      min: Math.floor(min / step) * step,
      max: Math.ceil(max / step) * step,
      step: step,
    };
  }

  function formatSoc(soc) {
    return Math.round(soc * 100) + "%";
  }

  function formatKwh(wh) {
    if (wh == null) return "Unknown";
    var kwh = wh / 1000;
    if (kwh >= 100) return kwh.toFixed(0) + " kWh";
    if (kwh >= 10) return kwh.toFixed(1) + " kWh";
    return kwh.toFixed(2) + " kWh";
  }
  function formatWhMagnitude(wh) {
    if (wh == null) return "Unknown";
    var abs = Math.abs(Number(wh) || 0);
    if (abs >= 1000) return (abs / 1000).toFixed(2) + " kWh";
    return Math.round(abs) + " Wh";
  }

  // Live-stats strip helpers. signClass picks a colour class based on
  // direction (import/export for grid, charging/discharging for
  // battery). Used by the stats strip just above the live power
  // chart. Threshold matches the live chart's idle band (±10 W) so
  // tiny noise doesn't flip the colour every poll.
  function signClass(kind, w) {
    var v = Number(w) || 0;
    if (Math.abs(v) <= 10) return "is-neutral";
    if (kind === "grid") return v > 0 ? "is-import" : "is-export";
    if (kind === "bat") return v > 0 ? "is-charging" : "is-discharging";
    return "is-neutral";
  }
  // The live strip's value: grid and battery go both ways, so a word says
  // which, on its own line; solar and car do not. Home use keeps Core's
  // sign (see formatSignedW).
  function liveStatParts(key, w) {
    if (key === "load") return { size: powerWords().formatSignedW(w), word: "" };
    var kind = key === "grid" ? "grid" : key === "bat" ? "battery" : null;
    return { size: formatW(w), word: kind ? powerWords().directionWord(w, kind) : "" };
  }
  function updateLiveStat(key, w, cls) {
    var el = document.getElementById("live-stat-" + key);
    if (!el) return;
    var parts = liveStatParts(key, w);
    el.textContent = parts.size;
    if (parts.word) {
      var dir = document.createElement("span");
      dir.className = "live-stat-dir";
      dir.textContent = " " + parts.word;
      el.appendChild(dir);
    }
    el.className = "live-stat-value " + (cls || "is-neutral");
  }
  function updateLiveSocStat(soc) {
    var el = document.getElementById("live-stat-soc");
    if (!el) return;
    if (soc == null || !isFinite(soc)) { el.textContent = "—"; return; }
    el.textContent = (soc * 100).toFixed(1) + " %";
    el.className = "live-stat-value is-neutral";
  }
  function batteryTargetLine(targetW) {
    if (targetW == null || !isFinite(targetW)) return "";
    // Just the target and one short word; "charging/discharging" overflowed
    // the node circle.
    return "target " + formatPower(targetW, "battery");
  }

  // A live tooltip row's value and target. The grid and batteries go both
  // ways, so their rows carry a word; Home use keeps Core's sign; the other
  // rows are sizes.
  function tooltipPowerText(lab, i) {
    var kind = lab.name === "Grid" ? "grid" : "target" in lab ? "battery" : null;
    var actual = kind ? formatPower(lab.data[i], kind)
      : lab.name === "Load" ? powerWords().formatSignedW(lab.data[i])
      : formatW(lab.data[i]);
    var target = lab.target && i < lab.target.length && Math.abs(lab.target[i]) > 1
      ? powerWords().formatTarget(lab.target[i], lab.data[i], kind || "")
      : "";
    return { actual: actual, target: target };
  }

  // A forecast tooltip row: the plan's battery and grid say their
  // direction, predicted Home use keeps its sign like the live value, and
  // the other rows are sizes or text as given.
  function forecastRowText(lab) {
    if (lab.literal) return lab.val;
    if (lab.showSign) return formatPower(lab.val, lab.name === "Grid" ? "grid" : "battery");
    if (lab.name === "Load pred") return powerWords().formatSignedW(lab.val);
    return formatW(lab.val);
  }

  // A driver card's battery row: the reading, its target and how far apart
  // they are.
  function batteryRowParts(actualW, targetW) {
    return {
      actual: formatPower(actualW, "battery"),
      target: powerWords().formatTarget(targetW, actualW, "battery"),
      tracking: powerWords().trackingText(actualW, targetW),
    };
  }

  function hasControllableBatteryDrivers(data) {
    var drvs = (data && data.drivers) || {};
    return Object.keys(drvs).some(function (name) {
      var d = drvs[name] || {};
      return d.bat_w != null && !d.observe_only;
    });
  }

  function smoothDisplayNumber(key, value, now) {
    if (value == null || !isFinite(value)) return value;
    var prev = statusDisplayState[key];
    if (!prev || !isFinite(prev.value)) {
      statusDisplayState[key] = { value: value, ts: now };
      return value;
    }
    var dt = Math.max(0, now - prev.ts);
    var alpha = 1 - Math.exp(-dt / STATUS_DISPLAY_TAU_MS);
    var next = prev.value + (value - prev.value) * alpha;
    statusDisplayState[key] = { value: next, ts: now };
    return next;
  }

  function smoothStatusForDisplay(data) {
    var now = Date.now();
    var out = Object.assign({}, data);
    ["grid_w", "pv_w", "bat_w", "ev_w", "ev_charging_w"].forEach(function (field) {
      if (out[field] != null) out[field] = smoothDisplayNumber("site:" + field, out[field], now);
    });
    var drivers = {};
    var sums = { pv_w: 0, bat_w: 0, ev_w: 0 };
    var have = { pv_w: false, bat_w: false, ev_w: false };
    Object.keys(data.drivers || {}).forEach(function (name) {
      var d = Object.assign({}, data.drivers[name] || {});
      ["meter_w", "pv_w", "bat_w", "ev_w"].forEach(function (field) {
        if (d[field] != null) d[field] = smoothDisplayNumber("driver:" + name + ":" + field, d[field], now);
      });
      var online = d.status !== "offline" && d.status !== "disabled" && !d.not_running;
      if (online) {
        ["pv_w", "bat_w", "ev_w"].forEach(function (field) {
          if (d[field] != null) {
            sums[field] += d[field] || 0;
            have[field] = true;
          }
        });
      }
      drivers[name] = d;
    });
    out.drivers = drivers;
    if (have.pv_w && data.pv_w != null) out.pv_w = sums.pv_w;
    if (have.bat_w && data.bat_w != null) out.bat_w = sums.bat_w;
    if (have.ev_w && data.ev_w != null) {
      out.ev_w = sums.ev_w;
      out.ev_charging_w = sums.ev_w;
    }
    if (out.grid_w != null && data.load_w != null) {
      out.load_w = smoothDisplayNumber("load_w", data.load_w, now);
    } else {
      // No live meter: do not keep a previous load or treat JSON null as 0 W.
      out.load_w = null;
      delete statusDisplayState.load_w;
    }
    return out;
  }

  function smoothSeriesForChart(values, timestamps, windowMs) {
    if (!windowMs || windowMs <= 0 || values.length < 3) return values;
    var out = new Array(values.length);
    for (var i = 0; i < values.length; i++) {
      if (values[i] == null) { out[i] = null; continue; }
      var t = timestamps[i];
      var sum = 0;
      var n = 0;
      for (var j = i; j >= 0; j--) {
        if (t - timestamps[j] > windowMs) break;
        var v = values[j];
        if (v == null || !isFinite(v)) break;
        sum += v;
        n++;
      }
      out[i] = n > 0 ? sum / n : values[i];
    }
    return out;
  }

  function statusClass(status) {
    if (!status) return "status-offline";
    const s = status.toLowerCase();
    if (s === "ok") return "status-ok";
    if (s === "degraded") return "status-degraded";
    return "status-offline";
  }

  // The component registry loads as a deferred module while this classic
  // dashboard script starts immediately at the end of the document. A fast
  // first /api/status response can therefore arrive before <ftw-energy-flow>
  // has upgraded, and before energy-flow-readings.js has assigned the
  // mapper. Cache the raw payload (not only the derived readings) and
  // replay when either the mapper or the element is ready, so the hero
  // does not sit in its loading skeleton until the next two-second poll.
  var lastFlowStatus = null;
  var lastFlowLive = true;
  var lastFlowReadings = null;
  var flowUpgradeReplayQueued = false;

  window.ftwOnFlowMapperReady = function () {
    if (lastFlowStatus) paintEnergyFlow(lastFlowStatus);
  };

  function energyFlowOpts() {
    // The battery bubble prints a size, so the line under it is the
    // readings' own word: charging, discharging, idle or observe only. The
    // target it used to show there did not fit beside that word; it stays
    // on the battery card in the Values view and on the driver card.
    return {
      idleW: (typeof window.FTW_FLOW_IDLE_W === "number" && window.FTW_FLOW_IDLE_W) || 42,
    };
  }

  function queueFlowReplay() {
    if (flowUpgradeReplayQueued) return;
    flowUpgradeReplayQueued = true;
    if (window.customElements && typeof window.customElements.whenDefined === "function") {
      window.customElements.whenDefined("ftw-energy-flow").then(function () {
        if (lastFlowStatus) paintEnergyFlow(lastFlowStatus);
      });
    }
  }

  function paintEnergyFlow(data, live) {
    if (data !== lastFlowStatus) lastFlowLive = true;
    if (typeof live === "boolean") lastFlowLive = live;
    lastFlowStatus = data;
    var flowEl = document.getElementById("energy-flow");
    if (!flowEl) return;
    if (typeof window.ftwFlowReadingsFromStatus !== "function") {
      queueFlowReplay();
      return;
    }
    var opts = energyFlowOpts(); opts.live = lastFlowLive;
    lastFlowReadings = window.ftwFlowReadingsFromStatus(data, opts);
    (lastFlowReadings.planets || []).forEach(function (p) {
      if (p.role !== "ev" || p.placeholder || !p.name) return;
      var lpEv = loadpointsByDriver && loadpointsByDriver[p.name];
      if (!lpEv) return;
      if (lpEv.vehicle_soc > 0) {
        p.soc = lpEv.vehicle_soc * 100;
        p.socSource = "vehicle";
      } else if (lpEv.current_soc > 0 && lpEv.soc_source !== "assumed") {
        p.soc = lpEv.current_soc * 100;
        p.socSource = lpEv.soc_source || "inferred";
      }
      if (lpEv.vehicle_charge_limit > 0) {
        p.chargeLimit = lpEv.vehicle_charge_limit * 100;
      }
      p.socStale = !!lpEv.vehicle_stale;
    });
    if (typeof flowEl.setReadings === "function") {
      if (typeof flowEl.toggleAttribute === "function") flowEl.toggleAttribute("static", !lastFlowLive);
      flowEl.setReadings(lastFlowReadings);
    } else {
      queueFlowReplay();
    }
  }

  // ---- Render ----
  function render(data) {
    var offGrid = window.ftwOffGridView ? window.ftwOffGridView(data) : null;
    updateOffGridBanner(offGrid);
    var batteryTargetsByDriver = {};
    var totalBatteryTargetW = 0;
    var hasBatteryTarget = false;
    (data.dispatch || []).forEach(function (d) {
      if (!d || !d.driver) return;
      var target = Number(d.target_w) || 0;
      batteryTargetsByDriver[d.driver] = target;
      totalBatteryTargetW += target;
      hasBatteryTarget = true;
    });

    // Battery presence → body.no-battery toggle. Drives visibility of
    // the "Bat charged" / "Bat discharged" tiles and the Plan chart's
    // Charge / Discharge / SoC legend + drawing layers. Any driver
    // exposing bat_w counts; if the current tick has zero such
    // drivers the class goes on and the CSS in app.css hides
    // everything tagged .bat-only. Re-evaluated every /api/status
    // poll so plugging in a battery lights everything back up
    // without a reload.
    var hasBattery = false;
    var hasControllableBattery = false;
    var drvMap = data.drivers || {};
    for (var drvName in drvMap) {
      if (drvMap[drvName] && drvMap[drvName].bat_w != null) {
        hasBattery = true;
        if (!drvMap[drvName].observe_only) hasControllableBattery = true;
      }
    }
    document.body.classList.toggle("no-battery", !hasBattery);
    var cardBatEl = document.getElementById("card-bat");
    if (cardBatEl) {
      cardBatEl.classList.toggle("clickable", hasControllableBattery);
      if (hasControllableBattery) {
        cardBatEl.setAttribute("role", "button");
        cardBatEl.setAttribute("tabindex", "0");
      } else {
        cardBatEl.removeAttribute("role");
        cardBatEl.removeAttribute("tabindex");
      }
    }

    // PUSH CHART DATA FIRST — never let a DOM render error somewhere below
    // silently kill the chart-update path. (Prior bug: missing #dispatch-list
    // threw inside renderDispatch, which is between renderDrivers and
    // pushChartData, so the chart starved while ticks kept incrementing.)
    try {
      // Build a {driver → target_w} index from the dispatch array so the
      // per-battery push below doesn't need an inner loop.
      pushChartData(data, batteryTargetsByDriver);
    } catch (e) { console.error("pushChartData error:", e); }

    data = smoothStatusForDisplay(data);

    // Version (live from API — survives stale browser cache of index.html)
    if (versionEl && data.version) {
      versionEl.textContent = data.version;
    }
    // Grid + target indicator. A stale meter arrives as JSON null, not 0 —
    // 0 W is a real balanced house and must not be used as a missing-data
    // stand-in.
    if (data.grid_w == null || !isFinite(data.grid_w)) {
      gridW.textContent = "—";
      gridDir.textContent = "no data";
      gridW.className = "card-value val-neutral";
    } else {
      gridW.textContent = formatW(data.grid_w);
      if (data.grid_w > 10) {
        gridDir.textContent = "importing";
        gridW.className = "card-value val-import";
      } else if (data.grid_w < -10) {
        gridDir.textContent = "exporting";
        gridW.className = "card-value val-export";
      } else {
        gridDir.textContent = "balanced";
        gridW.className = "card-value val-neutral";
      }
    }
    var targetDisp = document.getElementById("grid-target-display");
    if (targetDisp) {
      var t = data.grid_target_w || 0;
      targetDisp.textContent = t === 0 ? "target 0" : "target " + formatPower(t, "grid");
    }
    var slotBadge = document.getElementById("grid-slot-badge");
    if (slotBadge) {
      var slot = data.energy && data.energy.current_slot;
      if (slot) {
        // 15-min settlement: import_wh and export_wh accumulate
        // SEPARATELY within the slot — the bill is import × import_price
        // plus export × export_price, never their net. Render both
        // directions so the operator sees the slot's true exposure.
        var impWh = slot.import_wh;
        var expWh = slot.export_wh;
        // The same arrows as the flow's daily line: ↓ import, ↑ export.
        slotBadge.textContent = "15m ↓" + formatWhMagnitude(impWh) + " ↑" + formatWhMagnitude(expWh);
        slotBadge.className = "grid-slot-badge" +
          (impWh > expWh + 5 ? " slot-import" : expWh > impWh + 5 ? " slot-export" : "");
      } else {
        slotBadge.textContent = "";
        slotBadge.className = "grid-slot-badge";
      }
    }

    // PV — stored as negative (site convention) but displayed positive
    // so "SOLAR 5.3 kW" reads as generation magnitude without the minus.
    // Internal data (chart history, hero setReadings, plan math) stays
    // on site convention — flip is for this tile only. Configured-but-
    // offline solar is "—", not a pretend 0 W of generation.
    var pvLive = Object.keys(data.drivers || {}).some(function (name) {
      var d = data.drivers[name] || {};
      var online = window.ftwDriverOnline
        ? window.ftwDriverOnline(d)
        : d.status !== "offline" && d.status !== "disabled" && !d.not_running;
      return online && d.pv_w != null;
    });
    var pvConfigured = Object.keys(data.drivers || {}).some(function (name) {
      return Object.prototype.hasOwnProperty.call(data.drivers[name] || {}, "pv_w");
    });
    var pvDir = document.getElementById("pv-dir");
    if (pvConfigured && !pvLive) {
      pvW.textContent = "—";
      pvW.className = "card-value val-neutral";
      if (pvDir) pvDir.textContent = "no data";
    } else {
      pvW.textContent = formatW(-(data.pv_w || 0));
      pvW.className = "card-value val-generation";
      if (pvDir) pvDir.textContent = "generating";
    }

    // Load. Off-grid the grid meter reads 0 W; the inverter's house_load_w
    // is the house. The banner carries the same number.
    var shownLoadW = offGrid && offGrid.houseLoadW != null ? offGrid.houseLoadW : data.load_w;
    loadW.textContent = powerWords().formatSignedW(shownLoadW);
    var loadDir = document.getElementById("load-dir");
    if (loadDir) {
      loadDir.textContent = shownLoadW == null || !isFinite(shownLoadW) ? "no data"
        : offGrid && offGrid.houseLoadW != null ? "house"
        : data.load_quality === "estimated" ? "estimated" : "using now";
    }

    // EV tile (tile-mode parity with the energy-flow's EV planet).
    // Reads ev_charging_w (post sub-watt floor in /api/status); the
    // sub-card label flips to "charging" when active so the tile reads
    // the same way the planet does.
    var cardEvWEl   = document.getElementById("card-ev-w");
    var cardEvSubEl = document.getElementById("card-ev-sub");
    if (cardEvWEl) {
      var evWNow = data.ev_charging_w;
      cardEvWEl.textContent = formatW(evWNow);
      cardEvWEl.className = evWNow > 1 ? "card-value val-load" : "card-value val-neutral";
      if (cardEvSubEl) cardEvSubEl.textContent = evWNow == null ? "no data" : evWNow > 1 ? "charging" : "charger";
    }

    // Battery — positive=charge, negative=discharge. Same honesty as solar:
    // a configured pack that is not reporting is "—", not idle at 0 W.
    var batLive = Object.keys(data.drivers || {}).some(function (name) {
      var d = data.drivers[name] || {};
      var online = window.ftwDriverOnline
        ? window.ftwDriverOnline(d)
        : d.status !== "offline" && d.status !== "disabled" && !d.not_running;
      return online && d.bat_w != null;
    });
    var batConfigured = Object.keys(data.drivers || {}).some(function (name) {
      return Object.prototype.hasOwnProperty.call(data.drivers[name] || {}, "bat_w");
    });
    if (batConfigured && !batLive) {
      batW.textContent = "—";
      batDir.textContent = "no data";
      batW.className = "card-value val-neutral";
    } else {
      batW.textContent = formatW(data.bat_w);
      if (data.bat_w > 10) {
        batDir.textContent = "charging";
        batW.className = "card-value val-charging";
      } else if (data.bat_w < -10) {
        batDir.textContent = "discharging";
        batW.className = "card-value val-discharging";
      } else {
        batDir.textContent = "idle";
        batW.className = "card-value val-neutral";
      }
    }
    if (batSoc) {
      batSoc.textContent = (batConfigured && !batLive) || !Number.isFinite(data.bat_soc)
        ? "—"
        : Math.round(data.bat_soc * 100) + "% SoC";
    }
    updateBatteryFloors(data, shownLoadW);
    var batTargetDisp = document.getElementById("bat-target-display");
    if (batTargetDisp) {
      batTargetDisp.textContent = hasBatteryTarget ? batteryTargetLine(totalBatteryTargetW) : "";
    }

    // Live stats strip — mirrors the per-tile values up top but in one
    // mono-typed line above the live chart, so the Live card matches
    // the Plan card's information density. Each cell colours by sign
    // / direction so an operator scans the row and immediately sees
    // who's importing, exporting, charging, or idle.
    // Same honesty as the Values tiles: site-level pv_w / bat_w / bat_soc
    // become 0 when every reporter of that role is offline. 0 W here would
    // undo the "—" those tiles just drew.
    var pvStat = pvConfigured && !pvLive ? null : -(data.pv_w || 0);
    var batStat = batConfigured && !batLive ? null : data.bat_w;
    var socStat = batConfigured && !batLive ? null : data.bat_soc;
    updateLiveStat("grid", data.grid_w, signClass("grid", data.grid_w));
    updateLiveStat("pv", pvStat, pvStat == null ? "is-neutral" : "is-export");
    updateLiveStat("load", offGrid && offGrid.houseLoadW != null ? offGrid.houseLoadW : data.load_w, "is-neutral");
    updateLiveStat("bat", batStat, batStat == null ? "is-neutral" : signClass("bat", batStat));
    updateLiveSocStat(socStat);

    // Hero energy-flow diagram. Mapping lives in energy-flow-readings.js
    // so a stale meter cannot be drawn as 0 W "balanced" and a quiet
    // hybrid inverter cannot vanish from the X. EV SoC is overlayed in
    // paintEnergyFlow because it comes from the loadpoint table, not
    // /api/status.
    paintEnergyFlow(data);

    // Mode buttons — primary (strategy) + advanced (manual)
    currentMode = data.mode;
    // Buttons come from GET /api/modes; if that hasn't landed yet (offline at
    // first paint), this confirmed-live poll is the retry trigger.
    if (!modeCatalogRendered) renderModeCatalog();
    // A tap paints its button before the POST returns. A status read already
    // in flight still answers with the old mode, so prefer the tapped one
    // until the server confirms it or the short wait runs out.
    if (pendingMode && (data.mode === pendingMode || Date.now() >= pendingModeUntil)) pendingMode = null;
    var activeMode = pendingMode || data.mode;
    var allModeButtons = document.querySelectorAll("#mode-buttons-primary button, #mode-buttons button");
    allModeButtons.forEach(function (btn) {
      if (btn.dataset.mode === activeMode) btn.classList.add("active");
      else btn.classList.remove("active");
    });
    revealManualModes(activeMode);
    // When planner is driving, grey out the grid-target slider and show a hint.
    var plannerActive = !offGrid && (data.mode || "").indexOf("planner_") === 0;
    document.body.classList.toggle("is-offgrid", !!offGrid);
    // "Use the plan" belongs to plan.js, which also knows whether the
    // planner runs.
    var gridSlider = document.getElementById("grid-target-slider");
    var gridSend = document.getElementById("grid-target-send");
    var gridHint = document.getElementById("grid-target-hint");
    if (gridSlider) gridSlider.disabled = plannerActive;
    if (gridSend) gridSend.disabled = plannerActive;
    if (offGrid && gridHint) {
      gridHint.textContent = offGrid.mode + ". " + offGrid.text;
      gridHint.classList.add("card-hint-warn");
      gridHint.style.display = "block";
    } else if (gridHint) {
      // Always show the hint inside the modal — when planner is
      // driving, the hint *is* the explanation for the disabled
      // control, so it takes a brighter style (card-hint-active);
      // when the operator can edit the slider, it stays as quiet
      // small print.
      gridHint.style.display = "block";
      gridHint.classList.toggle("card-hint-active", plannerActive);
    }
    // Plan-stale banner. Off-grid already named the pause above.
    if (offGrid) {
      if (gridSlider) gridSlider.disabled = true;
      if (gridSend) gridSend.disabled = true;
    } else if (data.plan_stale && plannerActive && gridHint) {
      gridHint.textContent = "⚠ Plan stale — falling back to self_consumption.";
      gridHint.classList.add("card-hint-warn");
    } else if (gridHint) {
      gridHint.textContent = plannerActive
        ? "Planner is driving — set strategy to Manual to edit grid target."
        : "Planner controls this when a strategy is active.";
      gridHint.classList.remove("card-hint-warn");
    }

    // Grid target — only update slider if user has no pending edit. We
    // check `dirty` rather than activeElement so a value that was
    // dragged then mouse-released doesn't revert before Save is clicked.
    if (gridTargetSlider && !gridTargetDirty) {
      gridTargetSlider.value = data.grid_target_w;
      gridTargetValue.textContent = formatPower(data.grid_target_w, "grid");
    }
    // Peak import ceiling. Backed by the new peak_import_ceiling_w
    // (hard rule across modes); 0 = disabled. Falls back to the legacy
    // peak_limit_w field for older backends so the UI doesn't go blank
    // during a partial-deploy window.
    const peakSrcW = data.peak_import_ceiling_w != null
      ? data.peak_import_ceiling_w
      : data.peak_limit_w;
    peakLimitLastW = data.peak_import_ceiling_last_w > 0 ? data.peak_import_ceiling_last_w : null;
    if (peakLimitSlider && !peakLimitDirty && peakSrcW != null) {
      const enabled = peakSrcW > 0;
      if (peakLimitEnableToggle) {
        peakLimitEnableToggle.checked = enabled;
        if (peakLimitEnableLabel) peakLimitEnableLabel.textContent = enabled ? "On" : "Off";
      }
      peakLimitSlider.disabled = !enabled;
      // Off, the slider shows what switching on applies.
      const display = enabled ? peakSrcW : peakLimitLastW || Number(peakLimitSlider.defaultValue);
      peakLimitSlider.value = display;
      // Don't decorate the value with " (off)" — the toggle is the
      // single source of truth for enabled/disabled, doubling that
      // signal is the kind of redundancy the shared design system warns about.
      peakLimitValue.textContent = formatW(display);
      if (peakLimitSend) peakLimitSend.disabled = true; // pristine
    }
    // Energy today
    energyTodayUI.then(function (ui) {
      if (ui) ui.updateEnergyToday(data.energy && data.energy.today);
    });
    if (data.energy && data.energy.today) {
      var t = data.energy.today;
      // "Unknown" carries no direction colour (.is-unknown).
      var setKwh = function (el, wh) {
        if (!el) return;
        el.textContent = formatKwh(wh);
        el.classList.toggle("is-unknown", wh == null);
      };
      setKwh(eImport, t.import_wh);
      setKwh(eExport, t.export_wh);
      setKwh(ePv, t.pv_wh);
      setKwh(eCharged, t.bat_charged_wh);
      setKwh(eDischarged, t.bat_discharged_wh);
      setKwh(eLoad, t.load_wh);
      setKwh(overviewEImport, t.import_wh);
      setKwh(overviewEExport, t.export_wh);
      setKwh(overviewEPv, t.pv_wh);
    }

    // Fuse gauge — per-phase bars if the server reports phase amperage,
    // otherwise a single aggregate bar + number (fallback).
    if (fuseUse && fuseFill) {
      var fuseCfg = data.fuse || {};
      var maxAmps = fuseCfg.max_amps || 16;
      var phases  = fuseCfg.phases   || 3;
      var voltage = fuseCfg.voltage  || 230;

      var phaseI = Array.isArray(data.phase_amps) ? data.phase_amps : [];
      var phaseW = Array.isArray(data.phase_powers) ? data.phase_powers : [];
      var hasPhaseData = phaseI.length > 0;

      // Hide the per-phase box row entirely when no phase data, otherwise
      // we'd render `phases` boxes populated with 0 A alongside the
      // aggregate fallback and the two cards would double up.
      var fallbackBar = $("fuse-bar-fallback");
      if (fallbackBar) fallbackBar.style.display = hasPhaseData ? "none" : "block";
      fuseUse.style.display = hasPhaseData ? "none" : "block";
      if (fusePhases) fusePhases.style.display = hasPhaseData ? "" : "none";

      if (!hasPhaseData) {
        var totalDischarge = 0;
        if (data.bat_w < 0) totalDischarge = Math.abs(data.bat_w);
        var pvGen = Math.abs(data.pv_w);
        var throughput = Math.max(Math.abs(data.grid_w), pvGen + totalDischarge);
        var peakA = throughput / voltage / phases;
        fuseUse.textContent = peakA.toFixed(1) + " A";
        var totalFusePct = Math.min(100, (peakA / maxAmps) * 100);
        fuseFill.style.width = totalFusePct + "%";
        fuseFill.style.backgroundColor = fuseFillColor(totalFusePct);
        fuseFill.className = "fuse-fill";
      } else if (fusePhases) {
        // Per-phase boxes: one tile per configured phase, side-by-side.
        if (fusePhases.childElementCount !== phases) {
          fusePhases.innerHTML = "";
          for (var p = 0; p < phases; p++) {
            // Each grid column is a wrapper: the boxed fuse tile on
            // top, the signed-W readout BELOW the box (outside it),
            // smaller font, dimmed. Keeps the box clean and lets the
            // W label sit right under the bar without padding/border
            // around it.
            var col = document.createElement("div");
            col.className = "fuse-phase-col";

            var box = document.createElement("div");
            box.className = "fuse-phase-box";
            var lab = document.createElement("div");
            lab.className = "fuse-phase-label";
            lab.textContent = "L" + (p + 1);
            var v = document.createElement("div");
            v.className = "fuse-phase-val";
            v.textContent = "-- A";
            var bar = document.createElement("div");
            bar.className = "fuse-phase-bar";
            var fill = document.createElement("div");
            fill.className = "fuse-phase-fill";
            bar.appendChild(fill);
            box.appendChild(lab);
            box.appendChild(v);
            box.appendChild(bar);

            var vw = document.createElement("div");
            vw.className = "fuse-phase-w";
            vw.textContent = "-- W";

            col.appendChild(box);
            col.appendChild(vw);
            fusePhases.appendChild(col);
          }
        }
        var cols = fusePhases.querySelectorAll(".fuse-phase-col");
        for (var rb = 0; rb < cols.length; rb++) {
          var rawA = rb < phaseI.length ? phaseI[rb] : 0;
          var rawW = rb < phaseW.length ? phaseW[rb] : 0;
          var magA = Math.abs(rawA);
          var pct = Math.min(100, (magA / maxAmps) * 100);
          var bf = cols[rb].querySelector(".fuse-phase-fill");
          var bv = cols[rb].querySelector(".fuse-phase-val");
          var bvw = cols[rb].querySelector(".fuse-phase-w");
          bf.style.setProperty("--fill-pct", pct + "%");
          bf.style.backgroundColor = (rawA < -0.1) ? "" : fuseFillColor(pct);
          bf.className = "fuse-phase-fill" + (rawA < -0.1 ? " export" : "");
          // Display SIGNED current (operator-requested): the bar still
          // sizes by magnitude so the fuse-fraction is visually honest,
          // but the number shows direction so an exporting phase reads
          // "-7.3 A" rather than the same "7.3 A" as an importing one.
          var signedA = rawA;
          if (Math.abs(signedA) < 0.05) signedA = 0;
          bv.textContent = signedA.toFixed(1) + " A";
          if (bvw) {
            var sw = rawW;
            if (Math.abs(sw) < 1) sw = 0;
            bvw.textContent = formatPower(sw, "grid");
            bvw.classList.toggle("export", rawW < -1);
          }
        }
      }
    }

    // Status bar — driver health summary
    var sbDrivers = document.getElementById("sb-drivers");
    var sbVersion = document.getElementById("sb-version");
    if (sbDrivers && data.drivers) {
      var names = Object.keys(data.drivers);
      var parts = names.map(function (n) {
        var d = data.drivers[n];
        var dot = d.status === "ok" ? "\u25cf" : d.status === "degraded" ? "\u25cb" : "\u2715";
        var cls = d.status === "ok" ? "sb-ok" : d.status === "degraded" ? "sb-warn" : "sb-err";
        return '<span class="' + cls + '">' + dot + " " + escHtml(n) + "</span>";
      });
      sbDrivers.innerHTML = parts.join("  ");
    }
    if (sbVersion && data.version) {
      sbVersion.textContent = data.version;
    }

    // Dispatch targets — keyed by driver name so the driver card can show
    // its commanded target inline alongside the actual battery power.
    var dispatchByDriver = {};
    (data.dispatch || []).forEach(function (d) { dispatchByDriver[d.driver] = d; });

    // Drivers
    renderDrivers(data.drivers || {}, dispatchByDriver);
    if (window.FTWControlFeedback) {
      updateControlFeedback(data, true);
      clearTimeout(controlFeedbackExpiry);
      controlFeedbackExpiry = setTimeout(function () { updateControlFeedback(data, false); paintEnergyFlow(data, false); }, 15000);
    }

    // Dispatch
    renderDispatch(data.dispatch || []);

    // Chart push happens at the top of render() for resilience to DOM errors.
    // The rAF loop redraws ~30fps for the smooth flowing feel.
    // Timestamp is updated in fetchStatus (before render, so it's robust to render errors)
  }

  function pushChartData(data, targetsByDriver) {
    var t = (data.energy && data.energy.today) || {};
    var now = Date.now();
    // Dedupe via JS-side push timer ONLY — never compare against server timestamps
    // from chartHistory.timestamps because clock skew between RPi and browser
    // would silently block all pushes if server is even slightly ahead.
    if (lastPushAt > 0 && now - lastPushAt < 800) return;
    lastPushAt = now;

    chartHistory.grid.push(data.grid_w);
    chartHistory.pv.push(data.pv_w);
    chartHistory.load.push(data.load_w);
    chartHistory.timestamps.push(now);
    chartHistory.quality.push(data.history_quality || "complete");
    chartHistory.e_import.push(t.import_wh == null ? null : t.import_wh);
    chartHistory.e_export.push(t.export_wh == null ? null : t.export_wh);
    chartHistory.e_pv.push(t.pv_wh == null ? null : t.pv_wh);
    chartHistory.e_charged.push(t.bat_charged_wh == null ? null : t.bat_charged_wh);
    chartHistory.e_discharged.push(t.bat_discharged_wh == null ? null : t.bat_discharged_wh);
    chartHistory.e_load.push(t.load_wh == null ? null : t.load_wh);

    // Per-battery-driver push. Any driver in data.drivers that exposes
    // bat_w is considered battery-capable and gets its own chart series.
    var drivers = data.drivers || {};
    var seenBatteries = {};
    var seenEVs = {};
    Object.keys(drivers).forEach(function (name) {
      var d = drivers[name] || {};
      if (Object.prototype.hasOwnProperty.call(d, "bat_w")) {
        seenBatteries[name] = true;
        var bslot = ensureBatteryDriver(name);
        bslot.bat.push(d.status === "offline" || d.bat_w == null ? null : d.bat_w);
        bslot.target.push((targetsByDriver && targetsByDriver[name]) || 0);
      }
      if (Object.prototype.hasOwnProperty.call(d, "ev_w")) {
        seenEVs[name] = true;
        var eslot = ensureEVDriver(name);
        eslot.ev.push(d.status === "offline" || d.ev_w == null ? null : d.ev_w);
      }
    });
    // Preserve alignment while leaving a gap for an unavailable device.
    Object.keys(chartBatteries).forEach(function (name) {
      if (seenBatteries[name]) return;
      var slot = chartBatteries[name];
      slot.bat.push(null);
      slot.target.push(null);
    });
    Object.keys(chartEVs).forEach(function (name) {
      if (seenEVs[name]) return;
      chartEVs[name].ev.push(null);
    });

    if (chartHistory.grid.length > CHART_POINTS) {
      Object.keys(chartHistory).forEach(function(k) { chartHistory[k].shift(); });
      Object.keys(chartBatteries).forEach(function (name) {
        var slot = chartBatteries[name];
        slot.bat.shift();
        slot.target.shift();
      });
      Object.keys(chartEVs).forEach(function (name) {
        chartEVs[name].ev.shift();
      });
    }
    lastDataTs = now;
    // Fire a discrete pulse for this new data point — heartbeat feel
    lastFlashAt = now;
  }

  function renderChart() {
    var canvas = document.getElementById("power-chart");
    if (!canvas) return;
    var ctx = canvas.getContext("2d");
    var dpr = window.devicePixelRatio || 1;
    var w = canvas.parentElement.clientWidth - 32;
    var h = 300;
    // Small-screen sizing for canvas-rendered axes + the NOW marker.
    // Canvas text doesn't honour CSS @media queries, so we branch in
    // JS — same threshold as ftw-price-chart (600 px) for consistency.
    // Fonts scale ~50 % up; the now-line stroke doubles. The values
    // below are read by every ctx.font / ctx.lineWidth assignment in
    // this function via the chartFont* / chartLine* variables.
    var smallScreen = window.matchMedia &&
      window.matchMedia("(max-width: 600px)").matches;
    var chartFontAxis     = smallScreen ? "16px monospace" : "11px monospace";
    var chartFontWaiting  = smallScreen ? "18px monospace" : "12px monospace";
    var chartFontTooltip  = smallScreen ? "14px monospace" : "10px monospace";
    var chartFontTooltipS = smallScreen ? "13px monospace" : "9px monospace";
    var chartNowStrokeW   = smallScreen ? 2 : 1;
    var chartFontSides    = smallScreen ? "11px monospace" : "10px monospace";
    if (canvas.width !== w * dpr || canvas.height !== h * dpr) {
      canvas.width = w * dpr;
      canvas.height = h * dpr;
      canvas.style.width = w + "px";
      canvas.style.height = h + "px";
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    }

    var C = chartColors(); // theme-aware chrome colors, re-read each draw

    var pad = { top: 20, right: 10, bottom: 25, left: 55 };
    var plotW = w - pad.left - pad.right;
    var plotH = h - pad.top - pad.bottom;

    var windowMs = CHART_RANGE_MS[chartRange] || CHART_RANGE_MS["5m"];
    var now = Date.now();
    var windowStart = now - windowMs;
    var qualityNote = document.getElementById("chart-history-quality");
    if (qualityNote) {
      var qualities = chartHistory.quality.filter(function (_,i) { return chartHistory.timestamps[i] >= windowStart; });
      var mismatch = qualities.indexOf("balance_mismatch") >= 0;
      var partial = mismatch || qualities.indexOf("incomplete") >= 0;
      qualityNote.hidden = !partial;
      qualityNote.textContent = mismatch ? "Measurements do not balance. Home use is unknown for those samples." : "Some measurements are missing.";
    }
    // Forward-looking forecast: at least 15 minutes so the transition
    // from actual→predicted is smooth. For longer ranges, use half the
    // past window. Keeps the live trace dominant on wide views while
    // giving short views enough runway to show the spline curve.
    var futureMs = Math.max(15 * 60 * 1000, windowMs / 2);
    var windowEnd = now + futureMs;
    var totalMs = windowEnd - windowStart;

    // Build series based on view
    var series;
    var chartSmoothMs = CHART_SMOOTH_MS[chartRange] || 0;
    var smoothedPVSeries = null;
    var smoothedLoadSeries = null;
    if (chartView === "energy") {
      function toKwh(arr) { return arr.map(function(x){ return x == null ? null : x / 1000; }); }
      series = [
        { data: toKwh(chartHistory.e_import),     color: C.grid,   width: 2, dash: [], name: "Import",     fill: true },
        // One pink both ways: export is told apart by its dash, not a hue.
        { data: toKwh(chartHistory.e_export),     color: C.grid,   width: 2, dash: [6, 4], name: "Export", fill: false },
        { data: toKwh(chartHistory.e_pv),         color: C.solar,  width: 2, dash: [], name: "PV",         fill: true },
        { data: toKwh(chartHistory.e_charged),    color: C.stores, width: 2, dash: [], name: "Charged",    fill: false },
        { data: toKwh(chartHistory.e_discharged), color: C.gives,  width: 2, dash: [], name: "Discharged", fill: false },
        { data: toKwh(chartHistory.e_load),       color: C.load, width: 2, dash: [], name: "Load",       fill: false },
      ];
    } else {
      var smoothedGridSeries = smoothSeriesForChart(chartHistory.grid, chartHistory.timestamps, chartSmoothMs);
      smoothedPVSeries = smoothSeriesForChart(chartHistory.pv, chartHistory.timestamps, chartSmoothMs);
      smoothedLoadSeries = smoothSeriesForChart(chartHistory.load, chartHistory.timestamps, chartSmoothMs);
      series = [
        { data: smoothedGridSeries, color: C.grid,  width: 2,   dash: [], name: "Grid", fill: true,  toggle: "grid" },
        { data: smoothedPVSeries,   color: C.solar, width: 2,   dash: [], name: "PV",   fill: true,  toggle: "pv" },
        { data: smoothedLoadSeries, color: C.load, width: 1.5, dash: [], name: "Load", fill: false, toggle: "load" },
      ];
      // Append one actual/target pair per discovered battery driver.
      // Stable order so chart colors don't jump as the driver set grows.
      Object.keys(chartBatteries).sort().forEach(function (name) {
        var slot = chartBatteries[name];
        var color = batteryColor(name);
        var toggle = "bat:" + name;
        var label = batteryLabel(name);
        series.push({ data: smoothSeriesForChart(slot.bat, chartHistory.timestamps, chartSmoothMs), color: color, width: 2, dash: [], name: label, fill: false, toggle: toggle });
        series.push({ data: slot.target, color: color, width: 1.5, dash: [6, 4], name: label + " tgt", fill: false, toggle: toggle });
      });
      // Append one line per EV charger. EV power is always ≥ 0 (pure
      // consumer — never exports), so a single actual-value line is
      // enough. No target dashed line like batteries have, because the
      // charger's "command" is just a current setpoint the driver sends
      // to the wallbox, not a separate power target worth charting.
      Object.keys(chartEVs).sort().forEach(function (name) {
        var slot = chartEVs[name];
        var color = evColor(name);
        var toggle = "ev:" + name;
        var label = evLabel(name);
        series.push({ data: smoothSeriesForChart(slot.ev, chartHistory.timestamps, chartSmoothMs), color: color, width: 2, dash: [], name: label, fill: false, toggle: toggle });
      });
      // Respect click-to-hide from legend.
      series = series.filter(function (s) { return !legendHidden[s.toggle]; });
    }

    // Y range only across points within the visible time window
    var visibleVals = [];
    for (var k = 0; k < chartHistory.timestamps.length; k++) {
      if (chartHistory.timestamps[k] >= windowStart) {
        for (var s = 0; s < series.length; s++) {
          if (series[s].data[k] != null) visibleVals.push(series[s].data[k]);
        }
      }
    }
    // Forecast values are intentionally NOT included in the y-range.
    // Including them made the live segment feel cramped whenever a
    // future slot predicted extreme power. Instead, forecasts are
    // clipped to the actual-data plot rect (see ctx.clip above).
    if (visibleVals.length === 0) {
      // Empty state — draw axes + "waiting for data" hint
      ctx.clearRect(0, 0, w, h);
      ctx.fillStyle = C.muted;
      ctx.font = chartFontWaiting;
      ctx.textAlign = "center";
      ctx.fillText("waiting for data...", w / 2, h / 2);
      ctx.textAlign = "left";
      return;
    }
    var yMin = Math.min(0, Math.min.apply(null, visibleVals));
    var yMax = Math.max(100, Math.max.apply(null, visibleVals));
    var yRange = yMax - yMin || 1;
    yMin -= yRange * 0.1;
    yMax += yRange * 0.1;
    yRange = yMax - yMin;

    // Smooth y-range transitions to avoid jarring re-scales
    if (chartLayout && chartLayout.yMin != null) {
      var lerp = 0.18; // tighter = snappier; looser = smoother
      yMin = chartLayout.yMin + (yMin - chartLayout.yMin) * lerp;
      yMax = chartLayout.yMax + (yMax - chartLayout.yMax) * lerp;
      yRange = yMax - yMin;
    }

    // Snap axis to "nice" round numbers so gridlines carry readable
    // labels ("0 W", "1.0 kW") instead of the raw fractional tick value
    // that the lerp produces mid-animation ("6 W", "1.04 kW").
    var nice = niceAxis(yMin, yMax, 5);
    yMin = nice.min; yMax = nice.max; yRange = yMax - yMin;
    var yStep = nice.step;

    ctx.clearRect(0, 0, w, h);

    // Clip to plot area so flowing lines don't draw over the y-axis labels
    ctx.save();
    ctx.beginPath();
    ctx.rect(pad.left, pad.top, plotW, plotH);
    ctx.clip();

    // Shaded band behind the forecast (future) portion of the chart so
    // it's immediately obvious what's measured vs predicted.
    var xNowShade = pad.left + plotW * (now - windowStart) / totalMs;
    if (xNowShade < pad.left + plotW) {
      ctx.fillStyle = hexAlpha(C.text, 0.04); // a trace of ink
      ctx.fillRect(xNowShade, pad.top, pad.left + plotW - xNowShade, plotH);
    }

    // Grid lines (drawn inside clip so they only appear in the plot area).
    // Walk yMin..yMax in yStep increments so every line lands on a round
    // number — that's what lets the y-axis labels stay readable.
    ctx.strokeStyle = C.line;
    ctx.lineWidth = 0.5;
    ctx.font = chartFontAxis;
    var steps = Math.round(yRange / yStep);
    for (var i = 0; i <= steps; i++) {
      var y = pad.top + plotH - (plotH * i / steps);
      ctx.beginPath();
      ctx.moveTo(pad.left, y);
      ctx.lineTo(w - pad.right, y);
      ctx.stroke();
    }

    // Zero line
    if (yMin < 0 && yMax > 0) {
      var zeroY = pad.top + plotH * (1 - (0 - yMin) / yRange);
      ctx.strokeStyle = C.muted;
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      ctx.moveTo(pad.left, zeroY);
      ctx.lineTo(w - pad.right, zeroY);
      ctx.stroke();
      ctx.setLineDash([]);
    }

    // Map ts → x. Spans the whole chart including the future segment.
    function tsToX(ts) {
      return pad.left + plotW * (ts - windowStart) / totalMs;
    }
    function valToY(v) {
      return pad.top + plotH * (1 - (v - yMin) / yRange);
    }

    // Collect latest-point coordinates per series so we can draw the live
    // pulses OUTSIDE the clip rect (otherwise they get cut off at the right edge)
    var liveTips = [];

    // Draw each series. Fill area under prominent ones with subtle gradient.
    series.forEach(function (sr) {
      if (sr.data.length < 2 || chartHistory.timestamps.length < 2) return;

      var segments = [], pts = [];
      for (var j = 0; j < sr.data.length; j++) {
        var ts = chartHistory.timestamps[j];
        if (sr.data[j] == null) { if (pts.length) segments.push(pts); pts = []; continue; }
        pts.push({ x: tsToX(ts), y: valToY(sr.data[j]) });
      }
      if (pts.length) segments.push(pts);
      segments.forEach(function (pts) {
      if (pts.length < 2) return;

      if (sr.fill) {
        var grad = ctx.createLinearGradient(0, pad.top, 0, pad.top + plotH);
        grad.addColorStop(0, hexAlpha(sr.color, 0.22));
        grad.addColorStop(1, hexAlpha(sr.color, 0.0));
        ctx.fillStyle = grad;
        ctx.beginPath();
        ctx.moveTo(pts[0].x, pad.top + plotH);
        for (var p = 0; p < pts.length; p++) ctx.lineTo(pts[p].x, pts[p].y);
        ctx.lineTo(pts[pts.length - 1].x, pad.top + plotH);
        ctx.closePath();
        ctx.fill();
      }

      ctx.strokeStyle = sr.color;
      ctx.lineWidth = sr.width;
      ctx.lineJoin = "round";
      // butt caps on dashed lines so each dash renders crisp; round caps
      // fill the gap between dashes and look like a solid line.
      ctx.lineCap = (sr.dash && sr.dash.length) ? "butt" : "round";
      ctx.setLineDash(sr.dash || []);
      ctx.beginPath();
      ctx.moveTo(pts[0].x, pts[0].y);
      for (var p2 = 1; p2 < pts.length; p2++) ctx.lineTo(pts[p2].x, pts[p2].y);
      ctx.stroke();
      ctx.setLineDash([]);

      });
      // Only the current sample may pulse. Earlier segments remain still.
      if (sr.width >= 2 && pts.length && sr.data.length === chartHistory.timestamps.length) {
        liveTips.push({ x: pts[pts.length - 1].x, y: pts[pts.length - 1].y, color: sr.color });
      }
    });

    // ---- Forward-looking forecast (dashed lines from plan) ----
    // Simple linear segments through slot midpoints. Anchored at the
    // current actual value so the transition is continuous.
    if (chartView === "power" && chartPlan && chartPlan.actions) {
      var lastIdx = chartHistory.timestamps.length - 1;
      var lastActualPV = lastIdx >= 0 && smoothedPVSeries ? smoothedPVSeries[lastIdx] : null;
      var lastActualLoad = lastIdx >= 0 && smoothedLoadSeries ? smoothedLoadSeries[lastIdx] : null;

      var drawForecast = function (field, color, lastActual) {
        var pts = [];
        if (lastActual != null) {
          pts.push({ x: tsToX(now), y: valToY(lastActual) });
        }
        for (var i = 0; i < chartPlan.actions.length; i++) {
          var a = chartPlan.actions[i];
          var aEnd = a.slot_start_ms + a.slot_len_min * 60000;
          if (aEnd < now) continue;
          if (a.slot_start_ms > windowEnd) break;
          var midMs = (a.slot_start_ms + aEnd) / 2;
          if (midMs < now) midMs = (now + aEnd) / 2;
          pts.push({ x: tsToX(midMs), y: valToY(a[field]) });
        }
        if (pts.length < 2) return;
        ctx.strokeStyle = color;
        ctx.lineWidth = 2;
        ctx.setLineDash([6, 4]);
        ctx.beginPath();
        ctx.moveTo(pts[0].x, pts[0].y);
        for (var j = 1; j < pts.length; j++) ctx.lineTo(pts[j].x, pts[j].y);
        ctx.stroke();
        ctx.setLineDash([]);
      };
      // A forecast is a plan's mark: its hue, weaker than live.
      if (!legendHidden.pv_fc)   drawForecast("pv_w",   hexAlpha(C.solar, 0.75), lastActualPV);
      if (!legendHidden.load_fc) drawForecast("load_w", hexAlpha(C.load, 0.75), lastActualLoad);
    }

    // ---- Now-line separator (between past actuals and future forecast) ----
    var xNow = tsToX(now);
    ctx.strokeStyle = hexAlpha(C.text, 0.75);
    ctx.lineWidth = 1.2;
    ctx.setLineDash([4, 4]);
    ctx.beginPath();
    ctx.moveTo(xNow, pad.top);
    ctx.lineTo(xNow, pad.top + plotH);
    ctx.stroke();
    ctx.setLineDash([]);
    // No in-canvas "now" / "predicted →" labels — the shaded band +
    // dashed vertical divider already communicate the boundary,
    // and the "now" text on the x-axis keeps the anchor obvious.

    ctx.restore();

    // ---- Live pulses (drawn outside clip so they're never cut off) ----
    // ONE discrete ripple per new data point — no continuous breathing.
    // Each new push (lastFlashAt) triggers an 800ms expanding ring + flash.
    var FLASH_MS = 800;
    var sinceFlash = lastFlashAt > 0 ? (now - lastFlashAt) : Infinity;
    var flashActive = sinceFlash < FLASH_MS;
    var flashProgress = flashActive ? (sinceFlash / FLASH_MS) : 1; // 0..1
    var rippleR = 5 + flashProgress * 32;
    var rippleAlpha = flashActive ? (1 - flashProgress) * 0.85 : 0;
    // Brief brightness boost on the dot itself for the first 200ms
    var dotBoost = sinceFlash < 200 ? (1 - sinceFlash / 200) : 0;

    liveTips.forEach(function (tip) {
      // Static halo — soft, always visible (NOT breathing)
      ctx.fillStyle = tip.color;
      ctx.globalAlpha = 0.18;
      ctx.beginPath();
      ctx.arc(tip.x, tip.y, 7, 0, Math.PI * 2);
      ctx.fill();

      // Solid core dot
      ctx.globalAlpha = 1;
      ctx.beginPath();
      ctx.arc(tip.x, tip.y, 3 + dotBoost * 1.5, 0, Math.PI * 2);
      ctx.fill();

      // White center for crispness
      ctx.fillStyle = "#fff";
      ctx.globalAlpha = 0.7 + dotBoost * 0.3;
      ctx.beginPath();
      ctx.arc(tip.x, tip.y, 1.2 + dotBoost, 0, Math.PI * 2);
      ctx.fill();

      // Ripple — fires once per new data point, expands and fades
      if (flashActive) {
        ctx.strokeStyle = tip.color;
        ctx.globalAlpha = rippleAlpha;
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.arc(tip.x, tip.y, rippleR, 0, Math.PI * 2);
        ctx.stroke();
      }
    });
    ctx.globalAlpha = 1;

    // Subtle vertical "now" line — anchor point so the eye knows
    // where present is. Stroke width bumps on small screens so the
    // marker stays visible alongside the larger axis labels.
    var nowX = pad.left + plotW;
    ctx.strokeStyle = C.line;
    ctx.lineWidth = chartNowStrokeW;
    ctx.beginPath();
    ctx.moveTo(nowX, pad.top);
    ctx.lineTo(nowX, pad.top + plotH);
    ctx.stroke();

    // Y-axis labels (outside clip so they're fully visible)
    ctx.fillStyle = C.dim;
    ctx.font = chartFontAxis;
    for (var i2 = 0; i2 <= steps; i2++) {
      var yVal = yMin + (yRange * i2 / steps);
      var ly = pad.top + plotH - (plotH * i2 / steps);
      // Today's totals never go below zero; that strip is only headroom.
      if (chartView === "energy" && yVal < 0) continue;
      ctx.fillText(chartView === "energy" ? yVal.toFixed(1) + " kWh" : formatW(yVal), 2, ly + 4);
    }
    // The labels are sizes; these words say what sits on each side of zero.
    if (chartView !== "energy" && yMin < 0 && yMax > 0) {
      var zeroLabelY = pad.top + plotH * (1 - (0 - yMin) / yRange);
      ctx.font = chartFontSides;
      powerWords().drawSides(ctx, pad.left + 6, zeroLabelY, powerWords().SIDES.live, C.dim, C.surface);
      ctx.font = chartFontAxis;
    }

    // Time labels
    ctx.fillStyle = C.muted;
    ctx.fillText(chartRange + " ago", pad.left, h - 5);
    ctx.textAlign = "right";
    ctx.fillText("now", w - pad.right, h - 5);
    ctx.textAlign = "left";

    // Live freshness indicator — top-right corner of plot area
    if (lastDataTs > 0) {
      var ageMs = now - lastDataTs;
      var ageStr;
      if (ageMs < 5000) ageStr = "live";
      else if (ageMs < 60_000) ageStr = Math.round(ageMs / 1000) + "s ago";
      else ageStr = Math.round(ageMs / 60_000) + "m ago";
      var fresh = ageMs < 5000;
      // Dot flashes briefly when fresh data lands (discrete, not breathing)
      var dotFlash = sinceFlash < 400 ? (1 - sinceFlash / 400) : 0;
      // Live is a state; a reading that has gone quiet falls to ink2.
      ctx.fillStyle = fresh ? C.live : C.dim;
      ctx.globalAlpha = 0.35 + dotFlash * 0.5;
      ctx.beginPath();
      ctx.arc(w - pad.right - 78, pad.top + 4, 3.5 + dotFlash * 3, 0, Math.PI * 2);
      ctx.fill();
      ctx.globalAlpha = 1;
      ctx.beginPath();
      ctx.arc(w - pad.right - 78, pad.top + 4, 2.5, 0, Math.PI * 2);
      ctx.fill();
      ctx.font = chartFontTooltip;
      ctx.fillStyle = C.dim;
      ctx.fillText(ageStr, w - pad.right - 70, pad.top + 8);
    }

    // Store layout for hover tooltip + animation loop
    chartLayout = {
      pad: pad, plotW: plotW, plotH: plotH, w: w, h: h,
      yMin: yMin, yMax: yMax, yRange: yRange,
      windowStart: windowStart, windowMs: windowMs,
      windowEnd: windowEnd, totalMs: totalMs, now: now,
      plan: chartPlan,
      series: series,
      pointCount: chartHistory.timestamps.length,
      fontTooltip: chartFontTooltip,
      fontTooltipS: chartFontTooltipS
    };

    if (hoverIndex >= 0 && hoverIndex < chartLayout.pointCount) {
      drawHoverOverlay(ctx);
    } else if (hoverForecast) {
      drawForecastHoverOverlay(ctx);
    }
  }

  // "#rrggbb" or a resolved "rgb(r, g, b)" → "rgba(r,g,b,a)"
  function hexAlpha(hex, alpha) {
    var rgb = /^rgba?\((\d+),\s*(\d+),\s*(\d+)/.exec(hex);
    if (rgb) return "rgba(" + rgb[1] + "," + rgb[2] + "," + rgb[3] + "," + alpha + ")";
    var h = hex.replace("#", "");
    if (h.length === 3) h = h[0]+h[0]+h[1]+h[1]+h[2]+h[2];
    var r = parseInt(h.substr(0,2), 16);
    var g = parseInt(h.substr(2,2), 16);
    var b = parseInt(h.substr(4,2), 16);
    return "rgba(" + r + "," + g + "," + b + "," + alpha + ")";
  }

  // Resolve a CSS custom property to a concrete color string for <canvas>,
  // which can't read var(). Re-read per draw so the charts follow the active
  // theme (html[data-theme]) without needing an explicit redraw on toggle —
  // a hidden probe element inherits :root, and getComputedStyle resolves the
  // var() + oklch token to a value canvas can paint.
  var _colorProbe = null;
  function cssColor(name, fallback) {
    if (!_colorProbe) {
      _colorProbe = document.createElement("span");
      _colorProbe.style.cssText = "position:absolute;visibility:hidden;pointer-events:none";
      document.body.appendChild(_colorProbe);
    }
    _colorProbe.style.color = "var(" + name + ", " + (fallback || "#888") + ")";
    return getComputedStyle(_colorProbe).color || fallback || "#888";
  }
  // Theme-aware chart colours: chrome, and the energy and state roles the
  // series draw in. Cached so the animation loop doesn't getComputedStyle
  // every frame — only recomputed when the active theme actually changes.
  var _chartColors = null, _chartColorsTheme = null;
  function chartColors() {
    var theme = document.documentElement.getAttribute("data-theme") || "";
    if (_chartColors && _chartColorsTheme === theme) return _chartColors;
    _chartColorsTheme = theme;
    _chartColors = {
      text:    cssColor("--fg", "#eef3ff"),
      dim:     cssColor("--fg-dim", "#9aa5b8"),
      muted:   cssColor("--fg-muted", "#727d90"),
      line:    cssColor("--line", "#1b2433"),
      surface: cssColor("--ink-raised", "#0b111c"),
      accent:  cssColor("--accent-e", "#eef3ff"),
      load:    cssColor("--white-s", "#eef3ff"),
      solar:   cssColor("--amber", "#ffe14d"),
      stores:  cssColor("--cyan", "#18d9ff"),
      gives:   cssColor("--energy-gives", "#ffb000"),
      grid:    cssColor("--red-e", "#ff5fa8"),
      car:     cssColor("--violet", "#b69cff"),
      live:    cssColor("--live", "#83f52c"),
    };
    return _chartColors;
  }

  function drawHoverOverlay(ctx) {
    if (!chartLayout) return;
    var C = chartColors();
    var l = chartLayout;
    var i = hoverIndex;
    var fontTooltip = l.fontTooltip || "10px monospace";
    var fontTooltipS = l.fontTooltipS || "9px monospace";
    // Map by timestamp (matches the time-anchored line drawing)
    var ts = chartHistory.timestamps[i];
    if (ts == null) return;
    var x = l.pad.left + l.plotW * (ts - l.windowStart) / l.totalMs;

    // Vertical line
    ctx.strokeStyle = C.muted;
    ctx.lineWidth = 1;
    ctx.setLineDash([2, 2]);
    ctx.beginPath();
    ctx.moveTo(x, l.pad.top);
    ctx.lineTo(x, l.pad.top + l.plotH);
    ctx.stroke();
    ctx.setLineDash([]);

    // Dots on each series at this x
    l.series.forEach(function (s) {
      if (i >= s.data.length) return;
      var y = l.pad.top + l.plotH * (1 - (s.data[i] - l.yMin) / l.yRange);
      ctx.fillStyle = s.color;
      ctx.beginPath();
      ctx.arc(x, y, 3, 0, Math.PI * 2);
      ctx.fill();
    });

    // Tooltip box — labels match current view
    var labels = chartView === "energy" ? [
      { name: "Import",     data: chartHistory.e_import,     color: C.grid },
      { name: "Export",     data: chartHistory.e_export,     color: C.grid, dash: true },
      { name: "PV",         data: chartHistory.e_pv,         color: C.solar },
      { name: "Charged",    data: chartHistory.e_charged,    color: C.stores },
      { name: "Discharged", data: chartHistory.e_discharged, color: C.gives },
      { name: "Load",       data: chartHistory.e_load,       color: C.load },
    ] : (function () {
      var rows = [
        { name: "Grid", data: chartHistory.grid, color: C.grid },
        { name: "PV",   data: chartHistory.pv,   color: C.solar },
        { name: "Load", data: chartHistory.load, color: C.load },
      ];
      // Battery rows render their target inline as "actual W (→ target W)"
      // so it's visually obvious the two numbers are the same metric — one
      // measured, one commanded. See value formatter below.
      Object.keys(chartBatteries).sort().forEach(function (name) {
        var slot = chartBatteries[name];
        rows.push({ name: batteryLabel(name), data: slot.bat, color: batteryColor(name), target: slot.target });
      });
      Object.keys(chartEVs).sort().forEach(function (name) {
        var slot = chartEVs[name];
        rows.push({ name: evLabel(name), data: slot.ev, color: evColor(name) });
      });
      return rows;
    })();

    var ts = chartHistory.timestamps[i] || 0;
    var timeStr = ts > 0 ? new Date(ts).toLocaleTimeString() : "";
    var lineHeight = 16;
    // Wide enough for the longest row: name, value and target.
    var boxW = 200;
    if (chartView !== "energy") {
      labels.forEach(function (lab) {
        if (i >= lab.data.length) return;
        var t = tooltipPowerText(lab, i);
        ctx.font = fontTooltip;
        var need = 30 + ctx.measureText(lab.name).width + ctx.measureText(t.actual).width;
        ctx.font = fontTooltipS;
        if (t.target) need += 8 + ctx.measureText(t.target).width;
        boxW = Math.max(boxW, Math.ceil(need));
      });
    }
    var boxH = (labels.length + 1) * lineHeight + 10;

    // Position tooltip (avoid going off-screen)
    var boxX = x + 10;
    if (boxX + boxW > l.w - 5) boxX = x - boxW - 10;
    var boxY = l.pad.top + 5;

    ctx.fillStyle = C.surface;
    ctx.strokeStyle = C.line;
    ctx.lineWidth = 1;
    ctx.fillRect(boxX, boxY, boxW, boxH);
    ctx.strokeRect(boxX, boxY, boxW, boxH);

    ctx.font = fontTooltip;
    ctx.fillStyle = C.dim;
    ctx.fillText(timeStr, boxX + 6, boxY + lineHeight - 2);

    labels.forEach(function (lab, idx) {
      if (i >= lab.data.length) return;
      var y = boxY + (idx + 2) * lineHeight - 4;
      if (lab.dash) {
        // A dashed series gets a dashed mark, as in the legend.
        ctx.strokeStyle = lab.color;
        ctx.lineWidth = 2;
        ctx.setLineDash([3, 2]);
        ctx.beginPath();
        ctx.moveTo(boxX + 6, y - 4);
        ctx.lineTo(boxX + 14, y - 4);
        ctx.stroke();
        ctx.setLineDash([]);
      } else {
        ctx.fillStyle = lab.color;
        ctx.fillRect(boxX + 6, y - 8, 8, 8);
      }
      ctx.fillStyle = lab.dim ? C.muted : C.text;
      ctx.fillText(lab.name, boxX + 18, y);
      ctx.textAlign = "right";
      if (chartView === "energy") {
        ctx.fillStyle = C.text;
        ctx.fillText(lab.data[i].toFixed(2) + " kWh", boxX + boxW - 6, y);
      } else {
        var text = tooltipPowerText(lab, i);
        ctx.fillStyle = C.text;
        ctx.fillText(text.actual, boxX + boxW - 6, y);
        // Inline target as dim "→ 674 W discharge" so user sees commanded vs
        // actual in one glance.
        if (text.target) {
          var actualW = ctx.measureText(text.actual).width;
          ctx.fillStyle = C.dim;
          ctx.font = fontTooltipS;
          ctx.fillText(text.target, boxX + boxW - 10 - actualW, y);
          ctx.font = fontTooltip;
        }
      }
      ctx.textAlign = "left";
    });
  }

  function drawForecastHoverOverlay(ctx) {
    if (!chartLayout || !hoverForecast) return;
    var C = chartColors();
    var l = chartLayout;
    var a = hoverForecast.action;
    var ts = hoverForecast.ts;
    var fontTooltip = l.fontTooltip || "10px monospace";
    var x = l.pad.left + l.plotW * (ts - l.windowStart) / l.totalMs;

    // Vertical line
    ctx.strokeStyle = hexAlpha(C.text, 0.4);
    ctx.lineWidth = 1;
    ctx.setLineDash([2, 2]);
    ctx.beginPath();
    ctx.moveTo(x, l.pad.top);
    ctx.lineTo(x, l.pad.top + l.plotH);
    ctx.stroke();
    ctx.setLineDash([]);

    // Tooltip box for forecast values
    var labels = [
      { name: "PV pred",   val: -a.pv_w,  color: C.solar },
      { name: "Load pred", val: a.load_w, color: C.load },
      { name: "Battery",   val: a.battery_w, color: a.battery_w < 0 ? C.gives : C.stores, showSign: true },
      { name: "Grid",      val: a.grid_w,    color: C.grid, showSign: true },
      { name: "SoC",       val: a.soc != null ? Math.round(a.soc * 100) + "%" : "—", color: C.stores, literal: true },
      { name: "Price",     val: fmtPricePerKwh(a.price_ore), color: hexAlpha(C.text, 0.5), literal: true },
    ];

    var lineHeight = 16;
    var boxW = 200;
    var boxH = (labels.length + 2) * lineHeight + 14;
    var boxX = x + 10;
    if (boxX + boxW > l.w - 5) boxX = x - boxW - 10;
    var boxY = l.pad.top + 5;

    ctx.fillStyle = C.surface;
    ctx.strokeStyle = C.accent;
    ctx.lineWidth = 1;
    ctx.fillRect(boxX, boxY, boxW, boxH);
    ctx.strokeRect(boxX, boxY, boxW, boxH);

    ctx.font = fontTooltip;
    var d = new Date(ts);
    var hh = d.getHours().toString().padStart(2, "0") + ":" + d.getMinutes().toString().padStart(2, "0");
    ctx.fillStyle = C.accent;
    ctx.fillText(hh + "  predicted", boxX + 6, boxY + lineHeight - 2);

    labels.forEach(function (lab, idx) {
      var y = boxY + (idx + 2) * lineHeight - 4;
      ctx.fillStyle = lab.color;
      ctx.fillRect(boxX + 6, y - 8, 8, 8);
      ctx.fillStyle = C.text;
      ctx.fillText(lab.name, boxX + 18, y);
      ctx.fillStyle = C.text;
      ctx.textAlign = "right";
      ctx.fillText(forecastRowText(lab), boxX + boxW - 6, y);
      ctx.textAlign = "left";
    });

    if (a.reason) {
      var ry = boxY + (labels.length + 2) * lineHeight + 2;
      ctx.fillStyle = C.dim;
      ctx.font = "italic 10px monospace";
      // Truncate if too long for box
      var reason = a.reason.length > 28 ? a.reason.substring(0, 27) + "…" : a.reason;
      ctx.fillText(reason, boxX + 6, ry);
    }
  }

  function driverLifecycleCall(name, action) {
    // CONTROL write — strict (FIX-B): driver enable/disable/restart/diagnose.
    return apiFetch("/api/drivers/" + encodeURIComponent(name) + "/" + action, { method: "POST" })
      .then(function (res) {
        if (!res.ok) return res.text().then(function (t) { throw new Error(t || ("HTTP " + res.status)); });
        return res.json();
      });
  }

  function parseResponseError(res) {
    return res.text().then(function (t) {
      if (!t) return "HTTP " + res.status;
      try {
        var j = JSON.parse(t);
        return j && j.error ? j.error : t;
      } catch (e) {
        return t;
      }
    });
  }

  // v2xCommand sends force_off_grid only when the operator confirmed a
  // forced charge off the grid (offGridForceConfirmed).
  function v2xCommand(driver, powerW, forceOffGrid) {
    var body = {
      action: powerW === 0 ? "v2x_stop" : "v2x_set_power",
      driver: driver,
      power_w: powerW,
    };
    if (forceOffGrid) body.force_off_grid = true;
    return apiFetch("/api/v2x/command", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    }).then(function (res) {
      if (!res.ok) {
        return parseResponseError(res).then(function (msg) { throw new Error(msg); });
      }
      return res.json();
    });
  }

  function renderDriverActions(name, d) {
    // Buttons per driver: Restart (if running), Disable (if running),
    // Enable (if disabled). Small, unobtrusive; rely on the existing
    // .btn-send style from index.html.
    var isDisabled = d.disabled === true || d.status === "disabled";
    var actions = '<div class="driver-actions" style="margin-top:6px;display:flex;gap:6px;flex-wrap:wrap">';
    actions += '<button class="btn-send" data-drv-action="diagnose" data-drv="' + escHtml(name) + '">Diagnose</button>';
    if (isDisabled) {
      actions += '<button class="btn-send" data-drv-action="enable" data-drv="' + escHtml(name) + '">Enable</button>';
    } else {
      actions += '<button class="btn-send" data-drv-action="restart" data-drv="' + escHtml(name) + '">Restart</button>';
      actions += '<button class="btn-send" data-drv-action="disable" data-drv="' + escHtml(name) + '" style="opacity:0.75">Disable</button>';
    }
    actions += "</div>";
    return actions;
  }

  function formatOptionalW(w) {
    return w == null ? "—" : formatW(w);
  }

  // offGridForceConfirmed asks before a charge is forced off the grid (the
  // V2X panel and the EV Charge now button). The text lives in offgrid.js.
  function offGridForceConfirmed(name, power) {
    var text = window.ftwOffGridForceConfirm ? window.ftwOffGridForceConfirm(name, power) : "";
    return !!text && window.confirm(text);
  }

  // ---------------------------------------------------------------------
  // V2X manual-command surface. Dashboard driver cards are rendered here
  // rather than in a framework so the static UI keeps working without a
  // build step.
  // ---------------------------------------------------------------------
  function renderV2XControls(name, d) {
    var isLive = d.status === "ok";
    var chargeMax = d.v2x_charge_power_max_w || d.v2x_rated_power_w || 50000;
    var dischargeMax = d.v2x_discharge_power_max_w || d.v2x_rated_power_w || 50000;
    var maxW = Math.max(1, Math.min(50000, Math.max(chargeMax, dischargeMax)));
    var suggested = Math.min(3000, maxW);
    var disabled = isLive ? "" : " disabled";
    // Mono eyebrow + caption flags that this manual surface bypasses the
    // dispatch policy envelope.
    var note = '' +
      '<div class="v2x-experimental-note" style="margin-top:8px">' +
      '  <span style="font-family:var(--mono);font-size:10px;letter-spacing:0.18em;text-transform:uppercase;color:var(--accent-e)">Experimentell</span>' +
      '  <span style="display:block;font-family:var(--mono);font-size:10px;color:var(--fg-dim);margin-top:2px">manuell styrning utan säkerhetsenvelope</span>' +
      '</div>';
    return '' +
      '<div class="v2x-control-panel" data-v2x-driver="' + escHtml(name) + '">' +
      '  <label class="v2x-power-label" for="v2x-power-' + escHtml(name) + '">Manual W</label>' +
      '  <input class="v2x-power-input" id="v2x-power-' + escHtml(name) + '" type="number" min="0" max="' + maxW + '" step="100" value="' + suggested + '"' + disabled + '>' +
      '  <button class="btn-send v2x-command-btn" data-v2x-action="charge" data-drv="' + escHtml(name) + '"' + disabled + '>Charge</button>' +
      '  <button class="btn-send v2x-command-btn" data-v2x-action="discharge" data-drv="' + escHtml(name) + '"' + disabled + '>Discharge</button>' +
      '  <button class="btn-send v2x-command-btn" data-v2x-action="stop" data-drv="' + escHtml(name) + '"' + disabled + '>Stop</button>' +
      '  <div class="v2x-command-status" role="status" aria-live="polite"></div>' +
      note +
      '</div>';
  }

  // Event delegation — one listener for all driver-action buttons. Saves
  // re-binding on every re-render.
  if (driversGrid) {
    driversGrid.addEventListener("click", function (ev) {
      var v2xBtn = ev.target.closest("[data-v2x-action]");
      if (v2xBtn) {
        var v2xName = v2xBtn.getAttribute("data-drv");
        var v2xAction = v2xBtn.getAttribute("data-v2x-action");
        var panel = v2xBtn.closest(".v2x-control-panel");
        var input = panel ? panel.querySelector(".v2x-power-input") : null;
        var status = panel ? panel.querySelector(".v2x-command-status") : null;
        if (!v2xName || !v2xAction) return;

        var requested = input ? Math.abs(Number(input.value || 0)) : 0;
        var max = input ? Number(input.max || 50000) : 50000;
        if (!Number.isFinite(requested)) requested = 0;
        requested = Math.min(Math.max(requested, 0), max);
        var powerW = v2xAction === "stop" ? 0 : requested;
        if (v2xAction === "discharge") powerW = -powerW;
        if (v2xAction === "discharge" && powerW < 0) {
          if (!window.confirm("Discharge " + v2xName + " at " + formatW(powerW) + "?")) return;
        }
        // Off the grid a charge is a forced charge: ask first, with the warning
        // spelled out. Cancel sends nothing.
        var forceOffGrid = false;
        if (v2xAction === "charge" && powerW > 0 && document.body.classList.contains("is-offgrid")) {
          if (!offGridForceConfirmed(v2xName, formatW(powerW))) return;
          forceOffGrid = true;
        }

        v2xBtn.disabled = true;
        if (status) {
          status.className = "v2x-command-status";
          status.textContent = "Sending " + formatPower(powerW, "v2x") + "…";
        }
        v2xCommand(v2xName, powerW, forceOffGrid)
          .then(function () {
            if (status) {
              status.className = "v2x-command-status ok";
              status.textContent = powerW === 0 ? "Stopped" : "Sent " + formatPower(powerW, "v2x");
            }
            setTimeout(fetchStatus, 600);
          })
          .catch(function (err) {
            if (status) {
              status.className = "v2x-command-status error";
              status.textContent = err.message;
            }
            alert("V2X command failed: " + err.message);
          })
          .finally(function () { v2xBtn.disabled = false; });
        return;
      }

      var btn = ev.target.closest("[data-drv-action]");
      if (!btn) return;
      var name = btn.getAttribute("data-drv");
      var action = btn.getAttribute("data-drv-action");
      if (!name || !action) return;
      // Diagnose is a UI-only action: no API mutation, just open the
      // modal and let it poll /api/drivers/{name} on its own cadence.
      if (action === "diagnose") {
        if (window.FTWDiagnostics) window.FTWDiagnostics.open(name);
        return;
      }
      if (action === "restart" && !window.confirm("Restart driver \"" + name + "\"? It will briefly stop reporting while it reconnects.")) return;
      if (action === "disable" && !window.confirm("Disable driver \"" + name + "\"? It will be stopped and won't auto-start until re-enabled.")) return;
      btn.disabled = true;
      btn.textContent = action + "ing…";
      driverLifecycleCall(name, action)
        .then(function () { fetchStatus(); })
        .catch(function (err) { alert("Driver " + action + " failed: " + err.message); })
        .finally(function () { btn.disabled = false; });
    });
  }

  function renderDrivers(drivers, dispatchByDriver) {
    driversGrid.innerHTML = "";
    var names = Object.keys(drivers).sort();
    names.forEach(function (name) {
      var d = drivers[name];
      var card = document.createElement("div");
      card.className = "driver-card";
      if (d.disabled === true || d.status === "disabled") card.className += " driver-card-disabled";
      if (d.not_running === true) card.className += " driver-card-warn";

      var ticks = d.tick_count != null ? d.tick_count : 0;
      var errors = d.consecutive_errors != null ? d.consecutive_errors : 0;

      // Detect driver kind from telemetry shape. Vehicle drivers
      // (e.g. tesla_vehicle) emit DerVehicle which carries SoC +
      // charge_limit + charging_state but no power; render a vehicle-
      // specific body. EV chargers emit DerEV with power. Anything
      // else falls through to the legacy meter/pv/battery layout.
      var isVehicle = (d.vehicle_soc != null || d.vehicle_charge_limit_pct != null);
      var isEV = !isVehicle && (d.ev_w != null || d.ev_connected != null || d.ev_charging != null);
      var isV2X = !isVehicle && (d.v2x_w != null || d.v2x_connected != null || d.v2x_vehicle_soc != null);

      var body;
      if (isVehicle) {
        var vSoc = d.vehicle_soc != null ? Math.round(d.vehicle_soc) : null;
        var vLimit = d.vehicle_charge_limit_pct != null ? Math.round(d.vehicle_charge_limit_pct) : null;
        var vState = d.vehicle_charging_state || "—";
        var vTtf = d.vehicle_time_to_full_min;
        var vStale = !!d.vehicle_stale;
        var vAmps = d.vehicle_charge_amps;             // car's in-app current limit
        var vActual = d.vehicle_charger_actual_current; // current actually flowing
        var socDisplay = (vSoc != null && vLimit != null)
          ? vSoc + " / " + vLimit + " %"
          : (vSoc != null ? vSoc + " %" : "—");
        if (vStale) socDisplay = "⚠ " + socDisplay;
        var stateClassV = (vState === "Charging") ? "stat-ok" : (vState === "Disconnected" ? "stat-dim" : "stat-warn");
        var ttfStr = (vTtf != null && vTtf > 0)
          ? (vTtf >= 60 ? Math.floor(vTtf / 60) + "h " + (vTtf % 60) + "m" : vTtf + " min")
          : "—";
        // Amps row reads "5 / 16 A" (actual / in-app limit) when both
        // present; flags as warn when actual lags the limit (vehicle
        // throttled itself or wallbox limit is lower than what the
        // car would accept). Skipped entirely when neither field is
        // reported (older proxies).
        var ampsRow = "";
        if (vAmps != null || vActual != null) {
          var ampsText = (vActual != null ? Math.round(vActual) : "?") +
                         " / " +
                         (vAmps != null ? Math.round(vAmps) : "?") +
                         " A";
          var ampsCls = (vActual != null && vAmps != null && vActual + 0.5 < vAmps)
            ? "stat-warn" : "stat-value";
          ampsRow =
            '  <span class="stat-label">Amps (actual/limit)</span>' +
            '<span class="stat-value ' + ampsCls + '">' + ampsText + '</span>';
        }
        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">SoC</span><span class="stat-value">' + socDisplay + '</span>' +
          '  <span class="stat-label">State</span><span class="stat-value ' + stateClassV + '">' + escHtml(vState) + '</span>' +
          ampsRow +
          '  <span class="stat-label">Time to full</span><span class="stat-value">' + ttfStr + '</span>' +
          (vStale ? '  <span class="stat-label">Note</span><span class="stat-value stat-warn">data stale</span>' : '') +
          '  <span class="stat-label">Ticks</span><span class="stat-value">' + ticks + '</span>' +
          '  <span class="stat-label">Errors</span><span class="stat-value">' + errors + '</span>' +
          '</div>' +
          (vSoc != null
            ? '<div class="driver-soc-bar"><div class="driver-soc-fill" style="width:' + vSoc + '%"></div></div>'
            : '');
      } else if (isV2X) {
        var v2xWVal = d.v2x_w != null ? d.v2x_w : 0;
        var connected = d.v2x_connected === true;
        var statusLabel = d.v2x_status
          || (v2xWVal > 100 ? "charging" : (v2xWVal < -100 ? "discharging" : (connected ? "connected" : "idle")));
        var v2xClass = v2xWVal < -100 ? "stat-ok" : (v2xWVal > 100 ? "stat-warn" : (connected ? "stat-warn" : "stat-dim"));
        var vehicleSoc = d.v2x_vehicle_soc != null ? formatSoc(d.v2x_vehicle_soc) : "—";
        var dcSummary = (d.v2x_dc_w != null || d.v2x_dc_v != null || d.v2x_dc_a != null)
          ? (d.v2x_dc_w == null ? "—" : formatPower(d.v2x_dc_w, "v2x")) + " · " +
            (d.v2x_dc_v != null ? d.v2x_dc_v.toFixed(0) + " V" : "—") + " · " +
            (d.v2x_dc_a != null ? d.v2x_dc_a.toFixed(1) + " A" : "—")
          : "—";
        var sessionParts = [];
        if (d.v2x_session_charge_wh != null) sessionParts.push("in " + formatKwh(d.v2x_session_charge_wh));
        if (d.v2x_session_discharge_wh != null) sessionParts.push("out " + formatKwh(d.v2x_session_discharge_wh));
        var session = sessionParts.length ? sessionParts.join(" / ") : "—";
        var limitParts = [];
        if (d.v2x_charge_power_max_w != null) limitParts.push("charge " + formatW(d.v2x_charge_power_max_w));
        if (d.v2x_discharge_power_max_w != null) limitParts.push("discharge " + formatW(d.v2x_discharge_power_max_w));
        if (!limitParts.length && d.v2x_rated_power_w != null) limitParts.push("rated " + formatW(d.v2x_rated_power_w));
        var limits = limitParts.length ? limitParts.join(" / ") : "—";
        var mode = d.v2x_control_mode || d.v2x_protocol || "—";

        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">State</span><span class="stat-value ' + v2xClass + '">' + escHtml(statusLabel) + '</span>' +
          '  <span class="stat-label">Power</span><span class="stat-value">' + formatPower(v2xWVal, "v2x") + '</span>' +
          '  <span class="stat-label">Vehicle SoC</span><span class="stat-value">' + vehicleSoc + '</span>' +
          '  <span class="stat-label">DC</span><span class="stat-value">' + escHtml(dcSummary) + '</span>' +
          '  <span class="stat-label">Session</span><span class="stat-value">' + escHtml(session) + '</span>' +
          '  <span class="stat-label">Limits</span><span class="stat-value">' + escHtml(limits) + '</span>' +
          '  <span class="stat-label">Mode</span><span class="stat-value">' + escHtml(mode) + '</span>' +
          '  <span class="stat-label">Ticks</span><span class="stat-value">' + ticks + '</span>' +
          '  <span class="stat-label">Errors</span><span class="stat-value">' + errors + '</span>' +
          '</div>' +
          renderV2XControls(name, d);
      } else if (isEV) {
        var evWVal = d.ev_w != null ? d.ev_w : 0;
        // state_label + reason_no_current_label come from the driver —
        // UI renders them verbatim. Protocol knowledge stays in Lua.
        var opLabel = d.ev_state_label
          || (d.ev_charging ? "charging" : (d.ev_connected ? "connected" : "idle"));
        var stateClass =
          (d.ev_charging ? "stat-ok"
          : (d.ev_connected ? "stat-warn" : "stat-dim"));
        var sessionKwh = d.ev_session_wh != null ? (d.ev_session_wh / 1000).toFixed(2) + " kWh" : "—";
        var maxA = d.ev_max_a != null ? d.ev_max_a.toFixed(0) + " A" : "—";
        var reason = d.ev_reason_no_current_label || null;

        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">State</span><span class="stat-value ' + stateClass + '">' + escHtml(opLabel) + '</span>' +
          '  <span class="stat-label">Power</span><span class="stat-value">' + formatW(evWVal) + '</span>' +
          '  <span class="stat-label">Session</span><span class="stat-value">' + sessionKwh + '</span>' +
          '  <span class="stat-label">Max current</span><span class="stat-value">' + maxA + '</span>' +
          (reason
            ? '  <span class="stat-label">Reason</span><span class="stat-value stat-warn">' + escHtml(reason) + '</span>'
            : '') +
          (d.ev_cable_locked === false && d.ev_connected
            ? '  <span class="stat-label">Cable</span><span class="stat-value stat-warn">unlocked</span>'
            : '') +
          (d.ev_is_online === false
            ? '  <span class="stat-label">Cloud</span><span class="stat-value stat-warn">offline</span>'
            : '') +
          '  <span class="stat-label">Ticks</span><span class="stat-value">' + ticks + '</span>' +
          '  <span class="stat-label">Errors</span><span class="stat-value">' + errors + '</span>' +
          '</div>';
      } else if (d.meter_w != null || d.pv_w != null || d.bat_w != null || d.bat_soc != null) {
        var meterW = d.meter_w != null ? d.meter_w : 0;
        var pvWVal = d.pv_w != null ? d.pv_w : 0;
        var batWVal = d.bat_w != null ? d.bat_w : 0;
        var batSocVal = d.bat_soc != null ? d.bat_soc : 0;

        // Battery target + tracking deviation. Skip if no dispatch (planner
        // hasn't run) OR this driver has no battery (target meaningless).
        var batteryRow =
          '  <span class="stat-label">Battery</span><span class="stat-value">' + formatPower(batWVal, "battery") + "</span>";
        var disp = (dispatchByDriver || {})[name];
        if (disp && d.bat_w != null && !d.observe_only) {
          // The same gap the words below describe, so a warning colour
          // never sits on "on target".
          var dev = powerWords().trackingGap(batWVal, disp.target_w);
          var devClass = Math.abs(dev) > 200 ? "stat-warn" : "stat-dim";
          var row = batteryRowParts(batWVal, disp.target_w);
          batteryRow =
            '  <span class="stat-label">Battery</span><span class="stat-value">' + row.actual +
            '    <span class="stat-target">' + row.target + '</span>' +
            '    <span class="' + devClass + '">' + row.tracking + '</span>' +
            "</span>";
        }

        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">Meter</span><span class="stat-value">' + formatPower(meterW, "grid") + "</span>" +
          '  <span class="stat-label">PV</span><span class="stat-value">' + formatW(-pvWVal) + "</span>" +
          batteryRow +
          (d.observe_only
            ? '  <span class="stat-label">Control</span><span class="stat-value stat-dim">observe only</span>'
            : "") +
          '  <span class="stat-label">SoC</span><span class="stat-value">' + formatSoc(batSocVal) + "</span>" +
          '  <span class="stat-label">Ticks</span><span class="stat-value">' + ticks + "</span>" +
          '  <span class="stat-label">Errors</span><span class="stat-value">' + errors + "</span>" +
          "</div>" +
          '<div class="driver-soc-bar"><div class="driver-soc-fill" style="width:' + Math.round(batSocVal * 100) + '%"></div></div>';
      } else {
        // Metrics-only driver (e.g. MyUplink heat-pump telemetry): emits
        // scalar metrics via emit_metric, no meter/pv/battery DER reading.
        // Don't render phantom 0 W / 0 % PV+battery+SoC rows — show liveness
        // and point at the per-driver metrics view (Diagnose) instead.
        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">Type</span><span class="stat-value stat-dim">telemetry only</span>' +
          '  <span class="stat-label">Ticks</span><span class="stat-value">' + ticks + "</span>" +
          '  <span class="stat-label">Errors</span><span class="stat-value">' + errors + "</span>" +
          "</div>";
      }

      // For disabled drivers the body is minimal — just show the label.
      if (d.disabled === true || d.status === "disabled") {
        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">State</span><span class="stat-value stat-dim">disabled</span>' +
          '</div>';
      } else if (d.not_running === true || (d.status === "offline" && d.tick_count == null)) {
        // Configured in yaml but never successfully spawned — most often
        // a cloud auth failure. Offer Restart to retry with fresh creds.
        body =
          '<div class="driver-stats">' +
          '  <span class="stat-label">State</span><span class="stat-value stat-warn">not running (spawn failed)</span>' +
          '  <span class="stat-label">Hint</span><span class="stat-value stat-dim">check credentials, then restart</span>' +
          '</div>';
      }

      card.innerHTML =
        '<div class="driver-header">' +
        '  <span class="driver-name">' + escHtml(name) + "</span>" +
        '  <span class="status-dot ' + statusClass(d.status) + '" title="' + escHtml(d.status || "unknown") + '"></span>' +
        "</div>" +
        body +
        renderDriverActions(name, d);

      driversGrid.appendChild(card);
    });
  }

  function renderDispatch(dispatch) {
    // index.html no longer has #dispatch-list — graceful no-op if missing
    if (!dispatchList) return;
    dispatchList.innerHTML = "";
    dispatch.forEach(function (d) {
      var item = document.createElement("div");
      item.className = "dispatch-item";
      item.innerHTML =
        '<span class="dispatch-driver">' + escHtml(d.driver) + "</span>" +
        "<span>" +
        '<span class="dispatch-target">' + formatPower(d.target_w, "battery") + "</span>" +
        (d.clamped ? '<span class="dispatch-clamped">CLAMPED</span>' : "") +
        "</span>";
      dispatchList.appendChild(item);
    });
    if (dispatch.length === 0) {
      dispatchList.innerHTML = '<div class="dispatch-item" style="color:var(--text-dim)">No dispatch targets</div>';
    }
  }

  // Names also go inside quoted attributes, so quotes are escaped too.
  function escHtml(s) {
    return String(s == null ? "" : s).replace(/&/g, "&amp;").replace(/</g, "&lt;")
      .replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&#39;");
  }

  // ---- API ----
  var firstLoad = true;
  var setupBannerShown = false;
  // Loadpoint cache — keyed by driver_name so the EV-planet builder
  // in render() can look up vehicle SoC + charge-limit without a
  // second round of fetches per status tick. Refreshed in parallel
  // with /api/status. `null` until the first fetch lands; missing
  // entries mean "no loadpoint for this driver" and the planet
  // falls back to legacy kW-only rendering.
  var loadpointsByDriver = null;
  // The owner's cars (GET /api/cars), apart from the chargers: a car shows
  // while unplugged too. carsFetchedAt dates the list, so a level's age stays
  // true between reads and an old list says how old it is.
  var lastCars = [];
  var carsFetchedAt = 0;
  // Where a car is comes from the chargers' read, which can fail while the
  // cars' read answers: each list has its own time.
  var loadpointsFetchedAt = 0;
  var carsCard = null;
  function openChargerOf(lp) {
    if (energyFlowEl) energyFlowEl.dispatchEvent(new CustomEvent("ftw-planet-click", { detail: { role: "ev", name: lp.driver_name } }));
  }
  function tapCar(ui, lp, carId) {
    return ui.tap(apiFetch, lp, carId).then(function (res) {
      if (res.ok) fetchStatus();
      return res;
    });
  }
  // One car's goal, from the cars card, plugged in or not. After each save
  // the modal reads the cars again, so it shows what the box holds.
  function openCarGoal(ui, car) {
    var modal = document.getElementById("car-goal-modal");
    var title = document.getElementById("car-goal-modal-title");
    var body = document.getElementById("car-goal-modal-body");
    if (!modal || !title || !body) return;
    function refresh() {
      return fetchStatus().then(function () {
        return lastCars.find(function (c) { return c.id === car.id; }) || null;
      });
    }
    function show(c) {
      title.textContent = c.name;
      body.replaceChildren(buildCarGoal(ui, c, siteHasPV(lastStatusPayload), { refresh: refresh, rebuild: show }));
    }
    show(car);
    modal.open();
  }
  function updateCars() {
    carsUI.then(function (ui) {
      var host = document.getElementById("overview-cars");
      if (!ui || !host) return;
      if (!carsCard) {
        carsCard = ui.createCarsCard(document, host, {
          onOpenCharger: openChargerOf,
          onSetGoal: function (car) { openCarGoal(ui, car); },
        });
      }
      carsCard.update({
        cars: lastCars, loadpoints: chargingNoticePoints, fetchedAt: carsFetchedAt, now: Date.now(),
        fresh: !document.hidden && Date.now() - carsFetchedAt < 15000,
        chargersFresh: !document.hidden && Date.now() - loadpointsFetchedAt < 15000,
      });
    }).catch(function (err) { console.error("cars:", err); });
  }
  var chargingNoticePoints = [];
  var chargingNoticeRows = new Map();
  var chargingNoticeTimer = null;
  function updateChargingNotice(payload) {
    var fresh = !!(payload && Array.isArray(payload.loadpoints));
    if (fresh) {
      chargingNoticePoints = payload.loadpoints.map(function (lp) {
        var previous = chargingNoticePoints.find(function (old) { return old.id === lp.id; });
        // Offline telemetry cannot establish that the cable was removed.
        return previous && previous.plugged_in && lp.charger && !lp.charger.available
          ? Object.assign({}, lp, { plugged_in: true }) : lp;
      });
      if (chargingNoticeTimer) clearTimeout(chargingNoticeTimer);
      chargingNoticeTimer = setTimeout(function () { updateChargingNotice(null); }, 15000);
    }
    fresh = fresh && !document.hidden;
    var host = document.getElementById("charging-notices");
    var anchor = document.getElementById("power-now");
    if (!anchor) return;
    if (!host) {
      host = document.createElement("div");
      host.id = "charging-notices";
      anchor.parentNode.insertBefore(host, anchor);
    }
    var keep = new Set();
    chargingNoticePoints.filter(function (lp) { return lp.plugged_in; }).forEach(function (lp) {
      keep.add(lp.id);
      var row = chargingNoticeRows.get(lp.id);
      if (!row) {
        var section = document.createElement("section");
        section.className = "overview-card";
        section.setAttribute("aria-label", "Car connection");
        var title = document.createElement("strong");
        var status = document.createElement("p");
        status.setAttribute("role", "status");
        var button = document.createElement("button");
        button.type = "button";
        section.append(title, status, button);
        host.appendChild(section);
        row = { section: section, title: title, status: status, button: button, which: null };
        chargingNoticeRows.set(lp.id, row);
      }
      var available = fresh && (!lp.charger || lp.charger.available);
      row.title.textContent = available ? "Car connected" : "Car status is out of date";
      // The car on this charger by name, and the one tap while the box
      // cannot say which car it is.
      carsUI.then(function (ui) {
        if (!ui || !row.section.isConnected) return;
        if (!row.which) {
          row.which = ui.createWhichCar(document, { onTap: function (point, carId) { return tapCar(ui, point, carId); } });
          row.section.appendChild(row.which.el);
        }
        if (available) row.title.textContent = ui.noticeTitle(lp, lastCars);
        row.which.update(lp, lastCars, chargingNoticePoints, available);
      }).catch(function (err) { console.error("cars:", err); });
      var message = available ? renderEvPlanStatus(lp, null) : null;
      row.status.textContent = message ? message.textContent : "Waiting for current charger status. The last reading cannot confirm charging.";
      row.button.textContent = "Check charging" + (lp.soc_source !== "vehicle" ? " and battery level" : "");
      row.button.onclick = function () {
        if (energyFlowEl) energyFlowEl.dispatchEvent(new CustomEvent("ftw-planet-click", { detail: { role: "ev", name: lp.driver_name } }));
      };
    });
    chargingNoticeRows.forEach(function (row, id) {
      if (!keep.has(id)) { row.section.remove(); chargingNoticeRows.delete(id); }
    });
    host.hidden = keep.size === 0;
    updateCars();
  }
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) updateChargingNotice(null);
  });
  // Last successful /api/status payload — surfaced so secondary
  // consumers (e.g. the EV modal's 5 s refresh) can read derived
  // facts like siteHasPV() without re-fetching. `null` until the
  // first fetch lands; consumers MUST handle null.
  var lastStatusPayload = null;
  var statusPollTimer = null;
  var statusPollInFlight = false;
  var liveHistoryPollTimer = null;
  function fetchStatus() {
    return Promise.all([
      boundedApiRead("/api/status", function (r) {
        if (!r.ok) return r.json().catch(function () { return {}; }).then(function (body) {
          var error = new Error("HTTP " + r.status);
          error.starting = body.error === "starting";
          throw error;
        });
        return r.json();
      }),
      boundedApiRead("/api/loadpoints", function (r) { return r.ok ? r.json() : null; })
        .catch(function () { return null; }),
      boundedApiRead("/api/cars", function (r) { return r.ok ? r.json() : null; })
        .catch(function () { return null; }),
      boundedApiRead("/api/health", function (r) { return r.ok ? r.json() : null; })
        .catch(function () { return null; })
        .then(function (health) {
          updateHistoryMigration(health);
          return health;
        }),
    ])
      .then(function (results) {
        var data = results[0];
        var lp = results[1];
        var carList = results[2];
        var health = results[3];
        lastStatusPayload = data;
        // Surface DB corruption-recovery events (boot-time, immutable per
        // process) and damage the nightly disk check found as a top banner.
        // Tolerant: health may be null.
        try { updateStorageBanner(health && health.storage, health && health.disk); }
        catch (eSb) { /* silent */ }
        if (lp && Array.isArray(lp.loadpoints)) {
          loadpointsFetchedAt = Date.now();
          var idx = {};
          lp.loadpoints.forEach(function (l) {
            if (l && l.driver_name) idx[l.driver_name] = l;
          });
          loadpointsByDriver = idx;
        }
        if (carList && Array.isArray(carList.cars)) {
          lastCars = carList.cars;
          carsFetchedAt = Date.now();
        }
        updateChargingNotice(lp);
        setConnected(true, data);
        if (firstLoad) { firstLoad = false; }
        if (setupBannerShown) { hideSetupBanner(); }
        // Always refresh timestamp on successful fetch
        lastUpdate.textContent = "Last update: " + new Date().toLocaleTimeString();
        // Isolate render errors from connection state / timestamp
        try { render(data); }
        catch (e) { console.error("render error:", e); }
        // Show a subtle prompt when no drivers are configured
        try { updateNoDevicesPrompt(data.drivers); }
        catch (e2) { /* silent */ }
      })
      .catch(function (e) {
        console.warn("status fetch failed:", e);
        updateChargingNotice(null);
        setConnected(false);
        if (firstLoad && !e.starting) { showSetupBanner(); }
      });
  }

  // Only the visibility-owned poll is coalesced. Command handlers still call
  // fetchStatus directly so an operator action can refresh without waiting for
  // the next timer. Settling a hidden poll only releases the lock; returning to
  // the tab or a later timer tick decides when the next poll starts.
  function pollStatus() {
    if (document.hidden || statusPollInFlight) return;
    statusPollInFlight = true;
    fetchStatus().finally(function () {
      statusPollInFlight = false;
    });
  }

  function syncStatusPolling() {
    if (document.hidden) {
      if (statusPollTimer !== null) {
        clearInterval(statusPollTimer);
        statusPollTimer = null;
      }
      if (liveHistoryPollTimer !== null) {
        clearInterval(liveHistoryPollTimer);
        liveHistoryPollTimer = null;
      }
      return;
    }

    // Refresh both live surfaces at once after returning to the tab, then keep
    // exactly one foreground timer for each. These reads are useless while
    // hidden; history's minute poll used to remain after status polling paused.
    pollStatus();
    loadHistory(chartRange, true);
    fetchLiveHistory(true);
    if (statusPollTimer === null) {
      statusPollTimer = setInterval(pollStatus, POLL_INTERVAL);
    }
    if (liveHistoryPollTimer === null) {
      liveHistoryPollTimer = setInterval(function () { fetchLiveHistory(true); }, 60_000);
    }
  }

  // The battery's minimum charge levels with where each came from, and the
  // backup time. All text comes from battery-floors.js; nothing numeric lives
  // here. Hidden when Core's status carries no floors.
  function updateBatteryFloors(data, loadW) {
    var el = document.getElementById("bat-floors");
    if (!el) return;
    var lines = window.ftwBatteryFloorLines ? window.ftwBatteryFloorLines(data, loadW) : [];
    el.hidden = !lines.length;
    el.textContent = "";
    lines.forEach(function (line) {
      var div = document.createElement("div");
      div.textContent = line;
      el.appendChild(div);
    });
  }

  function updateOffGridBanner(view) {
    var el = document.getElementById("offgrid-banner");
    if (!el) return;
    if (!view) {
      el.hidden = true;
      return;
    }
    el.hidden = false;
    var kicker = document.getElementById("offgrid-banner-kicker");
    var text = document.getElementById("offgrid-banner-text");
    var list = document.getElementById("offgrid-banner-lines");
    if (kicker) kicker.textContent = view.title || "Off the grid";
    if (text) text.textContent = view.text || "";
    if (list) {
      var lines = window.ftwOffGridLines ? window.ftwOffGridLines(view) : [];
      list.textContent = "";
      lines.slice(1).forEach(function (line) {
        var li = document.createElement("li");
        li.textContent = line;
        list.appendChild(li);
      });
    }
  }

  // ---- Storage-health banner ----
  // From /api/health: storage = { state, cache, history, last_event_ms,
  // detail } is a database repaired at boot, disk = { status, summary } the
  // nightly disk check. Damage that is there now goes before a repair that is
  // done. A session-scoped dismissal is keyed on what the banner says, so a
  // fresh alert shows again.
  function updateStorageBanner(storage, disk) {
    var existing = document.getElementById("storage-banner");
    var damaged = !!disk && disk.status === "damaged";
    var bad = damaged || !!storage && (
      (storage.state && storage.state !== "ok") ||
      (storage.cache && storage.cache !== "ok") ||
      (storage.history && storage.history !== "ok")
    );
    if (!bad) { if (existing) existing.remove(); return; }

    var key = damaged ? "disk:" + disk.summary : String(storage.last_event_ms || storage.detail || "1");
    try {
      if (sessionStorage.getItem("ftw-storage-banner-dismissed") === key) {
        if (existing) existing.remove();
        return;
      }
    } catch (e) { /* sessionStorage unavailable — show anyway */ }

    var detail = damaged ? disk.summary : storage.detail || "Database recovered from a problem.";
    if (existing) {
      var t = existing.querySelector(".storage-banner-text");
      if (t) t.textContent = detail;
      existing.classList.toggle("is-damaged", damaged);
      existing.setAttribute("data-key", key);
      return;
    }

    var banner = document.createElement("div");
    banner.id = "storage-banner";
    banner.className = damaged ? "storage-banner is-damaged" : "storage-banner";
    banner.setAttribute("data-key", key);

    var tag = document.createElement("span");
    tag.className = "storage-banner-tag";
    tag.textContent = "Storage";

    var text = document.createElement("span");
    text.className = "storage-banner-text";
    text.textContent = detail;

    var dismiss = document.createElement("button");
    dismiss.className = "storage-banner-dismiss";
    dismiss.type = "button";
    dismiss.setAttribute("aria-label", "Dismiss");
    dismiss.innerHTML = "&times;";
    dismiss.addEventListener("click", function () {
      try { sessionStorage.setItem("ftw-storage-banner-dismissed", banner.getAttribute("data-key") || "1"); }
      catch (e) { /* ignore */ }
      banner.remove();
    });

    banner.appendChild(tag);
    banner.appendChild(text);
    banner.appendChild(dismiss);
    var main = document.querySelector("main");
    if (main) main.parentNode.insertBefore(banner, main);
  }

  // ---- Setup banner (bootstrap mode — no config yet) ----
  function showSetupBanner() {
    if (setupBannerShown) return;
    var banner = document.createElement("div");
    banner.id = "setup-banner";
    banner.className = "setup-banner";
    banner.innerHTML = 'No devices configured yet. <a href="/setup">Run the setup wizard &rarr;</a>';
    var main = document.querySelector("main");
    if (main) main.parentNode.insertBefore(banner, main);
    setupBannerShown = true;
  }
  function hideSetupBanner() {
    var el = document.getElementById("setup-banner");
    if (el) el.remove();
    setupBannerShown = false;
  }

  // ---- "Add a device" prompt when drivers object is empty ----
  function updateNoDevicesPrompt(drivers) {
    var existing = document.getElementById("no-devices-prompt");
    var hasDrivers = drivers && typeof drivers === "object" && Object.keys(drivers).length > 0;
    if (hasDrivers) {
      if (existing) existing.remove();
      return;
    }
    if (existing) return; // already showing
    var prompt = document.createElement("div");
    prompt.id = "no-devices-prompt";
    prompt.className = "no-devices-prompt";
    // The wizard's Save replaces config (it doesn't merge yet), so the copy
    // says "Run setup wizard" rather than "Add a device". ?step=3 is honored
    // by setup.js init (deep-link → scan step).
    prompt.innerHTML = 'No devices connected. <a href="/setup?step=3">Run setup wizard &rarr;</a>';
    var cards = document.querySelector(".summary-cards");
    if (cards) cards.parentNode.insertBefore(prompt, cards.nextSibling);
  }

  function setMode(mode) {
    markModeActive(mode);
    revealManualModes(mode);
    pendingMode = mode;
    pendingModeUntil = Date.now() + 4000;
    apiFetch("/api/mode", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ mode: mode }),
    })
      .then(function (res) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        // Immediately poll to reflect change
        fetchStatus();
      })
      .catch(function () {
        pendingMode = null; // the write failed — show server truth again
        setConnected(false);
      });
  }

  function markModeActive(mode) {
    document.querySelectorAll("#mode-buttons-primary button, #mode-buttons button").forEach(function (btn) {
      if (btn.dataset.mode === mode) btn.classList.add("active");
      else btn.classList.remove("active");
    });
  }

  // Open the manual drawer when the live mode lives there, so a reload
  // (or a change made from the phone app / HA) never leaves the current
  // setting with no button on screen.
  //
  // Only on a transition. The status poll repeats the same mode every couple
  // of seconds; re-opening on every repeat would undo an explicit "Hide
  // manual" a second after the user pressed it. A move to a *different*
  // manual mode still opens the drawer — that button has to be on screen.
  function revealManualModes(mode) {
    if (!mode || mode === lastRevealedMode) return;
    var panel = document.getElementById("mode-buttons");
    if (!panel) return;
    var match = panel.querySelector('button[data-mode="' + mode + '"]');
    // Before the catalog paints, a missing button means "not rendered yet",
    // not "not a manual mode" — don't record it, or the catalog's own call
    // would come back as a repeat and never open the drawer.
    if (!match && !modeCatalogRendered) return;
    lastRevealedMode = mode;
    if (!match) return;
    panel.style.display = "flex";
    var advBtn = document.getElementById("mode-advanced-btn");
    if (advBtn) advBtn.textContent = "Hide manual";
  }

  // ---- Mode buttons, built from the server's canonical catalog ----
  // The dashboard no longer hard-codes which modes exist or how they're
  // labelled. GET /api/modes returns every selectable mode with a label,
  // tooltip, and tier; we render `primary` into the strategy row and
  // `advanced` behind the "Manual…" toggle (hidden modes are valid but not
  // shown). This is the UI-side counterpart to the HA discovery fix — both
  // surfaces derive from control.AllModes, so they can't drift.
  //
  // /api/modes is static, non-sensitive metadata, so it rides a plain fetch
  // (not the frequently-polled status path). If it fails — offline
  // at first paint — modeCatalogRendered stays false and fetchStatus retries
  // it on the next successful poll, so the buttons appear as soon as the host
  // is reachable, with no hard-coded fallback list.
  var modeCatalogRendered = false;
  function renderModeCatalog() {
    if (modeCatalogRendered) return Promise.resolve(true);
    var primary = document.getElementById("mode-buttons-primary");
    var advanced = document.getElementById("mode-buttons");
    if (!primary || !advanced) return Promise.resolve(false);
    return fetch("/api/modes", { headers: { Accept: "application/json" } })
      .then(function (r) {
        if (!r.ok) throw new Error("HTTP " + r.status);
        return r.json();
      })
      .then(function (data) {
        var modes = (data && data.modes) || [];
        if (!modes.length) return false;
        var frags = { primary: document.createDocumentFragment(), advanced: document.createDocumentFragment() };
        modes.forEach(function (m) {
          if (m.tier !== "primary" && m.tier !== "advanced") return; // skip hidden
          // Household prefs on the Plan card replaced Passive/Active as
          // the primary knobs. Catalog keys stay primary for HA/app.
          if (String(m.key || "").indexOf("planner_") === 0) return;
          var btn = document.createElement("button");
          btn.dataset.mode = m.key;
          btn.textContent = m.label;
          if (m.tooltip) btn.title = m.tooltip;
          if (currentMode && m.key === currentMode) btn.classList.add("active");
          frags[m.tier].appendChild(btn);
        });
        primary.replaceChildren(frags.primary);
        advanced.replaceChildren(frags.advanced);
        primary.hidden = !primary.childElementCount;
        modeCatalogRendered = true;
        revealManualModes(currentMode);
        return true;
      })
      .catch(function () {
        // Leave modeCatalogRendered false so a later poll retries.
        return false;
      });
  }

  // Fire-and-forget wrappers around postJson. postJson itself rethrows
  // so callers that chain .then/.finally behave correctly;
  // here we explicitly mark the rejection handled so the browser
  // doesn't log "Uncaught (in promise)" on every network hiccup.
  // postJson has already console.warn'd the failure.
  function setTarget(w) {
    postJson("/api/target", { grid_target_w: w }).catch(function () {});
  }

  function setPeakLimit(w) {
    postJson("/api/peak_limit", { peak_limit_w: w }).catch(function () {});
  }

  // POST the new hard-rule peak ceiling. 0 = disabled (operator opted
  // out of tariff protection — only the physical fuse applies).
  // Returns the postJson promise so callers can clear dirty + show
  // success on resolution.
  function setPeakImportCeiling(w) {
    return postJson("/api/peak_import_ceiling", { peak_import_ceiling_w: w });
  }

  function setBatteryCoversEV(enabled) {
    postJson("/api/battery_covers_ev", { enabled: !!enabled }).catch(function () {});
  }

  function postJson(url, body) {
    // CONTROL write — strict (FIX-B). Covers /api/target, /api/peak_limit,
    // /api/peak_import_ceiling, /api/battery_covers_ev,
    // /api/ev/command, … (every state-changing dashboard knob routes here).
    return apiFetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    })
      .then(function (res) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        fetchStatus();
        return res;
      })
      .catch(function (e) {
        console.warn("POST failed:", url, e);
        // Don't flip connection state on POST failures —
        // connection state reflects read polling, not write commands
        throw e;
      });
  }

  // A later answer wins: a paint queued behind the module load must not
  // relight LIVE after the connection was lost.
  var freshnessSeq = 0;
  function openSettingsTab(tab) {
    return function () {
      if (window.FTWSettings && typeof window.FTWSettings.open === "function") window.FTWSettings.open(tab);
    };
  }
  var openDevicesSettings = openSettingsTab("devices");
  var openPriceSettings = openSettingsTab("price");

  // ok says the box answered this poll; data is that answer. LIVE is lit
  // only when every device in it answers as well (overview-freshness.js).
  function setConnected(ok, data) {
    // update-badge.js is deferred, so on the first tick or two the element
    // may not have upgraded yet and the method is absent. Polling re-asserts
    // this every cycle and the component defaults to connected, which is
    // what the old #conn-status markup shipped as.
    if (updateBadge && typeof updateBadge.setConnected === "function") {
      updateBadge.setConnected(ok);
    }
    var seq = ++freshnessSeq;
    if (ok) {
      overviewFreshnessUI.then(function (ui) {
        if (seq !== freshnessSeq) return;
        if (ui) {
          ui.paintOverviewFreshness(document, data, openDevicesSettings);
          ui.paintPriceAreaNote(document, data, openPriceSettings);
        } else {
          if (overviewHealth) overviewHealth.classList.add("is-connected");
          if (overviewHealthLabel) overviewHealthLabel.textContent = "Connected";
        }
      });
      // render() will update lastUpdate with timestamp
    } else {
      if (overviewHealth) overviewHealth.classList.remove("is-connected", "is-live");
      if (overviewHealthLabel) overviewHealthLabel.textContent = "Connection lost";
      // What the devices said is as old as the last answer; say nothing.
      var quiet = document.getElementById("overview-quiet");
      if (quiet) { quiet.hidden = true; quiet.dataset.key = ""; }
      lastUpdate.textContent = "Connection lost";
    }
  }

  // ---- Events ----
  modeButtons.addEventListener("click", function (e) {
    if (e.target.tagName === "BUTTON" && e.target.dataset.mode) {
      setMode(e.target.dataset.mode);
    }
  });
  var primaryButtons = document.getElementById("mode-buttons-primary");
  if (primaryButtons) {
    primaryButtons.addEventListener("click", function (e) {
      if (e.target.tagName === "BUTTON" && e.target.dataset.mode) {
        setMode(e.target.dataset.mode);
      }
    });
  }
  // "Use the plan" lives in plan.js (plan-use.js): it may have to turn the
  // planner on and restart FTW before it hands the house to the plan.
  var advBtn = document.getElementById("mode-advanced-btn");
  if (advBtn) {
    advBtn.addEventListener("click", function () {
      var panel = document.getElementById("mode-buttons");
      if (!panel) return;
      var shown = panel.style.display !== "none";
      panel.style.display = shown ? "none" : "flex";
      advBtn.textContent = shown ? "Manual…" : "Hide manual";
    });
  }

  // Grid target slider: dirty on input, Save enabled while dirty,
  // poll skips overwrite while dirty. Mirrors the peak slider pattern.
  if (gridTargetSlider) {
    gridTargetSlider.addEventListener("input", function () {
      gridTargetValue.textContent = formatPower(Number(gridTargetSlider.value), "grid");
      gridTargetDirty = true;
      if (gridTargetSend) gridTargetSend.disabled = false;
    });
  }
  if (gridTargetSend) {
    gridTargetSend.addEventListener("click", function () {
      const w = Number(gridTargetSlider.value);
      gridTargetSend.disabled = true;
      postJson("/api/target", { grid_target_w: w })
        .then(function () { gridTargetDirty = false; })
        .catch(function () { gridTargetSend.disabled = false; /* keep dirty so user can retry */ });
    });
  }

  // Peak slider: same dirty pattern, plus an enable/disable checkbox.
  // Off → POST 0 (backend reads 0 = disabled). On → POST the box's last
  // ceiling. The slider is disabled when the toggle is off so the operator
  // can't accidentally drag a dead control.
  if (peakLimitSlider) {
    peakLimitSlider.addEventListener("input", function () {
      const w = Number(peakLimitSlider.value);
      peakLimitValue.textContent = formatW(w);
      peakLimitDirty = true;
      if (peakLimitSend) peakLimitSend.disabled = false;
    });
  }
  if (peakLimitEnableToggle) {
    peakLimitEnableToggle.addEventListener("change", function () {
      const enabled = peakLimitEnableToggle.checked;
      if (peakLimitEnableLabel) peakLimitEnableLabel.textContent = enabled ? "On" : "Off";
      if (peakLimitSlider) peakLimitSlider.disabled = !enabled;
      if (enabled && !peakLimitLastW) {
        // The box has never had a ceiling on, so there is none to restore:
        // the owner picks one and Save applies it.
        peakLimitDirty = true;
        if (peakLimitSend) peakLimitSend.disabled = false;
        return;
      }
      // On applies the ceiling the box last had on, shown as it applies;
      // off applies 0. The toggle is the switch, so neither waits for Save.
      const w = enabled ? peakLimitLastW : 0;
      if (enabled) {
        if (peakLimitSlider) peakLimitSlider.value = w;
        if (peakLimitValue) peakLimitValue.textContent = formatW(w);
      }
      peakLimitEnableToggle.disabled = true;
      setPeakImportCeiling(w)
        .then(function () { peakLimitDirty = false; if (peakLimitSend) peakLimitSend.disabled = true; })
        .catch(function () { /* leave dirty so user can retry */ })
        .finally(function () { peakLimitEnableToggle.disabled = false; });
    });
  }
  if (peakLimitSend) {
    peakLimitSend.addEventListener("click", function () {
      const w = Number(peakLimitSlider.value);
      peakLimitSend.disabled = true;
      setPeakImportCeiling(w)
        .then(function () { peakLimitDirty = false; })
        .catch(function () { peakLimitSend.disabled = false; /* keep dirty */ });
    });
  }

  // EV detail modal — <ftw-modal> handles ESC / backdrop / close button;
  // we only drive open()/close() and refresh the body on a timer. Opened
  // by clicking an EV planet in the energy-flow hero (no card-ev tile).
  var evModal = document.getElementById("ev-modal");
  var evModalBody = document.getElementById("ev-modal-body");
  var evModalDriver = null; // captured from the planet click; sent on commands
  var energyFlowEl = document.getElementById("energy-flow");
  var controlProofModal = document.getElementById("control-proof-modal");
  var controlProofScope = null;
  var controlProofLive = false;
  var batteryProofDriver = "";
  var pvProofDriver = "";
  var openPlanetControls = function () {};
  // Each device sheet answers "Are we in control?" first. Core decides the
  // status; the shared view only renders it.
  function updateControlFeedback(data, live) {
    controlProofLive = live;
    var feedback = window.FTWControlFeedback;
    if (!feedback) return;
    feedback.render(document.getElementById("control-results"), data.control_feedback, live, {compact:true});
    feedback.render(document.getElementById("battery-control-proof"), feedback.forPlanet(data.control_feedback, {role:"battery", name:batteryProofDriver}), live);
    feedback.render(document.getElementById("ev-control-proof"), feedback.forPlanet(data.control_feedback, {role:"ev", name:evModalDriver || ""}), live);
    feedback.render(document.getElementById("pv-control-proof"), feedback.forPlanet(data.control_feedback, {role:"pv", name:pvProofDriver}), live);
    if (controlProofModal && controlProofModal.hasAttribute("open")) {
      feedback.render(document.getElementById("control-proof-details"), feedback.forPlanet(data.control_feedback, controlProofScope || {}), live);
    }
  }
  function openControlProof(scope) {
    var feedback = window.FTWControlFeedback;
    if (!controlProofModal || !feedback || !lastStatusPayload) return false;
    var rows = feedback.forPlanet(lastStatusPayload.control_feedback, scope);
    if (!rows.length) return false;
    controlProofScope = scope;
    feedback.render(document.getElementById("control-proof-details"), rows, controlProofLive);
    controlProofModal.open();
    return true;
  }
  var batteryControls = document.getElementById("battery-control");
  if (batteryControls) batteryControls.addEventListener("ftw-battery-scope", function (event) {
    batteryProofDriver = event.detail.driver || "";
    if (lastStatusPayload) updateControlFeedback(lastStatusPayload, controlProofLive);
  });
  var pvControls = document.getElementById("pv-control");
  if (pvControls) pvControls.addEventListener("ftw-pv-scope", function (event) {
    pvProofDriver = event.detail.driver || "";
    if (lastStatusPayload) updateControlFeedback(lastStatusPayload, controlProofLive);
  });
  var proofSummary = document.getElementById("control-results");
  if (proofSummary) proofSummary.addEventListener("click", function (event) {
    var button = event.target.closest("button[data-driver]");
    if (button) {
      var scope = {name:button.dataset.driver, role:button.dataset.kind === "v2x_charger" ? "ev" : button.dataset.kind};
      if (!openPlanetControls(scope)) openControlProof(scope);
    }
  });


  // Render the EV modal by building DOM nodes (textContent) rather than
  // concatenating strings into innerHTML — d.driver comes from driver
  // config and would otherwise be an XSS vector if the config is edited
  // by a lower-trust user.
  function renderEvStatusTable(d) {
    var status = d.charging ? "Charging" : (d.connected ? "Connected" : "Idle");
    var rows = [
      ["Status", status],
      ["Power", formatW(d.w || 0)],
    ];
    if (d.session_wh != null) rows.push(["Session", (d.session_wh / 1000).toFixed(1) + " kWh"]);
    if (d.driver) rows.push(["Driver", String(d.driver)]);

    var table = document.createElement("table");
    table.style.width = "100%";
    table.style.borderCollapse = "collapse";
    rows.forEach(function (r) {
      var tr = document.createElement("tr");
      var tdLabel = document.createElement("td");
      tdLabel.style.padding = "0.3rem 0";
      tdLabel.style.color = "var(--text-dim)";
      tdLabel.textContent = r[0];
      var tdVal = document.createElement("td");
      tdVal.style.padding = "0.3rem 0";
      tdVal.style.textAlign = "right";
      tdVal.style.fontWeight = "600";
      tdVal.textContent = r[1];
      tr.appendChild(tdLabel);
      tr.appendChild(tdVal);
      table.appendChild(tr);
    });
    return table;
  }

  function setEvModalMessage(text) {
    evModalBody.textContent = "";
    var p = document.createElement("p");
    p.style.color = "var(--text-dim)";
    p.textContent = text;
    evModalBody.appendChild(p);
  }

  function evFmtClock(ms) {
    // 24-hour clock, matching plan-brief.js's formatClock — the rest of
    // the plan UI speaks 24 h regardless of browser locale.
    var d = new Date(ms);
    return String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
  }

  function evFmtElapsed(ms) {
    var s = Math.max(0, Math.round(ms / 1000));
    if (s < 90) return s + " s";
    var m = Math.round(s / 60);
    if (m < 90) return m + " min";
    return Math.round(m / 60) + " h";
  }

  // offGridForcedText says why a charger runs while the house is off the
  // grid, in the banner's language (offgrid.js).
  function offGridForcedText() {
    var copy = window.ftwOffGridCopy && window.ftwOffGridLanguage ? window.ftwOffGridCopy(window.ftwOffGridLanguage()) : null;
    return copy ? copy.forcedCharge : "Charging off the grid on your request.";
  }

  // manualStatusText is the one sentence the Manual tab and the plan strip
  // show while an operator hold runs. It follows the charger, not the
  // request: sent, taken by the charger, charging, not drawing, stalled or
  // limited by the fuse, each with the time elapsed. The box derives the
  // state (loadpoint.manual); this only puts words on it. Returns null
  // when no hold is active.
  function manualStatusText(lp, d) {
    if (lp && lp.manual_restore_unconfirmed) return "Confirm how to continue charging. FTW could not confirm the charger or connection.";
    var m = lp && lp.manual;
    if (!lp || !lp.manual_active || !m || !m.active) return null;
    var reqA = m.requested_a > 0 ? Math.round(m.requested_a) + " A" : formatW(m.requested_w || lp.manual_charge_w || 0);
    var cmdA = m.commanded_a > 0 ? Math.round(m.commanded_a) + " A" : formatW(m.commanded_w || 0);
    var since = m.since_ms > 0 ? evFmtElapsed(Date.now() - m.since_ms) : "";
    var sinceP = since ? " (" + since + ")" : "";
    var reason = m.charger_reason ? " Charger reports: " + m.charger_reason + "." : "";
    // A start/stop charger that sets its own current (own_load_balancing).
    var ownBalancing = !!(lp.fixed_charge && lp.fixed_charge.own_load_balancing);
    // The driver reports that the charger's own load balancing lets the car
    // take too little to start; Core waits up to 15 minutes for it.
    var balancerA = typeof m.load_balancer_a === "number" && isFinite(m.load_balancer_a) ? Math.round(m.load_balancer_a) + " A" : "";
    var end = lp.manual_release_soc > 0
      ? " Returns to the plan at the estimated " + Math.round(lp.manual_release_soc * 100) + " % target."
      : " Continues until the car stops drawing, you return to the plan, or unplug.";
    // Off the grid the operator forced this charge (force_off_grid); the
    // rest of the house stays on the inverter's backup.
    if (m.off_grid_forced) end = " " + offGridForcedText() + end;
    switch (m.state) {
      case "pausing":
        return "Pause requested. " + ((lp.current_power_w || 0) >= 100 ? formatW(lp.current_power_w) + " is still flowing. " : "") + "Waiting for the charger to stop.";
      case "paused":
        return "Paused by you. Charging stays off until you resume the plan, choose Charge now, or unplug.";
      case "unavailable":
        return "Charger status is out of date. FTW cannot confirm whether the car is charging.";
      case "charging":
        return ((lp.current_power_w || 0) >= 100
          ? "Charging at " + formatW(lp.current_power_w) + " — " + (ownBalancing
            ? "the charger sets its own current, up to " + reqA + "." : reqA + " requested.")
          : "The charger reports charging. Waiting for a power reading.") + end;
      case "sent":
        return "FTW received " + reqA + ". Waiting for the charger to confirm the new limit." + sinceP + ((lp.current_power_w || 0) >= 100 ? " Still charging at " + formatW(lp.current_power_w) + "." : "") + end;
      case "accepted":
        if (balancerA) {
          return "The charger holds " + cmdA + ", but its load balancing allows " + balancerA + ", too little for the car to start" + sinceP +
            ". It raises the current slowly once the home uses less, which can take up to 15 minutes." + end;
        }
        if (ownBalancing) {
          return "The charger may run, up to " + cmdA + ". It starts by itself when the home leaves it enough current" + sinceP + "." + reason + end;
        }
        return "Charger reports a " + cmdA + " limit. Waiting for the car to start drawing…" + sinceP + reason + end;
      case "not_drawing":
        if (balancerA) {
          return "The charger’s load balancing still allows only " + balancerA + ", so the car has not started" + sinceP +
            ". Compare its settings with FTW’s main fuse setting.";
        }
        return "Charger offers " + cmdA + " but the car is not drawing" + sinceP + "." +
          (reason || " It may be full, or held by its own charge limit or schedule.");
      case "stalled":
        if (evIsPaused(lp)) return "The charger has not stopped after your pause request. Check the charger’s app.";
        return "The charger has not acted on " + reqA + (since ? " after " + since : "") + "." +
          ((lp.current_power_w || 0) >= 100 ? " Still charging at " + formatW(lp.current_power_w) + "." : "") +
          (reason || " Check the car's own charge limit or schedule, then the charger's app.");
      case "limited":
        if (lp.fixed_charge && (m.limit_reason === "charger_limit" || m.limit_reason === "below_phase_minimum")) {
          return lp.fixed_charge.problem || lp.fixed_charge.setup_problem || "Start and stop only. This charger needs at least " +
            lp.fixed_charge.required_w + " W. Check its step in Settings > Chargers.";
        }
        if (lp.fixed_charge && (m.limit_reason === "fuse_limit" || m.limit_reason === "import_limit")) {
          if (ownBalancing && lp.fixed_charge.start_w > 0 && m.limit_reason === "fuse_limit") {
            return "Waiting for room under the site power limit for the charger’s lowest current, " + lp.fixed_charge.start_w + " W.";
          }
          var limit = m.limit_reason === "import_limit" ? "import limit" : "site power limit";
          return "Waiting for room under the " + limit + " for the full " + m.requested_w + " W step.";
        }
        if (m.limit_reason === "charger_limit") return "The charger limits this request to " + cmdA + " (" + reqA + " requested).";
        if (m.limit_reason === "below_phase_minimum") return "Not charging: " + reqA + " is below 6 A on each phase, and no charger runs lower. Ask for 6 A or more.";
        if (m.limit_reason === "fuse_cooldown") {
          return "Paused by site power limits — " + reqA + " requested; charging resumes on its own." + sinceP;
        }
        if (m.limit_reason === "site_meter_stale") {
          return "Paused for safety: site-meter data is stale — " + reqA + " requested; charging resumes when telemetry recovers.";
        }
        if (m.limit_reason === "off_grid") {
          return "Paused: the house is off the grid — " + reqA + " requested; charging resumes when the grid is back.";
        }
        return "Site power limits cap this charge at " + cmdA + " right now (" + reqA + " requested)." + sinceP;
    }
    return "FTW received " + reqA + ". Waiting for charger status." + end;
  }

  // renderEvPlanStatus answers the question the status table can't:
  // "why isn't it charging right now, and when will it?" Field
  // experience: a car plugged in against a schedule sits at 0 W until
  // the cheap slots arrive, the modal looks dead, and the operator
  // presses Start — which overrides the plan for the whole session.
  // One honest sentence here is what prevents that. Returns null when
  // there is nothing worth saying (no loadpoint, or unplugged — the
  // schedule note covers that case).
  function renderEvPlanStatus(lp, d) {
    if (!lp || (!lp.plugged_in && !lp.manual_restore_unconfirmed)) return null;
    var text = null;
    var tone = "var(--text-dim)";
    var kwPlanned = lp.plan_total_wh > 0 ? " ~" + (lp.plan_total_wh / 1000).toFixed(1) + " kWh planned." : "";
    var winActive = !lp.plan_pending && !lp.plan_outdated && lp.plan_next_start_ms > 0 && lp.plan_next_start_ms <= Date.now() && Date.now() < lp.plan_next_end_ms;
    var charging = (lp.current_power_w || 0) >= 100;
    // API current_soc is the controller estimate, even when a car reports
    // a separate vehicle_soc. Use the same level as the battery card.
    var statusSoC = lp.soc_source === "vehicle"
      ? (lp.vehicle_driver && !lp.vehicle_stale ? (lp.vehicle_soc == null ? 0 : lp.vehicle_soc) : NaN)
      : lp.current_soc;
    var hasSchedule = lp.schedule && (lp.schedule.finish_at_vehicle_limit === true || lp.schedule.soc > 0);
    if (lp.manual_restore_unconfirmed) {
      text = manualStatusText(lp, d);
    } else if (lp.charger && !lp.charger.available) {
      text = lp.charger.known
        ? "Charger status is out of date. FTW cannot confirm whether the car is charging."
        : "Waiting for the charger's first status report.";
      tone = "var(--text)";
    } else if (lp.power_unavailable) {
      text = "Paused: charger power data is out of date. Charging resumes when readings recover.";
      tone = "var(--text)";
    } else if (lp.manual_active) {
      // The same sentence as the charge controls, so the charger's own reason is
      // never hidden behind "manual charge is running".
      text = manualStatusText(lp, d) || "Manual charge requested. Waiting for charger status.";
      if (lp.manual && (lp.manual.state === "not_drawing" || lp.manual.state === "stalled")) {
        tone = "var(--text)";
      }
    } else if (charging) {
      text = winActive
        ? "Charging on plan until " + evFmtClock(lp.plan_next_end_ms) + "." + kwPlanned
        : "Charging.";
      if (lp.commanded_reason === "fuse_limit") {
        text += " Rate is limited by the main fuse right now.";
      } else if (lp.commanded_reason === "import_limit") {
        text += " Rate is limited by the hourly import limit right now.";
      }
    } else if (lp.goal_complete === true) {
      text = "The car confirmed this charging goal is complete.";
    } else if (lp.finish_at_vehicle_limit !== true && !(lp.schedule && lp.schedule.finish_at_vehicle_limit === true) &&
        lp.commanded_known && lp.commanded_w === 0 && !lp.power_unavailable &&
        typeof lp.target_soc === "number" && lp.target_soc > 0 && lp.target_soc <= 1 &&
        typeof statusSoC === "number" && statusSoC >= lp.target_soc && statusSoC <= 1 &&
        (lp.soc_source === "vehicle" || lp.soc_source === "inferred")) {
      text = "Charge target reached (" + Math.round(lp.target_soc * 100) + "%).";
      text += lp.soc_source === "vehicle"
        ? " Battery level reported by the car."
        : " Battery level is estimated by FTW; check the car to confirm.";
    } else if (lp.charging_declined) {
      text = "The car stopped asking for charge. Check its charge limit or schedule. This does not confirm the battery is full.";
    } else if (lp.commanded_known && lp.commanded_w > 0) {
      text = "FTW requests " + formatW(lp.commanded_w) + ". Waiting for the car to draw power.";
      var chargerReason = lp.charger && lp.charger.reason || d && d.reason_no_current_label;
      if (chargerReason) text += " Charger reports: " + chargerReason + ".";
      tone = "var(--text)";
    } else if (lp.commanded_known && !lp.commanded_w &&
        (lp.commanded_reason === "fuse_cooldown" || lp.commanded_reason === "fuse_limit")) {
      // The specific pauses beat the generic branches — this is the
      // line that stops an operator debugging cable and charger while
      // the box is protecting the main fuse (#1009).
      text = "Paused by the main fuse — the house is using the headroom; charging resumes on its own." + kwPlanned;
      tone = "var(--text)";
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "import_limit") {
      text = "Paused by the hourly import limit — this hour’s import budget is used; charging resumes on its own." + kwPlanned;
      tone = "var(--text)";
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "site_meter_stale") {
      text = "Paused for safety: site-meter data is stale — charging resumes when telemetry recovers.";
      tone = "var(--text)";
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "off_grid") {
      text = "Paused: the house is off the grid — charging resumes when the grid is back.";
      tone = "var(--text)";
    } else if (lp.commanded_known && lp.commanded_reason === "off_grid_forced") {
      text = offGridForcedText();
      tone = "var(--text)";
    } else if (lp.plan_pending) {
      text = "Updating the charging plan…";
    } else if (lp.plan_outdated) {
      text = "Charging times are unavailable. Your settings are saved.";
    } else if (lp.grid_deferred && hasSchedule) {
      // Richer than the pv_surplus_pause reason it usually co-occurs
      // with: it also says when normal planning resumes.
      text = "Waiting for tomorrow's electricity prices — until they arrive (~13:00) the car charges from PV surplus only.";
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "pv_surplus_pause") {
      text = "Paused: waiting for PV surplus — solar is below the charger's minimum step right now." + kwPlanned;
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "no_plan_budget" && !hasSchedule) {
      text = "No schedule set. Create a schedule or charge manually.";
      tone = "var(--text)";
    } else if (lp.commanded_known && !lp.commanded_w && lp.commanded_reason === "no_plan_budget") {
      var deadlineMs = lp.target_time ? Date.parse(lp.target_time) : NaN;
      if (isFinite(deadlineMs) && deadlineMs <= Date.now()) {
        text = "The ready time has passed, so FTW is not charging. Set a new ready time, or choose Charge now.";
      } else {
        text = "No charging energy in this interval. The plan will charge later, or choose Charge now.";
      }
      if (lp.soc_source === "assumed") {
        text += " Battery level is assumed, not read from the car.";
      }
      tone = "var(--text)";
    } else if (winActive) {
      text = "Paused by the box — charging resumes on its own." + kwPlanned;
    } else if (lp.plan_next_start_ms > Date.now()) {
      text = "Charging planned " + evFmtClock(lp.plan_next_start_ms) + "–" +
        evFmtClock(lp.plan_next_end_ms) + "." + kwPlanned +
        " The planner picks the cheapest hours before your target.";
    } else if (lp.surplus_only) {
      text = "PV surplus only — charges when solar exceeds house load.";
    } else if (!hasSchedule) {
      text = "No charging plan yet. Set a ready time, or choose Charge now.";
      tone = "var(--text)";
    } else {
      text = "No charge window yet. Choose Charge now to charge at once.";
    }
    if (lp.plan_pending && !lp.manual_active && text && text.indexOf("Updating the charging plan") < 0) text += " Updating the charging plan…";
    if (lp.manual_save_error) text = (text ? text + " " : "") + "This choice is active now, but could not be saved for restart. FTW is retrying.";
    else if (lp.manual_save_pending === true) text = (text ? text + " " : "") + "This choice is active now. Saving it for restart…";
    if (!text) return null;
    var p = document.createElement("p");
    p.style.color = tone;
    p.style.margin = "0 0 0.6rem 0";
    p.style.padding = "0.35rem 0.5rem";
    p.style.borderLeft = "3px solid var(--accent, #888)";
    p.style.background = "color-mix(in srgb, var(--accent, #888) 8%, transparent)";
    p.textContent = text;
    return p;
  }

  // Keep controls mounted while polling so editing never loses focus.
  var statusTableEl = null;
  var evPlanEl = null;   // { el, update } from buildEvPlanView
  var evPlanLpId = null;
  var evControlsEl = null;
  var evControlsLpId = null;
  var evBoostEl = null;  // { el, update } from buildEvBoostView
  var evBoostLpId = null;
  var evBoostDetails = null;
  var schedNeedsRebuild = false;
  var manualNeedsRebuild = false;

  // Detect whether the site has any PV driver configured. Used to hide
  // the "surplus charge from PV" option on PV-less sites where the
  // bat-SoC unlock wouldn't have anything to grab anyway.
  function siteHasPV(status) {
    if (!status || !status.drivers) return false;
    for (var k in status.drivers) {
      if (Object.prototype.hasOwnProperty.call(status.drivers, k)) {
        var dr = status.drivers[k];
        if (dr && typeof dr.pv_w === "number") return true;
      }
    }
    return false;
  }

  var evReading = false;
  var evReadPromise = null;
  var evLastLp = null;
  function refreshEvModal() {
    if (evReading) return evReadPromise;
    evReading = true;
    var requestedDriver = evModalDriver;
    // Pass driver query if known so the backend can scope the response
    // to the clicked planet (multi-EV setups). Falls back to whatever
    // the backend returns when no driver filter is honored.
    var url = "/api/ev/status" + (evModalDriver ? "?driver=" + encodeURIComponent(evModalDriver) : "");
    // siteHasPV is a static-per-config check, so we read the most
    // recent payload cached by fetchStatus() instead of issuing a
    // duplicate /api/status fetch on every 5 s modal tick. Falls back
    // to "no PV" until the dashboard's own fetchStatus lands once.
    evReadPromise = Promise.all([
      // Local API reads.
      boundedApiRead(url, function (r) { if (!r.ok) throw new Error("Charger status unavailable"); return r.json(); }),
      boundedApiRead("/api/loadpoints", function (r) { if (!r.ok) throw new Error("Charging settings unavailable"); return r.json(); }),
    ]).then(function (results) {
      if (requestedDriver !== evModalDriver || evModal.classList.contains("hidden")) return;
      var problem = evModalBody.querySelector('.ev-read-problem');
      if (problem) problem.remove();
      if (statusTableEl) statusTableEl.hidden = false;
      var d = results[0];
      var lps = results[1];
      var status = lastStatusPayload;
      var hasLoadpoints = lps && Array.isArray(lps.loadpoints) && lps.loadpoints.length > 0;
      var carConnected = d && d.connected !== false;
      // Hard short-circuit only when there's NOTHING to show: no
      // active EV AND no configured loadpoint. Otherwise we fall
      // through so the schedule editor stays reachable — operators
      // routinely want to set tomorrow morning's target before
      // plugging in tonight, and the schedule is LP state (persisted
      // across restarts), not driver state.
      if (!carConnected && !hasLoadpoints) {
        setEvModalMessage("No EV charger connected");
        statusTableEl = null;
        evPlanEl = null;
        evPlanLpId = null;
        evBoostEl = null;
        evBoostLpId = null;
        evControlsEl = null;
        evControlsLpId = null;
        return;
      }
      // Status table: replace in place so the rest of the modal body
      // (including any mounted schedule section) is untouched. On the
      // very first call evModalBody may still contain the placeholder
      // from setEvModalMessage; wipe only when we have no anchor yet.
      // When no car is connected but loadpoints exist, render a
      // dim placeholder note in place of the live status table so
      // the modal still has a header before the schedule editor.
      var freshStatus;
      if (carConnected) {
        freshStatus = document.createElement("details");
        freshStatus.open = !!(statusTableEl && statusTableEl.open);
        var detailsLabel = document.createElement("summary");
        detailsLabel.textContent = "Charger details";
        freshStatus.appendChild(detailsLabel);
        freshStatus.appendChild(renderEvStatusTable(d));
      } else {
        freshStatus = document.createElement("p");
        freshStatus.style.color = "var(--text-dim)";
        freshStatus.style.fontStyle = "italic";
        freshStatus.style.margin = "0 0 0.6rem 0";
        freshStatus.textContent = "No car connected. Set a ready time, or plug in and choose Charge now.";
      }
      if (statusTableEl && statusTableEl.parentNode === evModalBody) {
        evModalBody.replaceChild(freshStatus, statusTableEl);
      } else {
        evModalBody.textContent = "";
        evModalBody.appendChild(freshStatus);
      }
      statusTableEl = freshStatus;

      // Match the modal's driver to a configured loadpoint; the
      // surplus-only control only makes sense when the driver is
      // wired to one. With no driver filter we pick the first
      // plugged-in loadpoint as a best-effort fallback.
      var matched = null;
      if (lps && Array.isArray(lps.loadpoints) && lps.loadpoints.length > 0) {
        if (evModalDriver) {
          for (var i = 0; i < lps.loadpoints.length; i++) {
            if (lps.loadpoints[i].driver_name === evModalDriver) {
              matched = lps.loadpoints[i];
              break;
            }
          }
        }
        // Prefer a plugged-in loadpoint when no driver filter is active —
        // that's the one the operator is most likely thinking about. Fall
        // back to the first configured loadpoint so the schedule editor
        // is still reachable when no car is currently connected (the
        // schedule is persistent loadpoint state, not driver state, and
        // operators routinely want to set tomorrow morning's target
        // before plugging in tonight).
        if (!matched && !evModalDriver) {
          for (var j = 0; j < lps.loadpoints.length; j++) {
            if (lps.loadpoints[j].plugged_in) { matched = lps.loadpoints[j]; break; }
          }
        }
        if (!matched && !evModalDriver) {
          matched = lps.loadpoints[0];
        }
      }
      if (!carConnected && matched && matched.schedule && (matched.schedule.finish_at_vehicle_limit === true || matched.schedule.soc > 0)) {
        freshStatus.textContent = matched.goal_complete === true
          ? "No car connected. The car confirmed this goal is complete. " + (matched.schedule.recurring
            ? "The recurring schedule remains saved." : "Set a new goal for the next charge.")
          : "No car connected. This goal is saved and applies when you plug in." + (matched.plan_pending ? " Updating the plan…" : matched.plan_outdated ? " Charging times are unavailable." : "");
      }
      evLastLp = matched;
      if (matched && matched.charger && !matched.charger.available) {
        var oldReport = document.createElement("p");
        oldReport.textContent = matched.charger.updated_at_ms
          ? "Last charger report: " + evFmtClock(matched.charger.updated_at_ms) + " (out of date)."
          : "Waiting for the charger's first status report.";
        evModalBody.replaceChild(oldReport, statusTableEl);
        statusTableEl = oldReport;
      }
      var setupNote = evModalBody.querySelector(".ev-setup-note");
      if (!matched && lps) {
        if (!setupNote) {
          setupNote = document.createElement("p");
          setupNote.className = "ev-setup-note";
          setupNote.setAttribute("role", "status");
          evModalBody.insertBefore(setupNote, statusTableEl.nextSibling);
        }
        setupNote.textContent = "FTW can read this charger, but charging control is not set up. Open Settings → Chargers and add the charger.";
      } else if (setupNote) {
        setupNote.remove();
      }
      // A charger whose driver only reads it: the plan and the charge buttons
      // below cannot move it, so the modal says so first.
      var readOnlyNote = evModalBody.querySelector(".ev-read-only-note");
      var readOnly = window.FTWDriverControl ? window.FTWDriverControl.loadpointNote(matched) : null;
      if (readOnly) {
        if (!readOnlyNote) {
          readOnlyNote = document.createElement("p");
          readOnlyNote.className = "ev-read-only-note read-only-note";
          readOnlyNote.setAttribute("role", "status");
          evModalBody.insertBefore(readOnlyNote, evModalBody.firstChild);
        }
        readOnlyNote.textContent = window.FTWDriverControl.sentence(readOnly);
      } else if (readOnlyNote) {
        readOnlyNote.remove();
      }
      // Plan view: what the box will do with this car (one sentence +
      // the planned windows on a 24 h track) and the car's charge level,
      // which the plan is built from. Mounted once per loadpoint so the
      // slider survives polls; update() redraws the rest every tick.
      if (matched) {
        if (evPlanEl == null || evPlanLpId !== matched.id) {
          if (evPlanEl && evPlanEl.el.parentNode === evModalBody) {
            evModalBody.removeChild(evPlanEl.el);
          }
          evPlanEl = buildEvPlanView(matched, d);
          evPlanLpId = matched.id;
          evModalBody.insertBefore(evPlanEl.el, statusTableEl);
        } else {
          evPlanEl.update(matched, d);
          if (evPlanEl.el.parentNode !== evModalBody) {
            evModalBody.insertBefore(evPlanEl.el, statusTableEl);
          }
        }
      } else if (evPlanEl) {
        if (evPlanEl.el.parentNode === evModalBody) {
          evModalBody.removeChild(evPlanEl.el);
        }
        evPlanEl = null;
        evPlanLpId = null;
      }
      if (matched) {
        // Rebuild only for a changed charger or a removed goal.
        var supportsVehicleLimit = lps.vehicle_limit_goal_supported === true;
        var fixedKey = matched.fixed_charge && JSON.stringify([matched.fixed_charge, matched.phases,
          matched.min_charge_w, matched.max_charge_w, matched.allowed_steps_w]);
        var lpChanged = evControlsEl == null || evControlsLpId !== matched.id ||
          evControlsEl.fixedKey !== fixedKey ||
          evControlsEl.vehicleLimitSupported !== supportsVehicleLimit;
        if (lpChanged || schedNeedsRebuild || manualNeedsRebuild) {
          if (evControlsEl && evControlsEl.parentNode === evModalBody) {
            evModalBody.removeChild(evControlsEl);
          }
          evControlsEl = buildEvControls(matched, siteHasPV(status), supportsVehicleLimit);
          evControlsEl.fixedKey = fixedKey;
          evControlsLpId = matched.id;
          schedNeedsRebuild = false;
          manualNeedsRebuild = false;
          evModalBody.appendChild(evControlsEl);
        } else if (evControlsEl.parentNode !== evModalBody) {
          // Modal was previously closed: body got wiped but our cached
          // section is still valid — re-attach.
          evModalBody.appendChild(evControlsEl);
        }
      } else {
        if (evControlsEl && evControlsEl.parentNode === evModalBody) {
          evModalBody.removeChild(evControlsEl);
        }
        evControlsEl = null;
        evControlsLpId = null;
      }
      if (matched && evControlsEl && statusTableEl) evModalBody.appendChild(statusTableEl);
      if (matched && evControlsEl && typeof evControlsEl.update === "function") {
        evControlsEl.update(matched, d);
      }
      // Boost from the home battery: one control, below the goal, for
      // whichever mode the loadpoint is in. Mounted once per loadpoint
      // (the reserve slider keeps its value); update() redraws state
      // every poll. Always kept last so a controls rebuild cannot land
      // underneath it.
      if (matched) {
        if (evBoostEl == null || evBoostLpId !== matched.id) {
          if (evBoostEl && evBoostEl.el.parentNode === evModalBody) {
            evModalBody.removeChild(evBoostEl.el);
          }
          if (evBoostDetails && evBoostDetails.parentNode === evModalBody) evBoostDetails.remove();
          evBoostEl = buildEvBoostView(matched, status);
          evBoostLpId = matched.id;
          evBoostDetails = document.createElement("details");
          var boostSummary = document.createElement("summary");
          boostSummary.textContent = "Use the home battery";
          evBoostDetails.appendChild(boostSummary);
          evBoostDetails.appendChild(evBoostEl.el);
        } else {
          evBoostEl.update(matched, status);
        }
        if (evModalBody.lastChild !== evBoostDetails) {
          evModalBody.appendChild(evBoostDetails);
        }
      } else if (evBoostEl) {
        if (evBoostDetails && evBoostDetails.parentNode === evModalBody) evBoostDetails.remove();
        evBoostEl = null;
        evBoostLpId = null;
      }
    }).catch(function () {
      if (requestedDriver !== evModalDriver || evModal.classList.contains("hidden")) return;
      var problem = evModalBody.querySelector('.ev-read-problem');
      if (!problem) {
        problem = document.createElement("p");
        problem.className = "ev-read-problem";
        problem.setAttribute("role", "alert");
        evModalBody.prepend(problem);
      }
      problem.textContent = "Waiting for current charger status. FTW cannot confirm whether the car is charging. Trying again…";
      if (statusTableEl) statusTableEl.hidden = true;
      if (evLastLp) {
        var stale = Object.assign({}, evLastLp, {
          read_unavailable: true,
          charger: { known: true, available: false },
          manual: Object.assign({}, evLastLp.manual, { state: "unavailable" }),
        });
        if (evControlsEl && evControlsEl.update) evControlsEl.update(stale, null);
        if (evPlanEl) evPlanEl.update(stale, null);
      }
    }).finally(function () { evReading = false; });
    return evReadPromise;
  }

  function refreshEvModalAfterWrite() {
    if (evReading) return evReadPromise.then(function () { return refreshEvModal(); });
    return refreshEvModal();
  }

  // Stop reasons the controller reports for a battery boost lease, in
  // the operator's words. Unknown reasons fall back to the raw token.
  var EV_BOOST_STOP_LABELS = {
    cancelled: "stopped by you",
    expired: "time limit reached",
    vehicle_unplugged: "car unplugged",
    ev_target_reached: "car target reached",
    departure_reached: "departure time reached",
    surplus_only: "PV only took priority",
    site_safety_block: "site-meter safety stopped it",
    loadpoint_driver_unavailable: "charger driver unavailable",
    battery_unavailable: "home battery unavailable",
    battery_reserve_reached: "home battery reached its reserve",
    battery_hold: "a battery hold took priority",
    core_mode: "the site mode does not allow it",
    fuse_safety_block: "fuse protection stopped it",
    import_limit_block: "the hourly import limit stopped it",
    restart_lease_invalid: "the saved lease was no longer safe after a restart",
  };

  function evFmtRemaining(ms) {
    var leftS = Math.max(0, Math.ceil((ms - Date.now()) / 1000));
    var h = Math.floor(leftS / 3600);
    var m = Math.ceil((leftS % 3600) / 60);
    return h > 0 ? h + " h " + m + " min" : m + " min";
  }

  // buildEvBoostView — the one way to let the home battery help the car.
  // A per-loadpoint, time-boxed lease with a reserve the house keeps
  // (POST/DELETE /api/loadpoints/{id}/battery_boost); the controller ends
  // it on its own with a reason the view names. Replaces the site-wide
  // battery_covers_ev toggle that used to sit here: that setting had no
  // time limit and no reserve. A site that still has it on sees one
  // line about it here with a way to turn it off, so the state is never
  // hidden. Mounted once per loadpoint; update() runs on every poll.
  function buildEvBoostView(lp, status) {
    var box = document.createElement("div");
    box.style.marginTop = "0.9rem";
    box.style.paddingTop = "0.6rem";
    box.style.borderTop = "1px solid var(--line)";

    var eyebrow = document.createElement("div");
    eyebrow.textContent = "Boost from home battery";
    eyebrow.style.fontFamily = "var(--mono)";
    eyebrow.style.fontSize = "0.7rem";
    eyebrow.style.letterSpacing = "0.18em";
    eyebrow.style.textTransform = "uppercase";
    eyebrow.style.color = "var(--text-dim)";
    eyebrow.style.marginBottom = "0.45rem";
    box.appendChild(eyebrow);

    // Active state.
    var activeRow = document.createElement("div");
    activeRow.style.display = "flex";
    activeRow.style.alignItems = "center";
    activeRow.style.gap = "0.6rem";
    var activeText = document.createElement("div");
    activeText.style.flex = "1";
    activeText.style.fontSize = "0.9rem";
    var stopBtn = document.createElement("button");
    stopBtn.type = "button";
    stopBtn.textContent = "Stop boost";
    stopBtn.style.padding = "0.35rem 0.7rem";
    stopBtn.style.border = "1px solid var(--line)";
    stopBtn.style.borderRadius = "4px";
    stopBtn.style.cursor = "pointer";
    stopBtn.style.background = "transparent";
    stopBtn.style.color = "var(--fg)";
    activeRow.appendChild(activeText);
    activeRow.appendChild(stopBtn);
    box.appendChild(activeRow);

    // Idle state: reserve + duration + start.
    var form = document.createElement("div");
    var copy = document.createElement("small");
    copy.style.display = "block";
    copy.style.color = "var(--text-dim)";
    copy.style.marginBottom = "0.5rem";
    copy.textContent = "Let the home battery feed the car for a while. Fuse, reserve and battery-health limits still apply.";
    form.appendChild(copy);
    var hdr = sliderHeader("Keep home battery above", "30%");
    form.appendChild(hdr.row);
    var reserve = fullWidthSlider(30, hdr.value);
    reserve.min = "5";
    reserve.setAttribute("aria-label", "Home battery reserve, percent");
    form.appendChild(reserve);
    var durRow = document.createElement("div");
    durRow.style.display = "flex";
    durRow.style.alignItems = "center";
    durRow.style.gap = "0.6rem";
    durRow.style.margin = "0.55rem 0";
    var durLbl = document.createElement("span");
    durLbl.textContent = "For";
    durLbl.style.fontFamily = "var(--mono)";
    durLbl.style.fontSize = "0.68rem";
    durLbl.style.letterSpacing = "0.14em";
    durLbl.style.textTransform = "uppercase";
    durLbl.style.color = "var(--text-dim)";
    var dur = document.createElement("select");
    [["1800", "30 min"], ["3600", "1 h"], ["7200", "2 h"], ["14400", "4 h"]].forEach(function (o) {
      var opt = document.createElement("option");
      opt.value = o[0];
      opt.textContent = o[1];
      if (o[0] === "3600") opt.selected = true;
      dur.appendChild(opt);
    });
    dur.style.flex = "1";
    var startBtn = document.createElement("button");
    startBtn.type = "button";
    startBtn.style.padding = "0.4rem 0.8rem";
    startBtn.style.border = "none";
    startBtn.style.borderRadius = "4px";
    startBtn.style.cursor = "pointer";
    startBtn.style.fontWeight = "600";
    startBtn.style.background = "var(--accent-e)";
    startBtn.style.color = "var(--on-accent)";
    function renderStartLabel() { startBtn.textContent = "Boost for " + dur.options[dur.selectedIndex].textContent; }
    renderStartLabel();
    dur.addEventListener("change", renderStartLabel);
    durRow.appendChild(durLbl);
    durRow.appendChild(dur);
    durRow.appendChild(startBtn);
    form.appendChild(durRow);
    var blocked = document.createElement("small");
    blocked.style.display = "block";
    blocked.style.color = "var(--text-dim)";
    form.appendChild(blocked);
    box.appendChild(form);

    var msg = document.createElement("small");
    msg.style.display = "block";
    msg.style.color = "var(--text-dim)";
    msg.style.minHeight = "1em";
    msg.style.marginTop = "0.3rem";
    msg.setAttribute("aria-live", "polite");
    box.appendChild(msg);

    // Older site-wide setting, shown only while it is on.
    var legacy = document.createElement("div");
    legacy.style.display = "flex";
    legacy.style.alignItems = "center";
    legacy.style.gap = "0.6rem";
    legacy.style.marginTop = "0.6rem";
    legacy.style.padding = "0.4rem 0.5rem";
    legacy.style.borderLeft = "3px solid var(--accent, #888)";
    legacy.style.background = "color-mix(in srgb, var(--accent, #888) 8%, transparent)";
    var legacyText = document.createElement("small");
    legacyText.style.flex = "1";
    legacyText.textContent = "Site-wide battery cover is on (older setting): the home battery feeds the car with no time limit and no reserve.";
    var legacyOff = document.createElement("button");
    legacyOff.type = "button";
    legacyOff.textContent = "Turn off";
    legacyOff.style.padding = "0.3rem 0.6rem";
    legacyOff.style.border = "1px solid var(--line)";
    legacyOff.style.borderRadius = "4px";
    legacyOff.style.cursor = "pointer";
    legacyOff.style.background = "transparent";
    legacyOff.style.color = "var(--fg)";
    legacy.appendChild(legacyText);
    legacy.appendChild(legacyOff);
    box.appendChild(legacy);

    // Self (manual) follows the raw grid meter, so the battery covers the car
    // as any other load, with no boost and no reserve.
    var selfNote = document.createElement("small");
    selfNote.style.display = "none";
    selfNote.style.marginTop = "0.6rem";
    selfNote.style.padding = "0.4rem 0.5rem";
    selfNote.style.borderLeft = "3px solid var(--accent, #888)";
    selfNote.style.background = "color-mix(in srgb, var(--accent, #888) 8%, transparent)";
    selfNote.textContent = "Self (manual) is on: the home battery also covers the car. Choose Passive or Active arbitrage to keep the battery for the house.";
    box.appendChild(selfNote);

    startBtn.addEventListener("click", function () {
      var r = parseInt(reserve.value, 10);
      if (!isFinite(r) || r < 5 || r > 100) { msg.textContent = "Reserve must be 5–100 %."; return; }
      startBtn.disabled = true;
      msg.textContent = "Starting boost…";
      // CONTROL write — strict (FIX-B): time-boxed battery boost lease.
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/battery_boost", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          duration_s: parseInt(dur.value, 10),
          min_battery_soc: r / 100,
        }),
      }).then(function (res) { return res.json().then(function (j) { return { ok: res.ok, body: j }; }); })
        .then(function (res) {
          startBtn.disabled = false;
          if (res.ok) { msg.textContent = ""; refreshEvModalAfterWrite(); }
          else { msg.textContent = (res.body && res.body.error) || "Boost could not start."; }
        }).catch(function (e) { startBtn.disabled = false; msg.textContent = "Boost could not start: " + e.message; });
    });

    stopBtn.addEventListener("click", function () {
      stopBtn.disabled = true;
      msg.textContent = "Stopping boost…";
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/battery_boost", { method: "DELETE" })
        .then(function (res) {
          stopBtn.disabled = false;
          if (res.ok) { msg.textContent = ""; refreshEvModalAfterWrite(); }
          else { msg.textContent = "Boost could not be stopped."; }
        }).catch(function (e) { stopBtn.disabled = false; msg.textContent = "Boost could not be stopped: " + e.message; });
    });

    legacyOff.addEventListener("click", function () {
      legacyOff.disabled = true;
      setBatteryCoversEV(false);
      msg.textContent = "Site-wide battery cover turned off.";
    });

    function update(lpNow, statusNow) {
      var boost = (lpNow && lpNow.battery_boost) || { state: "inactive", active: false };
      var active = !!boost.active;
      activeRow.style.display = active ? "flex" : "none";
      form.hidden = active;
      if (active) {
        activeText.textContent = "Active · " + evFmtRemaining(boost.expires_at_ms) + " left · home battery kept above " +
          Math.round((boost.min_battery_soc || 0) * 100) + " %.";
      } else {
        var why = "";
        if (!lpNow.plugged_in) why = "Plug in the car first.";
        else if (lpNow.surplus_only) why = "Turn off PV only first.";
        startBtn.disabled = !!why;
        startBtn.style.opacity = why ? "0.5" : "1";
        var last = boost.stop_reason
          ? "Last boost ended: " + (EV_BOOST_STOP_LABELS[boost.stop_reason] || boost.stop_reason) + "."
          : "";
        blocked.textContent = why || last;
      }
      var coverOn = !!(statusNow && statusNow.battery_covers_ev);
      legacy.style.display = coverOn ? "flex" : "none";
      if (!coverOn) legacyOff.disabled = false;
      // A solar-only car is kept off the battery in every mode.
      var solarOnly = !!(lpNow && lpNow.surplus_only && !lpNow.manual_active);
      selfNote.style.display = statusNow && statusNow.mode === "self_consumption" && !coverOn && !solarOnly ? "block" : "none";
    }

    update(lp, status);
    return { el: box, update: update };
  }

  // buildManualChargeSection renders the Tesla-style manual override: an
  // amp slider (range = the charger's minimum up to evChargeNowTopW) plus Start /
  // Stop. Start pins a persistent manual hold at the slider's amps,
  // which overrides surplus_only and the plan (the fuse clamp still
  // applies); Stop clears the hold and drops back to whatever mode the
  // loadpoint is in (PV-surplus-only if that toggle is on). The amperage
  // is sent as watts (power_w = A × phases × voltage); the driver
  // converts back to amps given the wallbox it's talking to.
  function evIsPaused(lp) {
    return !!(lp && !lp.manual_restore_unconfirmed && lp.manual_active && (lp.manual_charge_w === 0 ||
      lp.manual && (lp.manual.requested_w === 0 || lp.manual.state === "paused" || lp.manual.state === "pausing")));
  }

  // evChargeNowTopW is the most a hold can order. Core treats the hold as a
  // ceiling and floors it to the step table within max_charge_w, so a
  // one-phase charger rated 7,360 W with a table that stops at 3,680 W
  // charges at 16 A, not 32.
  function evChargeNowTopW(lp) {
    var maxW = (lp && lp.max_charge_w) || 0;
    var steps = lp && Array.isArray(lp.allowed_steps_w) ? lp.allowed_steps_w : [];
    var topW = 0;
    steps.forEach(function (w) {
      if (w > topW && (maxW <= 0 || w <= maxW)) topW = w;
    });
    return topW || maxW;
  }

  // evChargeNowEndsAt is when a Charge now with a time hands the car back to
  // the plan, or 0 when it runs until the owner stops it. The apps set a time.
  function evChargeNowEndsAt(lp) {
    var ends = lp && lp.manual_active && lp.manual ? Number(lp.manual.expires_at_ms) : 0;
    return ends > Date.now() ? ends : 0;
  }

  function buildManualChargeSection(lp) {
    var phases = (lp && lp.phases) || 3;
    var voltage = (lp && lp.voltage_v) || 230;
    var perA = phases * voltage; // watts per amp
    function wToA(w) { return perA > 0 ? w / perA : 0; }
    function aToW(a) { return Math.round(a * perA); }

    var minA = Math.max(1, Math.round(wToA((lp && lp.min_charge_w) || 0)) || 6);
    var topW = evChargeNowTopW(lp);
    var fixed = lp.fixed_charge;
    var problem = fixed && fixed.problem;
    if (fixed && !problem && fixed.site_max_w && topW > fixed.site_max_w) {
      problem = fixed.setup_problem || "The saved step exceeds the site's " + fixed.site_max_w +
        " W limit. Review the " + fixed.step_w + " W step in Settings > Chargers.";
    } else if (fixed && !problem && (phases !== fixed.phases || topW < fixed.required_w)) {
      problem = fixed.setup_problem || "Start and stop only. This charger needs at least " + fixed.required_w +
        " W on " + fixed.phases + (fixed.phases === 1 ? " phase." : " phases.") + " Review the step in Settings > Chargers.";
    }
    // No charger runs below 6 A a phase: Core orders a top below that at
    // 6 A (srcfl/ftw#1861).
    if (topW > 0 && topW < aToW(6)) { topW = aToW(6); }
    var maxA = Math.round(wToA(topW)) || 16;
    if (maxA <= minA) { maxA = minA + 1; }
    // orderW is the hold a slider position sends. The top sends the top step
    // itself: a step off whole amps rounds down, and Core floors the rounded
    // watts to the step below (10,400 W at 3 × 230 V reads 15 A, and
    // 15 A = 10,350 W orders 9,700 W).
    function orderW(a) { return (fixed || a >= maxA) && topW > 0 ? topW : aToW(a); }
    // orderA is the current that order names: the top is the top step's.
    function orderA(a) { return fixed ? fixed.amps : Math.round(wToA(orderW(a))); }

    var active = !!(lp && lp.manual_active);
    var curA = active ? Math.round(wToA((lp && lp.manual_charge_w) || 0)) : maxA;
    if (curA < minA) { curA = minA; }
    if (curA > maxA) { curA = maxA; }

    // Manual charge has no SoC gate. The estimate is a guess when the
    // charger cannot read the car, and gating Start on it left the
    // operator with a button that released itself on the next tick
    // whenever the guess already sat at the target. Start runs until the
    // car stops asking for current, Stop, or unplug; the plan takes over
    // again after that.

    var box = document.createElement("div");
    box.style.marginTop = "0.75rem";
    box.style.paddingTop = "0.6rem";
    box.style.borderTop = "1px solid var(--line)";

    var eyebrow = document.createElement("div");
    eyebrow.textContent = "Charge now is active";
    eyebrow.hidden = !active;
    eyebrow.style.fontFamily = "var(--mono)";
    eyebrow.style.fontSize = "0.7rem";
    eyebrow.style.letterSpacing = "0.18em";
    eyebrow.style.textTransform = "uppercase";
    eyebrow.style.color = "var(--text-dim)";
    eyebrow.style.marginBottom = "0.45rem";
    box.appendChild(eyebrow);

    // Slider + live readout.
    var row = document.createElement("div");
    row.style.display = "flex";
    row.style.alignItems = "center";
    row.style.gap = "0.6rem";

    var slider = document.createElement("input");
    slider.type = "range";
    slider.min = String(minA);
    slider.max = String(maxA);
    slider.step = "1";
    slider.value = String(curA);
    slider.setAttribute("aria-label", "Charging current");
    slider.style.flex = "1";
    slider.style.accentColor = "var(--accent-e)";

    var readout = document.createElement("div");
    readout.style.fontFamily = "var(--mono)";
    readout.style.fontSize = "0.9rem";
    readout.style.minWidth = "6.5em";
    readout.style.textAlign = "right";
    readout.style.color = "var(--fg)";
    function renderReadout() {
      var a = parseInt(slider.value, 10) || minA;
      readout.textContent = orderA(a) + " A · " + (orderW(a) / 1000).toFixed(1) + " kW";
    }
    renderReadout();
    var currentEditingUntil = 0;
    slider.addEventListener("input", function () { currentEditingUntil = Date.now() + 1500; renderReadout(); });

    row.appendChild(slider);
    row.appendChild(readout);
    row.hidden = !!fixed || !active;
    row.style.display = row.hidden ? "none" : "flex";
    box.appendChild(row);

    // Status line.
    var status = document.createElement("small");
    status.style.display = "block";
    status.style.color = "var(--text-dim)";
    status.style.marginTop = "0.35rem";
    status.style.minHeight = "1em";
    status.setAttribute("role", "status");
    status.setAttribute("aria-live", "polite");
    var idleText = "Starts at up to " + orderA(maxA) + " A · " + (orderW(maxA) / 1000).toFixed(1) + " kW. Ignores the goal and solar rule until you return to the plan or unplug.";
    var activeText = "Changes apply when you release the slider.";
    if (fixed) {
      idleText = "Start and stop only. Requests " + fixed.amps + " A per phase when " + topW + " W fits. Ignores the goal and solar rule until you return to the plan or unplug.";
      activeText = "Start and stop only. Pause charging or return to the plan to end this request.";
      if (fixed.own_load_balancing && fixed.start_w > 0) {
        idleText = "Start and stop only. Starts when " + fixed.start_w + " W fits; the charger then sets its own current, up to " + fixed.amps +
          " A per phase. Ignores the goal and solar rule until you return to the plan or unplug.";
      }
    }
    status.textContent = problem || (active ? activeText : idleText);
    box.appendChild(status);

    // Start / Stop buttons.
    var btnRow = document.createElement("div");
    btnRow.style.display = "flex";
    btnRow.style.gap = "0.5rem";
    btnRow.style.marginTop = "0.5rem";

    var startBtn = document.createElement("button");
    startBtn.type = "button";
    startBtn.textContent = "Charge now";
    startBtn.hidden = active;
    startBtn.disabled = !!problem;
    startBtn.style.flex = "1";
    startBtn.style.padding = "0.4rem 0.6rem";
    startBtn.style.border = "none";
    startBtn.style.borderRadius = "4px";
    startBtn.style.cursor = "pointer";
    startBtn.style.fontWeight = "600";
    startBtn.style.background = "var(--accent-e)";
    startBtn.style.color = "var(--on-accent)";

    var stopBtn = document.createElement("button");
    stopBtn.type = "button";
    stopBtn.textContent = "Return to plan";
    stopBtn.style.flex = "1";
    stopBtn.style.padding = "0.4rem 0.6rem";
    stopBtn.style.border = "1px solid var(--line)";
    stopBtn.style.borderRadius = "4px";
    stopBtn.style.cursor = "pointer";
    stopBtn.style.background = "transparent";
    stopBtn.style.color = "var(--fg)";
    stopBtn.hidden = !active;
    stopBtn.disabled = !active;
    stopBtn.style.opacity = active ? "1" : "0.5";

    var pauseBtn = stopBtn.cloneNode(false);
    pauseBtn.textContent = "Pause charging";
    pauseBtn.hidden = false;
    pauseBtn.disabled = false;
    pauseBtn.style.opacity = "1";
    btnRow.appendChild(startBtn);
    btnRow.appendChild(pauseBtn);
    btnRow.appendChild(stopBtn);
    box.appendChild(btnRow);

    // Live state. The section is mounted once per loadpoint; update() runs
    // on every poll and rewrites the status line from lp.manual, so what the
    // operator reads follows the charger instead of the click. A message
    // written by a click holds the line until the box shows the new state.
    var lastLp = lp;
    var lastD = null;
    var busy = false;
    var holdLineUntil = 0;
    function endsText() {
      var ends = evChargeNowEndsAt(lastLp);
      return ends ? "Back to the plan at " + new Date(ends).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) + ". " : "";
    }
    function renderStatus() {
      var on = !!(lastLp && lastLp.manual_active);
      var paused = evIsPaused(lastLp);
      var restore = !!lastLp.manual_restore_unconfirmed;
      if (!busy && paused && lastLp.manual && lastLp.manual.state === "paused") holdLineUntil = 0;
      if (!busy) {
        stopBtn.hidden = !on && !restore;
        stopBtn.disabled = !on && !restore;
        eyebrow.hidden = !on || paused || restore;
        row.hidden = !!fixed || !on || paused || restore;
        row.style.display = row.hidden ? "none" : "flex";
        pauseBtn.hidden = paused;
        pauseBtn.disabled = false;
        stopBtn.textContent = paused || restore ? "Resume plan" : "Return to plan";
        stopBtn.style.opacity = on || restore ? "1" : "0.5";
        startBtn.hidden = on && !paused && !restore;
        if (!on || paused || restore) { slider.value = String(maxA); renderReadout(); }
        startBtn.disabled = !!problem;
      }
      if (busy || Date.now() < holdLineUntil) return;
      if (problem) { status.textContent = problem; return; }
      if (fixed && on && !paused && !restore && lastLp.manual_charge_w < fixed.required_w) {
        startBtn.hidden = false;
        status.textContent = "The current request is below the " + fixed.required_w + " W minimum. Choose Charge now for the full step.";
        return;
      }
      status.textContent = restore ? "Choose Charge now to request charging, Resume plan to use your goal, or Pause charging to request a stop." : paused ? "The goal and solar rule wait until you resume the plan. Charge now requests a start when there is room." : on ? endsText() + activeText : idleText;
    }
    function update(nextLp, d) {
      if (nextLp) lastLp = nextLp;
      if (d) lastD = d;
      if (!busy && Date.now() >= currentEditingUntil && lastLp.manual_active) {
        slider.value = String(Math.min(maxA, Math.max(minA, Math.round(wToA(lastLp.manual_charge_w || 0)))));
        renderReadout();
      }
      renderStatus();
    }

    // failOn turns an HTTP error into a rejection carrying the server's
    // reason, so a refused Start (403, 404, 409) never reads as success.
    function failOn(r) {
      if (r.ok) return r;
      return r.json().catch(function () { return {}; }).then(function (j) {
        throw new Error((j && j.error) || ("HTTP " + r.status));
      });
    }

    // forcedStart starts a charge off the grid once the operator confirmed
    // it. It goes through /api/ev/command with force_off_grid, the one
    // path that forces a charge; Pause, Return to plan and the slider keep
    // using manual_hold, and the force ends with the hold.
    function forcedStart() {
      if (busy) return;
      var a = parseInt(slider.value, 10) || minA;
      if (!offGridForceConfirmed(lp.driver_name || lp.id, a + " A · " + (orderW(a) / 1000).toFixed(1) + " kW")) return;
      busy = true;
      slider.disabled = true;
      stopBtn.disabled = true;
      startBtn.disabled = true;
      pauseBtn.disabled = true;
      status.textContent = "Asking FTW for a forced charge…";
      evWrite("/api/ev/command", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: "ev_start", driver: lp.driver_name, force_off_grid: true }),
      }).then(failOn).then(function () {
        busy = false;
        slider.disabled = false;
        status.textContent = "FTW received the forced charge. Waiting for the charger…";
        holdLineUntil = Date.now() + 6000;
        refreshEvModalAfterWrite();
      }).catch(function (e) {
        busy = false;
        slider.disabled = false;
        startBtn.disabled = false;
        stopBtn.disabled = !lastLp.manual_active;
        pauseBtn.disabled = false;
        status.textContent = "Request not confirmed: " + ((e && e.message) || "try again") + ".";
        holdLineUntil = Infinity;
      });
    }

    function requestCharge(pause) {
      pause = pause === true;
      if (busy) return;
      busy = true;
      slider.disabled = true;
      stopBtn.disabled = true;
      startBtn.disabled = true;
      var a = parseInt(slider.value, 10) || minA;
      pauseBtn.disabled = true;
      status.textContent = pause ? "Sending pause request…" : "Asking FTW for " + orderA(a) + " A…";
      // CONTROL write — strict (FIX-B): persistent manual hold (hold_s:0)
      // with no SoC release — see the note above the slider. A new current
      // keeps the time a running Charge now has left.
      var ends = pause || evIsPaused(lastLp) ? 0 : evChargeNowEndsAt(lastLp);
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/manual_hold", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          power_w: pause ? 0 : orderW(a),
          hold_s: ends ? Math.max(1, Math.round((ends - Date.now()) / 1000)) : 0,
          phase_mode: phases === 1 ? "1p" : "3p",
        }),
      }).then(failOn).then(function () {
        busy = false;
        slider.disabled = false;
        status.textContent = pause ? "Pause requested. Waiting for the charger to stop…" : "FTW received " + orderA(a) + " A. Waiting for the charger…";
        holdLineUntil = Date.now() + 6000;
        refreshEvModalAfterWrite(); // read the hold and charger response without rebuilding focused inputs
      }).catch(function (e) {
        busy = false;
        slider.disabled = false;
        startBtn.disabled = false;
        stopBtn.disabled = !lastLp.manual_active;
        pauseBtn.disabled = false;
        status.textContent = "Request not confirmed: " + ((e && e.message) || "try again") + ".";
        holdLineUntil = Infinity;
      });
    }
    // Off the grid Charge now is a forced charge: ask first. Elsewhere it is
    // the ordinary manual hold.
    startBtn.addEventListener("click", function () {
      if (problem) return;
      if (document.body && document.body.classList.contains("is-offgrid")) { forcedStart(); return; }
      requestCharge(false);
    });
    pauseBtn.addEventListener("click", function () { requestCharge(true); });
    slider.addEventListener("change", function () {
      if (fixed) return;
      if (lastLp.manual_active) requestCharge();
    });

    stopBtn.addEventListener("click", function () {
      busy = true;
      stopBtn.disabled = true;
      slider.disabled = true;
      startBtn.disabled = true;
      pauseBtn.disabled = true;
      status.textContent = "Returning to the plan…";
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/manual_hold", {
        method: "DELETE",
      }).then(failOn).then(function () {
        busy = false;
        slider.disabled = false;
        startBtn.disabled = false;
        pauseBtn.disabled = false;
        status.textContent = "The plan decides when to charge.";
        holdLineUntil = Date.now() + 6000;
        refreshEvModalAfterWrite();
      }).catch(function (e) {
        busy = false;
        slider.disabled = false;
        startBtn.disabled = false;
        stopBtn.disabled = false;
        pauseBtn.disabled = false;
        status.textContent = "Return to plan not confirmed: " + ((e && e.message) || "try again") + ".";
        holdLineUntil = Infinity;
      });
    });

    return { el: box, update: update };
  }

  // sliderHeader builds a "LABEL ............ value" row (mono uppercase
  // label on the left, mono accent value on the right) that sits above a
  // full-width slider, so the Current-charge and Target sliders read as a
  // consistent pair. Returns the row plus the value span — the caller
  // wires the slider's input event to update value.textContent.
  function sliderHeader(labelText, valueText) {
    var row = document.createElement("div");
    row.style.display = "flex";
    row.style.justifyContent = "space-between";
    row.style.alignItems = "baseline";
    row.style.marginBottom = "0.3rem";
    var lbl = document.createElement("span");
    lbl.textContent = labelText;
    lbl.style.fontFamily = "var(--mono)";
    lbl.style.fontSize = "0.68rem";
    lbl.style.letterSpacing = "0.14em";
    lbl.style.textTransform = "uppercase";
    lbl.style.color = "var(--text-dim)";
    var val = document.createElement("span");
    val.textContent = valueText;
    val.style.fontFamily = "var(--mono)";
    val.style.fontSize = "0.95rem";
    val.style.color = "var(--accent-e)";
    row.appendChild(lbl);
    row.appendChild(val);
    return { row: row, value: val };
  }

  // fullWidthSlider returns a 0–100 whole-percent range input spanning the
  // modal width, wired to update a value span on drag.
  function fullWidthSlider(initVal, valueSpan) {
    var s = document.createElement("input");
    s.type = "range";
    s.min = "0"; s.max = "100"; s.step = "1";
    s.value = String(initVal);
    s.style.width = "100%";
    s.style.margin = "0";
    s.style.accentColor = "var(--accent-e)";
    s.style.cursor = "pointer";
    s.addEventListener("input", function () { valueSpan.textContent = s.value + "%"; });
    return s;
  }

  // buildEvPlanView — the plug-in moment. Above the controls, the operator
  // sees what the box will do with this car: the plan-status sentence,
  // the planned charge windows drawn on a 24 h track, and right under
  // it the car's CURRENT charge, which is the input the plan is built
  // from. Chargers like Easee cannot read the car, so that value is an
  // estimate; correcting it should be the easiest thing in the modal.
  // The slider writes on release (POST /api/loadpoints/{id}/soc, which
  // replans before it answers) and the view refetches so the plan on
  // screen moves with the value. No button. Mounted once per loadpoint;
  // update() runs on every poll and leaves the slider alone while the
  // operator is dragging it.
  function buildEvPlanView(lp, d) {
    var box = document.createElement("div");
    box.style.margin = "0 0 0.6rem 0";

    var headline = null; // <p> from renderEvPlanStatus, or null

    var levels = document.createElement("div");
    levels.className = "ev-charge-levels";
    function levelColumn(label) {
      var col = document.createElement("div");
      var name = document.createElement("span"); name.textContent = label;
      var value = document.createElement("strong");
      var source = document.createElement("small");
      col.appendChild(name); col.appendChild(value); col.appendChild(source);
      levels.appendChild(col);
      return { value: value, source: source };
    }
    var currentLevel = levelColumn("Battery now");
    var carLimit = levelColumn("Car’s charge limit");
    var levelsNote = document.createElement("p");
    levelsNote.className = "ev-timeline-note";
    var planWrap = document.createElement("div");
    var timeline = null;
    var planUI = null;
    evPlanUI.then(function (ui) {
      if (!ui) throw new Error("Charging view unavailable");
      planUI = ui;
      timeline = ui.createChargingTimeline();
      planWrap.appendChild(timeline.el);
      update(lastLp, lastDriver);
    }).catch(function () { planWrap.textContent = "Charging details could not load. Reload to try again."; });

    // Car's current charge.
    var socWrap = document.createElement("div");
    socWrap.style.marginTop = "0.75rem";
    var hdr = sliderHeader("Update battery estimate", "—");
    socWrap.appendChild(hdr.row);
    var slider = fullWidthSlider(50, hdr.value);
    slider.setAttribute("aria-label", "Car's current charge, percent");
    socWrap.appendChild(slider);
    var note = document.createElement("small");
    note.style.display = "block";
    note.style.color = "var(--text-dim)";
    note.style.marginTop = "0.3rem";
    note.style.minHeight = "1em";
    socWrap.appendChild(note);

    box.appendChild(levels);
    box.appendChild(levelsNote);
    box.appendChild(socWrap);
    box.appendChild(planWrap);
    var capacityView = buildEvCapacityView(lp);
    box.appendChild(capacityView.el);

    // While the operator holds the slider (pointer down, or keyboard
    // input in the last moment), polls must not snap it back to the
    // server's value. Focus alone does not count: a range input keeps
    // focus after a drag, and the slider must still follow the box.
    var dragging = false;
    var lastInputAt = 0;
    var noteTimer = null;
    var socFailed = false;
    slider.addEventListener("pointerdown", function () { dragging = true; });
    ["pointerup", "pointercancel"].forEach(function (ev) {
      slider.addEventListener(ev, function () { dragging = false; });
    });
    slider.addEventListener("input", function () { lastInputAt = Date.now(); });
    function operatorHolds() { return dragging || socSaving || socPending !== null || (Date.now() - lastInputAt) < 1500; }

    function sourceNote(lpNow) {
      var src = (lpNow && lpNow.soc_source) || "";
      var retention = lpNow.soc_retention === "session"
        ? " FTW keeps this level for the same charging session, including after a box restart."
        : lpNow.soc_retention === "pending"
          ? " Saving this level for the current charging session…"
        : lpNow.soc_retention === "error"
          ? " This level could not be saved for a box restart. Enter it again before relying on the plan after restarting."
          : " This level must be entered again after a box restart.";
      if (src === "assumed") return "Battery level needs confirmation. The plan currently assumes " + Math.round(lpNow.current_soc * 100) + " %. Drag to match the car." + retention;
      if (src === "vehicle") return "The car reports its current level automatically.";
      if (src === "completed") return "The car stopped asking for charge. Its actual battery level is not confirmed. Drag to match the car.";
      return "Estimated from energy delivered. Drag to the real value and the plan follows." + retention;
    }

    var socPending = null;
    var socSaving = false;
    var socRevision = 0;
    function sendSoc() {
      if (socSaving || socPending === null) return;
      var v = socPending;
      var revision = socRevision;
      socPending = null;
      socSaving = true;
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/soc", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ soc: v / 100 }),
      }).then(function (r) { return r.json().then(function (j) { return { ok: r.ok, body: j }; }); })
        .then(function (res) {
          if (!(res.ok && res.body && res.body.ok)) throw new Error((res.body && res.body.error) || "FTW refused the change.");
          if (revision !== socRevision) return;
          note.textContent = "Charge level saved: " + v + " %." +
            (!(lastLp.schedule && (lastLp.schedule.finish_at_vehicle_limit === true || lastLp.schedule.soc > 0)) && !lastLp.manual_active && !lastLp.surplus_only
              ? " Set a ready time, or choose Charge now." : " Reading the updated plan…");
          noteTimer = setTimeout(function () { noteTimer = null; if (!socFailed) note.textContent = sourceNote(lastLp); }, 6000);
          refreshEvModalAfterWrite().then(function () {
            if (revision === socRevision && lastLp.soc_retention === "error") {
              if (noteTimer) { clearTimeout(noteTimer); noteTimer = null; }
              socFailed = true;
              note.textContent = "Charge level updated: " + v + " %. It could not be saved for a box restart.";
            }
          });
        }).catch(function (e) {
          if (revision === socRevision) { socFailed = true; note.textContent = "Charge level not confirmed: " + e.message; }
        }).finally(function () {
          socSaving = false;
          if (socPending !== null) sendSoc();
        });
    }
    slider.addEventListener("change", function () {
      var v = parseInt(slider.value, 10);
      if (!isFinite(v) || v < 0 || v > 100) return;
      if (noteTimer) { clearTimeout(noteTimer); noteTimer = null; }
      socRevision++;
      socFailed = false;
      socPending = v;
      note.textContent = "Sending charge level: " + v + " %…";
      sendSoc();
    });

    var lastLp = lp;

    var lastDriver = d;

    function update(lpNow, dNow) {
      lastLp = lpNow;
      lastDriver = dNow;
      capacityView.update(lpNow);
      var fresh = renderEvPlanStatus(lpNow, dNow);
      if (headline && headline.parentNode === box) {
        if (fresh) { box.replaceChild(fresh, headline); } else { box.removeChild(headline); }
      } else if (fresh) {
        box.insertBefore(fresh, levels);
      }
      headline = fresh;
      if (timeline) timeline.update(lpNow);
      var info = planUI && planUI.chargingLevels(lpNow);
      if (info) {
        currentLevel.value.textContent = info.now;
        currentLevel.source.textContent = info.source;
        carLimit.value.textContent = info.limit;
        carLimit.source.textContent = info.limitSource;
        levelsNote.textContent = info.explanation;
      }
      levels.hidden = !lpNow.plugged_in;
      levelsNote.hidden = !lpNow.plugged_in;
      var plugged = !!(lpNow && lpNow.plugged_in);
      socWrap.hidden = !plugged || !!(info && info.fromCar && !lpNow.vehicle_stale && lpNow.soc_source === "vehicle");
      slider.disabled = !!lpNow.read_unavailable;
      if (!plugged) return;
      var cur = (lpNow.current_soc != null) ? Math.max(0, Math.min(100, Math.round(lpNow.current_soc * 100))) : null;
      if (!operatorHolds() && cur != null) {
        slider.value = String(cur);
        hdr.value.textContent = lpNow.soc_source === "assumed" ? "Not confirmed" : cur + "%";
      }
      if (lpNow.read_unavailable) note.textContent = "Waiting for current charging data.";
      else if (!noteTimer && !socFailed && !operatorHolds()) note.textContent = sourceNote(lpNow);
    }

    update(lp, d);
    return { el: box, update: update, slider: slider };
  }

  function buildEvCapacityView(lp) {
    var wrap = document.createElement("details");
    wrap.style.cssText = "margin-top:0.6rem;font-size:0.85rem";
    var summary = document.createElement("summary");
    summary.style.cssText = "cursor:pointer;color:var(--text-dim)";
    wrap.appendChild(summary);
    var hint = document.createElement("p");
    hint.style.cssText = "color:var(--text-dim);margin:0.4rem 0";
    wrap.appendChild(hint);
    var label = document.createElement("label");
    label.textContent = "Usable battery size (kWh) ";
    var input = document.createElement("input");
    input.type = "number"; input.min = "1"; input.max = "300"; input.step = "0.1";
    input.setAttribute("inputmode", "decimal");
    input.setAttribute("aria-label", "Usable battery size, kWh");
    input.style.cssText = "width:7em;padding:0.3rem;border:1px solid var(--line);border-radius:4px;background:var(--bg);color:var(--fg)";
    label.appendChild(input); wrap.appendChild(label);
    var help = document.createElement("p");
    help.style.cssText = "color:var(--text-dim);margin:0.4rem 0";
    help.textContent = "Applies when you leave the field. Find the usable size in your car’s specifications.";
    wrap.appendChild(help);
    var note = document.createElement("p");
    note.setAttribute("role", "status");
    note.style.cssText = "color:var(--text-dim);margin:0.4rem 0";
    wrap.appendChild(note);
    var retry = document.createElement("button");
    retry.type = "button"; retry.textContent = "Try battery size again"; retry.hidden = true;
    wrap.appendChild(retry);
    var busy = false, dirty = false, currentCapacity = null, available = true;
    input.addEventListener("input", function () { dirty = true; });
    function save() {
      if (busy) return;
      var value = Number(input.value);
      if (!isFinite(value) || value < 1 || value > 300) { note.textContent = "Enter the usable battery size from 1 to 300 kWh."; note.setAttribute("role", "alert"); return; }
      busy = true; input.disabled = true; retry.hidden = true;
      note.setAttribute("role", "status"); note.textContent = "Sending battery size…";
      evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/vehicle", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ capacity_wh: Math.round(value * 1000) }),
      }).then(function (r) { return r.json().then(function (j) { if (!r.ok || !j.ok) throw new Error(j.error || "FTW refused the change."); return j; }); })
        .then(function () {
          dirty = false;
          note.textContent = "Battery size saved. Reading charging status…";
          return refreshEvModalAfterWrite().then(function () {
            note.textContent = !available ? "Battery size saved. Current charging status is unavailable."
              : currentCapacity !== null && currentCapacity !== Math.round(value * 1000)
                ? "Saved as the usual battery size. This session uses " + (currentCapacity / 1000) + " kWh."
                : "Battery size saved. The plan uses this size for its estimates.";
          });
        })
        .catch(function (err) { note.textContent = "Battery size not confirmed: " + err.message; note.setAttribute("role", "alert"); retry.hidden = false; })
        .finally(function () { busy = false; input.disabled = false; });
    }
    input.addEventListener("change", save); retry.addEventListener("click", save);
    function update(next) {
      var capacity = Number(next.vehicle_capacity_wh);
      currentCapacity = isFinite(capacity) && capacity > 0 ? capacity : null;
      available = !next.charger || next.charger.available !== false;
      wrap.hidden = !next.plugged_in || !(capacity > 0);
      summary.textContent = "Car battery · " + (capacity / 1000) + " kWh";
      hint.textContent = next.capacity_source === "default" ? "FTW is using a default size. Check it against your car." : "Used for estimates. Check this size if you use another car.";
      if (!busy && !dirty && document.activeElement !== input) input.value = String(capacity / 1000);
    }
    update(lp);
    return { el: wrap, update: update };
  }

  // Solar is a rule of the plan. A manual hold overrides it. io is where
  // the choice is saved: the charger's (the default) or one car's.
  function buildPVModeSection(lp, io) {
    io = io || chargerGoalIO(lp);
    var soBox = document.createElement("div");
    soBox.style.marginTop = "0.7rem";
    var soWrap = document.createElement("label");
    soWrap.style.cssText = "display:flex;align-items:center;gap:0.5rem;font-size:0.85rem;cursor:pointer";
    var soCb = document.createElement("input");
    soCb.type = "checkbox";
    soCb.setAttribute("role", "switch");
    soCb.style.accentColor = "var(--accent-e)";
    var soText = document.createElement("span");
    soText.textContent = "Only spare solar";
    soWrap.appendChild(soCb);
    soWrap.appendChild(soText);
    var soStatus = document.createElement("small");
    soStatus.style.cssText = "display:block;color:var(--text-dim);margin:0.25rem 0 0 1.5rem";
    soStatus.setAttribute("role", "status");
    var busy = false, failure = "", latest = lp;
    function update(next) {
      latest = next;
      if (busy) return;
      soCb.checked = !!latest.surplus_only;
      soCb.disabled = !!latest.manual_active || !!latest.manual_restore_unconfirmed;
      soStatus.textContent = failure || (evIsPaused(latest) || latest.manual_restore_unconfirmed
        ? "This rule resumes with the plan."
        : latest.manual_active
        ? "Charge now overrides this rule. It resumes when you return to the plan."
        : latest.surplus_only
          ? "No grid or home battery. Your target may not be reached in time."
          : "The plan may use grid power to reach your target.");
    }
    soCb.addEventListener("change", function () {
      var on = soCb.checked;
      busy = true;
      failure = "";
      soCb.disabled = true;
      soStatus.textContent = "Applying solar rule…";
      io.saveSurplus(on).then(function (r) {
        if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || ("HTTP " + r.status)); });
        soStatus.textContent = "Solar rule saved. Reading the plan…";
        // Keep it pending until the read finishes; a poll cannot undo the choice.
        return io.saved();
      }).catch(function (e) {
        failure = "Solar rule not confirmed: " + e.message;
      }).finally(function () { busy = false; update(latest); });
    });
    soBox.appendChild(soWrap);
    soBox.appendChild(soStatus);
    soBox.update = update;
    update(lp);
    return soBox;
  }

  // buildScheduleSection — target SoC by a deadline + recurring + the
  // home battery threshold for spare solar. Persisted across
  // restarts; the backend rolls the deadline forward daily when Recurring
  // is set and arms the surplus-grab when the home battery is at/above the
  // threshold (5 pp release hysteresis). goalIO is the goal it edits: the
  // charger's (the default) or one car's (carGoalIO).
  function buildScheduleSection(lp, hasPV, supportsVehicleLimit, goalIO) {
    var io = goalIO || chargerGoalIO(lp);
    var sched = io.schedule;
    // The ready time is on the household clock, the box's zone, wherever
    // the browser is.
    supportsVehicleLimit = supportsVehicleLimit === true;
    var useVehicleLimit = sched.finish_at_vehicle_limit === true;
    var hasSched = !!(useVehicleLimit || sched.soc || sched.recurring || sched.surplus_unlock_bat_soc);
    var initHHMM = hasSched ? readyHHMM(sched) : "07:00";
    var initSoC = typeof sched.soc === "number" && sched.soc > 0 ? sched.soc * 100 : 80;
    var percentSoC = useVehicleLimit && typeof sched.soc === "number" ? sched.soc : initSoC / 100;
    var initRec = !!sched.recurring;
    var savedUnlock = typeof sched.surplus_unlock_bat_soc === "number" ? sched.surplus_unlock_bat_soc * 100 : 0;
    // Surplus on/off is derived from the saved threshold: > 0 ⇒ enabled.
    // The threshold input retains the last-used value (or defaults to 50)
    // so unchecking + re-checking doesn't wipe the user's pick.
    var initSurplus = savedUnlock > 0;
    var initUnlock = savedUnlock > 0 ? savedUnlock : 50;

    // The goal editor opens below the saved goal summary.
    var box = document.createElement("div");
    box.style.marginTop = "0.9rem";
    box.style.paddingTop = "0.9rem";
    box.style.borderTop = "1px solid var(--line)";

    // Schedule is persistent loadpoint state — operators can configure
    // tomorrow morning's target tonight before plugging in. Show a
    // small hint when the loadpoint isn't currently connected so saved
    // edits don't feel inert: they'll apply at the next plug-in.
    if (io.note) {
      var unpluggedHint = document.createElement("div");
      unpluggedHint.textContent = io.note;
      unpluggedHint.style.fontSize = "0.72rem";
      unpluggedHint.style.color = "var(--text-dim)";
      unpluggedHint.style.marginBottom = "0.5rem";
      unpluggedHint.style.fontStyle = "italic";
      box.appendChild(unpluggedHint);
    }

    // Surplus-only ↔ schedule interaction. The schedule's explainer
    // promises "the planner uses cheap grid hours to fill the gap PV
    // can't cover" — but that promise is conditional on grid charging
    // being allowed in the first place. Surplus only is a hard
    // constraint in the MPC (mpc.go:474): EV actions that would import
    // grid are rejected outright, regardless of how close the deadline
    // is. So if both are on, the deadline becomes best-effort against
    // whatever PV happens to land. Flag that clearly to the operator
    // so they don't set a 05:00 deadline + surplus-only and expect
    // overnight grid charging to make it happen.
    //
    // The hint's visibility is wired live to the surplus-only checkbox
    // above, so toggling it gives instant feedback without waiting on
    // the network save round-trip.
    var surplusBestEffortHint = document.createElement("div");
    surplusBestEffortHint.textContent = "Only spare solar is on. Your target may not be reached in time.";
    surplusBestEffortHint.style.fontSize = "0.72rem";
    surplusBestEffortHint.style.color = "var(--fg)";
    surplusBestEffortHint.style.fontStyle = "italic";
    surplusBestEffortHint.style.marginBottom = "0.5rem";
    surplusBestEffortHint.style.padding = "0.4rem 0.55rem";
    surplusBestEffortHint.style.borderLeft = "2px solid var(--accent-e)";
    surplusBestEffortHint.style.background = "var(--ink-raised)";
    surplusBestEffortHint.style.display = io.surplusOnly ? "" : "none";
    box.appendChild(surplusBestEffortHint);

    function row(labelText, controlEl) {
      var r = document.createElement("div");
      r.style.display = "flex";
      r.style.alignItems = "center";
      r.style.justifyContent = "space-between";
      r.style.gap = "0.5rem";
      r.style.marginBottom = "0.4rem";
      var l = document.createElement("label");
      l.textContent = labelText;
      l.style.fontSize = "0.85rem";
      l.style.color = "var(--fg)";
      r.appendChild(l);
      r.appendChild(controlEl);
      return r;
    }

    function numInput(value, min, max, step, suffix) {
      var wrap = document.createElement("div");
      wrap.style.display = "inline-flex";
      wrap.style.alignItems = "baseline";
      wrap.style.gap = "0.25rem";
      var inp = document.createElement("input");
      inp.type = "number";
      inp.value = String(value);
      inp.min = String(min);
      inp.max = String(max);
      inp.step = String(step);
      inp.style.width = "4.5rem";
      inp.style.padding = "0.25rem 0.4rem";
      inp.style.background = "var(--ink-raised)";
      inp.style.color = "var(--fg)";
      inp.style.border = "1px solid var(--line)";
      inp.style.borderRadius = "3px";
      inp.style.fontFamily = "var(--mono)";
      inp.style.fontSize = "0.85rem";
      inp.style.textAlign = "right";
      wrap.appendChild(inp);
      if (suffix) {
        var s = document.createElement("span");
        s.textContent = suffix;
        s.style.color = "var(--text-dim)";
        s.style.fontSize = "0.8rem";
        wrap.appendChild(s);
      }
      wrap.input = inp;
      return wrap;
    }

    var unlockWrap = numInput(initUnlock, 0, 100, 5, "%");

    var timeInp = document.createElement("input");
    timeInp.type = "time";
    timeInp.value = initHHMM;
    timeInp.style.padding = "0.25rem 0.4rem";
    timeInp.style.background = "var(--ink-raised)";
    timeInp.style.color = "var(--fg)";
    timeInp.style.border = "1px solid var(--line)";
    timeInp.style.borderRadius = "3px";
    timeInp.style.fontFamily = "var(--mono)";
    timeInp.style.fontSize = "0.85rem";

    function checkbox(checked, labelText) {
      var cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = checked;
      cb.style.accentColor = "var(--accent-e)";
      var wrap = document.createElement("label");
      wrap.style.display = "inline-flex";
      wrap.style.alignItems = "center";
      wrap.style.gap = "0.4rem";
      wrap.style.cursor = "pointer";
      wrap.style.fontSize = "0.85rem";
      wrap.appendChild(cb);
      var txt = document.createElement("span");
      txt.textContent = labelText;
      wrap.appendChild(txt);
      wrap.input = cb;
      return wrap;
    }

    var recWrap = checkbox(initRec, "Repeat on chosen days");
    var surWrap = checkbox(initSurplus && !!hasPV, "Also use spare solar before the planned hours");
    var recCb = recWrap.input;
    var surCb = surWrap.input;

    // Weekdays. The wire's zero means every day (older rows and clients);
    // the chips show that as all seven lit, and send zero back for it,
    // the same spelling the webapp uses. Bit 0 = Monday (ISO).
    var initDays = (typeof sched.days === "number" && (sched.days & 0x7f) > 0) ? (sched.days & 0x7f) : 0x7f;
    var dayChips = [];
    var daysRow = document.createElement("div");
    daysRow.setAttribute("role", "group");
    daysRow.setAttribute("aria-label", "Days");
    daysRow.style.display = "flex";
    daysRow.style.gap = "0.3rem";
    daysRow.style.margin = "0.1rem 0 0.55rem";
    ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"].forEach(function (name, bit) {
      var chip = document.createElement("button");
      chip.type = "button";
      chip.textContent = name;
      chip.dataset.bit = String(bit);
      chip.style.flex = "1";
      chip.style.padding = "0.25rem 0";
      chip.style.fontFamily = "var(--mono)";
      chip.style.fontSize = "0.68rem";
      chip.style.letterSpacing = "0.06em";
      chip.style.borderRadius = "3px";
      chip.style.cursor = "pointer";
      chip.style.border = "1px solid var(--line)";
      chip.on = !!(initDays & (1 << bit));
      dayChips.push(chip);
      daysRow.appendChild(chip);
    });
    function paintChips() {
      dayChips.forEach(function (chip) {
        chip.setAttribute("aria-pressed", chip.on ? "true" : "false");
        chip.style.background = chip.on ? "var(--accent-e)" : "transparent";
        chip.style.color = chip.on ? "var(--on-accent)" : "var(--text-dim)";
        chip.style.borderColor = chip.on ? "var(--accent-e)" : "var(--line)";
      });
    }
    function selectedDays() {
      var mask = 0;
      dayChips.forEach(function (chip) { if (chip.on) mask |= 1 << Number(chip.dataset.bit); });
      return mask;
    }
    paintChips();

    var targetMode = document.createElement("select");
    targetMode.setAttribute("aria-label", "Charge target");
    targetMode.style.cssText = "max-width:100%;padding:0.4rem;background:var(--ink-raised);color:var(--fg);border:1px solid var(--line);border-radius:4px;font:inherit;font-size:0.85rem";
    [["vehicle", "Car's charge limit"], ["percent", "Choose percent"]].forEach(function (item) {
      var option = document.createElement("option");
      option.value = item[0];
      option.textContent = item[1];
      targetMode.appendChild(option);
    });
    targetMode.value = useVehicleLimit ? "vehicle" : "percent";
    targetMode.disabled = !supportsVehicleLimit;
    if (supportsVehicleLimit) box.appendChild(row("Charge to", targetMode));

    var vehicleLimitHint = document.createElement("p");
    vehicleLimitHint.textContent = "The car decides when to stop. Change its limit in the car or its app.";
    vehicleLimitHint.style.cssText = "margin:0.3rem 0 0.7rem;font-size:0.8rem;color:var(--text-dim)";
    box.appendChild(vehicleLimitHint);
    var limitDetails = document.createElement("details");
    limitDetails.style.cssText = "margin:0.5rem 0;color:var(--text-dim);font-size:0.8rem";
    var limitSummary = document.createElement("summary");
    limitSummary.textContent = "How this goal works";
    limitSummary.style.cursor = "pointer";
    limitDetails.appendChild(limitSummary);
    var limitExplanation = document.createElement("p");
    limitExplanation.textContent = "FTW plans to the car's reported limit when available. Without it, FTW reserves time for up to 100%. An estimated battery level does not end this charge. This choice does not change the limit set in your car.";
    limitDetails.appendChild(limitExplanation);
    var retentionDetail = document.createElement("p");
    limitDetails.appendChild(retentionDetail);

    // Target: same header + full-width slider treatment as the car's
    // current charge above the goal.
    var targetHdr = sliderHeader("Charge to", Math.max(0, Math.min(100, Math.round(initSoC))) + "%");
    box.appendChild(targetHdr.row);
    var targetSlider = fullWidthSlider(Math.max(0, Math.min(100, Math.round(initSoC))), targetHdr.value);
    targetSlider.min = "10";
    targetSlider.step = "1";
    targetSlider.setAttribute("aria-label", "Target charge, percent");
    box.appendChild(targetSlider);
    box.appendChild(row("Ready by", timeInp));
    timeInp.setAttribute("aria-label", "Ready by");
    box.appendChild(limitDetails);

    function applyTargetMode() {
      useVehicleLimit = targetMode.value === "vehicle";
      targetHdr.row.style.display = useVehicleLimit ? "none" : "flex";
      targetSlider.hidden = useVehicleLimit;
      targetSlider.disabled = useVehicleLimit;
      vehicleLimitHint.hidden = !useVehicleLimit;
      limitDetails.hidden = !useVehicleLimit;
    }
    applyTargetMode();

    var checkRow = document.createElement("div");
    checkRow.style.display = "flex";
    checkRow.style.flexDirection = "column";
    checkRow.style.gap = "0.35rem";
    checkRow.style.marginBottom = "0.55rem";
    checkRow.appendChild(recWrap);
    box.appendChild(checkRow);
    box.appendChild(daysRow);
    var solarDetails = document.createElement("details");
    var solarSummary = document.createElement("summary");
    solarSummary.textContent = "Solar timing";
    solarSummary.style.cssText = "cursor:pointer;font-size:0.8rem;color:var(--text-dim)";
    solarDetails.appendChild(solarSummary);
    if (hasPV) box.appendChild(solarDetails);
    // Surplus-from-PV only makes sense on sites with a PV driver — the
    // bat-SoC unlock would have no surplus to grab otherwise. Omit the
    // checkbox + threshold entirely on PV-less sites.
    if (hasPV) {
      solarDetails.appendChild(surWrap);
    }

    var unlockHint = document.createElement("small");
    unlockHint.style.display = "block";
    unlockHint.style.color = "var(--text-dim)";
    unlockHint.style.marginTop = "0.2rem";
    unlockHint.style.marginBottom = "0.3rem";
    unlockHint.textContent = "Only once the home battery is at or above this level.";

    var thresholdRow = row("Home battery ≥", unlockWrap);

    if (hasPV) {
      solarDetails.appendChild(unlockHint);
      solarDetails.appendChild(thresholdRow);
    }

    function applySurplusGate() {
      var on = surCb.checked;
      unlockWrap.input.disabled = !on;
      thresholdRow.style.opacity = on ? "1" : "0.4";
      thresholdRow.style.pointerEvents = on ? "auto" : "none";
      unlockHint.style.opacity = on ? "1" : "0.55";
    }
    function applyDaysGate() {
      // Inline display:flex beats the [hidden] attribute; toggle display.
      daysRow.style.display = recCb.checked ? "flex" : "none";
    }
    if (hasPV) {
      applySurplusGate();
    }
    applyDaysGate();

    // One explicit action remains: removing the schedule. Everything
    // else saves as it changes (see scheduleSave below).
    var btnRow = document.createElement("div");
    btnRow.style.display = "flex";
    btnRow.style.gap = "0.5rem";
    btnRow.style.marginTop = "0.55rem";
    btnRow.style.justifyContent = "flex-end";

    function mkBtn(label) {
      var b = document.createElement("button");
      b.type = "button";
      b.textContent = label;
      b.style.padding = "0.3rem 0.8rem";
      b.style.fontSize = "0.8rem";
      b.style.fontFamily = "var(--mono)";
      b.style.letterSpacing = "0.06em";
      b.style.textTransform = "uppercase";
      b.style.borderRadius = "3px";
      b.style.cursor = "pointer";
      b.style.border = "1px solid var(--line)";
      b.style.background = "transparent";
      b.style.color = "var(--fg)";
      return b;
    }
    function chooseLabel() {
      return "Use " + (useVehicleLimit ? "car's limit" : targetSlider.value + " %") + " by " + timeInp.value;
    }
    var chooseBtn = mkBtn(chooseLabel());
    chooseBtn.style.textTransform = "none";
    chooseBtn.style.letterSpacing = "normal";
    chooseBtn.addEventListener("click", scheduleSave);
    btnRow.appendChild(chooseBtn);
    var clearBtn = mkBtn("Remove schedule");
    function paintClear() {
      chooseBtn.hidden = hasSched;
      clearBtn.hidden = !hasSched;
      clearBtn.disabled = !hasSched;
      clearBtn.style.opacity = hasSched ? "1" : "0.4";
    }
    paintClear();
    btnRow.appendChild(clearBtn);
    box.appendChild(btnRow);

    var status = document.createElement("small");
    status.style.display = "block";
    status.style.color = "var(--text-dim)";
    status.style.marginTop = "0.4rem";
    status.style.minHeight = "1em";
    status.setAttribute("role", "status");
    status.textContent = hasSched
      ? io.savesHint
      : "No goal set yet. Choose this goal, or change the level or time.";
    box.appendChild(status);

    // Every control writes when it changes: the slider on release, the
    // time and checkboxes on change, a chip on click. Debounced so a
    // burst of edits is one request; a stale response never overwrites
    // a newer status. The box replans before it answers the schedule
    // write, so the refetch right after redraws the plan view above
    // from the new schedule. No Save button.
    var saveTimer = null;
    var saveSeq = 0;
    var writeQueue = Promise.resolve();
    var statusTimer = null;
    function scheduleSave() {
      if (useVehicleLimit && !supportsVehicleLimit) {
        status.textContent = "This Core version cannot save a car-limit goal.";
        return;
      }
      if (saveTimer) clearTimeout(saveTimer);
      if (statusTimer) { clearTimeout(statusTimer); statusTimer = null; }
      saveSeq++;
      chooseBtn.disabled = true;
      status.textContent = "Applying schedule…";
      saveTimer = setTimeout(function () { saveTimer = null; doSave(); }, 400);
    }
    function doSave() {
      var seq = saveSeq;
      var hhmm = timeInp.value || initHHMM;
      // Surplus checkbox gates the threshold: when off (or hidden on
      // PV-less sites), the threshold is sent as 0 — the backend
      // interprets 0 as "feature disabled".
      var unlockVal = (hasPV && surCb.checked) ? Number(unlockWrap.input.value) : 0;
      var days = recCb.checked ? selectedDays() : 0;
      if (recCb.checked && days === 0) {
        status.textContent = "Pick at least one day.";
        return;
      }
      var body = {
        schedule: {
          soc: percentSoC,
          // The household clock. A Core without time_of_day_min reads
          // the UTC minute instead, worked out in this browser's zone.
          time_of_day_min: hhmmToMins(hhmm),
          time_of_day_min_utc: localHHMMToUtcMins(hhmm),
          recurring: !!recCb.checked,
          // All seven days is the wire's zero.
          days: days === 0x7f ? 0 : days,
          surplus_unlock_bat_soc: unlockVal > 0 ? unlockVal / 100 : 0,
        },
      };
      // Older Core versions omit the support flag. Never offer or send an
      // unsupported goal that their parser would silently ignore.
      if (supportsVehicleLimit) body.schedule.finish_at_vehicle_limit = useVehicleLimit;
      // Complete writes in order, even when the charger or planner is slow.
      writeQueue = writeQueue.catch(function () {}).then(function () {
        if (seq !== saveSeq) return;
        return io.save(body.schedule).then(function (r) {
          if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || ("HTTP " + r.status)); });
          if (seq !== saveSeq) return;
          hasSched = true;
          paintClear();
          status.textContent = "Schedule saved.";
          io.saved();
        }).catch(function (e) {
          if (seq === saveSeq) {
            chooseBtn.disabled = false;
            chooseBtn.textContent = chooseLabel();
            status.textContent = "Schedule not confirmed: " + e.message;
          }
        });
      });
    }

    targetMode.addEventListener("change", function () {
      applyTargetMode();
      if (!useVehicleLimit && percentSoC <= 0) percentSoC = Number(targetSlider.value) / 100;
      chooseBtn.textContent = chooseLabel();
      scheduleSave();
    });
    targetSlider.addEventListener("change", function () {
      percentSoC = Number(targetSlider.value) / 100;
      scheduleSave();
    });
    timeInp.addEventListener("change", scheduleSave);
    recCb.addEventListener("change", function () { applyDaysGate(); scheduleSave(); });
    dayChips.forEach(function (chip) {
      chip.addEventListener("click", function () { chip.on = !chip.on; paintChips(); scheduleSave(); });
    });
    if (hasPV) {
      surCb.addEventListener("change", function () { applySurplusGate(); scheduleSave(); });
      unlockWrap.input.addEventListener("change", scheduleSave);
    }

    clearBtn.addEventListener("click", function () {
      clearBtn.disabled = true;
      if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
      saveSeq++;
      status.textContent = "Removing…";
      writeQueue = writeQueue.catch(function () {}).then(function () {
        return io.clear().then(function (r) {
          if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || ("HTTP " + r.status)); });
          status.textContent = "Schedule removed.";
          io.cleared();
        }).catch(function (e) {
          status.textContent = "Removal not confirmed: " + e.message;
          clearBtn.disabled = false;
        });
      });
    });

    box.update = function (nextLp) {
      surplusBestEffortHint.style.display = nextLp.surplus_only && !nextLp.manual_active ? "" : "none";
      retentionDetail.textContent = nextLp.goal_retention === "pending"
        ? "Saving this session’s goal…"
        : nextLp.goal_retention === "unavailable"
        ? "Your schedule is saved. FTW cannot identify this charging session, so it may not restore this session's goal after a restart."
        : nextLp.goal_retention === "session"
        ? "This session's goal is saved and can be restored after a restart."
        : "";
      retentionDetail.hidden = !retentionDetail.textContent;
    };
    return box;
  }

  // The charger's goal, as the EV modal edits it: the goal of the car on it,
  // or of the car it last had (docs/cars.md, One release of overlap).
  function chargerGoalIO(lp) {
    function post(body) {
      return evWrite("/api/loadpoints/" + encodeURIComponent(lp.id) + "/target", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
    }
    return {
      schedule: (lp && lp.schedule) || {},
      surplusOnly: !!(lp && lp.surplus_only),
      note: lp && !lp.plugged_in ? "Car not plugged in. Edits are saved and apply at next plug-in." : "",
      savesHint: "Changes save as you make them; the plan above follows.",
      save: function (schedule) { return post({ schedule: schedule }); },
      clear: function () { return post({ schedule: null }); },
      saveSurplus: function (on) { return post({ surplus_only: on }); },
      saved: function () { return refreshEvModalAfterWrite(); },
      cleared: function () { schedNeedsRebuild = true; return refreshEvModalAfterWrite(); },
    };
  }

  // One session view. Opening settings never changes the charging mode.
  function buildEvControls(lp, hasPV, supportsVehicleLimit) {
    var container = document.createElement("div");
    container.className = "ev-controls";
    container.vehicleLimitSupported = supportsVehicleLimit === true;
    var manual = buildManualChargeSection(lp);
    container.appendChild(manual.el);

    var goal = document.createElement("section");
    goal.className = "ev-goal";
    goal.style.cssText = "margin-top:1rem;padding:0.8rem;border:1px solid var(--line);border-radius:8px";
    var heading = document.createElement("div");
    heading.textContent = "Your goal";
    heading.style.cssText = "font-weight:600;font-size:0.95rem;margin-bottom:0.3rem";
    goal.appendChild(heading);
    var summary = document.createElement("p");
    summary.style.cssText = "margin:0;font-size:0.9rem";
    goal.appendChild(summary);
    var retentionError = document.createElement("p");
    retentionError.setAttribute("role", "status");
    retentionError.style.cssText = "margin:0.5rem 0;padding-left:0.5rem;border-left:2px solid var(--accent-e);font-size:0.85rem";
    retentionError.textContent = "FTW could not save this charging session. Its goal may not be restored after a restart. Your schedule is still saved.";
    goal.appendChild(retentionError);
    var suspended = document.createElement("small");
    suspended.style.cssText = "display:block;color:var(--text-dim);margin-top:0.3rem";
    goal.appendChild(suspended);

    var editor = document.createElement("details");
    var editLabel = document.createElement("summary");
    editLabel.style.cssText = "cursor:pointer;color:var(--accent-e);font-size:0.85rem;margin-top:0.65rem";
    editor.appendChild(editLabel);
    var schedule = buildScheduleSection(lp, hasPV, supportsVehicleLimit);
    editor.appendChild(schedule);
    goal.appendChild(editor);
    var solar = hasPV || lp.surplus_only ? buildPVModeSection(lp) : null;
    if (solar) goal.appendChild(solar);
    container.appendChild(goal);

    container.update = function (nextLp, d) {
      // A charger FTW only reads gets no Charge now or Pause charging: they
      // cannot work, and showing them says FTW controls it. The note at the
      // top of the sheet says why. A hold left from before still shows, so
      // it can be returned to the plan.
      var readOnlyIdle = nextLp.driver_read_only === true && !nextLp.manual_active &&
        !nextLp.manual_restore_unconfirmed;
      manual.el.hidden = !nextLp.plugged_in || readOnlyIdle;
      manual.update(nextLp, d);
      retentionError.hidden = nextLp.goal_retention !== "error";
      var s = nextLp.schedule;
      var hasGoal = !!(s && (s.finish_at_vehicle_limit === true || s.soc > 0));
      summary.textContent = hasGoal
        ? (s.finish_at_vehicle_limit === true ? "Car's charge limit" : Math.round(s.soc * 100) + " %") +
          " by " + readyHHMM(s) +
          (nextLp.goal_complete === true ? " · completed" : s.recurring ? " · repeats" : " · once")
        : "No ready time set.";
      editLabel.textContent = hasGoal ? "Change goal" : "Set a ready time";
      suspended.textContent = evIsPaused(nextLp) || nextLp.manual_restore_unconfirmed
        ? "Resume the plan to use this goal. Edits apply then."
        : nextLp.manual_active
        ? "Charge now overrides this goal. Edits apply when you return to the plan."
        : "Changes apply as you make them.";
      schedule.update(nextLp);
      if (solar) solar.update(nextLp);
    };
    container.update(lp, null);
    return container;
  }

  // One car's goal, wherever the car is: car.goal.set's route
  // (docs/cars.md). ui is cars.js, which spells the op's arguments.
  function carGoalIO(ui, car, hooks) {
    function put(args) {
      return evWrite(ui.goalPath(car), {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(args),
      });
    }
    return {
      schedule: ui.scheduleOfGoal(car.goal),
      surplusOnly: !!car.surplus_only,
      note: "Saved with the car. It applies wherever the car plugs in.",
      savesHint: "Changes save as you make them.",
      save: function (schedule) { return put(ui.goalArgs(schedule)); },
      clear: function () { return put(ui.goalArgs(null)); },
      saveSurplus: function (on) { return put(ui.surplusArgs(on)); },
      saved: hooks.saved,
      cleared: hooks.cleared,
    };
  }

  // buildCarGoal is one car's goal, as the cars card opens it: the EV
  // modal's goal editor and solar rule, saved with the car, so a car that
  // is away gets its goal too. The site's battery rule for spare solar is
  // the charger's and stays in the EV modal. hooks.refresh reads the cars
  // again and gives back this car, or null; hooks.rebuild redraws it.
  function buildCarGoal(ui, car, hasPV, hooks) {
    var box = document.createElement("section");
    box.className = "ev-goal";
    box.style.cssText = "padding:0.8rem;border:1px solid var(--line);border-radius:8px";
    var heading = document.createElement("div");
    heading.textContent = "Your goal";
    heading.style.cssText = "font-weight:600;font-size:0.95rem;margin-bottom:0.3rem";
    box.appendChild(heading);
    var summary = document.createElement("p");
    summary.style.cssText = "margin:0;font-size:0.9rem";
    box.appendChild(summary);
    var io = carGoalIO(ui, car, {
      saved: function () {
        return hooks.refresh().then(function (next) { if (next) box.update(next); });
      },
      cleared: function () {
        return hooks.refresh().then(function (next) { if (next) hooks.rebuild(next); });
      },
    });
    var schedule = buildScheduleSection(null, false, true, io);
    box.appendChild(schedule);
    var solar = hasPV || car.surplus_only ? buildPVModeSection(car, io) : null;
    if (solar) box.appendChild(solar);
    box.update = function (next) {
      summary.textContent = ui.goalText(next.goal);
      schedule.update(next);
      if (solar) solar.update(next);
    };
    box.update(car);
    return box;
  }

  // The ready time as "HH:MM" on the household clock. A Core without
  // time_of_day_min sends only the UTC minute, read in this browser's zone.
  function readyHHMM(s) {
    if (typeof s.time_of_day_min === "number") {
      return String(Math.floor(s.time_of_day_min / 60)).padStart(2, "0") + ":" + String(s.time_of_day_min % 60).padStart(2, "0");
    }
    return utcMinsToLocalHHMM(typeof s.time_of_day_min_utc === "number" ? s.time_of_day_min_utc : 360);
  }
  function utcMinsToLocalHHMM(min) {
    var d = new Date();
    d.setUTCHours(Math.floor(min / 60), min % 60, 0, 0);
    return String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
  }
  // "HH:MM" as minutes after midnight; 06:00 when it does not parse.
  function hhmmToMins(hhmm) {
    var parts = String(hhmm).split(":");
    var h = parseInt(parts[0], 10), m = parseInt(parts[1], 10);
    return parts.length === 2 && !isNaN(h) && !isNaN(m) ? h * 60 + m : 360;
  }
  function localHHMMToUtcMins(hhmm) {
    var min = hhmmToMins(hhmm);
    var d = new Date();
    d.setHours(Math.floor(min / 60), min % 60, 0, 0);
    return d.getUTCHours() * 60 + d.getUTCMinutes();
  }

  var evRefreshTimer = null;
  if (evModal) {
    function openEvModal(driver) {
      evModalDriver = driver || null;
      if (lastStatusPayload) updateControlFeedback(lastStatusPayload, controlProofLive);
      evModal.open();
      refreshEvModal();
      // Guard against stacked timers if the modal opens again while a
      // previous timer is still alive.
      if (evRefreshTimer) { clearInterval(evRefreshTimer); }
      evRefreshTimer = setInterval(refreshEvModal, 5000);
    }
    evModal.addEventListener("ftw-modal-close", function () {
      if (evRefreshTimer) { clearInterval(evRefreshTimer); evRefreshTimer = null; }
      evModalDriver = null;
    });

    // Planet click routing. EV → EV modal scoped to driver. A battery
    // driver opens its own short hold; the merged battery opens pool
    // control. Grid → grid modal hosting the peak-import ceiling and
    // the legacy grid target setpoint.
    var gridModal = document.getElementById("grid-modal");
    if (energyFlowEl) {
      energyFlowEl.addEventListener("ftw-planet-click", function (e) {
        var d = (e && e.detail) || {};
        if (d.id && d.id.indexOf("agg-") === 0) d = {role:d.role, id:d.id, name:""};
        if (!openPlanetControls(d)) openControlProof(d);
      });
    }
    openPlanetControls = function (d) {
        if (d.id && d.id.indexOf("agg-") === 0) d = {role:d.role};
        if (d.role === "ev") { openEvModal(d.name || null); return true; }
        if (d.role === "battery") {
          var drv = (lastStatusPayload && lastStatusPayload.drivers) || {};
          var clicked = drv[d.name || ""] || {};
          if (clicked.observe_only) return;
          var bc = document.getElementById("battery-control");
          if (bc && typeof bc.open === "function") { bc.open(d.name || d.id || ""); return true; }
        }
        if (d.role === "pv") {
          var pc = document.getElementById("pv-control");
          if (pc && typeof pc.open === "function") {
            // The node id includes a role prefix; controls take the driver name.
            pc.open(d.name || "");
            return true;
          }
        }
        if (d.role === "grid" && gridModal) { gridModal.open(); return true; }
        return false;
    };

    // Tile-mode (numeric cards) parity: when the operator toggles the
    // hero off, the energy-flow planets aren't on screen, so the
    // modal triggers need a second home. Binding click on the matching
    // .summary-card opens the same modal, with a `.clickable` class
    // that gives the card a pointer cursor + hover lift to advertise
    // the affordance. EV has no tile-mode card today (loadpoints are
    // listed separately) — leave that one to the planet for now.
    var cardBat = document.getElementById("card-bat");
    if (cardGrid && gridModal) {
      cardGrid.classList.add("clickable");
      cardGrid.setAttribute("role", "button");
      cardGrid.setAttribute("tabindex", "0");
      cardGrid.setAttribute("aria-label", "Open grid controls");
      cardGrid.addEventListener("click", function () { gridModal.open(); });
      cardGrid.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); gridModal.open(); }
      });
    }
    if (cardBat) {
      if (hasControllableBatteryDrivers(lastStatusPayload)) {
        cardBat.classList.add("clickable");
        cardBat.setAttribute("role", "button");
        cardBat.setAttribute("tabindex", "0");
        cardBat.setAttribute("aria-label", "Open battery controls");
      }
      var openBat = function () {
        if (!hasControllableBatteryDrivers(lastStatusPayload)) return;
        var bc = document.getElementById("battery-control");
        if (bc && typeof bc.open === "function") bc.open();
      };
      cardBat.addEventListener("click", openBat);
      cardBat.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); openBat(); }
      });
    }
    var cardEv = document.getElementById("card-ev");
    if (cardEv && typeof openEvModal === "function") {
      cardEv.classList.add("clickable");
      cardEv.setAttribute("role", "button");
      cardEv.setAttribute("tabindex", "0");
      cardEv.setAttribute("aria-label", "Open EV charger");
      // Pass null so openEvModal aggregates across all EV drivers —
      // matches the no-driver-scoping fallback the planet click uses
      // when the operator hasn't picked a specific charger.
      var openEv = function () { openEvModal(null); };
      cardEv.addEventListener("click", openEv);
      cardEv.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); openEv(); }
      });
    }

    // Legacy Start/Pause/Resume footer buttons were removed in favour of
    // the in-body Manual Charge control (buildManualControl): an amp slider
    // + Start/Stop that pins a persistent manual hold at a chosen current
    // (Start, overrides surplus) or clears it (Stop, back to automatic).
    // The POST /api/ev/command endpoint stays for HA / scripts.
  }


  // Click-to-toggle legend items. Each item has data-toggle with a
  // key; clicking toggles visibility of the matching series and
  // persists to localStorage.
  var chartLegend = document.getElementById("chart-legend");
  if (chartLegend) {
    // Apply persisted "off" state on initial render.
    chartLegend.querySelectorAll(".legend-item[data-toggle]").forEach(function (el) {
      if (legendHidden[el.dataset.toggle]) el.classList.add("legend-off");
    });
    chartLegend.addEventListener("click", function (e) {
      var item = e.target.closest(".legend-item[data-toggle]");
      if (!item) return;
      var key = item.dataset.toggle;
      legendHidden[key] = !legendHidden[key];
      item.classList.toggle("legend-off", !!legendHidden[key]);
      try { localStorage.setItem("legend-hidden", JSON.stringify(legendHidden)); } catch (e2) {}
      renderChart();
    });
  }

  // Range selector
  var rangeButtons = document.getElementById("range-buttons");
  if (rangeButtons) {
    rangeButtons.addEventListener("click", function (e) {
      if (e.target.tagName === "BUTTON" && e.target.dataset.range) {
        rangeButtons.querySelectorAll("button").forEach(function (b) {
          b.classList.toggle("active", b === e.target);
        });
        chartRange = e.target.dataset.range;
        loadHistory(chartRange, true);
      }
    });
  }

  // Power / Energy view toggle
  var viewButtons = document.getElementById("view-buttons");
  var chartTitle = document.getElementById("chart-title");
  if (viewButtons) {
    viewButtons.addEventListener("click", function (e) {
      if (e.target.tagName === "BUTTON" && e.target.dataset.view) {
        viewButtons.querySelectorAll("button").forEach(function (b) {
          b.classList.toggle("active", b === e.target);
        });
        chartView = e.target.dataset.view;
        if (chartTitle) chartTitle.textContent = chartView === "energy" ? "Energy (cumulative today)" : "Power";
        // Reset cached layout so the y-axis snaps to the new view's range
        // instead of lerp-ing from the previous view's scale.
        chartLayout = null;
        updateLegend();
        renderChart();
      }
    });
  }

  function updateLegend() {
    var legend = document.getElementById("chart-legend");
    if (!legend) return;
    var items = chartView === "energy" ? [
      ["var(--red-e)", "Import"], ["var(--green-e)", "Export", true], ["var(--amber)", "PV"],
      ["var(--cyan)", "Charged"], ["var(--energy-gives)", "Discharged"], ["var(--white-s)", "Load"],
    ] : [
      ["var(--red-e)", "Grid"], ["var(--amber)", "PV"], ["var(--white-s)", "Load"],
      [stepSwatch("--cyan", 1), "Ferroamp"], [stepSwatch("--cyan", 0.72), "Sungrow"],
    ];
    legend.innerHTML = items.map(function(it) {
      var swatch = it[2]
        ? '<span class="legend-color legend-dash" style="border-color:'+it[0]+'"></span>'
        : '<span class="legend-color" style="background:'+it[0]+'"></span>';
      return '<span class="legend-item">'+swatch+' '+it[1]+'</span>';
    }).join('');
  }

  // ---- Chart hover ----
  var canvas = document.getElementById("power-chart");
  if (canvas) {
    canvas.addEventListener("mousemove", function (e) {
      if (!chartLayout) return;
      var rect = canvas.getBoundingClientRect();
      var x = e.clientX - rect.left;
      var l = chartLayout;
      if (x < l.pad.left || x > l.pad.left + l.plotW) {
        if (hoverIndex !== -1 || hoverForecast) { hoverIndex = -1; hoverForecast = null; }
        return;
      }
      // Map x → timestamp using the FULL plot span (past + future).
      var hoverTs = l.windowStart + (x - l.pad.left) / l.plotW * l.totalMs;
      if (hoverTs <= l.now) {
        // Past: nearest history point
        var bestIdx = -1, bestDelta = Infinity;
        for (var i = 0; i < chartHistory.timestamps.length; i++) {
          var d = Math.abs(chartHistory.timestamps[i] - hoverTs);
          if (d < bestDelta) { bestDelta = d; bestIdx = i; }
        }
        hoverIndex = bestIdx;
        hoverForecast = null;
      } else {
        // Future: find the plan slot covering hoverTs
        hoverIndex = -1;
        hoverForecast = null;
        var plan = l.plan;
        if (plan && plan.actions) {
          for (var j = 0; j < plan.actions.length; j++) {
            var a = plan.actions[j];
            var aEnd = a.slot_start_ms + a.slot_len_min * 60000;
            if (hoverTs >= a.slot_start_ms && hoverTs < aEnd) {
              hoverForecast = { ts: hoverTs, action: a };
              break;
            }
          }
        }
      }
    });
    canvas.addEventListener("mouseleave", function () {
      hoverIndex = -1;
      hoverForecast = null;
    });
  }

  // ---- History loader ----
  function loadHistory(range, force) {
    var points = CHART_POINTS;
    return fetchHistory(range || "5m", points, force)
      .then(function (data) {
        if (!data || !data.items) return;
        // Populate chart history from persisted data
        Object.keys(chartHistory).forEach(function(k) { chartHistory[k] = []; });
        // Reset the dynamic battery + EV sets and rediscover from the
        // history items themselves — drivers that existed earlier but no
        // longer appear in /api/status will simply not be recreated.
        chartBatteries = {};
        chartEVs = {};
        data.items.forEach(function (it) {
          var et = it.energy_today || {};
          chartHistory.grid.push(it.grid_w == null ? null : it.grid_w);
          chartHistory.pv.push(it.pv_w == null ? null : it.pv_w);
          chartHistory.load.push(it.load_w == null ? null : it.load_w);
          chartHistory.timestamps.push(it.ts || 0);
          chartHistory.quality.push(it.history_quality || "complete");
          chartHistory.e_import.push(et.import_wh == null ? null : et.import_wh);
          chartHistory.e_export.push(et.export_wh == null ? null : et.export_wh);
          chartHistory.e_pv.push(et.pv_wh == null ? null : et.pv_wh);
          chartHistory.e_charged.push(et.bat_charged_wh == null ? null : et.bat_charged_wh);
          chartHistory.e_discharged.push(et.bat_discharged_wh == null ? null : et.bat_discharged_wh);
          chartHistory.e_load.push(et.load_wh == null ? null : et.load_wh);

          // Per-driver discovery from this item's drivers + targets maps.
          // A driver can expose bat_w, ev_w, or both.
          var itDrivers = it.drivers || {};
          var itTargets = it.targets || {};
          var seenBat = {}, seenEV = {};
          Object.keys(itDrivers).forEach(function (name) {
            var d = itDrivers[name] || {};
            if (Object.prototype.hasOwnProperty.call(d, "bat_w")) {
              seenBat[name] = true;
              var bslot = ensureBatteryDriver(name);
              bslot.bat.push(d.status === "offline" || d.bat_w == null ? null : d.bat_w);
              bslot.target.push(itTargets[name] == null ? null : itTargets[name]);
            }
            if (Object.prototype.hasOwnProperty.call(d, "ev_w")) {
              seenEV[name] = true;
              ensureEVDriver(name).ev.push(d.ev_w == null ? null : d.ev_w);
            }
          });
          Object.keys(chartBatteries).forEach(function (name) {
            if (seenBat[name]) return;
            var slot = chartBatteries[name];
            slot.bat.push(null);
            slot.target.push(null);
          });
          Object.keys(chartEVs).forEach(function (name) {
            if (seenEV[name]) return;
            chartEVs[name].ev.push(null);
          });
        });
        syncBatteryLegend();
        syncEVLegend();
        renderChart();
      })
      .catch(function () { /* silent */ });
  }

  // ---- Animation loop ----
  // Drives the chart at ~30fps — points scroll left smoothly as time advances,
  // pulse rings shimmer at the latest data point. Cards still update on poll.
  var lastFrame = 0;
  function animationFrame(ts) {
    if (animating) {
      // Throttle to ~30fps to keep CPU low — the visual feel is the same
      if (ts - lastFrame > 33) {
        renderChart();
        lastFrame = ts;
      }
    }
    requestAnimationFrame(animationFrame);
  }

  // Pause animation when tab is hidden (saves battery on background tabs)
  document.addEventListener("visibilitychange", function () {
    animating = !document.hidden;
    syncStatusPolling();
  });

  // ---- History wrapper: one period selector drives all history tiles ----
  // The wrapper card in index.html hosts #history-toggle and the three
  // <ftw-history-card hide-toggle> children. Period selection pushes
  // `week` or `month:YYYY-MM` onto every child — the component observes that
  // attribute and re-fetches, so the three charts stay in lock-step.
  var historyToggle = $("history-toggle");
  var historyViewToggle = $("history-view-toggle");
  var historyTiles = $("history-tiles");
  var historyCakeWrap = $("history-cake");
  var historyCakeEl = $("history-cake-el");
  var historyCakeWaitingForUpgrade = false;
  var historyCakeReqSeq = 0;

  // historyState keeps the Bars/Cakes view and selected period coordinated.
  // Only the cake re-fetches
  // /api/energy/daily on a range change; the bar tiles each
  // re-fetch themselves when their range= attribute is updated.
  var historyMonthTools = null;
  var historyTimeZone = "";
  var selectedHistoryMonth = null;
  var historySelectionTouched = false;
  var historyMonthPicker = $("history-month-picker");
  // Keep the initial request timezone-independent while the box's timezone
  // metadata loads. The markup and history cards both start on Week.
  var historyState = { range: "week", view: "bars" };

  function monthKey(date) {
    return historyMonthTools && historyTimeZone
      ? historyMonthTools.monthKeyAt(date, historyTimeZone)
      : null;
  }
  function shiftMonth(month, offset) {
    return historyMonthTools ? historyMonthTools.shiftMonthKey(month, offset) : null;
  }
  function setHistoryPeriodActive(active) {
    if (!historyToggle) return;
    historyToggle.setAttribute("data-active", active);
    historyToggle.querySelectorAll("button[data-range]").forEach(function (button) {
      var action = button.getAttribute("data-range");
      var on = action === active;
      button.classList.toggle("active", on);
      button.setAttribute("aria-pressed", on ? "true" : "false");
      button.disabled = action !== "week" && !historyTimeZone;
    });
  }
  function setHistoryRange(range, active) {
    historyState.range = range;
    setHistoryPeriodActive(active);
    document.querySelectorAll(".history-tiles ftw-history-card").forEach(function (tile) {
      tile.setAttribute("range", range);
    });
    if (historyState.view === "cakes") fetchHistoryCake();
  }

  if (historyMonthPicker) historyMonthPicker.disabled = true;
  setHistoryPeriodActive("week");
  if (historyToggle) {
    import("/history-month.js")
      .then(function (tools) {
        historyMonthTools = tools;
        return boundedApiRead("/api/setup/schema", function (response) {
          if (!response.ok) throw new Error("Could not read the box timezone");
          return response.json();
        });
      })
      .then(function (schema) {
        historyTimeZone = historyMonthTools.runtimeTimezoneFromSchema(schema);
        var currentMonth = monthKey(new Date());
        if (!currentMonth) throw new Error("Could not determine the current box month");
        selectedHistoryMonth = currentMonth;
        if (historyMonthPicker) {
          historyMonthPicker.max = currentMonth;
          historyMonthPicker.value = currentMonth;
          historyMonthPicker.disabled = false;
        }
        setHistoryPeriodActive(historyToggle.getAttribute("data-active") || "week");
        if (!historySelectionTouched) setHistoryRange("month:" + currentMonth, "this-month");
      })
      .catch(function () {
        // Stay on the timezone-independent week range if setup metadata is
        // unavailable; a browser-local month could select the wrong period.
      });
  }

  function fetchHistoryCake() {
    var seq = ++historyCakeReqSeq;
    historyCakeEl = $("history-cake-el");
    if (!historyCakeEl || typeof historyCakeEl.setTotals !== "function") {
      if (!historyCakeWaitingForUpgrade && window.customElements && customElements.whenDefined) {
        historyCakeWaitingForUpgrade = true;
        customElements.whenDefined("ftw-energy-cake").then(function () {
          historyCakeWaitingForUpgrade = false;
          if (historyState.view === "cakes") fetchHistoryCake();
        });
      }
      return;
    }
    if (historyCakeWrap) historyCakeWrap.classList.add("loading");
    var query = historyState.range.startsWith("month:")
      ? "month=" + encodeURIComponent(historyState.range.slice(6))
      : "days=7";
    var clearLoading = function () {
      if (seq !== historyCakeReqSeq) return;
      if (historyCakeWrap) historyCakeWrap.classList.remove("loading");
    };
    // Local API read.
    apiFetch("/api/energy/daily?" + query)
      .then(function (r) { return r.json(); })
      .then(function (j) {
        if (seq !== historyCakeReqSeq) return;
        var arr = (j && j.days) || [];
        var totals = { import_wh: 0, load_wh: 0, export_wh: 0, pv_wh: 0 };
        for (var i = 0; i < arr.length; i++) {
          totals.import_wh += arr[i].import_wh || 0;
          totals.load_wh   += arr[i].load_wh   || 0;
          totals.export_wh += arr[i].export_wh || 0;
          totals.pv_wh     += arr[i].pv_wh     || 0;
        }
        if (arr.some(function (day) { return ["import_wh", "load_wh", "export_wh", "pv_wh"].some(function (key) { return day[key] == null; }); })) { totals.incomplete = true; }
        historyCakeEl.setTotals(totals);
      })
      .catch(function () { /* network blip — leave the previous render */ })
      .then(clearLoading, clearLoading);
  }

  if (historyToggle) {
    historyToggle.addEventListener("click", function (e) {
      var btn = e.target.closest("button[data-range]");
      if (!btn) return;
      var action = btn.getAttribute("data-range");
      if (action !== "week" && action !== "this-month" && action !== "last-month") return;
      historySelectionTouched = true;
      if (action === "week") {
        if (historyState.range !== "week") setHistoryRange("week", "week");
        else setHistoryPeriodActive("week");
        return;
      }

      // Read the current month at interaction time, in the box timezone. This
      // also handles a page left open across a calendar-month boundary.
      var currentMonth = monthKey(new Date());
      if (!currentMonth) return;
      selectedHistoryMonth = action === "last-month" ? shiftMonth(currentMonth, -1) : currentMonth;
      if (!selectedHistoryMonth) return;
      if (historyMonthPicker) {
        historyMonthPicker.max = currentMonth;
        historyMonthPicker.value = selectedHistoryMonth;
      }
      var active = action === "last-month" ? "last-month" : "this-month";
      var next = "month:" + selectedHistoryMonth;
      if (next !== historyState.range) setHistoryRange(next, active);
      else setHistoryPeriodActive(active);
    });
  }

  if (historyMonthPicker) {
    historyMonthPicker.addEventListener("change", function () {
      if (!historyMonthTools || !historyTimeZone || !historyMonthTools.isCalendarMonthKey(historyMonthPicker.value)) return;
      var currentMonth = monthKey(new Date());
      if (!currentMonth || historyMonthPicker.value > currentMonth) return;
      historySelectionTouched = true;
      selectedHistoryMonth = historyMonthPicker.value;
      historyMonthPicker.max = currentMonth;
      var active = selectedHistoryMonth === currentMonth ? "this-month" : "picked-month";
      var next = "month:" + selectedHistoryMonth;
      if (next !== historyState.range) setHistoryRange(next, active);
      else setHistoryPeriodActive(active);
    });
  }

  if (historyViewToggle) {
    historyViewToggle.addEventListener("click", function (e) {
      var btn = e.target.closest("button[data-view]");
      if (!btn) return;
      var next = btn.getAttribute("data-view");
      if (!next || next === historyViewToggle.getAttribute("data-active")) return;
      historyViewToggle.setAttribute("data-active", next);
      historyState.view = next;
      var buttons = historyViewToggle.querySelectorAll("button[data-view]");
      for (var i = 0; i < buttons.length; i++) {
        var on = buttons[i].getAttribute("data-view") === next;
        buttons[i].classList.toggle("active", on);
        buttons[i].setAttribute("aria-selected", on ? "true" : "false");
      }
      if (historyTiles) historyTiles.classList.toggle("hidden", next !== "bars");
      if (historyCakeWrap) historyCakeWrap.classList.toggle("hidden", next !== "cakes");
      if (next === "cakes") fetchHistoryCake();
    });
  }

  // ---- Live 24h history (battery + SoC) ----
  // Self-contained: fetches /api/history once a minute, draws a
  // compact stacked canvas of (battery action bars, SoC line) over
  // the last 24 h. Mirrors the Plan card's lower charts so the two
  // cards have matching visual weight. Read-only — no interaction.
  var lastLiveHistoryItems = null;
  function renderLiveHistory(items) {
    lastLiveHistoryItems = items;
    var canvas = document.getElementById("live-history-chart");
    if (!canvas || !items || !items.length) return;
    // Normalise the /api/history payload: `ts` for the timestamp and
    // `bat_soc` (0–1 fraction) for the SoC field, plus `bat_w` from
    // the row blob. Skip rows with no battery sample so the chart
    // doesn't draw spurious zero bars.
    var points = items
      .map(function (it) {
        return {
          ts_ms: it.ts || it.ts_ms,
          bat_w: it.bat_w == null ? null : it.bat_w,
          soc_pct: (it.bat_soc != null) ? it.bat_soc * 100 : null,
        };
      });
    if (!points.length) return;
    var dpr = window.devicePixelRatio || 1;
    var cssW = canvas.parentElement.clientWidth || canvas.width;
    var cssH = 140;
    if (canvas.width !== Math.round(cssW * dpr) || canvas.height !== Math.round(cssH * dpr)) {
      canvas.width = Math.round(cssW * dpr);
      canvas.height = Math.round(cssH * dpr);
    }
    canvas.style.width = cssW + "px";
    canvas.style.height = cssH + "px";
    var ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, cssW, cssH);

    var C = chartColors();
    if (!points.some(function(p) { return p.bat_w != null || p.soc_pct != null; })) { ctx.fillStyle = C.muted; ctx.font = "13px system-ui"; ctx.fillText("Battery measurements unknown", 16, 28); return; }
    var pad = { left: 36, right: 36, top: 8, bottom: 18 };
    var plotW = cssW - pad.left - pad.right;
    var plotH = cssH - pad.top - pad.bottom;
    if (plotW <= 0 || plotH <= 0) return;

    // x: time. Use first/last point timestamps for the window.
    var t0 = points[0].ts_ms;
    var t1 = points[points.length - 1].ts_ms;
    var span = Math.max(1, t1 - t0);
    var xOf = function (ts) { return pad.left + (ts - t0) / span * plotW; };

    // Battery action axis: symmetric around 0. Find absmax for bat_w.
    var batMax = 0;
    for (var i = 0; i < points.length; i++) {
      var b = Math.abs(points[i].bat_w || 0);
      if (b > batMax) batMax = b;
    }
    if (batMax < 1000) batMax = 1000; // sane minimum
    var batMid = pad.top + plotH * 0.55;
    var batH = plotH * 0.55;
    var yOfBat = function (w) {
      var frac = (w || 0) / batMax;
      return batMid - frac * (batH / 2);
    };

    // Zero baseline for battery
    ctx.strokeStyle = C.line;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(pad.left, batMid);
    ctx.lineTo(pad.left + plotW, batMid);
    ctx.stroke();

    // Battery action bars. Charge (positive) above zero in the storing
    // hue, discharge below in the giving hue, as on the Plan.
    var barW = Math.max(1, plotW / points.length - 0.5);
    for (var j = 0; j < points.length; j++) {
      var p = points[j];
      var bw = p.bat_w || 0;
      if (Math.abs(bw) < 50) continue; // suppress noise
      var x = xOf(p.ts_ms);
      var y = yOfBat(bw);
      ctx.fillStyle = bw > 0 ? C.stores : C.gives;
      var h = Math.abs(y - batMid);
      var top = bw > 0 ? y : batMid;
      ctx.fillRect(x - barW / 2, top, barW, h);
    }

    // SoC line. Plotted in a dedicated bottom strip with its own
    // 0-100% scale and right-axis labels.
    var socTop = pad.top + plotH * 0.62;
    var socH = plotH * 0.38;
    var socOf = function (pct) {
      var v = Math.max(0, Math.min(100, pct || 0));
      return socTop + socH - (v / 100) * socH;
    };
    ctx.strokeStyle = C.stores;
    ctx.lineWidth = 1.5;
    ctx.beginPath();
    var started = false;
    for (var k = 0; k < points.length; k++) {
      var sp = points[k];
      if (sp.soc_pct == null) { started = false; continue; }
      var sx = xOf(sp.ts_ms);
      var sy = socOf(sp.soc_pct);
      if (!started) { ctx.moveTo(sx, sy); started = true; }
      else { ctx.lineTo(sx, sy); }
    }
    ctx.stroke();

    // Axis labels — small, mono, dim.
    ctx.fillStyle = C.dim;
    ctx.font = "10px ui-monospace, SFMono-Regular, Menlo, Monaco, monospace";
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    // battery: max charge / max discharge at the edges, as sizes; the words
    // beside the zero line say which side is which.
    ctx.fillText((batMax / 1000).toFixed(1) + "kW", pad.left - 4, pad.top + 6);
    ctx.fillText((batMax / 1000).toFixed(1) + "kW", pad.left - 4, batMid + (batH / 2) - 6);
    powerWords().drawSides(ctx, pad.left + 4, batMid, powerWords().SIDES.battery, C.dim, C.surface);
    // SoC: 100% / 0% on the right
    ctx.textAlign = "left";
    ctx.fillText("100%", pad.left + plotW + 4, socTop + 6);
    ctx.fillText("0%", pad.left + plotW + 4, socTop + socH - 6);
    // time axis: 24h ago / now
    ctx.fillStyle = C.muted;
    ctx.textAlign = "left";
    ctx.fillText("24h ago", pad.left, cssH - 4);
    ctx.textAlign = "right";
    ctx.fillText("now", pad.left + plotW, cssH - 4);
  }

  // Shared, deduped /api/history fetch. Several triggers ask for the SAME
  // range+points payload — boot, the 1-min poll, and (undebounced) every
  // window resize — so on first load a layout-driven resize storm would
  // otherwise fan out into many identical requests. Coalesce in-flight calls
  // and reuse a fresh result for a short TTL; pass force=true to bypass the
  // cache when a genuinely fresh sample is wanted (the periodic poll).
  // Mirrors ftw-history-card.js's dailyFetchCache.
  var HISTORY_CACHE_TTL_MS = 15000;
  var historyFetchCache = Object.create(null); // "range|points" -> { at, data?, promise? }
  function fetchHistory(range, points, force) {
    var key = range + "|" + points;
    var now = Date.now();
    var c = historyFetchCache[key];
    // Never overlap the same history read. A forced timer or visibility
    // refresh may bypass completed cache data, but not work already in flight.
    if (c && c.promise) return c.promise;
    if (!force && c && c.data && (now - c.at) < HISTORY_CACHE_TTL_MS) {
      return Promise.resolve(c.data);
    }
    var promise = boundedApiRead(
      "/api/history?range=" + range + "&points=" + points,
      function (r) { return r.ok ? r.json() : null; }
    )
      .then(function (data) { historyFetchCache[key] = { at: Date.now(), data: data }; return data; })
      .catch(function (err) {
        var cur = historyFetchCache[key];
        if (cur && cur.promise === promise) delete historyFetchCache[key];
        throw err;
      });
    historyFetchCache[key] = { at: now, promise: promise };
    return promise;
  }

  var lastLiveHistFetch = 0;
  function fetchLiveHistory(force) {
    if (document.hidden) return Promise.resolve();
    lastLiveHistFetch = Date.now();
    return fetchHistory("24h", 288, force) // 5-min cadence
      .then(function (d) {
        if (!d || !d.items) return;
        renderLiveHistory(d.items);
      })
      .catch(function () { /* silent — chart just shows last state */ });
  }

  // ---- Init ----
  renderModeCatalog(); // build mode buttons from the server's canonical catalog
  syncStatusPolling();
  window.addEventListener("resize", function () {
    // Redraw the 24h chart at the new width. Reuses the cached payload
    // (fetchHistory's short TTL) so a first-load resize storm doesn't
    // fan out into identical /api/history requests — only the data is
    // shared; renderLiveHistory still re-measures the canvas each call.
    fetchLiveHistory();
  });
  // The 24h chart draws in theme roles, so it redraws from what it last
  // showed when the theme flips. The live chart redraws every frame.
  window.addEventListener("ftw-theme-change", function () {
    if (lastLiveHistoryItems) renderLiveHistory(lastLiveHistoryItems);
  });
  requestAnimationFrame(animationFrame);
})();
