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
            '<div class="field-row"><div>' +
            field("Min SoC (fraction 0–1)", "batteries." + d.name + ".soc_min", "number", "",
              "Fallback only. If the inverter reports its own minimum charge level, that value is used and this one is ignored (the dashboard shows which). Leave blank to use the battery BMS default.") +
            '</div><div>' +
            field("Max SoC (fraction 0–1)", "batteries." + d.name + ".soc_max", "number", "",
              "Upper SoC bound the planner is allowed to charge to. 0.95 = 95%. Avoid 1.0 to extend battery life.") +
            '</div></div>' +
            '<div class="field-row"><div>' +
            field("Min SoC off grid (fraction 0–1)", "batteries." + d.name + ".soc_min_off_grid", "number", "",
              "Fallback only, for inverters that do not report their off-grid minimum. Used to show the backup time left; FTW does not control anything off the grid.") +
            '</div></div>' +
            '<div class="field-row"><div>' +
            field("Max charge (W)", "batteries." + d.name + ".max_charge_w", "number", "",
              "Peak charge rate the driver will command. Defaults to 0.5C (half capacity).") +
            '</div><div>' +
            field("Max discharge (W)", "batteries." + d.name + ".max_discharge_w", "number", "",
              "Peak discharge rate the driver will command. Defaults to 0.5C.") +
            '</div></div>' +
            '</fieldset>';
        }
      });
      return html;
    },
    // Which minimum charge level FTW works with, and where it came from
    // (the inverter, the config, or unknown), from the live /api/status. The
    // text comes from battery-floors.js; nothing numeric is built in here.
    after: function (ctx) {
      var hosts = ctx.bodyEl ? ctx.bodyEl.querySelectorAll(".battery-floor-source") : [];
      if (!hosts.length || !window.ftwBatteryFloorLinesFor) return;
      fetch("/api/status")
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (status) {
          if (!status) return;
          Array.prototype.forEach.call(hosts, function (el) {
            var lines = window.ftwBatteryFloorLinesFor(status, el.getAttribute("data-battery"));
            el.textContent = "";
            lines.forEach(function (line) {
              var div = document.createElement("div");
              div.textContent = line;
              el.appendChild(div);
            });
          });
        })
        .catch(function () {});
    },
  };
})();
