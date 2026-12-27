// Settings → Batteries tab: per-battery limit overrides.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  // The setting takes any 7–180 days; one saved outside this page keeps its
  // own option.
  function fullChargeOptions(stored) {
    var days = [14, 30, 90];
    if (stored > 0 && days.indexOf(stored) < 0) days.push(stored);
    days.sort(function (a, b) { return a - b; });
    return [[0, "Off"]].concat(days.map(function (d) { return [d, d + " days"]; }));
  }

  S.tabs.batteries = {
    render: function (ctx) {
      var field = ctx.field, selectField = ctx.selectField, escHtml = ctx.escHtml, config = ctx.config;
      if (!config.batteries) config.batteries = {};
      var html = '<p style="color:var(--text-dim);font-size:0.8rem">Per-battery limits override the defaults. Leave blank to use BMS defaults.</p>';
      (config.drivers || []).forEach(function (d) {
        if (d.battery_capacity_wh > 0 && !d.observe_only) {
          if (!config.batteries[d.name]) config.batteries[d.name] = {};
          html += '<fieldset><legend>' + escHtml(d.name) + ' &mdash; ' + (d.battery_capacity_wh / 1000).toFixed(1) + ' kWh</legend>' +
            '<div class="battery-floor-source" data-battery="' + escHtml(d.name) + '" ' +
              'style="color:var(--text-dim);font-size:0.78rem;margin:4px 0 8px"></div>' +
            '<div class="field-row"><div>' +
            field("Min charge (%)", ["batteries", d.name, "soc_min"], "percent", "",
              "Fallback only. If the inverter reports its own minimum charge level, that value is used and this one is ignored (the dashboard shows which). Leave blank to use the battery BMS default.") +
            '</div><div>' +
            field("Max charge (%)", ["batteries", d.name, "soc_max"], "percent", "",
              "Highest charge level FTW charges this battery to. Leave blank to use Max charge under Planner.") +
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
            selectField("Full charge at least every", ["batteries", d.name, "full_charge_days"],
              fullChargeOptions(config.batteries[d.name].full_charge_days), 0,
              "Some batteries need to reach 100 % now and then to balance their cells and show the right level. When it is due, FTW charges to 100 % in the cheapest hours, past Max charge, and keeps it there for two hours. Check the battery's manual for how often.") +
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
