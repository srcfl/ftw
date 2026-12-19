// Settings → System tab: read-only host OS resources (CPU, memory,
// disk, network IPs). CPU + memory poll every 5 s; network IPs and
// hostname/uptime come along for free in the same response.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  function apiFetch(path, opts) {
    return fetch(path, opts);
  }

  function fmtBytes(n) {
    if (!Number.isFinite(n) || n <= 0) return "—";
    var units = ["B", "KB", "MB", "GB", "TB"];
    var i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return n.toFixed(n < 10 && i > 0 ? 1 : 0) + " " + units[i];
  }

  function fmtUptime(s) {
    if (!Number.isFinite(s) || s <= 0) return "—";
    var d = Math.floor(s / 86400); s -= d * 86400;
    var h = Math.floor(s / 3600);  s -= h * 3600;
    var m = Math.floor(s / 60);
    if (d > 0) return d + "d " + h + "h";
    if (h > 0) return h + "h " + m + "m";
    return m + "m";
  }

  function optimizerStatus(optimizer) {
    optimizer = optimizer || {};
    var runtime = optimizer.runtime || {};
    var solver = optimizer.active_solver || {};
    var degraded = optimizer.degraded === true || optimizer.healthy === false || solver.fallback === true;
    if (!optimizer.configured) {
      return { label: "Core planner", degraded: false, warning: "", lastPlanAtMs: 0 };
    }
    var runtimeLabel = (optimizer.bundled_with_core ? "Energyplan " : "") + (runtime.version || "unknown") + " · " + (runtime.transport || "unknown");
    if (optimizer.role === "shadow") runtimeLabel += " · shadow";
    var solverLabel = [solver.engine, solver.backend].filter(Boolean).join(" / ");
    var reason = optimizer.fallback_reason || solver.fallback_reason || optimizer.health_error || optimizer.error || "";
    var warning = "";
    // Only the fallback flag means a failure: under the default engine the
    // sidecar is attached as a shadow and Core plans on purpose.
    if (solver.fallback) {
      warning = "Planner fallback active" + (solverLabel ? " — " + solverLabel : "") + (reason ? ". " + reason : "");
    } else if (degraded) {
      warning = "Optimizer unavailable" + (reason ? " — " + reason : "");
    }
    return {
      label: runtimeLabel + (degraded ? " · degraded" : ""),
      degraded: degraded,
      warning: warning,
      lastPlanAtMs: Number(optimizer.last_plan_at_ms) || 0,
    };
  }

  // In a single-image bundle (the Home Assistant add-on) Core and the
  // Optimizer ship and update together under one bundled FTW release, and
  // the host platform owns update and rollback. Showing per-container
  // versions and update buttons there would only mislead.
  function bundleDisplay(d) {
    d = d || {};
    var bundle = d.bundle || {};
    // Deliberately literal: /api/components' Bundle is generic over Kind, but
    // the collapsed row is not — a new bundle kind needs its own branch here,
    // and falls back to the per-component view until it gets one.
    if (bundle.kind !== "home_assistant_addon") return null;
    var ftwVersion = (d.core || {}).version || "dev";
    return {
      ftwVersion: ftwVersion,
      bundleVersion: bundle.version || "",
      note: "FTW " + ftwVersion + " is bundled with the Home Assistant add-on" +
        (bundle.version ? " " + bundle.version : "") +
        ". Home Assistant manages updates and rollback.",
    };
  }

  var FIX_RESULTS = {
    kept: "the owner kept it",
    reverted: "the owner reverted it",
    window_ended: "its trial window ended",
    stopped: "it stopped before its window ended",
    not_started: "it did not start",
    fell_back: "it kept stopping, so the release before it returned",
    replaced: "an update or a rollback replaced it",
  };

  var FIX_TAG = /^v[0-9]+\.[0-9]+\.[0-9]+(-beta\.[0-9]+)?-fix\.[0-9a-z]{6,32}$/;
  var FIX_RELEASES = "https://github.com/srcfl/ftw-candidates/releases/tag/";

  // fixDetails is what a fix changes, from its record: the id, the files,
  // the patch's SHA-256 and where the patch and build log are public.
  function fixDetails(fix) {
    var files = Array.isArray(fix.files) ? fix.files.filter(function (f) { return typeof f === "string"; }) : [];
    return {
      id: typeof fix.id === "string" ? fix.id : "",
      files: files,
      patch: typeof fix.patch_sha256 === "string" ? fix.patch_sha256 : "",
      url: FIX_TAG.test(fix.tag) ? FIX_RELEASES + fix.tag : "",
    };
  }

  // fixNotice says what Settings shows about a Core fix: a trial that runs,
  // a kept fix, or how the last one ended in the past day. null shows nothing.
  function fixNotice(view, nowMs) {
    var fix = view && view.fix;
    var runsFix = !!view && FIX_TAG.test(view.running || "");
    if (!fix || !fix.tag) {
      fix = null;
    }
    var running = !!fix && view.running === fix.tag;
    if (running && fix.state === "running") {
      var until = fix.until ? new Date(fix.until) : null;
      var when = until ? until.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "the end of its window";
      return {
        tag: fix.tag,
        text: "A fix trial runs: " + fix.tag + ". " + fix.base + " returns at " + when + " unless you keep the fix. " +
          "It runs with Core's full rights. Read what it changes before you keep it.",
        keep: true,
        keepReady: !!fix.ready_at,
        revert: "Revert now",
        details: fixDetails(fix),
      };
    }
    if (running && fix.state === "kept") {
      return { tag: fix.tag, text: "Core runs a kept fix: " + fix.tag + ", built from " + fix.base + ".", keep: false,
        revert: "Revert to " + fix.base, details: fixDetails(fix) };
    }
    if (runsFix && !running) {
      // A kept fix that runs again after a rollback, or whose record a
      // newer fix replaced.
      var previous = view.slots && view.slots.previous;
      return { tag: view.running, text: "Core runs a kept fix: " + view.running + ", built from " + view.release + ".", keep: false,
        revert: previous ? "Revert to " + previous : "", details: fixDetails({ tag: view.running }) };
    }
    var ended = fix && fix.ended_at ? Date.parse(fix.ended_at) : NaN;
    if (fix && fix.state === "ended" && ended && nowMs - ended < 24 * 3600 * 1000) {
      return { tag: fix.tag, text: "The fix " + fix.tag + " ended: " + (FIX_RESULTS[fix.result] || fix.result || "unknown") + ".", keep: false, revert: "" };
    }
    return null;
  }

  // fixDetailsHtml shows fixDetails. esc escapes every value.
  function fixDetailsHtml(details, esc) {
    if (!details) return "";
    var rows = [];
    if (details.id) rows.push('<div class="sys-row"><span class="sys-label">Fix id</span><span>' + esc(details.id) + '</span></div>');
    if (details.files.length) {
      rows.push('<div class="sys-row"><span class="sys-label">Changes ' + details.files.length +
        (details.files.length === 1 ? " file" : " files") + '</span><span>' +
        details.files.map(function (f) { return '<code>' + esc(f) + '</code>'; }).join("<br>") + '</span></div>');
    }
    if (details.patch) rows.push('<div class="sys-row"><span class="sys-label">Patch SHA-256</span><span><code>' + esc(details.patch) + '</code></span></div>');
    if (details.url) {
      rows.push('<div class="sys-row"><span class="sys-label">Patch and build log</span><span><a href="' + esc(details.url) +
        '" target="_blank" rel="noopener noreferrer">' + esc(details.url) + '</a></span></div>');
    }
    return rows.length ? '<div class="sys-fix-details">' + rows.join("") + '</div>' : "";
  }

  var BACKUP_PHASES = {
    waiting_for_maintenance: "waiting for the history",
    checking_sources: "checking the files",
    copying_database: "copying the database",
    compressing_database: "compressing the database",
    packing_archive: "packing",
    verifying_archive: "checking the finished backup",
    syncing_backup: "writing to the disk",
  };

  // backupView says what Settings shows about full backups, from GET
  // /api/backups: what there is, what is wrong, and which file to download.
  function backupView(list) {
    list = list || {};
    var schedule = list.schedule || {};
    var progress = list.progress || {};
    var latest = (Array.isArray(list.backups) ? list.backups : [])[0];
    function day(ms) {
      return new Date(ms).toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
    }
    var lines = [];
    var running = !!progress.phase && progress.phase !== "complete" && progress.phase !== "failed";
    if (running) {
      var share = progress.total_bytes > 0
        ? " " + Math.floor(100 * progress.completed_bytes / progress.total_bytes) + " %" : "";
      lines.push("Making a backup: " + (BACKUP_PHASES[progress.phase] || String(progress.phase).replace(/_/g, " ")) + share + ".");
    }
    if (latest) {
      lines.push("Latest: " + day(Date.parse(latest.created_at)) + ", " + fmtBytes(latest.size_bytes) +
        (list.on_device ? ", on FTW's own disk." : ", on another disk."));
    } else {
      // The disk that holds the backups may be out.
      lines.push(schedule.last_ms > 0 ? "Latest: " + day(schedule.last_ms) + "." : "No backup yet.");
    }
    if (schedule.state === "scheduled" && schedule.next_ms > 0) lines.push("Next: " + day(schedule.next_ms) + ".");
    if (schedule.state === "off") lines.push("FTW makes none by itself.");
    return {
      text: lines.join(" "),
      alert: (schedule.state === "overdue" ? "No new backup for too long. " : "") + (schedule.detail || ""),
      running: running,
      download: latest && latest.download_url ? latest.download_url : "",
    };
  }

  function bar(percent) {
    var p = Math.max(0, Math.min(100, Number(percent) || 0));
    return '<div class="sys-bar"><div class="sys-bar-fill" style="width:' + p.toFixed(1) + '%"></div></div>';
  }

  S.tabs.system = {
    render: function (ctx) {
      return '' +
        '<style>' +
        '  .sys-grid { display: grid; gap: 12px; }' +
        '  .sys-row { display: grid; grid-template-columns: 110px 1fr 80px; gap: 10px; align-items: center; }' +
        '  .sys-row .sys-label { color: var(--text-dim); font-family: var(--mono, monospace); font-size: 0.85rem; }' +
        '  .sys-row .sys-value { font-family: var(--mono, monospace); font-variant-numeric: tabular-nums; text-align: right; }' +
        '  .sys-bar { width: 100%; height: 10px; border-radius: 5px; background: var(--line, rgba(255,255,255,0.08)); overflow: hidden; }' +
        '  .sys-bar-fill { height: 100%; background: var(--accent-e, #f5b942); transition: width 250ms ease-out; }' +
        '  .sys-meta { color: var(--text-dim); font-size: 0.8rem; margin-top: -4px; }' +
        '  .sys-alert { grid-column: 1 / -1; padding: 9px 11px; border: 1px solid #f59e0b; border-radius: 6px; background: rgba(245,158,11,0.12); color: var(--text, #e8e8e8); font-size: 0.82rem; line-height: 1.4; overflow-wrap: anywhere; }' +
        '  .sys-fix-details { display: grid; gap: 6px; margin: 8px 0; }' +
        '  .sys-fix-details .sys-row { grid-template-columns: 110px 1fr; align-items: start; }' +
        '  .sys-fix-details code, .sys-fix-details a { font-size: 0.8rem; overflow-wrap: anywhere; }' +
        '  .sys-fix-details a { color: var(--accent-e, #f5b942); }' +
        '  .sys-net { font-family: var(--mono, monospace); font-size: 0.85rem; }' +
        '  .sys-net-iface { color: var(--text-dim); margin-right: 8px; }' +
		'  .sys-fleet-preview { grid-column: 1 / -1; max-height: 260px; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font: 0.75rem/1.45 var(--mono, monospace); background: var(--line, rgba(255,255,255,0.06)); border-radius: 6px; padding: 10px; }' +
		'  .sys-help-actions { display:flex; gap:8px; flex-wrap:wrap; align-items:center; }' +
		'  #sys-restart { min-height: 44px; }' +
		'  #sys-restart-status:empty { display: none; }' +
		'  .sys-help-secondary { margin:10px 0 0; color:var(--text-dim); font-size:0.8rem; }' +
		'  .sys-help-secondary a { color:var(--accent-e, #f5b942); }' +
        '</style>' +
        '<fieldset>' +
        '<legend>Savings</legend>' +
        '<label class="checkbox-row"><input type="checkbox" id="savings-compare-self"> Compare with a plain self-use battery</label>' +
        '<p class="sys-help-secondary">The card compares with no solar and no battery. Tick this to compare with a battery that only stores surplus solar and covers the house. It changes at once.</p>' +
        '</fieldset>' +
        (window.FTWHomeAssistant ?
          '<fieldset><legend>Home Assistant access</legend><p>Home Assistant manages access to FTW. No separate FTW password is needed.</p></fieldset>' :
        '<fieldset>' +
        '<legend>House password</legend>' +
        '<p class="sys-meta" id="sys-lan-auth-status">…</p>' +
        '<label for="sys-lan-auth-password">New password</label>' +
        '<input type="password" id="sys-lan-auth-password" autocomplete="new-password">' +
        '<label for="sys-lan-auth-confirm">Type it again</label>' +
        '<input type="password" id="sys-lan-auth-confirm" autocomplete="new-password">' +
        '<div class="sys-help-actions" style="margin-top:10px">' +
        '  <button class="btn-add" type="button" id="sys-lan-auth-enable">Turn on</button>' +
        '  <button class="btn-add" type="button" id="sys-lan-auth-disable">Turn off</button>' +
        '</div>' +
        '<p class="sys-help-secondary" id="sys-lan-auth-msg"></p>' +
        '<p class="sys-help-secondary">Other devices on your network need this password before they change settings or let an assistant in. Live numbers stay visible without it. <a href="https://github.com/srcfl/ftw/blob/master/docs/operations.md#house-password" target="_blank" rel="noopener">Forgot it, and details for experts</a></p>' +
        '</fieldset>') +
        (window.FTWHomeAssistant ?
          '<fieldset><legend>Backup</legend><p>Home Assistant backs FTW up with its own backups.</p></fieldset>' :
        '<fieldset>' +
        '<legend>Backup</legend>' +
        '<p class="sys-meta" id="sys-backup-text" role="status">…</p>' +
        '<div class="sys-alert" id="sys-backup-alert" hidden></div>' +
        '<div class="sys-help-actions" style="margin-top:10px">' +
        '  <button class="btn-add" type="button" id="sys-backup-now">Back up now</button>' +
        '  <a class="btn-add" id="sys-backup-download" hidden>Download the latest</a>' +
        '</div>' +
        '<p class="sys-help-secondary" id="sys-backup-msg" role="status"></p>' +
        ctx.field("Directory on another disk", "state.backup_dir", "text", "",
          "FTW makes full backups here by itself and keeps the four newest. It must be on another disk than FTW's own, such as a USB disk or a network share.") +
        ctx.field("Days between backups", "state.backup_every_days", "number", 7, "0 turns them off.") +
        '<p class="sys-help-secondary">A backup holds passwords and your history. Keep it private. <a href="https://github.com/srcfl/ftw/blob/master/docs/backup-and-restore.md#let-ftw-back-up-by-itself" target="_blank" rel="noopener">Connect a USB disk</a></p>' +
        '</fieldset>') +
        '<fieldset>' +
        '<legend>Cases sent to FTW</legend>' +
        '<p>Your assistant can send a fix it tested with you, or a report when there is no fix yet. FTW opens a public GitHub issue for each. It sends nothing until you say yes.</p>' +
        '<a class="btn-add" href="/community-report.html">Review and withdraw</a>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Host</legend>' +
        '<div class="sys-grid">' +
        '  <div class="sys-row">' +
        '    <span class="sys-label">Hostname</span>' +
        '    <span class="sys-value" id="sys-hostname" style="text-align:left">—</span>' +
        '    <span></span>' +
        '  </div>' +
        '  <div class="sys-row">' +
        '    <span class="sys-label">Uptime</span>' +
        '    <span class="sys-value" id="sys-uptime" style="text-align:left">—</span>' +
        '    <span></span>' +
        '  </div>' +
        '</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>CPU &amp; memory <span class="sys-meta">(updates every 5 s)</span></legend>' +
        '<div class="sys-grid">' +
        '  <div class="sys-row">' +
        '    <span class="sys-label">CPU</span>' +
        '    <span id="sys-cpu-bar">' + bar(0) + '</span>' +
        '    <span class="sys-value" id="sys-cpu-pct">—</span>' +
        '  </div>' +
        '  <div class="sys-meta" id="sys-cpu-cores" style="grid-column: 1 / -1; margin-left: 110px">—</div>' +
        '  <div class="sys-row">' +
        '    <span class="sys-label">Memory</span>' +
        '    <span id="sys-mem-bar">' + bar(0) + '</span>' +
        '    <span class="sys-value" id="sys-mem-pct">—</span>' +
        '  </div>' +
        '  <div class="sys-meta" id="sys-mem-detail" style="grid-column: 1 / -1; margin-left: 110px">—</div>' +
        '</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Disk</legend>' +
        '<div class="sys-grid">' +
        '  <div class="sys-row">' +
        '    <span class="sys-label" id="sys-disk-path">/</span>' +
        '    <span id="sys-disk-bar">' + bar(0) + '</span>' +
        '    <span class="sys-value" id="sys-disk-pct">—</span>' +
        '  </div>' +
        '  <div class="sys-meta" id="sys-disk-detail" style="grid-column: 1 / -1; margin-left: 110px">—</div>' +
        '</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Network</legend>' +
        '<label style="display:inline-flex;align-items:center;gap:6px;font-size:0.85rem;margin-bottom:8px">' +
        '  <input type="checkbox" id="sys-net-show-v6"> Show IPv6' +
        '</label>' +
        '<div class="sys-net" id="sys-network">—</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Components</legend>' +
        '<div id="sys-fix" hidden></div>' +
        '<div class="sys-grid" id="sys-components">Loading component status…</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Restart</legend>' +
        '<p class="sys-meta">Restarts FTW on this box. Readings pause for a few seconds, then this page comes back on its own.</p>' +
        '<div class="sys-help-actions">' +
        '  <button type="button" class="btn-add" id="sys-restart">Restart FTW</button>' +
        '</div>' +
        '<p class="sys-meta" id="sys-restart-status" role="status"></p>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Setup wizard</legend>' +
        '<p class="sys-meta">Runs the guided setup again. Saving it replaces the current settings.</p>' +
        '<div class="sys-help-actions">' +
        '  <a class="btn-add" href="/setup">Run setup wizard</a>' +
        '</div>' +
        '</fieldset>' +
        '<fieldset>' +
        '<legend>Help</legend>' +
        '<div class="sys-help-actions">' +
        '  <a class="btn-add" href="https://github.com/srcfl/ftw/issues/new?template=bug_report.yml" target="_blank" rel="noopener">Report FTW bug</a>' +
        '  <a class="btn-add" href="https://github.com/srcfl/ftw/issues/new?template=feature_request.yml" target="_blank" rel="noopener">Request FTW feature</a>' +
        '</div>' +
        '<p class="sys-help-secondary">GitHub tracks bugs and features. For help, ask your AI assistant first, then <a href="https://ftw.energy/discord" target="_blank" rel="noopener">the community on Discord</a>.</p>' +
        '</fieldset>';
    },

    after: function (ctx) {
      var restartBtn = document.getElementById("sys-restart");
      if (restartBtn) restartBtn.onclick = function () {
        var status = document.getElementById("sys-restart-status");
        restartBtn.disabled = true;
        var done = S.restartNow ? S.restartNow(status) : Promise.reject(new Error("Restart is not available."));
        Promise.resolve(done).catch(function () {
          restartBtn.disabled = false;
        });
      };
      var savingsCompare = document.getElementById("savings-compare-self");
      if (savingsCompare) {
        var savedBaseline = "none";
        try { savedBaseline = localStorage.getItem("ftw.savings.baseline") || "none"; } catch (e) {}
        savingsCompare.checked = savedBaseline === "self";
        savingsCompare.addEventListener("change", function () {
          var baseline = savingsCompare.checked ? "self" : "none";
          try { localStorage.setItem("ftw.savings.baseline", baseline); } catch (e) {}
          window.dispatchEvent(new CustomEvent("ftw-savings-baseline", { detail: { baseline: baseline } }));
        });
      }
      var escHtml = ctx.escHtml;
      function setBar(id, pct) {
        var el = document.getElementById(id);
        if (el) el.innerHTML = bar(pct);
      }
      function setText(id, txt) {
        var el = document.getElementById(id);
        if (el) el.textContent = txt;
      }

      // IPv4 detection — anything containing ":" is IPv6 (covers fe80::,
      // ::1, full ::ffff: forms). Cheaper and more reliable than parsing.
      function isV4(ip) { return ip.indexOf(":") < 0; }

      var lastNetwork = [];
      function renderNetwork() {
        var netEl = document.getElementById("sys-network");
        if (!netEl) return;
        var showV6 = !!(document.getElementById("sys-net-show-v6") || {}).checked;
        var filtered = lastNetwork.map(function (n) {
          var ips = (n.ips || []).filter(function (ip) { return showV6 || isV4(ip); });
          return { iface: n.iface, ips: ips };
        }).filter(function (n) { return n.ips.length > 0; });
        if (!filtered.length) {
          netEl.textContent = showV6
            ? "no non-loopback interfaces"
            : "no IPv4 addresses (toggle Show IPv6 to see IPv6-only interfaces)";
          return;
        }
        netEl.innerHTML = filtered.map(function (n) {
          return '<div><span class="sys-net-iface">' + escHtml(n.iface) + '</span>' + escHtml(n.ips.join(", ")) + '</div>';
        }).join("");
      }

      var v6cb = document.getElementById("sys-net-show-v6");
      if (v6cb) v6cb.addEventListener("change", renderNetwork);

      function refresh() {
        apiFetch("/api/system/info").then(function (r) { return r.json(); }).then(function (d) {
          setText("sys-hostname", d.hostname || "—");
          setText("sys-uptime", fmtUptime(d.uptime_s));

          var cpu = d.cpu || {};
          setBar("sys-cpu-bar", cpu.percent);
          setText("sys-cpu-pct", Number.isFinite(cpu.percent) ? cpu.percent.toFixed(1) + " %" : "—");
          setText("sys-cpu-cores", (cpu.cores || "?") + " cores");

          var mem = d.memory || {};
          setBar("sys-mem-bar", mem.percent);
          setText("sys-mem-pct", Number.isFinite(mem.percent) ? mem.percent.toFixed(1) + " %" : "—");
          setText("sys-mem-detail", fmtBytes(mem.used_bytes) + " used of " + fmtBytes(mem.total_bytes));

          var disk = d.disk || {};
          setText("sys-disk-path", disk.path || "/");
          setBar("sys-disk-bar", disk.percent);
          setText("sys-disk-pct", Number.isFinite(disk.percent) ? disk.percent.toFixed(1) + " %" : "—");
          setText("sys-disk-detail", fmtBytes(disk.used_bytes) + " used of " + fmtBytes(disk.total_bytes));

          lastNetwork = Array.isArray(d.network) ? d.network : [];
          renderNetwork();
        }).catch(function () {
          setText("sys-cpu-pct", "?");
          setText("sys-mem-pct", "?");
        });
      }

      function refreshComponents() {
        apiFetch("/api/components").then(function (r) { return r.json(); }).then(function (d) {
          var el = document.getElementById("sys-components");
          if (!el) return;
          var core = d.core || {};
          var optimizer = d.optimizer || {};
          var optimizerState = optimizerStatus(optimizer);
          var drivers = d.drivers || {};
          var release = (d.updates || {}).release || {};
          var updateStatus = (d.updates || {}).status || {};
          var previousImages = updateStatus.previous_images || {};
          var active = Array.isArray(drivers.active) ? drivers.active.length : 0;
          var planTime = optimizerState.lastPlanAtMs
            ? " Last plan: " + new Date(optimizerState.lastPlanAtMs).toLocaleString() + "."
            : "";
          var bundled = bundleDisplay(d);
          var warningHTML = optimizerState.warning
            ? '<div class="sys-alert" role="alert"><strong>' + escHtml(optimizerState.warning) + '</strong>' + escHtml(planTime) + '</div>'
            : '';
          var driversHTML =
            '<div class="sys-row"><span class="sys-label">Drivers</span><span>host API ' +
              escHtml(drivers.driver_host_api || drivers.host_api || 1) + ' · ' + active +
              ' managed</span><span class="sys-value">versions under Devices</span></div>';
          if (bundled) {
            el.innerHTML =
              '<div class="sys-row"><span class="sys-label">FTW</span><span>' + escHtml(bundled.ftwVersion) +
                '</span><span class="sys-value">bundled</span></div>' +
              warningHTML +
              driversHTML +
              '<div class="sys-meta" style="grid-column:1/-1">' + escHtml(bundled.note) + '</div>';
          } else {
            el.innerHTML =
              '<div class="sys-row"><span class="sys-label">Core</span><span>' + escHtml(core.version || "dev") +
                ' · ' + escHtml(release.channel || "native") + '</span><span class="sys-value">safety</span></div>' +
              warningHTML +
              driversHTML;
          }
        }).catch(function () {
          setText("sys-components", "Component status unavailable");
        });
      }

      function refreshFix() {
        apiFetch("/api/version/fix").then(function (r) { return r.json(); }).then(function (view) {
          var el = document.getElementById("sys-fix");
          if (!el) return;
          var notice = fixNotice(view, Date.now());
          if (!notice) {
            el.hidden = true;
            el.innerHTML = "";
            return;
          }
          el.hidden = false;
          el.innerHTML =
            '<div class="sys-alert" role="status">' + escHtml(notice.text) + '</div>' +
            fixDetailsHtml(notice.details, escHtml) +
            '<div class="sys-help-actions">' +
            (notice.keep ? '<button type="button" class="btn-add" id="sys-fix-keep"' + (notice.keepReady ? "" : " disabled") + '>' +
              (notice.keepReady ? "Keep this fix" : "Keep (after the first control cycle)") + '</button>' : "") +
            (notice.revert ? '<button type="button" class="btn-add" id="sys-fix-revert">' + escHtml(notice.revert) + '</button>' : "") +
            '</div><p class="sys-meta" id="sys-fix-msg"></p>';
          function act(path, body, done) {
            var msg = document.getElementById("sys-fix-msg");
            apiFetch(path, {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify(body || {}),
            }).then(function (r) {
              return r.json().catch(function () { return {}; }).then(function (reply) {
                if (!r.ok) throw new Error(reply.error || "The box refused.");
                if (msg) msg.textContent = done;
                refreshFix();
              });
            }).catch(function (err) {
              if (msg) msg.textContent = err.message || "The box did not answer. Try again in a moment.";
            });
          }
          var keepBtn = document.getElementById("sys-fix-keep");
          if (keepBtn) keepBtn.onclick = function () {
            keepBtn.disabled = true;
            act("/api/version/fix/keep", { tag: notice.tag }, "Kept. Updates replace it as usual.");
          };
          var revertBtn = document.getElementById("sys-fix-revert");
          if (revertBtn) revertBtn.onclick = function () {
            revertBtn.disabled = true;
            act("/api/version/fix/revert", null, "Core restarts into the release before the fix.");
          };
        }).catch(function () {});
      }

      function refreshBackup() {
        var text = document.getElementById("sys-backup-text");
        if (!text) return Promise.resolve();
        return apiFetch("/api/backups").then(function (r) {
          if (!r.ok) throw new Error("backups " + r.status);
          return r.json();
        }).then(function (list) {
          var view = backupView(list);
          text.textContent = view.text;
          var alert = document.getElementById("sys-backup-alert");
          if (alert) {
            alert.hidden = !view.alert;
            alert.textContent = view.alert;
          }
          var now = document.getElementById("sys-backup-now");
          if (now) now.disabled = view.running;
          var link = document.getElementById("sys-backup-download");
          if (link) {
            link.hidden = !view.download;
            if (view.download) link.href = view.download;
          }
        }).catch(function () {
          text.textContent = "Backup status unavailable.";
        });
      }

      var backupNow = document.getElementById("sys-backup-now");
      if (backupNow) backupNow.onclick = function () {
        var msg = document.getElementById("sys-backup-msg");
        backupNow.disabled = true;
        msg.textContent = "FTW keeps running. This takes minutes, or longer with a long history.";
        // Core answers when the archive is checked, so the list tells how far
        // it has come meanwhile.
        var poll = setInterval(refreshBackup, 3000);
        apiFetch("/api/backups", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: "{}",
        }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (reply) {
            if (!r.ok) throw new Error(reply.error || "The box refused.");
            msg.textContent = reply.warning || "Backup made and checked.";
          });
        }).catch(function (err) {
          msg.textContent = "No backup was made: " + (err.message || "the box did not answer.");
        }).then(function () {
          clearInterval(poll);
          backupNow.disabled = false;
          return refreshBackup();
        });
      };

      function setLanMsg(txt) {
        var el = document.getElementById("sys-lan-auth-msg");
        if (el) el.textContent = txt || "";
      }

      function lanStatusText(d) {
        if (!d || typeof d !== "object") return "Status unavailable";
        if (d.lan_auth && d.configured) return "On. Other devices sign in with it.";
        if (d.lan_auth && !d.configured) return "On, but no password is stored. Choose one below.";
        return "Off. Any device on your Wi-Fi can change settings. Choose a password to stop that.";
      }

      // The box's refusal, in the owner's words. The box may say how to
      // sign in itself, as it does in Access.
      function lanFailureText(status, body) {
        var said = String((body && body.error) || "");
        if (status === 401 && !/^Sign in first/.test(said)) return "Sign in with the current house password first.";
        return said || "The box did not answer. Try again in a moment.";
      }

      var lanOn = false;
      function refreshLanAuth() {
        apiFetch("/api/auth/status").then(function (r) { return r.json(); }).then(function (d) {
          var statusEl = document.getElementById("sys-lan-auth-status");
          if (statusEl) statusEl.textContent = lanStatusText(d);
          lanOn = !!(d.lan_auth && d.configured);
          var enableBtn = document.getElementById("sys-lan-auth-enable");
          if (enableBtn) enableBtn.textContent = lanOn ? "Change password" : "Turn on";
          var disableBtn = document.getElementById("sys-lan-auth-disable");
          if (disableBtn) disableBtn.disabled = !d.lan_auth;
        }).catch(function () {
          var statusEl = document.getElementById("sys-lan-auth-status");
          if (statusEl) statusEl.textContent = "Status unavailable";
        });
      }

      // A short password is the owner's choice: a word, not a refusal.
      var pwInput = document.getElementById("sys-lan-auth-password");
      if (pwInput) pwInput.addEventListener("input", function () {
        var n = Array.from(pwInput.value).length;
        setLanMsg(n > 0 && n < 8 ? "Short passwords are easy to guess. You can still use this one." : "");
      });

      var enableBtn = document.getElementById("sys-lan-auth-enable");
      if (enableBtn) enableBtn.onclick = function () {
        var pwEl = document.getElementById("sys-lan-auth-password");
        var cfEl = document.getElementById("sys-lan-auth-confirm");
        var pw = pwEl ? pwEl.value : "";
        var cf = cfEl ? cfEl.value : "";
        if (!pw) {
          setLanMsg("Choose a password.");
          return;
        }
        if (pw !== cf) {
          setLanMsg("The two passwords are not the same.");
          return;
        }
        var changing = lanOn;
        enableBtn.disabled = true;
        setLanMsg("");
        apiFetch("/api/auth/password", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ password: pw, enabled: true }),
        }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (body) {
            if (!r.ok) throw new Error(lanFailureText(r.status, body));
            if (pwEl) pwEl.value = "";
            if (cfEl) cfEl.value = "";
            setLanMsg(changing ? "Changed. Other browsers must sign in again." : "The house password is on. This browser stays signed in.");
            refreshLanAuth();
          });
        }).catch(function (err) {
          setLanMsg(err.message || "The box did not answer. Try again in a moment.");
        }).then(function () {
          enableBtn.disabled = false;
        });
      };

      var disableBtn = document.getElementById("sys-lan-auth-disable");
      if (disableBtn) disableBtn.onclick = function () {
        disableBtn.disabled = true;
        setLanMsg("");
        apiFetch("/api/auth/password", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled: false }),
        }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (body) {
            if (!r.ok) throw new Error(lanFailureText(r.status, body));
            setLanMsg("The house password is off.");
            refreshLanAuth();
          });
        }).catch(function (err) {
          setLanMsg(err.message || "The box did not answer. Try again in a moment.");
          disableBtn.disabled = false;
        });
      };

      function settingsOpen() {
        var modal = document.getElementById("settings-modal");
        return !!(modal && !modal.classList.contains("hidden"));
      }
      function stopTimer() {
        if (window._systemStatusTimer) {
          clearInterval(window._systemStatusTimer);
          window._systemStatusTimer = null;
        }
      }
      function shouldPoll() {
        return !document.hidden && settingsOpen() && !!document.getElementById("sys-hostname");
      }
      function syncPolling() {
        if (!shouldPoll()) {
          stopTimer();
          return;
        }
        refresh();
        if (!window._systemStatusTimer) {
          window._systemStatusTimer = setInterval(function () {
            if (!shouldPoll()) {
              stopTimer();
              return;
            }
            refresh();
          }, 5000);
        }
      }
      if (window._systemOnVisibility) {
        document.removeEventListener("visibilitychange", window._systemOnVisibility);
      }
      window._systemOnVisibility = syncPolling;
      document.addEventListener("visibilitychange", syncPolling);
      if (window._systemModalObserver) window._systemModalObserver.disconnect();
      var modal = document.getElementById("settings-modal");
      if (modal && typeof MutationObserver === "function") {
        window._systemModalObserver = new MutationObserver(syncPolling);
        window._systemModalObserver.observe(modal, { attributes: true, attributeFilter: ["class"] });
      }
      refreshComponents();
      refreshFix();
      refreshLanAuth();
      refreshBackup();
      syncPolling();
    },
  };
  S.tabs.system._pure = { optimizerStatus: optimizerStatus, bundleDisplay: bundleDisplay, fixNotice: fixNotice, fixDetailsHtml: fixDetailsHtml, backupView: backupView };
})();
