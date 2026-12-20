// Settings → Batteries tab: per-battery limit overrides.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  S.tabs.batteries = {
    render: function (ctx) {
      var field = ctx.field, escHtml = ctx.escHtml, config = ctx.config;
      if (!config.batteries) config.batteries = {};
      var html = '<p style="color:var(--text-dim);font-size:0.8rem">Per-battery limits override the defaults. Leave blank to use BMS defaults.</p>';
      (config.drivers || []).forEach(function (d) {
        if (d.battery_capacity_wh > 0 && !d.observe_only) {
          if (!config.batteries[d.name]) config.batteries[d.name] = {};
          html += '<fieldset><legend>' + escHtml(d.name) + ' &mdash; ' + (d.battery_capacity_wh / 1000).toFixed(1) + ' kWh</legend>' +
            '<div class="battery-floor-source" data-battery="' + escHtml(d.name) + '" ' +
              'style="color:var(--text-dim);font-size:0.78rem;margin:4px 0 8px"></div>' +
            '<div class="battery-idle-source" data-battery="' + escHtml(d.name) + '" ' +
              'style="color:var(--text-dim);font-size:0.78rem;margin:0 0 8px"></div>' +
            '<div class="field-row"><div>' +
            field("Min charge (%)", ["batteries", d.name, "soc_min"], "percent", "",
              "Fallback only. If the inverter reports its own minimum charge level, that value is used and this one is ignored (the dashboard shows which). Leave blank to use the battery BMS default.") +
            '</div><div>' +
            field("Max charge (%)", ["batteries", d.name, "soc_max"], "percent", "",
              "Highest charge level the planner may charge to. Avoid 100 % to extend battery life.") +
            '</div></div>' +
            '<div class="field-row"><div>' +
            field("Min charge off grid (%)", ["batteries", d.name, "soc_min_off_grid"], "percent", "",
              "Fallback only, for inverters that do not report their off-grid minimum. Used to show the backup time left; FTW does not control anything off the grid.") +
            '</div></div>' +
            '<div class="field-row"><div>' +
            field("Max charge (W)", ["batteries", d.name, "max_charge_w"], "number", "",
              "Peak charge rate the driver will command. Defaults to 0.5C (half capacity).") +
            '</div><div>' +
            field("Max discharge (W)", ["batteries", d.name, "max_discharge_w"], "number", "",
              "Peak discharge rate the driver will command. Defaults to 0.5C.") +
            '</div></div>' +
            '<div class="field-row"><div>' +
            field("Idle tolerance (W)", ["batteries", d.name, "idle_tolerance_w"], "number", "",
              "How much power the battery may show while FTW asks it to idle before FTW warns, 100 to 500 W. Leave blank to use the driver's value, or 100 W if it gives none. Raise it if the inverter runs on the battery and draws more than that by itself.") +
            '</div></div>' +
            '</fieldset>';
        }
      });
      return html;
    },
    // Which minimum charge level FTW works with, and where it came from
    // (the inverter, the config, or unknown), from the live /api/status. The
    // text comes from battery-floors.js; nothing numeric is built in here.
    // The same status says which idle tolerance each battery is judged by;
    // a blank field shows what it falls back to. An older Core sends no
    // battery_idle_tolerance, and the field stays as rendered.
    after: function (ctx) {
      var body = ctx.bodyEl;
      var hosts = body ? body.querySelectorAll(".battery-floor-source") : [];
      var idleHosts = body ? body.querySelectorAll(".battery-idle-source") : [];
      var floorLines = window.ftwBatteryFloorLinesFor;
      if (!(hosts.length && floorLines) && !idleHosts.length) return;
      fetch("/api/status")
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (status) {
          if (!status) return;
          if (floorLines) {
            Array.prototype.forEach.call(hosts, function (el) {
              var lines = floorLines(status, el.getAttribute("data-battery"));
              el.textContent = "";
              lines.forEach(function (line) {
                var div = document.createElement("div");
                div.textContent = line;
                el.appendChild(div);
              });
            });
          }
          showIdleTolerance(body, idleHosts, status.battery_idle_tolerance);
        })
        .catch(function () {});
    },
  };

  var IDLE_SOURCE = { config: "from config", driver: "from the driver", "default": "FTW's default" };

  function watts(v) {
    return typeof v === "number" && isFinite(v) ? Math.round(v) + " W" : null;
  }

  // idleToleranceLine is the fact line for one battery's status row, or ""
  // when the row says nothing FTW can show.
  function idleToleranceLine(row) {
    var w = row && watts(row.w);
    if (!w || !Object.prototype.hasOwnProperty.call(IDLE_SOURCE, row.source)) return "";
    var line = "Idle tolerance: " + w + " · " + IDLE_SOURCE[row.source];
    var driverW = watts(row.driver_w);
    if (row.source === "config" && driverW) line += " · the driver gives " + driverW;
    return line;
  }

  function showIdleTolerance(body, hosts, rows) {
    if (!rows || typeof rows !== "object") return;
    var inputs = body.querySelectorAll("[data-path]");
    Array.prototype.forEach.call(hosts, function (el) {
      var name = el.getAttribute("data-battery");
      var row = Object.prototype.hasOwnProperty.call(rows, name) ? rows[name] : null;
      el.textContent = idleToleranceLine(row);
      if (!el.textContent) return;
      // What a blank field means: the driver's value, else FTW's default.
      var blank = row.source === "config" ? (watts(row.driver_w) ? row.driver_w : null) : row.w;
      var path = JSON.stringify(["batteries", name, "idle_tolerance_w"]);
      Array.prototype.forEach.call(inputs, function (input) {
        if (input.dataset && input.dataset.path === path && blank != null) input.placeholder = String(Math.round(blank));
      });
    });
  }
})();
