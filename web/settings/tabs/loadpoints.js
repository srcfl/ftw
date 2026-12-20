// Settings → Chargers tab: connect an EV charger to the planner and set its
// electrical envelope (min/max charging power, allowed steps, vehicle
// capacity). Internally a charger binding is a "loadpoint" — the config
// field names keep that spelling. Schedules + surplus_only stay on the
// dashboard EV modal — those are operator-day decisions, not site-setup.
//
// Bound state: config.loadpoints[] — same JSON shape persisted to YAML
// (see go/internal/config/config.go::Loadpoint).
//
// Chargers come from two places: Lua drivers the catalog tags "ev", and
// OCPP charge points, which have no driver at all — they dial FTW's
// built-in central system and self-register. GET /api/ocpp/chargers is
// the live view of the latter.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  function apiFetch(path, opts) {
    return fetch(path, opts);
  }

  // Drivers eligible to back a charger binding = ones the catalog tags with
  // the "ev" capability. We resolve via the same catalogByLua map the
  // Devices tab populates (loaded once per modal open).
  function evDrivers(config) {
    var out = [];
    var cat = S.catalogByLua || {};
    (config.drivers || []).forEach(function (d) {
      var entry = d.lua ? cat[d.lua] : null;
      var caps = (entry && entry.capabilities) || [];
      if (caps.indexOf("ev") >= 0) out.push(d.name || "");
    });
    return out;
  }

  // Set of charge-point ids seen by the OCPP server. An OCPP charger is
  // bound to a loadpoint by its identity (the last URL segment it dialed),
  // so these ids belong in the same driver dropdown as Lua EV drivers. A
  // charger with two or more outlets also offers each one ("<id>:<n>"), so
  // each car on it can be its own charger entry.
  function ocppChargerIds(ocppStatus) {
    var out = [];
    ((ocppStatus && ocppStatus.chargers) || []).forEach(function (c) {
      if (!c.id) return;
      out.push(c.id);
      var outlets = c.connectors || [];
      if (outlets.length < 2) return;
      outlets.forEach(function (o) {
        if (o.address) out.push(o.address);
      });
    });
    return out;
  }

  // Everything a loadpoint may name as its power source, OCPP ids included.
  function evDriverNames(config, ocppStatus) {
    var out = evDrivers(config);
    ocppChargerIds(ocppStatus).forEach(function (id) {
      if (out.indexOf(id) < 0) out.push(id);
    });
    return out;
  }

  function chargerConnection(config, lp, ocppStatus) {
    var name = lp.driver_name || "";
    var driver = name && (config.drivers || []).find(function (driver) { return driver.name === name; });
    if (driver) {
      if (!driver.disabled) return null;
      return { kind: "disabled", label: "disabled connection",
        message: 'Saved connection "' + name + '" uses a disabled driver. Enable it in Settings > Devices, select an enabled charger, or remove this charger.' };
    }
    if (name && ocppChargerIds(ocppStatus).indexOf(name) >= 0) return null;
    if (name && config.ocpp && config.ocpp.enabled) {
      return { kind: "unverified_ocpp", label: "OCPP not seen",
        message: 'Connection "' + name + '" is not a configured driver and has not been seen by OCPP. Check its OCPP identity or select a configured charger.' };
    }
    return { kind: "missing", label: "missing connection",
      message: (name ? 'Saved connection "' + name + '" is missing. ' : 'No charger is selected. ') +
        'Select a configured charger or remove this charger.' };
  }

  // The note for a charger whose driver reads it but cannot control it, in
  // the shared words of driver-control.js. Null for an OCPP charger, a
  // driver that controls, or before the catalog has loaded.
  function readOnlyNote(config, name) {
    var words = window.FTWDriverControl;
    var driver = name && (config.drivers || []).find(function (d) { return d.name === name; });
    var entry = driver && driver.lua ? (S.catalogByLua || {})[driver.lua] : null;
    return words && entry ? words.readOnlyNote(entry) : null;
  }

  // One human-readable state per charger. Online is the WebSocket session;
  // connected is a vehicle on the connector — a charger is usually online
  // long before anything is plugged into it.
  function ocppStateLabel(c) {
    if (!c.online) return "offline";
    if (c.charging) return "charging";
    if (c.connected) return "vehicle plugged";
    return "online, no vehicle";
  }

  function fmtPowerW(w) {
    if (!w || !isFinite(w)) return "0 W";
    if (Math.abs(w) >= 1000) return (w / 1000).toFixed(1) + " kW";
    return Math.round(w) + " W";
  }

  // Which vehicle profile claims a session identity (RFID tag / MAC /
  // eMAID). Mirrors config.VehicleByIdentifier in Go: trimmed,
  // case-insensitive.
  function vehicleForIdentifier(vehicles, ident) {
    if (!ident) return null;
    var want = String(ident).trim().toLowerCase();
    if (!want) return null;
    for (var i = 0; i < (vehicles || []).length; i++) {
      var ids = vehicles[i].identifiers || [];
      for (var j = 0; j < ids.length; j++) {
        if (String(ids[j]).trim().toLowerCase() === want) return vehicles[i];
      }
    }
    return null;
  }

  // What the charger answered when asked which OCPP feature profiles it
  // supports. Tri-state on purpose: a charger that never answered is
  // "not reported", which is not the same as "cannot be steered".
  function steerLabel(c) {
    if (c.steerable === true) return "smart charging";
    if (c.steerable === false) return "telemetry only";
    return "not reported";
  }

  function parseIdentifiers(s) {
    if (!s || !s.trim()) return [];
    return s.split(",").map(function (p) { return p.trim(); }).filter(Boolean);
  }

  // The OCPP block of the Chargers tab: what the server is, where a charger
  // should dial, and the live list of charge points it has seen. vehicles
  // (config.vehicles) resolves each session's identity to a profile name.
  // The OCPP server's own settings, editable here rather than only in
  // config.yaml. The Settings shell's generic capture pass writes these back
  // by data-path, and creates the ocpp object when the config has none —
  // which is the case on a box that has never turned OCPP on.
  //
  // TLS paths and per-charger credentials stay in config.yaml on purpose:
  // they are host filesystem paths and one secret per charger, and both are
  // set once at commissioning by someone with a shell. See docs/ocpp.md.
  function ocppServerForm(config, escHtml, help) {
    var h = typeof help === "function" ? help : function () { return ""; };
    var o = (config && config.ocpp) || {};
    return (
      '<div class="field-row">' +
      '<div>' +
      '<label><input type="checkbox" data-checkbox-path="ocpp.enabled"' + (o.enabled ? ' checked' : '') + '> Run the OCPP server ' +
      h("Chargers dial FTW, so there is no driver to add. Turning this on opens a WebSocket port they connect to.") + '</label>' +
      '</div>' +
      '<div>' +
      '<label>Bind address ' +
      h("Which of this machine's addresses chargers may reach the server on. Blank means every interface, which is what a normal home LAN wants. The port itself stays open on every interface either way — the setting refuses the connection, it does not close the port.") + '</label>' +
      '<input type="text" data-path="ocpp.bind" value="' + escHtml(o.bind || "") + '" placeholder="every interface">' +
      '</div>' +
      '</div>' +
      '<div class="field-row">' +
      '<div>' +
      '<label>Port (OCPP 1.6J) ' + h("The port 1.6 chargers connect to. 8887 is the usual choice.") + '</label>' +
      '<input type="number" min="0" max="65535" step="1" data-path="ocpp.port" value="' + (o.port || 8887) + '">' +
      '</div>' +
      '<div>' +
      '<label>Port (OCPP 2.0.1) ' + h("A charger picks its dialect during the connection handshake, so each version needs its own port. 0 turns 2.0.1 off.") + '</label>' +
      '<input type="number" min="0" max="65535" step="1" data-path="ocpp.port_v201" value="' + (o.port_v201 || 0) + '">' +
      '</div>' +
      '</div>' +
      '<div class="field-row">' +
      '<div>' +
      '<label>Path ' + h("URL prefix chargers dial, before the charger name. Usually just /.") + '</label>' +
      '<input type="text" data-path="ocpp.path" value="' + escHtml(o.path || "/") + '" placeholder="/">' +
      '</div>' +
      '<div>' +
      '<label>Username ' + h("The username every charger presents, unless it has a credential of its own in config.yaml.") + '</label>' +
      '<input type="text" data-path="ocpp.username" value="' + escHtml(o.username || "ftw") + '">' +
      '</div>' +
      '</div>' +
      '<div class="field-row">' +
      '<div>' +
      '<label>Password ' +
      h("Required. Use a long random string: this is the gate in front of a port that is open on every interface. Leave blank to keep the stored one.") + '</label>' +
      '<input type="password" data-path="ocpp.password" value="" placeholder="' + (o.password ? "unchanged" : "a long random string") + '">' +
      '</div>' +
      '<div></div>' +
      '</div>'
    );
  }

  function ocppSection(status, host, escHtml, vehicles, config, help) {
    var html = '<fieldset><legend>OCPP chargers</legend>';

    if (!status) {
      html += '<p style="color:var(--text-dim);font-size:0.8rem;margin:0">Checking the OCPP server…</p></fieldset>';
      return html;
    }

    if (!status.enabled && config && !config.ocpp) {
      return html + '<p>For chargers that connect directly to FTW using OCPP.</p>' +
        '<button type="button" id="configure-ocpp">Set up OCPP</button></fieldset>';
    }

    if (!status.enabled) {
      html +=
        '<p style="color:var(--text-dim);font-size:0.8rem;margin:0 0 8px">' +
        'An EV charger that speaks <b>OCPP</b> needs no driver: FTW has a built-in OCPP 1.6J + 2.0.1 server, ' +
        'and the charger connects to it and registers itself. The server is currently <b>off</b> — ' +
        'turn it on here, set a password, and save.' +
        '</p>' +
        ocppServerForm(config, escHtml, help) +
        '<p style="color:var(--text-dim);font-size:0.8rem;margin:8px 0 0">' +
        'Then point the charger at <code>ws://' + escHtml(host) + ':8887/&lt;charger-name&gt;</code> ' +
        'and it appears here. See <b>docs/ocpp.md</b> for per-vendor steps, and for TLS and ' +
        'per-charger credentials, which are set in <code>config.yaml</code>.' +
        '</p>';
      html += '</fieldset>';
      return html;
    }

    html += ocppServerForm(config, escHtml, help);

    var port = status.port || 8887;
    var path = status.path || "/";
    var base = 'ws://' + escHtml(host) + ':' + port + escHtml(path);
    html +=
      '<p style="color:var(--text-dim);font-size:0.8rem;margin:0 0 8px">' +
      'The OCPP server is <b>on</b>. A charger that speaks OCPP needs no driver — set its backend URL to ' +
      '<code>' + base + '&lt;charger-name&gt;</code>' +
      (status.port_v201 ? ' (OCPP 2.0.1: port ' + status.port_v201 + ')' : '') +
      ', with the username and password above. A charger with no password field takes ' +
      '<code>' + base + '&lt;password&gt;/&lt;charger-name&gt;</code> instead. ' +
      'Once connected it appears below. The <code>&lt;charger-name&gt;</code> you choose is the id to pick ' +
      'as the charger driver when adding it as a charger binding on this tab. Until a charger entry ' +
      'names it, a charge point is <b>pending</b>: visible here, but FTW ignores its data and never ' +
      'commands it.' +
      '</p>' +
      '<p style="color:var(--text-dim);font-size:0.8rem;margin:0 0 8px">' +
      'Give this machine a <b>DHCP reservation</b> (fixed IP) in your router first: chargers store the URL ' +
      'at commissioning time, and some also whitelist which addresses may talk to them, so an FTW host that ' +
      'changes address silently orphans every charger pointed at it. A plain DNS hostname works on most ' +
      'chargers too, but <code>.local</code> (mDNS) names usually do not — charger firmware rarely resolves them.' +
      '</p>';

    var chargers = status.chargers || [];
    if (!chargers.length) {
      html +=
        '<div class="ha-status-indicator ha-off" style="margin:0">' +
        '○ No OCPP charger has connected yet.' +
        '</div>';
    } else {
      html += '<table class="settings-table" style="width:100%;font-size:0.8rem"><thead><tr>' +
        '<th style="text-align:left">Charger</th>' +
        '<th style="text-align:left">Hardware</th>' +
        '<th style="text-align:left">OCPP</th>' +
        '<th style="text-align:left">Control</th>' +
        '<th style="text-align:left">State</th>' +
        '<th style="text-align:left">Vehicle</th>' +
        '<th style="text-align:right">Power</th>' +
        '<th style="text-align:right">Session</th>' +
        '</tr></thead><tbody>';
      chargers.forEach(function (c) {
        var hw = [c.vendor, c.model].filter(Boolean).join(" ") || "—";
        var state = ocppStateLabel(c);
        if (c.pending) state += " · pending";
        // Session identity → profile name; an unmatched identity is shown
        // raw so the operator can paste it into a vehicle profile below.
        var veh = "—";
        if (c.vehicle_id) {
          var match = vehicleForIdentifier(vehicles, c.vehicle_id);
          veh = match
            ? escHtml(match.name || match.id || "")
            : '<code>' + escHtml(c.vehicle_id) + '</code> <span style="color:var(--text-dim)">(no profile)</span>';
        }
        var steer = escHtml(steerLabel(c));
        if (c.steerable === false) steer = '<b style="color:var(--warn,#e6a700)">' + steer + '</b>';
        html += '<tr' + (c.pending ? ' style="opacity:.65"' : '') + '>' +
          '<td><code>' + escHtml(c.id || "") + '</code></td>' +
          '<td>' + escHtml(hw) + '</td>' +
          '<td>' + escHtml(c.version || "?") + '</td>' +
          '<td' + (c.feature_profiles ? ' title="' + escHtml(c.feature_profiles) + '"' : '') + '>' + steer + '</td>' +
          '<td>' + escHtml(state) + '</td>' +
          '<td>' + veh + '</td>' +
          '<td style="text-align:right">' + fmtPowerW(c.power_w) + '</td>' +
          '<td style="text-align:right">' + ((c.session_wh || 0) / 1000).toFixed(2) + ' kWh</td>' +
          '</tr>';
      });
      html += '</tbody></table>';
      if (chargers.some(function (c) { return c.steerable === false; })) {
        html +=
          '<p style="color:var(--text-dim);font-size:0.8rem;margin:8px 0 0">' +
          '⚠ A charger marked <b>telemetry only</b> answered FTW’s capability probe without the ' +
          '<code>SmartCharging</code> feature profile: it reports power and sessions, but rejects the ' +
          'charging profiles FTW steers with, so binding it to a charger entry gets you metering and ' +
          'no planning. Some vendors ship smart charging behind a firmware update or a setting in the ' +
          'installer app. FTW still attempts control — the probe is advisory, and a charger that ' +
          'under-reports itself is not locked out.' +
          '</p>';
      }
      if (chargers.some(function (c) { return c.pending; })) {
        html +=
          '<p style="color:var(--text-dim);font-size:0.8rem;margin:8px 0 0">' +
          '<b>Pending</b> chargers are connected but not part of the site: FTW ignores their ' +
          'telemetry and never commands them, so an unknown device cannot influence dispatch. ' +
          'To use one, choose it under Add charger. FTW saves and adds it to the site.' +
          '</p>';
      }
    }
    html += '</fieldset>';
    return html;
  }

  // Car profiles: capacity + charging policy applied to a charger for the
  // session when the transaction's identity (RFID tag on 1.6, MAC/eMAID on
  // 2.0.1) matches. A session matching no profile changes nothing — that is
  // the visitor default.
  function vehiclesSection(config, escHtml, help) {
    var vehicles = config.vehicles || [];
    var html = '<fieldset><legend>Vehicles</legend>' +
      '<p style="color:var(--text-dim);font-size:0.8rem;margin:0 0 8px">' +
      'Car profiles for chargers shared by several cars. When a charging session identifies the car — ' +
      'the <b>RFID tag</b> that started it on OCPP 1.6, the car’s own <b>MAC / eMAID</b> on OCPP 2.0.1 — ' +
      'FTW switches the charger to that car’s battery capacity and charging policy for the session. ' +
      'A car matching no profile changes nothing. The identity a session presented shows in the ' +
      '<b>Vehicle</b> column above; paste it into Identifiers here.' +
      '</p>';

    vehicles.forEach(function (v, idx) {
      if (v.target_soc == null && v.target_soc_pct != null) {
        v.target_soc = v.target_soc_pct / 100;
      }
      delete v.target_soc_pct;
      var prefix = "vehicles." + idx;
      html +=
        '<fieldset class="device-card" data-vehicle-idx="' + idx + '">' +
        '<legend>Vehicle ' + (idx + 1) + ' <span class="dim">·</span> ' + escHtml(v.name || v.id || "(unnamed)") + '</legend>' +
        '<div class="field-row">' +
        '<div>' +
        '<label>ID ' + help("Stable identifier used in config and logs. Letters/digits/dashes.") + '</label>' +
        '<input type="text" data-path="' + prefix + '.id" value="' + escHtml(v.id || "") + '" placeholder="leaf">' +
        '</div>' +
        '<div>' +
        '<label>Name ' + help("Human label shown in the charger table and logs.") + '</label>' +
        '<input type="text" data-path="' + prefix + '.name" value="' + escHtml(v.name || "") + '" placeholder="Nissan Leaf">' +
        '</div>' +
        '</div>' +
        '<div class="field-row">' +
        '<div>' +
        '<label>Battery capacity (Wh) ' + help("This car’s usable capacity. Applied to the charger for the session so SoC estimation and planner sizing follow the car actually plugged in. 40000 = 40 kWh.") + '</label>' +
        '<input type="number" min="0" step="500" data-path="' + prefix + '.capacity_wh" value="' + (v.capacity_wh || 0) + '">' +
        '</div>' +
        '<div>' +
        '<label>Identifiers ' + help("Comma-separated identities that mean this car: RFID tag uid (1.6), MAC address or eMAID (2.0.1 / ISO 15118). Case-insensitive.") + '</label>' +
        '<input type="text" data-path="' + prefix + '.identifiers__str" value="' + escHtml((v.identifiers || []).join(", ")) + '" placeholder="04A2B3C4, aa:bb:cc:dd:ee:ff">' +
        '</div>' +
        '</div>' +
        '<div class="field-row">' +
        '<div>' +
        '<label><input type="checkbox" data-checkbox-path="' + prefix + '.surplus_only"' + (v.surplus_only ? ' checked' : '') + '> Charge from PV surplus only ' +
        help("When this car is identified, the charger goes PV-surplus-only: it never imports grid power for this car. Unchecked = grid charging allowed.") + '</label>' +
        '</div>' +
        '<div>' +
        // Core stores the target as 0–1; the owner types percent and Save
        // divides by 100 through data-unit-scale.
        '<label>Target charge (%) ' + help("Above 0, identifying this car sets a charge target, which hands the session to the planner: it fills toward the target in the cheapest tariff hours. 0 = no target.") + '</label>' +
        '<input type="number" min="0" max="100" step="any" data-unit-scale="0.01" data-path="' + prefix + '.target_soc" value="' + (Math.round((Number(v.target_soc) || 0) * 10000) / 100) + '">' +
        '</div>' +
        '</div>' +
        '<div style="margin-top:12px">' +
        '<button class="btn-remove" data-action="remove-vehicle" data-idx="' + idx + '">Remove vehicle</button>' +
        '</div>' +
        '</fieldset>';
    });

    html +=
      '<div class="field-row" style="margin-top:8px"><div>' +
      '<label>ID</label><input type="text" id="new-vehicle-id" placeholder="leaf">' +
      '</div><div style="align-self:end">' +
      '<button class="btn-add" id="new-vehicle-add">+ Add vehicle</button>' +
      '</div></div>' +
      '</fieldset>';
    return html;
  }

  function fmtStepsW(arr) {
    if (!Array.isArray(arr) || !arr.length) return "";
    return arr.map(function (n) { return String(Math.round(n)); }).join(", ");
  }

  function parseStepsW(s) {
    if (!s || !s.trim()) return [];
    var parts = s.split(/[,\s]+/).filter(Boolean);
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var n = parseFloat(parts[i]);
      if (!isFinite(n) || n < 0) continue;
      out.push(Math.round(n));
    }
    // 0 is implicit (always allowed). Dedup + sort.
    if (out.indexOf(0) < 0) out.unshift(0);
    out.sort(function (a, b) { return a - b; });
    var seen = {};
    return out.filter(function (n) {
      if (seen[n]) return false;
      seen[n] = true;
      return true;
    });
  }

  // The choices of a charger's Car select (loadpoints[].car): any car, each
  // of the box's cars by name, and visitors. A stored id no car has stays
  // selected as "Removed car", so the saved setting shows; until the cars
  // have loaded it is a "Saved car".
  function carChoices(value, cars) {
    value = value || "";
    var out = [{ value: "", label: "Any car" }];
    var known = value === "" || value === "visitors";
    (cars || []).forEach(function (car) {
      if (car.id === value) known = true;
      out.push({ value: car.id, label: car.name || car.id });
    });
    if (!known) out.push({ value: value, label: cars ? "Removed car" : "Saved car" });
    out.push({ value: "visitors", label: "Visitors" });
    out.forEach(function (o) { o.selected = o.value === value; });
    return out;
  }

  function fixedCharger(config, name) {
    var byName = config.fixed_chargers;
    return byName && Object.prototype.hasOwnProperty.call(byName, name) ? byName[name] : null;
  }

  function fixedSettings(f) {
    return { min_charge_w: f.step_w, max_charge_w: f.step_w,
      allowed_steps_w: [0, f.step_w], phase_mode: f.phases + 'p' };
  }

  // Keep the preview local. Never copy a config, a driver message, a name,
  // an id or a log line. Only Core's fixed explanations can appear here.
  function chargerSummary(lp, version, now) {
    var lines = [];
    var check = lp.charger_check;
    var age = now - lp.power_updated_at_ms;
    var fresh = lp.charger && lp.charger.available && Number.isFinite(lp.current_power_w) &&
      Number.isFinite(age) && age >= -5000 && age <= 90000 &&
      (!lp.control_feedback || lp.control_feedback.readings_fresh === true);
    if (check) lines.push(check.message, check.next);
    if (!fresh) lines.push('No fresh charging measurement. Check the device connection.');
    if (lp.manual && lp.manual.active && Number.isFinite(lp.manual.requested_w)) {
      lines.push('Manual request ' + Math.round(lp.manual.requested_w) + ' W');
    }
    lines.push(lp.commanded_known && Number.isFinite(lp.commanded_w)
      ? 'FTW command ' + Math.round(lp.commanded_w) + ' W' : 'No confirmed FTW command');
    if (fresh) lines.push('Measured ' + Math.round(lp.current_power_w) + ' W, ' + Math.max(0, Math.round(age / 1000)) + ' s ago');
    var build = version === 'dev' || /^v?\d+\.\d+\.\d+(?:-beta\.\d+)?$/.test(version) ? version : 'version unknown';
    lines.push('FTW ' + build + ' · ' + new Date(now).toISOString());
    return lines.join('\n');
  }

  function bindChargerCheck(ctx, button) {
    var lp = ctx.config.loadpoints[Number(button.dataset.checkCharger)];
    var area = button.parentElement;
    var status = area.querySelector('[role="status"]');
    var report = area.querySelector('textarea');
    var copy = area.querySelector('[data-copy-check]');
    button.addEventListener('click', async function () {
      button.disabled = true;
      report.hidden = copy.hidden = true;
      report.value = '';
      status.textContent = 'Checking the charger…';
      try {
        var response = await ctx.apiFetch('/api/loadpoints', { cache: 'no-store' });
        if (!response.ok) throw new Error();
        var data = await response.json();
        var live = (data.loadpoints || []).find(function (row) {
          return row.id === lp.id && row.driver_name === lp.driver_name;
        });
        if (!live) {
          status.textContent = 'No matching charger. Check the saved device in Settings > Chargers.';
          return;
        }
        var version = document.getElementById('version');
        report.value = chargerSummary(live, version ? version.textContent.trim() : '', Date.now());
        report.hidden = copy.hidden = false;
        report.style.height = 'auto';
        report.style.height = (report.scrollHeight + 4) + 'px';
        status.textContent = 'Local preview. Review before sharing.';
      } catch (_) {
        status.textContent = 'FTW could not check this charger. Check your connection and try again.';
      } finally {
        button.disabled = false;
      }
    });
    copy.addEventListener('click', async function () {
      try {
        await navigator.clipboard.writeText(report.value);
        status.textContent = 'Copied. Nothing was sent.';
      } catch (_) {
        report.focus();
        report.select();
        status.textContent = 'Copy the selected summary. Nothing was sent.';
      }
    });
  }

  // A charger that balances its own load starts where its lowest current fits.
  function balances(f) {
    return f.own_load_balancing === true && f.start_w > 0;
  }

  function fixedWait(f, watts) {
    if (balances(f)) return 'FTW starts it when ' + f.start_w + ' W fits under the main fuse, or the whole step while a peak import limit is set. The charger then sets its own current.';
    return f.site_max_w && watts === f.site_max_w
      ? 'This needs the full site limit on the charging phases. Other loads may keep the charger waiting.'
      : 'FTW waits until there is room on each charging phase.';
  }

  function fixedNote(config, lp, idx, escHtml) {
    var f = fixedCharger(config, lp.driver_name);
    if (!f) return '';
    if (f.problem) return '<p role="alert">' + escHtml(f.problem) + '</p>';
    var steps = lp.allowed_steps_w || [];
    var ready = lp.phase_mode === f.phases + 'p' && lp.min_charge_w === lp.max_charge_w &&
      lp.max_charge_w >= f.required_w && steps.includes(lp.max_charge_w) &&
      steps.every(function (w) { return !w || w === lp.max_charge_w; });
    var note = balances(f)
      ? 'Start and stop only. The charger balances its own load, up to ' + f.amps + ' A per phase on ' +
        f.phases + (f.phases === 1 ? ' phase' : ' phases') + '. '
      : 'Start and stop only. The charger needs ' + f.amps + ' A per phase on ' +
        f.phases + (f.phases === 1 ? ' phase' : ' phases') + '. ';
    if (ready && (!f.site_max_w || lp.min_charge_w <= f.site_max_w)) {
      return '<p>' + note + (balances(f) ? 'The plan counts on ' : 'FTW reserves ') + lp.max_charge_w + ' W. ' + fixedWait(f, lp.max_charge_w) + '</p>';
    }
    if (f.setup_problem) return '<p role="alert">' + escHtml(f.setup_problem) + '</p>';
    var issue = f.site_max_w && lp.max_charge_w > f.site_max_w
      ? 'The saved step exceeds the site limit of ' + f.site_max_w + ' W.'
      : 'Orders below ' + f.required_w + ' W stop it.';
    return '<p role="note">' + note + issue + ' Review the suggested setting below.</p>' +
      '<button class="btn-add" type="button" data-fixed-step="' + idx + '">Review ' + f.step_w + ' W step</button>';
  }

  function confirmFixed(btn, f, lp, save) {
    var before = lp ? 'Replace the current ' + (lp.min_charge_w || 0) + '–' + (lp.max_charge_w || 0) +
      ' W range and its steps for ' + lp.id + '? ' : 'Add this start/stop charger? ';
    var review = document.createElement('div');
    review.setAttribute('role', 'group');
    review.setAttribute('aria-label', 'Confirm charging step');
    var note = document.createElement('p');
    note.textContent = before + 'Check that the charger is set to ' + f.amps + ' A per phase on ' +
      f.phases + (f.phases === 1 ? ' phase. ' : ' phases. ') +
      'FTW can only stop it or request ' + f.step_w + ' W. ' + fixedWait(f, f.step_w) +
      ' Existing charge requests may start when there is room.';
    review.appendChild(note);
    function choice(label, action) {
      var button = document.createElement('button');
      button.type = 'button';
      button.className = 'btn-add';
      button.textContent = label;
      button.addEventListener('click', function () {
        review.remove();
        btn.hidden = false;
        btn.focus();
        if (action) action();
      });
      review.appendChild(button);
      return button;
    }
    choice(lp ? 'Apply ' + f.step_w + ' W step' : 'Add start/stop charger', save);
    var cancel = choice('Cancel');
    btn.hidden = true;
    btn.after(review);
    cancel.focus();
  }

  var chargerSaveQueue = Promise.resolve();
  var chargerSaveText = '';
  var chargerSaveFailed = false;
  // A retry or another edit in this modal must not drop a pending review.
  var reviewedLimits = new WeakMap();
  function persistChargers(ctx, reviewed) {
    if (reviewed && !reviewedLimits.has(ctx.config)) reviewedLimits.set(ctx.config, reviewed);
    var snapshot = JSON.parse(JSON.stringify(ctx.config.loadpoints || []));
    var expected = snapshot.map(function (lp) { return fixedCharger(ctx.config, lp.driver_name); });
    var etag;
    var button = document.getElementById('settings-save');
    var status = document.getElementById('settings-status');
    function feedback(text, kind) {
      chargerSaveText = text;
      chargerSaveFailed = kind === 'error';
      var inline = document.getElementById('charger-save-status');
      if (inline) inline.textContent = text;
      var retry = document.getElementById('charger-save-retry');
      if (retry) retry.hidden = !chargerSaveFailed;
      var added = document.getElementById('new-lp-status');
      if (added && /^Adding /.test(added.textContent) && kind) added.textContent = text;
      if (status) {
        status.textContent = text;
        status.className = 'settings-status' + (kind ? ' ' + kind : '');
        status.setAttribute('role', kind === 'error' ? 'alert' : 'status');
      }
    }
    if (button) button.disabled = true;
    feedback('Applying charger settings…');
    var operation = chargerSaveQueue.catch(function () {}).then(function () {
      // Read the current config so this save never commits another tab's draft.
      function request(opts) {
        var abort = new AbortController();
        var timeout = setTimeout(function () { abort.abort(); }, 30000);
        return ctx.apiFetch('/api/config', Object.assign({}, opts, { signal: abort.signal }))
          .then(function (r) {
            if (!opts && r.headers && r.headers.get) etag = r.headers.get('ETag');
            return r.json().then(function (body) {
              if (!r.ok) throw new Error(body.error || ('HTTP ' + r.status));
              return body;
            });
          })
          .catch(function (e) {
            if (abort.signal.aborted) throw new Error('FTW did not answer within 30 seconds');
            throw e;
          })
          .finally(function () { clearTimeout(timeout); });
      }
      return request().then(function (latest) {
        var baseline = reviewedLimits.get(ctx.config);
        if (baseline && JSON.stringify(latest.loadpoints || []) !== baseline) {
          throw new Error('The saved chargers changed. Reopen Settings and review the step again.');
        }
        snapshot.forEach(function (lp, i) {
          if (JSON.stringify(expected[i]) !== JSON.stringify(fixedCharger(latest, lp.driver_name))) {
            throw new Error('The charger settings changed. Reopen Settings and check the charging step.');
          }
        });
        latest.loadpoints = snapshot;
        var headers = { 'Content-Type': 'application/json' };
        if (etag) headers['If-Match'] = etag;
        return request({
          method: 'POST', headers: headers, body: JSON.stringify(latest),
        });
      });
    });
    chargerSaveQueue = operation;
    return operation.then(function (result) {
      if (reviewed) reviewedLimits.delete(ctx.config);
      if (chargerSaveQueue !== operation) return;
      if (result && Array.isArray(result.loadpoints)) {
        ctx.config.loadpoints = result.loadpoints;
        result.loadpoints.forEach(function (lp, idx) {
          var input = document.querySelector('[data-path="loadpoints.' + idx + '.allowed_steps_w__str"]');
          if (input) input.value = fmtStepsW(lp.allowed_steps_w);
        });
      }
      if (button) button.disabled = false;
      var message = result && result.restart_required
        ? 'Charger settings saved. FTW requires a restart to apply them.'
        : 'Charger settings saved. No Save button needed.';
      var warnings = result && Array.isArray(result.warnings) ? result.warnings : [];
      feedback(message + (warnings.length ? ' ' + warnings.join(' ') : ''), warnings.length ? 'warning' : 'success');
    }).catch(function (e) {
      if (chargerSaveQueue !== operation) return;
      if (button) button.disabled = false;
      feedback('Charger settings not confirmed: ' + e.message + '. Try again when ready.', 'error');
    });
  }

  S.tabs.loadpoints = {
    render: function (ctx) {
      var help = ctx.help, escHtml = ctx.escHtml, config = ctx.config;
      if (!config.loadpoints) config.loadpoints = [];
      var ocppIds = ocppChargerIds(S.ocppStatus);
      var drivers = evDriverNames(config, S.ocppStatus).filter(function (name) {
        return name !== S.chargerSetupPending;
      });

      var html =
        '<p style="color:var(--text-dim);font-size:0.8rem;margin:0 0 12px">' +
        'Choose the charger FTW will control, then check its power limit and your car’s battery size. ' +
        'Charger settings apply as you change them. Set when to charge from the car on Overview.' +
        '</p>';

      html += '<p id="charger-save-status" role="status" aria-live="polite">' + escHtml(chargerSaveText) + '</p>' +
        '<button type="button" id="charger-save-retry"' + (chargerSaveFailed ? '' : ' hidden') + '>Try again</button>';

      var ocppHtml = ocppSection(S.ocppStatus, (window.location && window.location.hostname) || "<ftw-host>", escHtml, config.vehicles, config, help);

      if (!drivers.length) {
        html +=
          '<section aria-label="Connect a charger" style="margin:12px 0">' +
          '<h3>Connect a charger</h3>' +
          '<p>Choose your charger and enter its connection details. Then check its power limit and your car’s battery size here.</p>' +
          '<button type="button" class="btn-add" id="connect-charger">Connect a charger</button>' +
          '<p style="color:var(--text-dim);font-size:0.8rem">If your charger connects directly using OCPP, open OCPP connection settings below.</p>' +
          '</section>';
      }

      html += '<div class="devices-list">';
      config.loadpoints.forEach(function (lp, idx) {
        var prefix = "loadpoints." + idx;
        var connection = chargerConnection(config, lp, S.ocppStatus);
        var stepsStr = fmtStepsW(lp.allowed_steps_w);
        var driverOpts = drivers.map(function (n) {
          var label = n + (ocppIds.indexOf(n) >= 0 ? " (OCPP)" : "") +
            (readOnlyNote(config, n) ? " (reads only)" : "");
          return '<option value="' + escHtml(n) + '"' +
            (n === lp.driver_name ? " selected" : "") + ">" + escHtml(label) + "</option>";
        }).join("");
        var readOnly = readOnlyNote(config, lp.driver_name);
        var fixed = fixedCharger(config, lp.driver_name);
        if (lp.driver_name && drivers.indexOf(lp.driver_name) < 0) {
          // Preserve the saved choice; a missing catalogue or offline OCPP
          // identity must never select a different physical charger.
          driverOpts = '<option value="' + escHtml(lp.driver_name) + '" selected>' +
            escHtml(lp.driver_name) + ' (' + (connection ? connection.label : 'saved connection') + ')</option>' + driverOpts;
        }

        html +=
          '<fieldset class="device-card" data-lp-idx="' + idx + '">' +
          '<legend>Charger ' + (idx + 1) + ' <span class="dim">·</span> ' + escHtml(lp.id || "(unnamed)") + '</legend>' +
          fixedNote(config, lp, idx, escHtml) +
          (connection ? '<p data-charger-connection-status="' + idx + '" role="' +
            (connection.kind !== 'unverified_ocpp' ? 'alert' : 'status') + '" style="color:var(--' +
            (connection.kind !== 'unverified_ocpp' ? 'amber' : 'text-dim') + ')">' + escHtml(connection.message) + '</p>' : '') +
          (readOnly ? '<p class="read-only-note" data-charger-read-only="' + idx + '" role="note">' +
            escHtml(window.FTWDriverControl.sentence(readOnly)) + '</p>' : '') +

          '<div class="field-row">' +
          '<div>' +
          '<label>Name ' + help("Name used to identify this charger.") + '</label>' +
          '<input type="text" data-path="' + prefix + '.id" value="' + escHtml(lp.id || "") + '" placeholder="garage">' +
          '</div>' +
          '<div>' +
          '<label>Charger ' + help("The charger FTW controls.") + '</label>' +
          '<select data-path="' + prefix + '.driver_name">' +
          '<option value="">— choose charger —</option>' +
          driverOpts +
          '</select>' +
          '</div>' +
          '</div>' +

          '<div class="field-row">' +
          '<div>' +
          '<label>Car ' + help("FTW names this car here when neither the charger nor the car says which car it is. Visitors: a car here charges as a visitor unless a tag or the car itself says otherwise.") + '</label>' +
          '<select data-path="' + prefix + '.car" data-lp-car="' + idx + '">' +
          carChoices(lp.car, S.chargerCars).map(function (o) {
            return '<option value="' + escHtml(o.value) + '"' + (o.selected ? ' selected' : '') + '>' + escHtml(o.label) + '</option>';
          }).join('') +
          '</select>' +
          '</div>' +
          '</div>' +

          '<div style="margin:8px 0 12px">' +
          '<button class="btn-add" type="button" data-check-charger="' + idx + '">Check charging</button>' +
          '<p role="status" aria-live="polite" style="color:var(--text-dim);margin:6px 0;font-size:0.85rem"></p>' +
          '<textarea readonly hidden rows="8" style="width:100%;box-sizing:border-box;padding:12px;margin:0 0 8px;' +
          'font:inherit;line-height:1.45;background:var(--surface);color:var(--text);border:1px solid var(--border);' +
          'border-radius:8px;resize:vertical" aria-label="Charging summary"></textarea>' +
          '<button class="btn-add" type="button" data-copy-check hidden>Copy summary</button>' +
          '</div>' +
          (fixed ? '<details><summary>Battery and power settings</summary>' : '') +
          '<div class="field-row">' +
          '<div>' +
          '<label>Min power (W) ' + help("Lowest sustained power the charger can deliver. IEC 61851 sets a 6 A floor → 1380 W (1φ) / 4140 W (3φ) at 230 V.") + '</label>' +
          '<input type="number" min="0" step="10" data-path="' + prefix + '.min_charge_w" value="' + (lp.min_charge_w || 0) + '">' +
          '</div>' +
          '<div>' +
          '<label>Max power (W) ' + help("Highest power the planner is allowed to request. Use the fuse limit, not the charger nameplate — leave headroom for household load.") + '</label>' +
          '<input type="number" min="0" step="10" data-path="' + prefix + '.max_charge_w" value="' + (lp.max_charge_w || 0) + '">' +
          '</div>' +
          '</div>' +

          '<div class="field-row">' +
          '<div>' +
          '<label>Vehicle capacity (Wh) ' + help("Usable battery capacity of ONE car — the one this charger usually serves. 75000 = 75 kWh. Used by MPC to size the energy needed to reach the target SoC; a wrong value costs planning accuracy, not safety. If several cars share the charger, add Vehicle profiles below — an identified car overrides this for its session; unidentified cars (visitors) charge under this value.") + '</label>' +
          '<input type="number" min="0" step="500" data-path="' + prefix + '.vehicle_capacity_wh" value="' + (lp.vehicle_capacity_wh || 0) + '">' +
          '</div>' +
          '<div>' +
          '<label>Phase mode ' + help('"3p" = always 3-phase, "1p" = always 1-phase, "auto" = controller picks per slot. Most EU installs are 3p.') + '</label>' +
          '<select data-path="' + prefix + '.phase_mode">' +
          ['3p', '1p', 'auto'].map(function (m) {
            return '<option value="' + m + '"' + (m === (lp.phase_mode || '3p') ? ' selected' : '') + '>' + m + '</option>';
          }).join('') +
          '</select>' +
          '</div>' +
          '</div>' +

          '<label>Allowed steps (W) ' + help("Discrete charging-power levels the charger can hold, comma-separated. The planner picks one per slot. Empty = use min/max as a binary on/off. CTEK 6–11 A 3φ: 4140, 4830, 5520, 6210, 6900, 7590.") + '</label>' +
          '<input type="text" data-path="' + prefix + '.allowed_steps_w__str" value="' + escHtml(stepsStr) + '" placeholder="4140, 4830, 5520, 6210, 6900, 7590">' +
          (fixed ? '</details>' : '') +

          '<div style="margin-top:12px">' +
          '<button class="btn-remove" data-action="remove-lp" data-idx="' + idx + '">Remove charger</button>' +
          '</div>' +
          '</fieldset>';
      });
      html += '</div>';

      if (drivers.length) html +=
        '<fieldset><legend>Add charger</legend>' +
        '<div class="field-row"><div>' +
        '<label for="new-lp-id">Name (optional)</label><input type="text" id="new-lp-id" placeholder="Uses the charger name">' +
        '</div><div>' +
        '<label for="new-lp-driver">Charger</label>' +
        '<select id="new-lp-driver">' +
        '<option value="">— choose charger —</option>' +
        drivers.map(function (n) {
          var label = n + (ocppIds.indexOf(n) >= 0 ? " (OCPP)" : "") +
            (readOnlyNote(config, n) ? " (reads only)" : "");
          return '<option value="' + escHtml(n) + '"' + (drivers.length === 1 ? ' selected' : '') + '>' + escHtml(label) + '</option>';
        }).join('') +
        '</select>' +
        '</div></div>' +
        '<button class="btn-add" id="new-lp-add" type="button">+ Add charger</button>' +
        '<p id="new-lp-status" role="status" aria-live="polite" style="margin:8px 0 0"></p>' +
        '</fieldset>';

      html += '<details><summary>OCPP connection settings</summary>' + ocppHtml +
        '<button type="button" class="btn-add" data-save-charger-extra="OCPP connection settings">Save OCPP connection settings</button><p role="status" data-extra-save-status></p></details>';
      html += '<details><summary>Cars that share a charger</summary>' + vehiclesSection(config, escHtml, help) +
        '<button type="button" class="btn-add" data-save-charger-extra="Car profiles">Save car profiles</button><p role="status" data-extra-save-status></p></details>';

      return html;
    },

    after: function (ctx) {
      var bodyEl = ctx.bodyEl, config = ctx.config;

      bodyEl.querySelectorAll('[data-check-charger]').forEach(function (button) {
        bindChargerCheck(ctx, button);
      });

      var connectCharger = document.getElementById('connect-charger');
      if (connectCharger) connectCharger.addEventListener('click', function () {
        S.chargerSetup = true;
        ctx.navigateTab('devices');
      });
      bodyEl.querySelectorAll('[data-save-charger-extra]').forEach(function (button) {
        button.addEventListener('click', function () {
          var status = button.parentElement.querySelector('[data-extra-save-status]');
          button.disabled = true;
          status.textContent = 'Saving ' + button.dataset.saveChargerExtra.toLowerCase() + '…';
          chargerSaveQueue.catch(function () {}).then(function () { return ctx.saveConfig(); }).then(function (result) {
            status.textContent = button.dataset.saveChargerExtra + (result && result.restart_required ? ' saved. Restart FTW to apply them.' : ' saved.');
          }).catch(function (error) {
            status.textContent = 'Not saved: ' + error.message + '. Try again.';
          }).finally(function () { button.disabled = false; });
        });
      });

      var configureOcpp = document.getElementById('configure-ocpp');
      if (configureOcpp) configureOcpp.addEventListener('click', function () {
        ctx.captureCurrentTab();
        config.ocpp = { enabled: true, port: 8887, username: 'ftw', path: '/' };
        ctx.renderTab('loadpoints');
        var button = bodyEl.querySelector('[data-checkbox-path="ocpp.enabled"]');
        if (button) button.closest('details').open = true;
      });

      // Redraw when an answer this tab asked for arrives. Skip it once the
      // user has left the tab. The Add charger form is absent until a
      // charger exists, so its absence must not skip the redraw. Keep what
      // was typed there and which sections were open.
      function refreshTab() {
        if (!document.getElementById('charger-save-status')) return;
        var idInput = document.getElementById('new-lp-id');
        var driverInput = document.getElementById('new-lp-driver');
        var name = idInput ? idInput.value : '';
        var driver = driverInput ? driverInput.value : '';
        var open = Array.prototype.map.call(bodyEl.querySelectorAll('details'), function (d) { return d.open; });
        ctx.captureCurrentTab();
        ctx.renderTab('loadpoints');
        var nextName = document.getElementById('new-lp-id');
        var nextDriver = document.getElementById('new-lp-driver');
        if (nextName) nextName.value = name;
        if (nextDriver && driver) nextDriver.value = driver;
        bodyEl.querySelectorAll('details').forEach(function (d, i) { if (open[i]) d.open = true; });
      }

      // Live OCPP view. Re-render only when the answer actually changed,
      // so the refetch on every tab open cannot loop.
      apiFetch('/api/ocpp/chargers')
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (data) {
          if (!data) return;
          var raw = JSON.stringify(data);
          if (raw === S._ocppStatusRaw) return;
          S._ocppStatusRaw = raw;
          S.ocppStatus = data;
          refreshTab();
        })
        .catch(function () { /* section keeps its last known state */ });

      // The box's cars, for each charger's Car select. Re-render only when
      // they changed, and only while this tab shows.
      apiFetch('/api/cars')
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (data) {
          if (!data) return;
          var cars = (data.cars || []).map(function (c) { return { id: c.id, name: c.name }; });
          var raw = JSON.stringify(cars);
          if (raw === S._chargerCarsRaw) return;
          S._chargerCarsRaw = raw;
          S.chargerCars = cars;
          if (!document.querySelector('select[data-lp-car]')) return;
          refreshTab();
        })
        .catch(function () { /* the selects keep the saved choice */ });

      // Ensure catalog is loaded so evDrivers() resolves capability tags.
      // The Devices tab also primes this; calling again is cheap because
      // the response is small and the browser caches it.
      if (!S.catalogByLua) {
        apiFetch('/api/drivers/catalog')
          .then(function (r) { return r.json(); })
          .then(function (data) {
            var byLua = {};
            (data.entries || []).forEach(function (e) {
              if (e.path) byLua[e.path] = e;
            });
            S.catalogByLua = byLua;
            // Re-render so driver dropdowns populate.
            refreshTab();
          })
          .catch(function () { /* leave dropdowns empty; user can still type */ });
      }

      function applyChargers(skipCapture, reviewed) {
        if (skipCapture !== true) ctx.captureCurrentTab();
        (config.loadpoints || []).forEach(function (lp) { delete lp.allowed_steps_w__str; });
        persistChargers(ctx, reviewed);
      }

      var retry = document.getElementById('charger-save-retry');
      if (retry) retry.addEventListener('click', applyChargers);

      bodyEl.querySelectorAll('[data-fixed-step]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          ctx.captureCurrentTab();
          var lp = config.loadpoints[Number(btn.dataset.fixedStep)];
          var f = lp && fixedCharger(config, lp.driver_name);
          if (!f || f.problem || f.setup_problem) return;
          var reviewed = JSON.stringify(config.loadpoints);
          confirmFixed(btn, f, lp, function () {
            if (config.loadpoints[Number(btn.dataset.fixedStep)] !== lp) {
              ctx.renderTab('loadpoints');
              return;
            }
            Object.assign(lp, fixedSettings(f));
            applyChargers(true, reviewed);
            ctx.renderTab('loadpoints');
          });
        });
      });

      // Remove handlers.
      bodyEl.querySelectorAll('[data-action="remove-lp"]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var idx = parseInt(btn.dataset.idx, 10);
          if (!isFinite(idx)) return;
          ctx.captureCurrentTab();
          config.loadpoints.splice(idx, 1);
          applyChargers(true);
          ctx.renderTab('loadpoints');
        });
      });

      // Add handler.
      var addBtn = document.getElementById('new-lp-add');
      if (addBtn) {
        addBtn.addEventListener('click', function () {
          var idEl = document.getElementById('new-lp-id');
          var drvEl = document.getElementById('new-lp-driver');
          var id = (idEl && idEl.value || '').trim();
          var drv = (drvEl && drvEl.value || '').trim();
          var message = document.getElementById('new-lp-status');
          if (!drv) {
            if (message) message.textContent = 'Choose a charger first. If it is missing, add it under Devices.';
            if (drvEl) drvEl.focus();
            return;
          }
          if (!id) id = drv;
          var bound = (config.loadpoints || []).some(function (lp) { return lp.driver_name === drv; });
          if (bound) {
            if (message) message.textContent = 'This charger is already in the list above.';
            return;
          }
          // Reject duplicates — the controller treats id as the join key.
          var exists = (config.loadpoints || []).some(function (lp) { return lp.id === id; });
          if (exists) {
            if (message) message.textContent = 'That name is already in use. Choose another name.';
            if (idEl) idEl.focus();
            return;
          }
          ctx.captureCurrentTab();
          config.loadpoints = config.loadpoints || [];
          var f = fixedCharger(config, drv);
          if (f && (f.problem || f.setup_problem)) {
            if (message) message.textContent = f.problem || f.setup_problem;
            return;
          }
          var reviewed = f && JSON.stringify(config.loadpoints);
          function add() {
            if (f && (drvEl.value.trim() !== drv || ((idEl && idEl.value || '').trim() || drv) !== id)) {
              if (message) message.textContent = 'The selection changed. Review the charger again.';
              return;
            }
            config.loadpoints.push(Object.assign({
              id: id,
              driver_name: drv,
              min_charge_w: 4140,
              max_charge_w: 11000,
              vehicle_capacity_wh: 60000,
              phase_mode: '3p',
              allowed_steps_w: [],
            }, f ? fixedSettings(f) : {}));
            applyChargers(true, reviewed);
            ctx.renderTab('loadpoints');
            var added = document.getElementById('new-lp-status');
            if (added) added.textContent = 'Adding ' + id + ' to FTW…' + (f ? '' : ' Check its power limit and battery size above.');
            var card = bodyEl.querySelector('[data-action="remove-lp"][data-idx="' + (config.loadpoints.length - 1) + '"]');
            if (card) card.closest('fieldset').scrollIntoView({ block: 'nearest' });
          }
          if (f) confirmFixed(addBtn, f, null, add);
          else add();
        });
      }

      // Vehicle profile handlers.
      bodyEl.querySelectorAll('[data-action="remove-vehicle"]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var idx = parseInt(btn.dataset.idx, 10);
          if (!isFinite(idx) || !config.vehicles) return;
          ctx.captureCurrentTab();
          config.vehicles.splice(idx, 1);
          ctx.renderTab('loadpoints');
        });
      });
      var addVehicleBtn = document.getElementById('new-vehicle-add');
      if (addVehicleBtn) {
        addVehicleBtn.addEventListener('click', function () {
          var idEl = document.getElementById('new-vehicle-id');
          var id = (idEl && idEl.value || '').trim();
          if (!id) { if (idEl) idEl.focus(); return; }
          var exists = (config.vehicles || []).some(function (v) { return v.id === id; });
          if (exists) {
            alert('A vehicle with id "' + id + '" already exists.');
            return;
          }
          ctx.captureCurrentTab();
          config.vehicles = config.vehicles || [];
          config.vehicles.push({
            id: id,
            name: '',
            capacity_wh: 60000,
            identifiers: [],
            surplus_only: false,
            target_soc: 0,
          });
          ctx.renderTab('loadpoints');
        });
      }
      // Same __str trick as allowed_steps_w below: the shell's generic
      // capture writes the literal string; rewrite it to the real array.
      bodyEl.querySelectorAll('input[data-path$=".identifiers__str"]').forEach(function (inp) {
        inp.addEventListener('change', function () {
          var idx = parseInt(inp.dataset.path.split('.')[1], 10);
          if (!isFinite(idx) || !config.vehicles || !config.vehicles[idx]) return;
          config.vehicles[idx].identifiers = parseIdentifiers(inp.value);
        });
        inp.addEventListener('blur', function () {
          inp.dispatchEvent(new Event('change'));
        });
      });

      // Translate the freeform "allowed steps" text input into the real
      // allowed_steps_w[] array on every change — the Settings shell's
      // generic capture pass writes the literal string into
      // `allowed_steps_w__str`, which isn't a real config field, so we
      // intercept and rewrite to the array.
      bodyEl.querySelectorAll('input[data-path$=".allowed_steps_w__str"]').forEach(function (inp) {
        inp.addEventListener('change', function () {
          var path = inp.dataset.path;
          var idx = parseInt(path.split('.')[1], 10);
          if (!isFinite(idx) || !config.loadpoints[idx]) return;
          config.loadpoints[idx].allowed_steps_w = parseStepsW(inp.value);
        });
        // Fire once on render so a fresh-typed value persists even if
        // the operator hits Save without leaving the field.
        inp.addEventListener('blur', function () {
          inp.dispatchEvent(new Event('change'));
        });
      });
      bodyEl.querySelectorAll('[data-path^="loadpoints."]').forEach(function (input) {
        input.addEventListener('change', function () {
          applyChargers();
          var lp = config.loadpoints[Number(input.dataset.path.split('.')[1])];
          if (/\.driver_name$/.test(input.dataset.path) || (lp && fixedCharger(config, lp.driver_name))) ctx.renderTab('loadpoints');
        });
      });
    },

    // Pure helpers exposed for node tests.
    _pure: {
      chargerSummary: chargerSummary,
      carChoices: carChoices,
      evDriverNames: evDriverNames,
      ocppChargerIds: ocppChargerIds,
      ocppStateLabel: ocppStateLabel,
      ocppSection: ocppSection,
      ocppServerForm: ocppServerForm,
      steerLabel: steerLabel,
      vehiclesSection: vehiclesSection,
      vehicleForIdentifier: vehicleForIdentifier,
      parseIdentifiers: parseIdentifiers,
    },
  };
})();
