// Settings → Control tab: site + fuse scalars that feed the PI loop.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  S.tabs.control = {
    render: function (ctx) {
      var field = ctx.field, help = ctx.help, getByPath = ctx.getByPath, escHtml = ctx.escHtml, config = ctx.config;
      // Local helper for fractional-amp fields — the central field()
      // helper emits no step attribute, which most browsers treat as
      // step=1 and refuse 0.5 entries on validation.
      function decimalField(label, path, dflt, helpText, step) {
        var val = getByPath(config, path, dflt);
        return '<label>' + label + (helpText ? ' ' + help(helpText) : '') + '</label>' +
          '<input type="number" step="' + step + '" data-path="' + path +
          '" value="' + escHtml(val == null ? "" : String(val)) + '">';
      }
      if (!config.site) config.site = {};
      if (config.site.pv_surplus_absorb_soc_cap == null && config.site.pv_surplus_absorb_soc_cap_pct != null) {
        config.site.pv_surplus_absorb_soc_cap = config.site.pv_surplus_absorb_soc_cap_pct / 100;
      }
      delete config.site.pv_surplus_absorb_soc_cap_pct;
      // What FTW does with the equipment, as one choice with its state on
      // top. The choice is setup.measurement_only; Core changes mode on a
      // restart, so the status says which mode runs now and which is saved.
      var measuring = !!(config.setup && config.setup.measurement_only);
      var setup = config.setup ? '<fieldset class="setup-mode"><legend>Equipment control</legend>' +
        '<p id="setup-control-status" class="setup-mode-status" role="status">Checking what FTW does now…</p>' +
        '<div class="setup-mode-choice" role="radiogroup" aria-label="What FTW does with your equipment">' +
          '<label class="setup-mode-option"><input type="radio" name="setup-mode" value="control"' + (measuring ? '' : ' checked') + '>' +
            '<span><strong>FTW controls</strong><span>Sends your equipment commands by the plan.</span></span></label>' +
          '<label class="setup-mode-option"><input type="radio" name="setup-mode" value="measure"' + (measuring ? ' checked' : '') + '>' +
            '<span><strong>Only measure</strong><span>FTW reads your devices and sends them no commands.</span></span></label>' +
        '</div>' +
        '<div id="setup-control-confirm" class="setup-mode-confirm" hidden>' +
          '<p>Check the main fuse against your network contract before FTW controls anything.</p>' +
          '<p id="setup-connection-summary" class="setup-mode-fact"></p>' +
          '<button type="button" id="setup-confirm-connection" class="btn-send">This is right, check the meter</button>' +
        '</div>' +
        '<p id="setup-connection-note" role="status"></p>' +
        '<button type="button" id="setup-refresh-status" class="btn-ghost">Check again</button>' +
        '</fieldset>' : '';
      // Expert tuning of the control loop sits under Advanced, closed. A box
      // whose stored value differs from Core's default opens it and marks
      // the field, so nothing changed stays out of sight. Each entry is
      // [label, path, Core's default, help, step]; untouched fields keep
      // what is stored on Save.
      var tuning = [
        ["Grid target (W)", "site.grid_target_w", 0],
        ["Grid tolerance (W)", "site.grid_tolerance_w", 42],
        ["Slew rate (W/cycle)", "site.slew_rate_w", 3000],
        ["Min dispatch interval (s)", "site.min_dispatch_interval_s", 2],
        ["Smoothing alpha", "site.smoothing_alpha", 0.3,
          "EMA smoothing factor for the grid reading (0-1). Lower = smoother but slower response.", "any"],
        ["PI gain", "site.gain", 0.5,
          "Proportional gain of the PI controller. Higher = more aggressive correction.", "any"],
        ["Control interval (s)", "site.control_interval_s", 2],
        ["Watchdog timeout (s)", "site.watchdog_timeout_s", 60],
      ];
      var changed = 0;
      function isDefault(path, dflt) {
        var v = getByPath(config, path, null);
        return v == null || v === "" || Number(v) === dflt;
      }
      function mark(on) {
        if (!on) return "";
        changed++;
        return ' <span class="changed-mark">Changed from default</span>';
      }
      function tuned(t) {
        var val = getByPath(config, t[1], t[2]);
        return '<div><label>' + t[0] + (t[3] ? ' ' + help(t[3]) : '') + mark(!isDefault(t[1], t[2])) + '</label>' +
          '<input type="number"' + (t[4] ? ' step="' + t[4] + '"' : '') + ' data-path="' + t[1] +
          '" value="' + escHtml(val == null ? "" : String(val)) + '"></div>';
      }
      var loop = '';
      for (var i = 0; i < tuning.length; i += 2) {
        loop += '<div class="field-row">' + tuned(tuning[i]) + tuned(tuning[i + 1]) + '</div>';
      }
      var troubleshooting = !!getByPath(config, "site.troubleshooting_mode", false);
      loop += '<label class="checkbox-row"><input type="checkbox" data-checkbox-path="site.troubleshooting_mode"' +
          (troubleshooting ? ' checked' : '') +
          '> Troubleshooting mode ' +
          help("Incident diagnostics only. Adds dispatch-decision logs and driver readback metrics without changing control behavior.") +
          mark(troubleshooting) +
        '</label>';
      var capChanged = !isDefault("site.pv_surplus_absorb_soc_cap", 0);
      var capLabel = "Operator charge cap (%)" + mark(capChanged);
      var thresholdChanged = !isDefault("site.pv_surplus_absorb_threshold_w", 100) &&
        !isDefault("site.pv_surplus_absorb_threshold_w", 0);
      var absorber = '<fieldset><legend>PV surplus absorber</legend>' +
        '<p style="color:var(--fg-dim);font-size:0.85rem;margin:0 0 8px">' +
        'Live underlay for passive and active arbitrage. The planner enables it automatically ' +
        'when surplus now can replace a more expensive future grid charge. ' +
        'When the plan would still leave the grid exporting beyond the threshold AND ' +
        'average battery charge is below the cap, the leftover export is redirected into the battery ' +
        'instead of crossing the meter. Never reverses a discharge plan. ' +
        'Set a cap below to force the policy for every eligible non-discharge slot.' +
        '</p>' +
        '<div class="field-row"><div>' +
        field(capLabel, "site.pv_surplus_absorb_soc_cap", "percent", 0,
          "Force surplus absorption until average battery charge reaches this level. 0 leaves the decision to the planner's economic comparison. Suggested override: 88 %, 2 points below a typical planner maximum of 90 %.") +
        '</div><div>' +
        field("Export threshold (W)" + mark(thresholdChanged), "site.pv_surplus_absorb_threshold_w", "number", 100,
          "Trigger when projected grid export exceeds this many watts after the plan's target. Defaults to 100 W whenever the operator or planner enables absorption.") +
        '</div></div>' +
        '</fieldset>';
      var advanced = '<details id="control-advanced" class="engine-details"' + (changed ? ' open' : '') + '>' +
        '<summary>Advanced' + (changed ? ' <span class="changed-mark">' + changed + ' changed from default</span>' : '') + '</summary>' +
        '<p class="field-note">Tuning for the control loop. FTW\u2019s defaults suit most homes.</p>' +
        '<fieldset><legend>Control loop</legend>' + loop + '</fieldset>' +
        absorber +
        '</details>';
      return setup + '<fieldset><legend>Site</legend>' +
        field("Name", "site.name", "text", "Home") +
        field("Time zone", "site.time_zone", "text", "",
          "The home's clock, such as Europe/Stockholm. Car goals, the import hour and daily history read it. Empty uses the host's zone, which is UTC in Docker. FTW restarts to apply a change.") +
        '</fieldset>' +
        '<fieldset><legend>Electricity connection</legend>' +
        '<label for="fuse-connection">Connection</label>' +
        '<select id="fuse-connection">' +
          '<option value="3">Three-phase</option>' +
          '<option value="1">Single-phase</option>' +
          '<option value="custom">Custom connection</option>' +
        '</select>' +
        '<p id="fuse-summary" role="status"></p>' +
        field("Main fuse (A)", "fuse.max_amps", "number", 16,
          "Use the rating on your electricity network contract, not a fuse for one appliance.") +
        '<details id="fuse-advanced"><summary>Advanced connection settings</summary>' +
        '<p>Standard three-phase uses 230 V from phase to neutral and 400 V between phases. ' +
        'FTW needs the phase-to-neutral value. The standard choices above set it to 230 V. ' +
        'Changing these values does not add support for a different grid type.</p>' +
        '<div class="field-row"><div>' +
        field("Phases", "fuse.phases", "number", 3) +
        '</div><div>' +
        field("Phase-to-neutral voltage (V)", "fuse.voltage", "number", 230) +
        '</div></div>' +
        decimalField("Safety margin (A)", "fuse.safety_margin_a", 0,
          "Optional. Amps to keep below the fuse rating, for an inverter whose own phase limiter trips at the rating. 0 works to the rating.",
          "0.1") +
        '</details></fieldset>' +
        advanced;
    },
    after: function (ctx) {
      var root = ctx.bodyEl;
      var connection = root.querySelector("#fuse-connection");
      var phases = root.querySelector('[data-path="fuse.phases"]');
      var voltage = root.querySelector('[data-path="fuse.voltage"]');
      var advanced = root.querySelector("#fuse-advanced");
      var summary = root.querySelector("#fuse-summary");
      function sync() {
        var standard = Number(voltage.value) === 230 && (phases.value === "1" || phases.value === "3");
        connection.value = standard ? phases.value : "custom";
        summary.textContent = standard
          ? (phases.value === "3" ? "Three-phase" : "Single-phase") + " · 230 V per phase"
          : "Custom connection · " + phases.value + " phases · " + voltage.value + " V per phase. Check Advanced before changing this.";
        if (!standard) advanced.open = true;
      }
      connection.addEventListener("change", function () {
        if (connection.value === "custom") {
          advanced.open = true;
          phases.focus();
          return;
        }
        phases.value = connection.value;
        voltage.value = "230";
        sync();
      });
      phases.addEventListener("input", sync);
      voltage.addEventListener("input", sync);
      sync();

      var confirmButton = root.querySelector("#setup-confirm-connection");
      if (!confirmButton) return;
      var setupCfg = ctx.config.setup;
      var note = root.querySelector("#setup-connection-note");
      var status = root.querySelector("#setup-control-status");
      var confirmBox = root.querySelector("#setup-control-confirm");
      var factEl = root.querySelector("#setup-connection-summary");
      var choices = root.querySelectorAll('input[name="setup-mode"]');
      var running = null; // the commissioning answer: what runs now
      var measuringAtOpen = !!setupCfg.measurement_only;
      var confirmedHere = false; // the connection was checked on this page

      function chosen() {
        var picked = root.querySelector('input[name="setup-mode"]:checked');
        return picked ? picked.value : (setupCfg.measurement_only ? "measure" : "control");
      }
      function fuseFact() {
        var amps = Number(root.querySelector('[data-path="fuse.max_amps"]').value);
        var n = Number(phases.value);
        if (!(amps > 0)) return "Main fuse: not set. Enter it under Electricity connection below.";
        return "Main fuse: " + amps + " A, " + (n === 1 ? "single-phase" : n === 3 ? "three-phase" : n + " phases") + ".";
      }
      // Only control needs the connection check. Turning it off is always
      // allowed. A box that already controls needs it again once the fuse or
      // phases change, or Save is refused with nothing here to press.
      function paint() {
        var wantControl = chosen() === "control";
        var runsControl = running ? !running.measurement_only : !measuringAtOpen;
        confirmBox.hidden = !(wantControl && !setupCfg.connection_confirmed && !confirmedHere);
        factEl.textContent = fuseFact();
        if (!running) return;
        if (wantControl === runsControl && running.measurement_only === running.configured_measurement_only) {
          status.textContent = runsControl ? "FTW controls your equipment." : "FTW only measures. It sends no commands to your equipment.";
          if (runsControl && running.control_blocked_reason) status.textContent += " Control is paused: " + running.control_blocked_reason + ".";
          status.dataset.state = runsControl ? (running.control_blocked_reason ? "paused" : "control") : "measure";
        } else {
          status.textContent = (runsControl ? "FTW controls your equipment now." : "FTW only measures now.") +
            (wantControl ? " FTW takes control after Save, when it restarts." : " FTW stops controlling after Save, when it restarts.");
          status.dataset.state = "pending";
        }
      }
      function readMode() {
        return ctx.apiFetch("/api/setup/draft").then(function (r) { if (!r.ok) throw new Error("Could not read what FTW does now."); return r.json(); }).then(function (body) {
          if (!body.commissioning) throw new Error("This box does not say what mode it runs.");
          running = body.commissioning;
          paint();
        }).catch(function (e) { status.textContent = e.message; status.dataset.state = "unknown"; });
      }
      choices.forEach(function (input) {
        input.addEventListener("change", function () {
          setupCfg.measurement_only = chosen() === "measure";
          note.textContent = "";
          paint();
        });
      });
      root.querySelector("#setup-refresh-status").addEventListener("click", readMode);
      root.querySelector('[data-path="fuse.max_amps"]').addEventListener("input", function () {
        // A changed fuse needs a new check before control.
        setupCfg.connection_confirmed = false;
        confirmedHere = false;
        paint();
      });
      function unconfirm() { setupCfg.connection_confirmed = false; confirmedHere = false; paint(); }
      phases.addEventListener("input", unconfirm);
      connection.addEventListener("change", unconfirm);
      paint();
      readMode();
      confirmButton.addEventListener("click", function () {
        ctx.captureCurrentTab();
        if (!(ctx.config.fuse.max_amps > 0)) {
          note.textContent = "Enter the main fuse from your network contract under Electricity connection, then check again.";
          return;
        }
        var snapshot = JSON.stringify(ctx.config.fuse);
        confirmButton.disabled = true;
        note.textContent = "Checking the connection and the live meter…";
        ctx.apiFetch("/api/setup/connection", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({fuse: ctx.config.fuse})})
          .then(function (r) { return r.json().then(function (body) { if (!r.ok) throw new Error(body.error || "The connection check failed."); return body; }); })
          .then(function (review) {
            ctx.captureCurrentTab();
            if (JSON.stringify(ctx.config.fuse) !== snapshot) throw new Error("The connection changed while FTW checked it. Check again.");
            if (!review.can_enable_control) throw new Error("FTW cannot take control yet: " + review.blocked_reason);
            setupCfg.connection_digest = review.connection_digest;
            setupCfg.connection_confirmed = true;
            confirmedHere = true;
            setupCfg.equipment_reviewed = true;
            if (review.meter_identity) setupCfg.meter_identity = review.meter_identity;
            var runsControl = running ? !running.measurement_only : !measuringAtOpen;
            note.textContent = runsControl
              ? "The meter answers. Save to keep FTW in control with these values."
              : "The meter answers. Save to let FTW take control; it restarts to do it.";
            paint();
          }).catch(function (e) {
            // Any failed check, a refusal or a lost connection, leaves
            // control unconfirmed, so the choice goes back to Only measure.
            setupCfg.measurement_only = true;
            root.querySelector('input[name="setup-mode"][value="measure"]').checked = true;
            note.textContent = e && e.name === "TypeError" ? "Could not reach FTW to check the connection. Try again." : e.message;
            paint();
          })
          .finally(function () { confirmButton.disabled = false; });
      });
    },
  };
})();
