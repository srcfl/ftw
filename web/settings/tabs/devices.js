// Settings → Devices tab: driver catalog picker + per-driver editor.
// Owns its own add/remove/connect button wiring; the Settings shell
// stays driver-agnostic.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  function apiFetch(path, opts) {
    return fetch(path, opts);
  }

  // Finding, adding and testing a device are shared with the setup guide in
  // device-flow.js, so a device is added the same way in both places.
  function flow() {
    return window.FTWDeviceFlow;
  }

  function catalogEntryForLua(lua) {
    return lua ? (S.catalogByLua || {})[lua] : null;
  }

  function catalogHasCapability(lua, capability) {
    var entry = catalogEntryForLua(lua);
    var caps = (entry && entry.capabilities) || [];
    return caps.indexOf(capability) >= 0;
  }

  // The name a homeowner reads. The catalog title wins ("Solis hybrid
  // inverter"); the file name is only a stand-in until the catalog arrives.
  function displayName(driver, entry) {
    var titled = "";
    if (entry) titled = flow() && flow().title ? flow().title(entry) : (entry.name || "");
    if (entry && entry.manufacturer && entry.name && titled) {
      // "Ginlong Solis" plus "Solis hybrid inverter" would read the maker twice.
      var maker = String(entry.manufacturer);
      var name = String(entry.name);
      var doubled = (maker + " " + name).toLowerCase();
      if (titled.toLowerCase() === doubled) {
        var tail = maker.split(/\s+/).pop();
        if (tail && name.toLowerCase().indexOf(tail.toLowerCase()) === 0) return name;
      }
    }
    if (titled) return titled;
    var file = String((driver && driver.lua) || "").split("/").pop().replace(/\.lua$/i, "");
    if (file && file !== "new") {
      return file.charAt(0).toUpperCase() + file.slice(1).replace(/[_-]+/g, " ");
    }
    return (driver && driver.name) || "Device";
  }

  function batteryPercent(soc) {
    if (soc == null || soc === "") return "";
    var n = Number(soc);
    if (!isFinite(n)) return "";
    if (n >= 0 && n <= 1) n = n * 100;
    return Math.round(n) + "%";
  }

  function joinAnd(parts) {
    if (!parts.length) return "";
    if (parts.length === 1) return parts[0];
    if (parts.length === 2) return parts[0] + " & " + parts[1];
    return parts.slice(0, -1).join(", ") + " & " + parts[parts.length - 1];
  }

  // One line for the device card. live is the driver's object from
  // /api/status, or null when the box has not answered yet. Freshness is
  // src_state only: live, lagging, stale, down, never. status: "ok" can
  // still be stale, so it must not light "Connected".
  function statusLine(live) {
    if (!live) return { state: "waiting", text: "Not read yet" };
    var src = String(live.src_state || "");
    var parts = [];
    if (live.meter_w != null) parts.push("grid");
    if (live.pv_w != null) parts.push("solar");
    if (live.bat_w != null || live.bat_soc != null) parts.push("battery");
    if (live.ev_w != null || live.ev_connected != null) parts.push("charger");
    var what = parts.length ? " · reading " + joinAnd(parts) : "";
    var pct = batteryPercent(live.bat_soc);
    if (pct) what += " · " + pct;
    if (src === "live") return { state: "ok", text: "Connected" + what };
    if (src === "lagging") return { state: "lagging", text: "Reading is late" + what };
    if (src === "stale") return { state: "stale", text: "Last reading is old" + what };
    if (src === "down") return { state: "off", text: "Not connected" };
    return { state: "waiting", text: "Not read yet" };
  }

  // A hybrid that reports the grid, and a dedicated meter. A charger that
  // also lists "meter" is the charger's own reading, not the house.
  function driverMeasuresGrid(entry) {
    var caps = (entry && entry.capabilities) || [];
    return caps.indexOf("meter") >= 0 && caps.indexOf("ev") < 0;
  }

  function noSiteMeter(drivers) {
    return !(drivers || []).some(function (d) { return d && d.is_site_meter; });
  }

  // Turn grid measurement on for a new device only when nothing else
  // already measures the house. An existing choice is left as it was.
  function defaultSiteMeter(entry, drivers, chargerSetup) {
    return !chargerSetup && driverMeasuresGrid(entry) && noSiteMeter(drivers);
  }

  S.devicePresentation = {
    displayName: displayName,
    statusLine: statusLine,
    defaultSiteMeter: defaultSiteMeter,
    noSiteMeter: noSiteMeter,
    driverMeasuresGrid: driverMeasuresGrid
  };

  // Whether FTW can control a driver's device, in the shared words of
  // driver-control.js. Nothing when that file is missing.
  function readOnlyNote(entry) {
    var words = window.FTWDriverControl;
    return words ? words.readOnlyNote(entry) : null;
  }
  function readOnlySentence(note) {
    var words = window.FTWDriverControl;
    return words && note ? words.sentence(note) : "";
  }

  // ---- Opt-in write path -------------------------------------------------
  //
  // Drivers read. One can also write, and only where its own catalog entry
  // says so: `write_capabilities` in the driver's DRIVER block. Today the
  // single member is "solar_pv" — the NIBE S-series surplus feed
  // (srcfl/ftw#537), where FTW keeps the pump's own "available power" input
  // updated and the pump's firmware decides what to do with the number, so a
  // wrong value costs comfort rather than safety.
  //
  // Two switches must agree before a write can leave the host: the host
  // grant (`capabilities.http.allow_write`, which is what unlocks
  // host.http_patch) and the driver opt-in (`config.write.solar_pv`).
  // Holding one without the other does nothing, so one checkbox sets both —
  // splitting them across two boxes would only invent a half-armed state to
  // explain. What the pump needs at its own end is stated in the panel,
  // because nothing here can check it.
  //
  // Lives at module scope, and fills a slot rather than rendering inline, for
  // two reasons: the catalog resolves after the first render, and an inert
  // hidden fieldset would still have its inputs read on save — writing a
  // write-block into the config of every driver that has no write path.
  function fillWriteSlot(slot, driver, entry, opts) {
    var writes = (entry && entry.write_capabilities) || [];
    if (writes.indexOf("solar_pv") < 0) return false;
    var idx = opts.idx, help = opts.help, escHtml = opts.escHtml;
    var wcfg = (driver.config && driver.config.write) || {};
    var httpCap = (driver.capabilities && driver.capabilities.http) || {};
    // Armed means both switches are on. A config carrying only one of them
    // has never written anything — the host refuses the verb without the
    // grant, and the driver disables the feed when host.http_patch is
    // absent — so rendering it as off, and saving it off, changes nothing.
    var armed = wcfg.solar_pv === true && httpCap.allow_write === true;
    var ceilingW = Number(wcfg.max_w);
    var ceilingValue = Number.isFinite(ceilingW) && ceilingW > 0 ? String(ceilingW) : "";
    slot.innerHTML = '<fieldset><legend>Solar PV surplus feed</legend>' +
      '<label style="display:flex;align-items:center;gap:6px;font-weight:normal">' +
      '<input type="checkbox" class="drv-write-toggle" ' +
      'data-checkbox-path="drivers.' + idx + '.config.write.solar_pv"' +
      (armed ? ' checked' : '') + '>' +
      'Send solar surplus to this device ' +
      help('Writes your solar surplus into the heat pump\'s own Solar PV input, so the pump soaks up production you would otherwise export. This is the only value FTW ever writes to the pump — everything else stays read-only.') +
      '</label>' +
      // The host grant rides along with the switch above rather than being a
      // second box: same decision, and nobody wants the feed without the
      // verb it needs.
      '<input type="checkbox" class="drv-write-grant" hidden ' +
      'data-checkbox-path="drivers.' + idx + '.capabilities.http.allow_write"' +
      (armed ? ' checked' : '') + '>' +
      '<label style="margin-top:8px">Maximum surplus to report (W) ' +
      help('The ceiling on every value FTW sends — normally your PV nameplate power. It is what stops a sign error or a telemetry spike from telling the pump there are 100 kW going spare, so the feed stays off until it is above 0.') +
      '</label>' +
      '<input type="number" min="0" step="100" class="drv-write-max" ' +
      'data-path="drivers.' + idx + '.config.write.max_w" value="' + escHtml(ceilingValue) + '" ' +
      'placeholder="e.g. 9000">' +
      '<p class="drv-write-warning" style="color:var(--alarm);font-size:0.78rem;margin:6px 0 0" hidden></p>' +
      '<p style="color:var(--text-dim);font-size:0.75rem;margin:8px 0 0">' +
      'On the pump itself: set the Local REST API to <strong>read/write</strong> (installer menu 7.5.15) and turn on the external Solar PV source — ' +
      '“<strong>Modbus TCP/IP Ext. (Solar PV)</strong>”, register 2107, in the pump’s <strong>solar electricity</strong> settings (menu 4.2.2; a plus function, added from installer menu 7.2.1 if the menu is missing). ' +
      'FTW cannot check either from here — a pump left read-only answers every write with “read only value”.' +
      '</p>' +
      '<p style="color:var(--text-dim);font-size:0.75rem;margin:6px 0 0">' +
      'Turning this off clears the feed to 0 W. Before removing FTW altogether, turn the Solar PV input off on the pump as well (menu 4.2.2): ' +
      'once FTW is gone nothing is left to clear a stale value.' +
      '</p>' +
      '</fieldset>';

    var toggle = slot.querySelector(".drv-write-toggle");
    var grant = slot.querySelector(".drv-write-grant");
    var ceiling = slot.querySelector(".drv-write-max");
    var warning = slot.querySelector(".drv-write-warning");
    if (!toggle || !grant || !ceiling || !warning) return true;
    function syncWriteFeed() {
      var w = parseFloat(ceiling.value);
      var hasCeiling = Number.isFinite(w) && w > 0;
      if (toggle.checked && !hasCeiling) {
        // The driver refuses a feed with no ceiling too, but it does so in a
        // log line an hour later. Refusing where the operator is already
        // looking is the same rule, findable.
        warning.textContent = "Set a maximum above 0 W first — it bounds every value FTW can send.";
        warning.hidden = false;
        toggle.checked = false;
      } else {
        warning.textContent = "";
        warning.hidden = true;
      }
      grant.checked = toggle.checked;
    }
    toggle.addEventListener("change", syncWriteFeed);
    ceiling.addEventListener("input", syncWriteFeed);
    // Run once so a hand-written config that is armed without a valid ceiling
    // shows as off with the reason, instead of looking armed and saving back
    // a state the driver would refuse anyway.
    syncWriteFeed();
    return true;
  }

  S.writeFeed = { fill: fillWriteSlot };

  // How many boxes ran exactly this version the last closed day, in the same
  // words the setup guide uses. Nothing when the counts are not known.
  function usageLabel(count) {
    return flow().usageLabel(count);
  }

  // The fleet's counts per "driver@version", from the catalog reply.
  var knownRunBy = null;
  function rememberRunBy(data) { if (data && data.run_by) knownRunBy = data.run_by; }
  function runByVersion(driverID, version) {
    if (!knownRunBy) return undefined;
    return knownRunBy[driverID + "@" + version] || 0;
  }

  // Every driver runs locally; they are just fetched from different places.
  // So this describes where a file came from, not a mode the driver is in.
  // The release's copy is the default. Anything else is an owner's choice,
  // and whether it stays across a Core update is part of saying what it is.
  function originLabel(entry) {
    var source = entry.source || "bundled";
    var release = entry.release_version ? "release has v" + entry.release_version : "";
    if (source === "local") return "your own file";
    if (source === "bundled") return "this release";
    if (entry.chosen) return ["chosen, kept across updates", release].filter(Boolean).join(" · ");
    if (entry.release_version && entry.release_version === (entry.installed_version || entry.version)) {
      return "from the driver channel · same as this release";
    }
    if (release) return "until a release has it · " + release;
    return "from the driver channel";
  }

  // What is running, in one line. Kept apart from the DOM so the wording can
  // be tested against a real catalog entry rather than by reading the source.
  function runningSummary(entry) {
    if (!entry) return null;
    var source = entry.source || "bundled";
    // An operator's own file carries no version the channel would recognise,
    // so naming one would read as provenance it does not have. Point at the
    // file instead, which is what they would edit or delete.
    var local = source === "local";
    var detail = [local ? entry.path || "" : originLabel(entry),
                  usageLabel(entry.run_by)].filter(Boolean);
    return {
      source: source,
      headline: local ? "your own file" : "v" + (entry.installed_version || entry.version || "unknown"),
      detail: detail.join(" · ")
    };
  }

  // What changed in a version, as the driver file's history at the commit it
  // was published from: the newest entries are the change. Only a GitHub
  // source with a commit hash gives a page an owner can open.
  function changesURL(repository, commit, filename) {
    if (!/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+$/.test(repository || "") ||
        !/^[0-9a-f]{7,40}$/.test(commit || "") || !filename) return "";
    return repository + "/commits/" + commit + "/drivers/lua/" + encodeURIComponent(filename);
  }

  function appendChangesLink(line, url) {
    if (!url) return;
    var link = document.createElement("a");
    link.className = "drv-version-changes";
    link.href = url;
    link.target = "_blank";
    link.rel = "noopener";
    link.textContent = "What changed";
    line.appendChild(link);
  }

  // GET /versions answers with VersionCandidate: {repository_id, driver:{…},
  // installed?}. The version lives on .driver, and whether a candidate is
  // already on disk is .installed -- not a string match against a second list.
  function versionRows(body) {
    var installed = (body && body.installed) || [];
    var available = (body && body.available) || [];
    var release = (body && body.release_version) || "";
    var chosen = (body && body.chosen_version) || "";
    // A selection the release's newer copy has overtaken is kept but does not
    // run. It is offered like any version on disk, so the owner can go back.
    var superseded = (body && body.superseded_version) || "";
    function selected(item, version) {
      return !!(item && item.active && version !== superseded);
    }
    var rows = [];
    var seen = {};

    // Two repositories can publish the same version number with different
    // content, and ActivateInstalled tells them apart by hash. Keying on the
    // version alone would drop one of them -- possibly the active one. The
    // hash is the artifact's identity, so prefer it: the same file listed as
    // both installed and available is one row, not two.
    function push(row) {
      var key = row.sha256 || row.version + "@" + (row.repositoryID || "");
      if (!row.version || seen[key]) return;
      seen[key] = true;
      rows.push(row);
    }

    available.forEach(function (candidate) {
      if (!candidate) return;
      var driver = candidate.driver || {};
      var onDisk = candidate.installed || null;
      push({
        version: driver.version || "",
        sha256: (onDisk && onDisk.sha256) || driver.sha256 || "",
        // POST /install refuses a request without one; a version by itself
        // does not say which repository signed it.
        repositoryID: candidate.repository_id || "",
        // Beta installs through the built-in channel, never by repository id.
        channel: candidate.channel === "beta" ? "beta" : "stable",
        changes: changesURL(candidate.repository, driver.source_commit, driver.filename),
        downloaded: !!onDisk,
        active: selected(onDisk, driver.version),
        chosen: !!(selected(onDisk, driver.version) && chosen && driver.version === chosen),
        verification: usageLabel(runByVersion(body.driver_id, driver.version))
      });
    });

    // Anything on disk the channel no longer lists -- an older version whose
    // manifest entry has since been dropped -- is still runnable, and is
    // exactly what someone reaches for when a new driver misbehaves.
    installed.forEach(function (item) {
      if (!item) return;
      push({
        version: item.version || "",
        sha256: item.sha256 || "",
        repositoryID: item.repo_id || "",
        channel: "",
        changes: "",
        downloaded: true,
        active: selected(item, item.version),
        chosen: !!(selected(item, item.version) && chosen && item.version === chosen),
        verification: ""
      });
    });

    // The release's own copy stands for its version. A channel file of the
    // same version is the same driver, so it is listed only while it runs.
    return rows.filter(function (row) {
      return row.active || !release || row.version !== release;
    });
  }

  // The version list as its own surface, so a test can drive it with a real
  // /versions payload. The previous version of this code read the wrong field
  // and rendered nothing; the test that covered it matched the source with a
  // regex, so it passed while the panel was empty on screen.
  S.driverVersions = {
    runtimeVerified: runtimeVerified,
    runningSummary: runningSummary,
    usageLabel: usageLabel,
    rememberRunBy: rememberRunBy,
    versionRows: versionRows,
    render: function (panel, driverID, body, opts) {
      return renderVersionPicker(panel, driverID, body, opts);
    },
    renderSource: function (panel, body) { return renderDriverSource(panel, body); },
    unifiedDiff: function (before, after, context) { return unifiedDiff(before, after, context); },
    suggestUpstreamURL: function (body, edited) { return suggestUpstreamURL(body, edited); },
    maxSuggestionURL: function () { return MAX_SUGGESTION_URL; },
    searchCatalog: function (entries, query) { return flow().search(entries, query); },
    catalogTitle: function (entry) { return flow().title(entry); }
  };

  // One list of everything this driver could run, and one click to switch.
  // Switching back matters as much as switching: a version that has been
  // downloaded stays on disk, so undo is just activating it again.
  function renderVersionPicker(panel, driverID, body, opts) {
    var overridden = !!(opts && opts.overridden);
    var rows = versionRows(body);
    var release = (body && body.release_version) || "";
    var releaseRuns = !!(opts && opts.runningSource === "bundled");
    panel.textContent = "";

    var own = (body && body.own_file) || {};

    if (rows.length === 0 && !release && !releaseRuns) {
      panel.textContent = "No versions found for this driver.";
      if (own.running || own.set_aside) renderOwnFileRow(panel, driverID, opts, own);
      renderCheckForVersions(panel, driverID, opts);
      return;
    }

    if (overridden) {
      var note = document.createElement("div");
      note.style.color = "var(--text-dim)";
      note.style.fontSize = "0.75rem";
      note.style.marginBottom = "6px";
      note.textContent = "Your own file runs while it is there. Downloading a " +
        "version here keeps it ready without taking over.";
      panel.appendChild(note);
    }
    if (own.running || own.set_aside) renderOwnFileRow(panel, driverID, opts, own);

    // The release's own copy comes first: it is what runs unless the owner
    // picks something else, and the way back once they have. The bundled
    // copy is not an install, so /versions never lists it as a row.
    if (!overridden && (release || releaseRuns)) {
      var pin = (body && body.release_source) || {};
      var file = String((body && body.logical_path) || "").split("/").pop();
      renderReleaseRow(panel, driverID, opts, release, releaseRuns, changesURL(pin.repository, pin.commit, file));
    }

    rows.forEach(function (row) {
      renderVersionRow(panel, driverID, row, rows, opts, overridden);
    });

    renderCheckForVersions(panel, driverID, opts);
  }

  // The way out of an owner's own file, and back to it. FTW saves the file
  // when it stops running, so neither button can lose the owner's work.
  function renderOwnFileRow(panel, driverID, opts, own) {
    var line = document.createElement("div");
    line.dataset.row = "own";
    line.style.display = "flex";
    line.style.alignItems = "center";
    line.style.flexWrap = "wrap";
    line.style.gap = "8px";
    line.style.marginTop = "4px";

    var label = document.createElement("span");
    label.className = "creds-badge";
    label.textContent = "your own file";
    line.appendChild(label);

    var detail = document.createElement("span");
    detail.className = "drv-version-detail";
    detail.textContent = own.running ? "running now" : "saved";
    line.appendChild(detail);

    var status = document.createElement("span");
    status.className = "drv-version-status";

    // Without another copy of the driver there is nothing to go back to.
    if (own.running && !own.next_source) {
      status.textContent = "FTW has no other copy of this driver.";
    } else {
      var action = document.createElement("button");
      action.type = "button";
      action.className = "btn-add";
      action.textContent = own.running
        ? "Use FTW's " + (own.next_version ? "v" + own.next_version : "version") + " instead"
        : "Use this";
      action.addEventListener("click", function () {
        action.disabled = true;
        status.textContent = "Switching…";
        switchOwnFile(driverID, own.running ? "set_aside" : "use", opts).then(function (body) {
          var said = own.running
            ? "FTW's " + (body.running ? "v" + body.running : "version") + " runs now. Your file is saved."
            : "Your own file runs now.";
          return refreshSummary(opts, driverID).then(function () {
            return listVersions(driverID);
          }).then(function (versions) {
            renderVersionPicker(panel, driverID, versions, opts);
            var row = null;
            Array.prototype.forEach.call(panel.children, function (child) {
              if (child.dataset && child.dataset.row === "own") row = child;
            });
            var note = row && row.querySelector(".drv-version-status");
            if (note) note.textContent = said;
          }, function () {
            // The switch is done; only the list could not be read again.
            status.textContent = said;
          });
        }).catch(function (err) {
          status.textContent = err.message;
          action.disabled = false;
        });
      });
      line.appendChild(action);
    }
    line.appendChild(status);
    panel.appendChild(line);
  }

  function switchOwnFile(driverID, action, opts) {
    return apiFetch("/api/drivers/" + encodeURIComponent(driverID) + "/own_file/" + action, {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({logical_path: (opts && opts.logicalPath) || ""})
    }).then(function (r) {
      return r.json().then(function (b) {
        if (!r.ok) throw new Error(b.error || "could not switch the driver file");
        return b;
      });
    });
  }

  function listVersions(driverID) {
    return apiFetch("/api/device_repository/drivers/" + encodeURIComponent(driverID) + "/versions").then(function (r) {
      return r.json().then(function (b) {
        if (!r.ok) throw new Error(b.error || "could not list versions");
        return b;
      });
    });
  }

  // Looking for newer versions is the owner's move, not a notification. It
  // reads both signed channels and changes nothing that runs.
  function renderCheckForVersions(panel, driverID, opts) {
    var line = document.createElement("div");
    line.style.display = "flex";
    line.style.alignItems = "center";
    line.style.gap = "8px";
    line.style.marginTop = "8px";
    var check = document.createElement("button");
    check.type = "button";
    check.className = "btn-add drv-version-check";
    check.textContent = "Check for new versions";
    var status = document.createElement("span");
    status.className = "drv-version-status";
    var warnings = [];
    check.addEventListener("click", function () {
      check.disabled = true;
      status.textContent = "Checking the signed channels…";
      apiFetch("/api/device_repository/refresh", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: "{}"
      }).then(function (r) {
        return r.json().then(function (b) {
          if (!r.ok) throw new Error(b.error || "could not check for versions");
          return b;
        });
      }).then(function (refreshed) {
        warnings = (refreshed && refreshed.warnings) || [];
        return listVersions(driverID);
      }).then(function (body) {
        renderVersionPicker(panel, driverID, body, opts);
        if (warnings.length) {
          var note = document.createElement("div");
          note.className = "drv-version-detail";
          note.textContent = "Checked, but " + warnings.join("; ");
          panel.appendChild(note);
        }
      }).catch(function (err) {
        status.textContent = err.message;
        check.disabled = false;
      });
    });
    line.appendChild(check);
    line.appendChild(status);
    panel.appendChild(line);
  }

  function configReloadNote(body) {
    return body && body.config_changed
      ? " Settings changed. Close and reopen Settings before saving."
      : "";
  }

  function runtimeVerified(body, opts) {
    var names = body && body.restarted_drivers;
    return !!(body && body.runtime_verified === true && Array.isArray(names) &&
      names.length > 0 && (!opts || !opts.driverName || names.indexOf(opts.driverName) >= 0));
  }

  function applyRuntimeResult(opts, body) {
    if (!opts || !runtimeVerified(body, opts)) return;
    if (body.logical_path) {
      if (opts.onPathChanged) opts.onPathChanged(opts.logicalPath, body.logical_path);
      opts.logicalPath = body.logical_path;
    }
  }

  function renderVersionRow(panel, driverID, row, rows, opts, overridden) {
    var line = document.createElement("div");
    line.dataset.row = "v" + row.version;
    line.style.display = "flex";
    line.style.alignItems = "center";
    line.style.gap = "8px";
    line.style.marginTop = "4px";

    var label = document.createElement("span");
    label.className = "creds-badge";
    label.textContent = "v" + row.version;
    line.appendChild(label);

    var detail = document.createElement("span");
    detail.className = "drv-version-detail";
    var facts = [];
    if (row.active && !overridden) facts.push("selected");
    else if (row.downloaded) facts.push("on disk");
    if (row.channel === "beta") facts.push("beta");
    if (row.chosen) facts.push("chosen, kept across updates");
    if (row.verification) facts.push(row.verification);
    detail.textContent = facts.join(" · ");
    line.appendChild(detail);
    appendChangesLink(line, row.changes);

    var status = document.createElement("span");
    status.className = "drv-version-status";

    if (!row.active || overridden) {
      var action = document.createElement("button");
      action.type = "button";
      action.className = "btn-add";
      // An override means nothing here can take over, so the button must not
      // claim it will. Otherwise: on disk switches instantly, anything else
      // is fetched from the channel first.
      action.textContent = overridden
        ? (row.downloaded ? "Downloaded" : "Download")
        : "Use this";
      if (overridden && row.downloaded) action.disabled = true;
      action.addEventListener("click", function () {
        action.disabled = true;
        var endpoint = row.downloaded ? "/activate" : "/install";
        var payload = row.downloaded
          ? {version: row.version, sha256: row.sha256 || ""}
          : row.channel === "beta"
          ? {version: row.version, channel: "beta"}
          : {version: row.version, repository_id: row.repositoryID || ""};
        status.textContent = row.downloaded ? "Switching…" : "Fetching…";
        apiFetch("/api/device_repository/drivers/" + encodeURIComponent(driverID) + endpoint, {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify(payload)
        }).then(function (r) {
          return r.json().then(function (b) {
            if (!r.ok) throw new Error(b.error || "could not switch version");
            return b;
          });
        }).then(function (body) {
          // It came down from the channel and is kept on disk now. Without
          // this the next attempt would fetch it again, which fails offline
          // for a file that is already there.
          row.downloaded = true;
          if (overridden) {
            status.textContent = "Downloaded. Your own file still runs.";
            action.textContent = "Downloaded";
            action.disabled = true;
            return;
          }
          if (!runtimeVerified(body, opts)) {
            status.textContent = "Installed. No running instance was verified for this device." + configReloadNote(body);
            action.textContent = "Use this";
            action.disabled = false;
            return;
          }
          applyRuntimeResult(opts, body);
          status.textContent = "v" + row.version + " is running; fresh telemetry verified." + configReloadNote(body);
          // The line above the panel still named the old version, and the
          // other rows still claimed to be running, so all three contradicted
          // each other until the tab was re-rendered.
          refreshSummary(opts, driverID);
          markRunning(panel, row.version);
          // Trying a driver and putting the old one back is the loop that
          // makes testing safe. It must not need a second trip through the
          // list, and it has to be repeatable -- undo re-arms this button so
          // the next attempt is one click, not a reopened panel.
          offerUndo(line, status, driverID, rows, opts, action, panel);
        }).catch(function (err) {
          status.textContent = err.message;
          action.disabled = false;
        });
      });
      line.appendChild(action);
    }

    line.appendChild(status);
    panel.appendChild(line);
  }

  // The release's own copy as a standing choice, not a transient undo. POST
  // /use_bundled refuses when no bundled copy exists rather than stopping the
  // driver it was meant to revert.
  function renderReleaseRow(panel, driverID, opts, release, running, changes) {
    var line = document.createElement("div");
    line.dataset.row = "release";
    line.style.display = "flex";
    line.style.alignItems = "center";
    line.style.gap = "8px";
    line.style.marginTop = "4px";

    var label = document.createElement("span");
    label.className = "creds-badge";
    label.textContent = release ? "v" + release : "this release";
    line.appendChild(label);

    var detail = document.createElement("span");
    detail.className = "drv-version-detail";
    detail.textContent = running ? "running now · this release" : "this release";
    line.appendChild(detail);
    appendChangesLink(line, changes);

    var status = document.createElement("span");
    status.className = "drv-version-status";

    if (!running) {
      var action = document.createElement("button");
      action.type = "button";
      action.className = "btn-add";
      action.textContent = "Use this";
      action.addEventListener("click", function () {
        action.disabled = true;
        status.textContent = "Switching…";
        useBundled(driverID, opts).then(function (body) {
          if (!runtimeVerified(body, opts)) {
            status.textContent = "The release's driver is selected. No running instance was verified for this device." + configReloadNote(body);
            action.disabled = false;
            return;
          }
          applyRuntimeResult(opts, body);
          status.textContent = "The release's driver is running." + configReloadNote(body);
          refreshSummary(opts, driverID);
          markRunning(panel, null);
          action.textContent = "Running";
        }).catch(function (err) {
          status.textContent = err.message;
          action.disabled = false;
        });
      });
      line.appendChild(action);
    }

    line.appendChild(status);
    panel.appendChild(line);
  }

  function useBundled(driverID, opts) {
    return apiFetch("/api/device_repository/drivers/" + encodeURIComponent(driverID) + "/use_bundled", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({logical_path: (opts && opts.logicalPath) || ""})
    }).then(function (r) {
      return r.json().then(function (b) {
        if (!r.ok) throw new Error(b.error || "could not switch to the bundled driver");
        return b;
      });
    });
  }

  // Keep the summary above the panel honest after a switch. Re-rendering the
  // whole tab would say the same thing but close the panel, which is the
  // opposite of what someone testing two versions against each other wants.
  //
  // It re-reads the catalog rather than editing the text in place: which
  // version runs, where it came from, how well tested it is and whether it may
  // control anything are all properties of the artifact now running, and
  // guessing any of them from the old line gets one of them wrong. The
  // telemetry-only badge in particular differs between versions of the same
  // driver.
  function refreshSummary(opts, driverID) {
    var badge = opts && opts.headlineEl;
    if (!badge || !opts.logicalPath) return Promise.resolve();
    return apiFetch("/api/drivers/catalog")
      .then(function (r) { return r.json(); })
      .then(function (data) {
        rememberRunBy(data);
        var entries = (data && data.entries) || [];
        var entry = null;
        entries.forEach(function (e) { if (e && e.path === opts.logicalPath) entry = e; });
        if (!entry) return;
        var summary = runningSummary(entry);
        // The picker is redrawn from these options (Check for new versions),
        // so they follow what runs now, not what ran when it was opened.
        opts.runningSource = entry.source || "bundled";
        opts.runningVersion = entry.installed_version || entry.version || "";
        opts.overridden = opts.runningSource === "local";
        if (opts.versionsEl) {
          opts.versionsEl.dataset.logicalPath = entry.path;
          opts.versionsEl.dataset.source = opts.runningSource;
          opts.versionsEl.dataset.runningVersion = opts.runningVersion;
        }
        badge.textContent = summary.headline;
        if (opts.detailEl) opts.detailEl.textContent = summary.detail;
        if (opts.readOnlyEl) opts.readOnlyEl.style.display = entry.read_only ? "" : "none";
        if (opts.readOnlyNoteEl) {
          var note = readOnlyNote(entry);
          opts.readOnlyNoteEl.hidden = !note;
          opts.readOnlyNoteEl.textContent = readOnlySentence(note);
        }
      })
      .catch(function () { /* the switch itself already reported its result */ });
  }

  // Only one row can be running. Leaving the old one marked would have the
  // panel contradict the line above it and itself. Nothing else in the row is
  // touched: whether a version is on disk did not change by switching away
  // from it.
  function markRunning(panel, version) {
    if (!panel) return;
    // Rows are told apart by what they are, not by their label: the release's
    // copy and a channel file can carry the same version.
    var wanted = version === null ? "release" : "v" + version;
    Array.prototype.forEach.call(panel.children, function (line) {
      var detail = line.querySelector ? line.querySelector(".drv-version-detail") : null;
      if (!detail || !line.dataset || !line.dataset.row) return;
      var facts = detail.textContent.split(" · ").filter(function (fact) {
        return fact !== "running now" && fact !== "selected";
      });
      if (line.dataset.row === wanted) facts.unshift("running now");
      detail.textContent = facts.join(" · ");
    });
  }

  // The Lua that is actually running, and where it came from. Built as DOM:
  // driver source is a file on disk that an operator may have written, and
  // setting it as innerHTML would execute whatever is in it.
  function renderDriverSource(panel, body) {
    panel.textContent = "";

    var header = document.createElement("div");
    header.style.display = "flex";
    header.style.alignItems = "center";
    header.style.flexWrap = "wrap";
    header.style.gap = "8px";
    header.style.marginBottom = "6px";

    var badge = document.createElement("span");
    badge.className = "creds-badge";
    badge.textContent = body.version ? "v" + body.version : body.filename || "driver";
    header.appendChild(badge);

    var detail = document.createElement("span");
    detail.className = "drv-version-detail";
    detail.textContent = [originLabel(body), body.filename, describeSize(body.bytes)]
      .filter(Boolean).join(" · ");
    header.appendChild(detail);

    // The published artifact carries generated metadata the repository copy
    // does not, so this is a link to the file's history, not to these bytes.
    if (body.repository_url) {
      var link = document.createElement("a");
      link.href = body.repository_url;
      link.target = "_blank";
      link.rel = "noopener";
      link.textContent = "Open in device-drivers";
      link.style.color = "var(--accent-e)";
      link.style.fontSize = "0.75rem";
      header.appendChild(link);
    }
    panel.appendChild(header);

    var pre = document.createElement("pre");
    pre.className = "drv-source-code";
    pre.textContent = body.lua || "";
    panel.appendChild(pre);

    var footer = document.createElement("div");
    footer.style.alignItems = "center";
    footer.style.display = "flex";
    footer.style.flexWrap = "wrap";
    footer.style.gap = "8px";
    footer.style.marginTop = "6px";

    var digest = document.createElement("span");
    digest.className = "drv-version-detail";
    digest.textContent = "sha256 " + String(body.sha256 || "").slice(0, 16) + "…";
    footer.appendChild(digest);

    var edit = document.createElement("button");
    edit.type = "button";
    edit.className = "btn-add";
    edit.textContent = "Edit and try";
    edit.addEventListener("click", function () {
      renderDriverEditor(panel, body);
    });
    footer.appendChild(edit);

    // Everything points at the repository, including from the read view: a
    // driver that is wrong for your hardware is worth reporting even if you
    // have not written the fix yourself.
    appendSuggestButton(footer, body, null);

    var status = document.createElement("span");
    status.className = "drv-draft-status";
    footer.appendChild(status);

    panel.appendChild(footer);

    // A draft may already be running from an earlier visit, or from another
    // tab. The countdown belongs to the gateway, not to this page.
    resumeDraft(panel, body, status);
  }

  // The editor is its own surface now: a driver is tens of kilobytes of Lua,
  // and editing that in a textarea wedged into a device row is squinting, not
  // editing. This hands it the driver and the actions, and knows nothing about
  // how the editor is drawn.
  function renderDriverEditor(panel, body) {
    if (!S.openDriverEditor) {
      panel.textContent = "The editor did not load.";
      return;
    }
    var id = encodeURIComponent(body.id);

    function post(path, payload) {
      return apiFetch("/api/drivers/" + id + path, {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: payload === undefined ? null : JSON.stringify(payload)
      }).then(function (r) {
        return r.json().then(function (b) {
          if (!r.ok) throw new Error(b.error || "the request was refused");
          return b;
        });
      });
    }

    S.openDriverEditor({
      id: body.id,
      filename: body.filename,
      version: body.version,
      bytes: body.bytes,
      lua: body.lua,
      sha256: body.sha256,
      source: body.source,
      sourceLabel: originLabel(body),
      repository_url: body.repository_url
    }, {
      runDraft: function (lua, minutes) { return post("/draft", {lua: lua, minutes: minutes}); },
      keepDraft: function () { return post("/draft/keep"); },
      revertDraft: function () { return post("/draft/revert"); },
      draftStatus: function () {
        return apiFetch("/api/drivers/" + id + "/draft").then(function (r) { return r.json(); });
      },
      lint: function (lua) { return post("/lint", {lua: lua}); },
      suggest: function (lua, say) {
        var url = suggestUpstreamURL(body, lua);
        if (url.length > MAX_SUGGESTION_URL) {
          url = suggestUpstreamURL(body, "");
          say("The driver is too large to prefill; paste it into the issue.");
        }
        window.open(url, "_blank", "noopener");
      }
    });
  }

  function resumeDraft(panel, body, status) {
    apiFetch("/api/drivers/" + encodeURIComponent(body.id) + "/draft")
      .then(function (r) { return r.json(); })
      .then(function (b) {
        if (b && b.running) showDraftRunning(panel, body, status, b.expires_at_ms);
      })
      .catch(function () { /* nothing is running, which is the normal case */ });
  }

  // While a draft runs, the only two things worth offering are keeping it and
  // putting it back. Both are one click, and the clock says how long the
  // decision stays open.
  function showDraftRunning(panel, body, status, expiresAtMS) {
    var host = status.parentElement || panel;
    host.querySelectorAll(".drv-draft-action").forEach(function (el) { el.remove(); });

    function tick() {
      var left = Math.max(0, Math.round((expiresAtMS - Date.now()) / 1000));
      if (left <= 0) {
        status.textContent = "The draft expired and the previous driver is back.";
        clearInterval(timer);
        return;
      }
      var minutes = Math.floor(left / 60);
      var seconds = left % 60;
      status.textContent = "Draft running · reverts in " + minutes + ":" +
        (seconds < 10 ? "0" : "") + seconds;
    }
    var timer = setInterval(tick, 1000);
    tick();

    function act(path, label, done) {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.className = "btn-add drv-draft-action";
      btn.textContent = label;
      btn.addEventListener("click", function () {
        btn.disabled = true;
        apiFetch("/api/drivers/" + encodeURIComponent(body.id) + "/draft/" + path, {method: "POST"})
          .then(function (r) {
            return r.json().then(function (b) {
              if (!r.ok) throw new Error(b.error || "could not " + path + " the draft");
              return b;
            });
          }).then(function () {
            clearInterval(timer);
            status.textContent = done;
            host.querySelectorAll(".drv-draft-action").forEach(function (el) { el.remove(); });
          }).catch(function (err) {
            status.textContent = err.message;
            btn.disabled = false;
          });
      });
      host.insertBefore(btn, status);
    }

    act("keep", "Keep it", "Kept. This is your own file now.");
    act("revert", "Put it back", "Reverted.");
  }

  // A line diff with a little context around each change, which is what fits
  // in a URL and what a maintainer reads anyway.
  //
  // Longest-common-subsequence over lines. A driver is a few thousand lines,
  // so the quadratic table is fine here and worth the exactness: a cheaper
  // heuristic would drift out of alignment after the first edit and report
  // changes that were never made.
  function unifiedDiff(before, after, context) {
    var a = String(before).split("\n");
    var b = String(after).split("\n");
    var contextLines = context === undefined ? 3 : context;

    var lcs = [];
    for (var i = 0; i <= a.length; i++) lcs.push(new Array(b.length + 1).fill(0));
    for (var i = a.length - 1; i >= 0; i--) {
      for (var j = b.length - 1; j >= 0; j--) {
        lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1
          : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
      }
    }

    var ops = [];
    var x = 0, y = 0;
    while (x < a.length && y < b.length) {
      if (a[x] === b[y]) { ops.push([" ", a[x]]); x++; y++; }
      else if (lcs[x + 1][y] >= lcs[x][y + 1]) { ops.push(["-", a[x]]); x++; }
      else { ops.push(["+", b[y]]); y++; }
    }
    while (x < a.length) { ops.push(["-", a[x]]); x++; }
    while (y < b.length) { ops.push(["+", b[y]]); y++; }

    // Only the changed regions, so an unchanged driver body does not fill the
    // issue with lines nobody needs to read.
    var keep = new Array(ops.length).fill(false);
    ops.forEach(function (op, index) {
      if (op[0] === " ") return;
      for (var k = Math.max(0, index - contextLines);
           k <= Math.min(ops.length - 1, index + contextLines); k++) {
        keep[k] = true;
      }
    });

    var out = [];
    var skipping = false;
    ops.forEach(function (op, index) {
      if (!keep[index]) {
        if (!skipping) { out.push("@@"); skipping = true; }
        return;
      }
      skipping = false;
      out.push(op[0] + op[1]);
    });
    return out.join("\n");
  }

  // Suggest the edit back to the repository the driver came from.
  //
  // The gateway holds no GitHub token and needs none: GitHub accepts a
  // pre-filled issue over a URL, and the operator is already signed in to
  // their own browser. One click opens it with the driver, the version, the
  // hardware and the edit already written out.
  function suggestUpstreamURL(body, edited) {
    var title = "[" + (body.id || "driver") + "] ";
    var lines = [
      "What I changed and why:",
      "",
      "",
      "---",
      "Driver: " + (body.id || "") + " " + (body.version ? "v" + body.version : ""),
      "Came from: " + originLabel(body),
      "File: " + (body.filename || ""),
      "Original sha256: " + (body.sha256 || "")
    ];
    if (edited && edited !== body.lua) {
      // A diff, not the file. Drivers run to tens of kilobytes and GitHub
      // rejects a URL past about 8k, so sending the whole file meant the code
      // never travelled at all -- while a fix is usually a handful of lines.
      lines.push("", "```diff", unifiedDiff(body.lua || "", edited), "```");
    }
    return "https://github.com/srcfl/device-drivers/issues/new" +
      "?title=" + encodeURIComponent(title) +
      "&body=" + encodeURIComponent(lines.join("\n"));
  }

  // GitHub rejects a URL past roughly 8k, and an edited driver is usually
  // larger than that. Past the limit the issue is opened without the file and
  // says so, rather than opening a page that errors.
  var MAX_SUGGESTION_URL = 8000;

  function appendSuggestButton(host, body, getEdited) {
    var suggest = document.createElement("button");
    suggest.type = "button";
    suggest.className = "btn-add";
    suggest.textContent = "Suggest to repo";
    suggest.addEventListener("click", function () {
      var edited = getEdited ? getEdited() : "";
      var url = suggestUpstreamURL(body, edited);
      var note = host.querySelector(".drv-draft-status");
      if (url.length > MAX_SUGGESTION_URL) {
        url = suggestUpstreamURL(body, "");
        if (note) {
          note.textContent = "The driver is too large to prefill; paste it into the issue.";
        }
      }
      window.open(url, "_blank", "noopener");
    });
    host.appendChild(suggest);
  }

  function describeSize(bytes) {
    if (typeof bytes !== "number" || bytes <= 0) return "";
    if (bytes < 1024) return bytes + " bytes";
    return (bytes / 1024).toFixed(1) + " kB";
  }

  // Put back whatever was running before the switch. Which call does that
  // depends on what it was, not on its version number: a managed artifact of
  // the same version can sit on disk from an earlier trial, and activating
  // that is not the same file as the bundled one -- they can differ in whether
  // the driver is allowed to control anything.
  function offerUndo(line, status, driverID, rows, opts, action, panel) {
    var previousVersion = opts && opts.runningVersion;
    if (!previousVersion) return;
    var wasBundled = opts.runningSource === "bundled";
    var onDisk = null;
    if (!wasBundled) {
      rows.forEach(function (row) {
        if (row.version === previousVersion && row.downloaded) onDisk = row;
      });
    }

    var undo = document.createElement("button");
    undo.type = "button";
    undo.className = "btn-add";
    undo.textContent = wasBundled
      ? "Undo (back to this release's driver)"
      : "Undo (back to v" + previousVersion + ")";
    undo.addEventListener("click", function () {
      undo.disabled = true;
      status.textContent = "Switching back…";
      var call = wasBundled
        ? useBundled(driverID, opts)
        : switchBack(driverID, previousVersion, onDisk, opts);
      call.then(function (body) {
        if (!runtimeVerified(body, opts)) {
          status.textContent = "Previous driver selected. No running instance was verified for this device." + configReloadNote(body);
          undo.disabled = false;
          return;
        }
        applyRuntimeResult(opts, body);
        status.textContent = (wasBundled
          ? "The release's driver is running again."
          : "v" + previousVersion + " is running again.") + configReloadNote(body);
        refreshSummary(opts, driverID);
        markRunning(panel, wasBundled ? null : previousVersion);
        undo.remove();
        if (action) action.disabled = false;
      }).catch(function (err) {
        status.textContent = err.message;
        undo.disabled = false;
      });
    });
    line.appendChild(undo);
  }

  // A managed version that is still on disk is activated; one that has been
  // pruned has to be rolled back to, which steps to whatever preceded it.
  function switchBack(driverID, version, onDisk, opts) {
    var request = onDisk
      ? {path: "/activate", body: {version: version, sha256: onDisk.sha256 || ""}}
      : {path: "/rollback", body: {logical_path: (opts && opts.logicalPath) || ""}};
    return apiFetch("/api/device_repository/drivers/" + encodeURIComponent(driverID) + request.path, {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify(request.body)
    }).then(function (r) {
      return r.json().then(function (b) {
        if (!r.ok) throw new Error(b.error || "could not switch back");
        return b;
      });
    });
  }

  // Some drivers expose more than one fixed register map; device-flow.js
  // keeps the list until the signed catalog grows a general config schema.
  function configProfilesFor(entry) {
    return flow().configProfiles(entry);
  }

  function profileByValue(profiles, value) {
    return flow().profileByValue(profiles, value);
  }

  function connectionFieldset(driver, entry, idx, help, escHtml) {
    var kind = flow().connectionKind(driver, entry);
    if (!kind) return '';
    var cfg = driver.config || {};
    var legend = {myenergi_zappi: 'myenergi connection', home_assistant_charger: 'Home Assistant charger',
      home_assistant_vehicle: 'Car from Home Assistant', teslamate_vehicle: 'Car from TeslaMate'}[kind];
    var html = '<fieldset><legend>' + legend + '</legend>';
    // The driver's own file has the automation for a car.
    var examples = {home_assistant_charger: 'docs/home-assistant-charger.md', home_assistant_vehicle: 'drivers/lua/home_assistant_vehicle.lua'}[kind];
    if (examples) {
      html += '<p><a href="https://github.com/srcfl/device-drivers/blob/main/' + examples + '" target="_blank" rel="noopener" style="color:var(--accent-e)">Home Assistant automation examples</a></p>';
    }
    flow().connectionFields(driver, entry).forEach(function (field) {
      var path = 'drivers.' + idx + '.config.' + field.key;
      var id = 'charger-' + idx + '-' + field.key;
      var label = field.label + (field.help ? ' ' + help(field.help) : '');
      var value = cfg[field.key];
      if (field.type === 'checkbox') {
        html += '<label><input type="checkbox" data-checkbox-path="' + path + '"' +
          (value === true ? ' checked' : '') + '> ' + label + '</label>' +
          (field.note ? '<p class="connection-hint">' + escHtml(field.note) + '</p>' : '');
        return;
      }
      if (field.type === 'password' && value) label += ' <span class="creds-badge creds-saved">✓ Set — not shown here</span>';
      html += '<label for="' + id + '">' + label + '</label>';
      var binding = ' id="' + id + '" data-path="' + path + '"';
      if (field.options) {
        var current = Number(value == null ? field.defaultValue : value);
        html += '<select' + binding + ' data-value-type="number">' + field.options.map(function (option) {
          return '<option value="' + option.value + '"' + (current === option.value ? ' selected' : '') + '>' + option.label + '</option>';
        }).join('') + '</select>';
        return;
      }
      var attrs = field.type === 'number' ? ' min="' + field.min + '" max="' + field.max + '" step="1"' : '';
      if (field.inputmode) attrs += ' inputmode="' + field.inputmode + '"';
      if (field.type === 'password') attrs += ' autocomplete="off"';
      var placeholder = field.type === 'password' && value ? 'Leave empty to keep' : field.placeholder || '';
      html += '<input type="' + field.type + '"' + binding + attrs +
        ' value="' + escHtml(field.type === 'password' || value == null ? '' : String(value)) + '"' +
        ' placeholder="' + escHtml(placeholder) + '">';
    });
    return html + '</fieldset>';
  }

  S.tabs.devices = {
    render: function (ctx) {
      var help = ctx.help, escHtml = ctx.escHtml, config = ctx.config;
      if (!config.drivers) config.drivers = [];
      S.scanPick = null; // a scanned address is for the add that follows it
      var html = S.chargerSetup ? '<section aria-label="Charger connection"><h3>Connect your charger</h3>' +
        '<p>Choose your charger below and enter its connection details. Continue to charging when the connection is ready.</p>' +
        '<button type="button" class="btn-add" id="charger-setup-continue"' + (S.chargerSetupPending ? '' : ' disabled') + '>Continue to charging</button>' +
        '<p id="charger-setup-status" role="status"></p></section>' : '<div class="driver-lab" data-driver-lab hidden></div>';
      // One way to add a device, as in the setup guide: scan the network,
      // or find the device in the catalog, then add it. By hand is the
      // fallback inside it, for a device no driver lists.
      html += '<fieldset id="device-add"><legend>' + (S.chargerSetup ? 'Choose your charger' : 'Add a device') + '</legend>' +
        '<div class="scan-row"><button type="button" class="btn-add" id="device-scan">Scan network</button> ' +
        '<span id="device-scan-status" class="drv-version-status" role="status"></span></div>' +
        '<div id="device-scan-results" class="scan-results" hidden></div>' +
        '<div class="drv-version-detail" id="device-scan-for" hidden></div>' +
        '<div class="field-row"><div>' +
        // You know your hardware, not which driver covers it. The catalog
        // carries tested_models for most drivers, so searching those is what
        // turns "I have an SH10RT" into the right answer.
        '<label>Find your device ' + help('Search by manufacturer, model or driver name. Drivers that have run on real hardware are listed first.') + '</label>' +
        '<input type="search" id="driver-catalog-search" placeholder="e.g. SH10RT, Ferroamp, Chargestorm" autocomplete="off">' +
        '</div></div>' +
        // The picker stays as the selection the rest of the form reads, but
        // the cards are what an operator actually looks at.
        '<select id="driver-catalog-picker" hidden><option value="">Loading catalog…</option></select>' +
        '<div id="driver-catalog-results" class="drv-catalog-results">Loading catalog…</div>' +
        // The list already holds every driver in the box's copy of the
        // signed channel. This asks the channel again now; nothing changes
        // until a driver is added.
        '<p style="margin:6px 0 0"><button type="button" class="btn-add" id="driver-catalog-more">Look for more drivers</button> ' +
        '<span id="driver-catalog-more-status" class="drv-version-status"></span></p>' +
        '<div class="field-row"><div>' +
        '<label class="device-plain-label">Name on this box</label><input type="text" id="driver-catalog-name" placeholder="e.g. garage inverter">' +
        '</div><div id="driver-catalog-profile-wrap" hidden>' +
        '<label>Register profile ' + help('Select the register map used by this inverter. The Unit ID remains editable after the driver is added.') + '</label>' +
        '<select id="driver-catalog-profile"></select>' +
        '</div></div>' +
        '<button class="btn-add" id="driver-catalog-add">+ Add selected</button>' +
        '<details class="device-advanced device-add-manual">' +
        '<summary>Not listed? Add it by hand</summary>' +
        '<div class="drv-version-detail">Choose how the device talks, then give it a driver and its address on the card. ' +
        'Or ask for a driver in the <a href="https://github.com/srcfl/device-drivers/issues" target="_blank" rel="noopener">driver issue tracker</a>.</div>' +
        '<button class="btn-add" id="add-mqtt" type="button">Add a device on the house network</button>' +
        '<button class="btn-add" id="add-modbus" type="button">Add a Modbus device</button>' +
        '</details>' +
        '<p style="color:var(--text-dim);font-size:0.75rem;margin:8px 0 0">' +
        '<a href="https://github.com/srcfl/device-drivers/blob/main/SUPPORT_STATUS.md" target="_blank" rel="noopener" style="color:var(--accent-e)">Driver support and hardware test status</a>' +
        '</p>' +
        '</fieldset>';
      var missingMeter = !S.chargerSetup && (config.drivers || []).length > 0 && noSiteMeter(config.drivers);
      html += '<div class="device-meter-callout" id="device-meter-callout" role="status"' + (missingMeter ? '' : ' hidden') + '>' +
        '<strong>No grid meter selected</strong>' +
        '<p>FTW cannot see house consumption or grid power yet. Enable “Measures house grid power” on your inverter, or add a meter.</p>' +
        '<button type="button" class="btn-add" id="device-meter-use" hidden>Use this inverter</button>' +
        '</div>';
      html += '<div class="devices-list">';
      config.drivers.forEach(function (d, idx) {
        var cap = d.capabilities || {};
        var mqtt = cap.mqtt || d.mqtt;
        var modbus = cap.modbus || d.modbus;
        var protocol = mqtt ? "mqtt" : (modbus ? "modbus" : (cap.http ? "http" : "?"));
        var driverFile = d.lua || "(none)";
        var entryForDriver = catalogEntryForLua(d.lua);
        var supportsBattery = catalogHasCapability(d.lua, "battery") &&
          !(entryForDriver && entryForDriver.read_only);
        var shown = displayName(d, entryForDriver);
        var stem = String(d.lua || "").split("/").pop().replace(/\.lua$/i, "");
        var customName = d.name && d.name.toLowerCase() !== stem.toLowerCase() &&
          d.name.toLowerCase() !== shown.toLowerCase();
        var line = statusLine(null);
        html += '<div class="device-item" data-device-idx="' + idx + '">' +
          '<div class="device-item-header">' +
          '<div class="device-identity">' +
          '<strong class="device-display-name">' + escHtml(shown) + '</strong>' +
          (customName ? '<span class="device-given-name">' + escHtml(d.name) + '</span>' : '') +
          '</div>' +
          '<button type="button" class="btn-remove" data-remove-idx="' + idx + '">Remove</button>' +
          '</div>' +
          '<p class="device-status-pill is-' + line.state + '" data-device-status="' + escHtml(d.name) + '">' + escHtml(line.text) + '</p>';
        if (modbus) {
          html += '<div class="device-connection"><div class="field-row"><div>' +
            '<label class="device-plain-label">Network address</label>' +
            '<input type="text" data-path="drivers.' + idx + '.capabilities.modbus.host" value="' + escHtml(modbus.host || "") + '">' +
            '</div><div>' +
            '<label class="device-plain-label">Port</label>' +
            '<input type="number" data-path="drivers.' + idx + '.capabilities.modbus.port" value="' + (modbus.port || 502) + '">' +
            '</div></div></div>';
          var plainHint = entryForDriver && flow().setupHint ? flow().setupHint(entryForDriver) : "";
          html += '<p class="connection-hint">' + escHtml(plainHint || "The address of this device on your home network.") + '</p>';
        } else if (mqtt) {
          var addrPath = 'drivers.' + idx + (cap.mqtt ? '.capabilities.mqtt.' : '.mqtt.');
          html += '<div class="device-connection"><div class="field-row"><div>' +
            '<label class="device-plain-label">Network address ' + help('IP or hostname of the MQTT broker: the device itself, or the broker it publishes to.') + '</label>' +
            '<input type="text" data-path="' + addrPath + 'host" value="' + escHtml(mqtt.host || "") + '">' +
            '</div><div>' +
            '<label class="device-plain-label">Port</label>' +
            '<input type="number" data-path="' + addrPath + 'port" value="' + (mqtt.port || 1883) + '">' +
            '</div></div></div>';
        }
        var showMeter = !entryForDriver || driverMeasuresGrid(entryForDriver) || d.is_site_meter;
        html += '<div class="device-core-row">' +
          '<div class="driver-battery-capacity" data-drv-lua="' + escHtml(d.lua || '') + '"' + (supportsBattery ? '' : ' hidden style="display:none"') + '>' +
          '<label class="device-plain-label">Battery size (kWh)</label>' +
          '<input type="number" step="0.1" data-path="drivers.' + idx + '.battery_capacity_wh" data-unit-scale="1000" value="' + ((d.battery_capacity_wh || 0) / 1000) + '">' +
          '<p class="device-choice-help">On the battery, or in its app. FTW uses this when it plans charge and discharge.</p>' +
          '<label class="device-choice driver-observe-only" data-drv-lua="' + escHtml(d.lua || '') + '">' +
          '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.observe_only"' + (d.observe_only ? ' checked' : '') + '>' +
          '<span class="device-choice-copy"><span class="device-choice-title">Read-only mode (do not control battery)</span>' +
          '<span class="device-choice-help">FTW keeps showing the battery, but does not send charge or discharge commands.</span></span>' +
          '</label>' +
          '</div>' +
          (showMeter
            ? '<label class="device-choice device-meter-choice" data-drv-lua="' + escHtml(d.lua || '') + '">' +
              '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.is_site_meter"' + (d.is_site_meter ? ' checked' : '') + '>' +
              '<span class="device-choice-copy"><span class="device-choice-title">Measures house grid power</span>' +
              '<span class="device-choice-help">Turn on if this inverter has the CT clamps / meter measuring total grid import and export for the house.</span></span>' +
              '</label>'
            : '') +
          '</div>';
        if (mqtt) {
          var mqttPath = 'drivers.' + idx + (cap.mqtt ? '.capabilities.mqtt.' : '.mqtt.');
          html += '<fieldset><legend>Sign-in</legend>';
          if (modbus) {
            html += '<div class="field-row"><div>' +
              '<label>Broker address ' + help('IP or hostname of the MQTT broker: the device itself, or the broker it publishes to.') + '</label>' +
              '<input type="text" data-path="' + mqttPath + 'host" value="' + escHtml(mqtt.host || "") + '">' +
              '</div><div>' +
              '<label>Broker port</label><input type="number" data-path="' + mqttPath + 'port" value="' + (mqtt.port || 1883) + '">' +
              '</div></div>';
          }
          html += '<div class="field-row"><div>' +
            '<label>Username</label><input type="text" data-path="' + mqttPath + 'username" value="' + escHtml(mqtt.username || "") + '">' +
            '</div><div>' +
            '<label>Password</label><input type="password" data-path="' + mqttPath + 'password" value="' + escHtml(mqtt.password || "") + '">' +
            '</div></div></fieldset>';
        }
        html += '<details class="device-advanced">' +
          '<summary>Advanced / Developer details</summary>' +
          '<div class="device-dev-row">' +
          '<p class="device-meta">lua · ' + protocol + ' · ' + escHtml(driverFile) + '</p>' +
          '<div class="driver-module-status" data-driver-name="' + escHtml(d.name) + '" data-drv-lua="' + escHtml(d.lua || '') + '"></div>' +
          '</div>' +
          '<label>Driver file ' + help('Path to the .lua driver. Absolute or relative to the config file directory.') + '</label>' +
          '<input type="text" data-path="drivers.' + idx + '.lua" value="' + escHtml(driverFile) + '">';
        if (modbus) {
          html += '<label>Unit number ' + help('Usually 1. Change it only when the job sheet gives another number.') + '</label>' +
            '<input type="number" data-path="drivers.' + idx + '.capabilities.modbus.unit_id" value="' + (modbus.unit_id || 1) + '">';
        }
        html += '</details>';
        if (modbus) html += '<div class="drv-profile-slot" data-driver-idx="' + idx + '"></div>';
        // Local-HTTP vs cloud-HTTP vs vehicle-over-proxy detection by
        // declared config shape + catalog capabilities. Vehicle drivers
        // (e.g. tesla_vehicle against a TeslaBLEProxy) expose only
        // {ip, vin} and read no power channel.
        var dcfg = d.config || {};
        var hasHostField = Object.prototype.hasOwnProperty.call(dcfg, 'host');
        var hasAuthField = Object.prototype.hasOwnProperty.call(dcfg, 'email') ||
                           Object.prototype.hasOwnProperty.call(dcfg, 'password');
        var hasApiCredsField = Object.prototype.hasOwnProperty.call(dcfg, 'client_id') ||
                               Object.prototype.hasOwnProperty.call(dcfg, 'client_secret');
        var catalogEntry = (S.catalogByLua || {})[d.lua];
        var knownCharger = flow().connectionKind(d, catalogEntry);
        var caps = (catalogEntry && catalogEntry.capabilities) || [];
        var isVehicleDriver = cap.http != null &&
          (caps.indexOf("vehicle") >= 0 ||
           Object.prototype.hasOwnProperty.call(dcfg, 'vin') ||
           Object.prototype.hasOwnProperty.call(dcfg, 'ip'));
        var isLocalHTTP = !knownCharger && !isVehicleDriver && cap.http != null && hasHostField;
        // OAuth2 client_credentials drivers (e.g. MyUplink): identify via client_id/client_secret keys.
        var isApiCredsDriver = !isVehicleDriver && cap.http != null && !hasHostField && hasApiCredsField;
        var isCloudDriver = !knownCharger && !isVehicleDriver && !isApiCredsDriver && cap.http != null && !hasHostField &&
          (hasAuthField || Object.keys(dcfg).length === 0);
        if (isVehicleDriver) {
          var vcfg = d.config || {};
          // Match both the configured logical path and the catalog entry.
          // Repository-installed drivers may use a versioned/managed path, so
          // filename-only detection can misclassify VAG as TeslaBLEProxy and
          // render Proxy IP while hiding the VAG email fieldset.
          var isVAGVehicle = (d.lua || '').indexOf('vag_vehicle.lua') >= 0 ||
            !!(catalogEntry && catalogEntry.id === 'vag_vehicle');
          if (isVAGVehicle) {
            // Core merges the driver's DRIVER.http_hosts into the allowlist,
            // so the UI leaves capabilities.http.allowed_hosts as saved.

            // VAG EU Data Act is a cloud vehicle driver, not a
            // TeslaBLEProxy-style LAN driver. Brand is required by
            // vag_vehicle.lua and must be part of the row so the generic
            // connection probe receives it together with VIN and secrets.
            var vagBrand = String(vcfg.brand || '').toLowerCase();
            var vagHasPassword = d.has_password === true ||
              (typeof vcfg.password === 'string' && vcfg.password !== '');
            var vagPasswordBadge = vagHasPassword
              ? '<span class="creds-badge creds-saved">✓ Saved</span>'
              : '<span class="creds-badge creds-missing">⚠ Not saved</span>';
            html += '<fieldset><legend>VAG EU Data Act</legend>' +
              '<div class="field-row"><div>' +
              '<label>Brand ' + help('Brand account linked to this VIN on the VW Group EU Data Act portal.') + '</label>' +
              '<select data-path="drivers.' + idx + '.config.brand">' +
              '<option value=""' + (!vagBrand ? ' selected' : '') + '>Choose brand…</option>' +
              ['audi', 'volkswagen', 'skoda', 'seat', 'cupra'].map(function (brand) {
                var labels = { audi: 'Audi', volkswagen: 'Volkswagen', skoda: 'Škoda', seat: 'SEAT', cupra: 'Cupra' };
                return '<option value="' + brand + '"' + (vagBrand === brand ? ' selected' : '') + '>' + labels[brand] + '</option>';
              }).join('') +
              '</select>' +
              '</div><div>' +
              '<label>VIN ' + help('Vehicle Identification Number registered to the selected brand account.') + '</label>' +
              '<input type="text" data-path="drivers.' + idx + '.config.vin" value="' + escHtml(vcfg.vin || '') + '" placeholder="WAUZZZ…">' +
              '</div></div>' +
              '<div class="field-row"><div>' +
              '<label>Email ' + help('Email address for the selected VW Group brand account. VAG driver v0.2.0 and newer use it to renew the portal session automatically.') + '</label>' +
              '<input type="email" autocomplete="username" data-path="drivers.' + idx + '.config.email" value="' + escHtml(vcfg.email || '') + '" placeholder="name@example.com">' +
              '</div><div>' +
              '<label>Password ' + vagPasswordBadge + ' ' + help('Stored as a masked driver secret. Leave empty to keep an already saved password. VAG driver v0.2.0 and newer use it for automatic re-login.') + '</label>' +
              '<input type="password" autocomplete="current-password" data-path="drivers.' + idx + '.config.password" value="" placeholder="' +
                (vagHasPassword ? '•••••••• (leave empty to keep)' : 'enter account password') + '">' +
              '</div></div>' +
              '<p style="color:var(--text-dim);font-size:0.75rem;margin:8px 0 0">' +
              'VAG driver v0.2.0+ signs in again automatically when the portal session expires.' +
              '</p>' +
              '</fieldset>';
          } else {
            // TeslaBLEProxy-style drivers only need the LAN IP of the
            // proxy and the VIN it's paired to. "Verify connection"
            // makes the backend issue a one-shot vehicle_data poll so
            // the operator can confirm pairing before saving.
            html += '<fieldset><legend>Vehicle</legend>' +
              '<div class="field-row"><div>' +
              '<label>Proxy IP ' + help('LAN address of the TeslaBLEProxy. Bare IP uses port 8080; append ":port" to override (e.g. 192.168.1.50:1234).') + '</label>' +
              '<input type="text" class="tesla-ip-input" data-driver-idx="' + idx + '" data-path="drivers.' + idx + '.config.ip" value="' + escHtml(vcfg.ip || '') + '" placeholder="192.168.1.50 (or 192.168.1.50:1234)">' +
              '</div><div>' +
              '<label>VIN ' + help('Vehicle Identification Number the proxy is paired to.') + '</label>' +
              '<input type="text" data-path="drivers.' + idx + '.config.vin" value="' + escHtml(vcfg.vin || '') + '" placeholder="5YJ3E1EA1KF000000">' +
              '</div></div>' +
              '<div style="margin-top:8px;display:flex;gap:10px;align-items:center">' +
              '<button class="btn-add tesla-verify-btn" type="button" data-driver-idx="' + idx + '">Verify connection</button>' +
              '<span class="tesla-verify-status" data-driver-idx="' + idx + '" style="font-size:0.82rem;color:var(--text-dim)"></span>' +
              '</div>' +
              '</fieldset>';
          }
        }
        if (isLocalHTTP) {
          var isZap = (d.lua || '').indexOf('zap.lua') >= 0;
          if (isZap) {
            // Zap reads PV and battery only on opt-in. An unchecked box must
            // save false: Core treats a missing read_pv as PV that may report.
            d.config = d.config || {};
            if (d.config.read_pv == null) d.config.read_pv = false;
            if (d.config.read_battery == null) d.config.read_battery = false;
          }
          var lcfg = d.config || {};
          // NIBE-style local-API drivers (catalog apicreds + a connection port)
          // also need a username + an optional self-signed cert pin; plain
          // local-HTTP gateways (e.g. a P1 meter) keep just the Host field.
          // Backend auto-derives capabilities.http.allowed_hosts from config.host.
          var localCreds = caps.indexOf('apicreds') >= 0;
          var pin = (cap.http && cap.http.tls_pin_sha256) || '';
          // Render overlap controls for local HTTP gateways. The post-fetch
          // pass reveals each one only when the signed catalog says that the
          // gateway reports both the site meter and that DER kind.
          html += '<fieldset><legend>HTTP</legend>' +
            '<label>Host / IP ' + help('Hostname (e.g. zap.local) or IP address of the device. Prefer the device\'s mDNS (.local) name when it broadcasts one — it survives DHCP lease changes. If you use a raw IP, reserve it for the device in your router\'s DHCP settings so it can\'t change.') + '</label>' +
            '<input type="text" data-path="drivers.' + idx + '.config.host" value="' + escHtml(lcfg.host || '') + '" placeholder="zap.local">' +
            (isZap
              ? '<p class="zap-p1-note" style="margin:8px 0 0;font-size:0.82rem;color:var(--text-dim);line-height:1.45">This driver is the P1/HAN site meter by default. Prefer a native driver for inverters and batteries. Turn on a read below only when Zap is the only reader — a SolarEdge whose Modbus is closed, or an inverter on RS-485 that Zap already owns. Zap never writes.</p>' +
                '<label class="drv-read-pv" style="margin-top:8px;display:flex;align-items:center;gap:6px;font-weight:normal">' +
                '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.config.read_pv"' +
                (lcfg.read_pv ? ' checked' : '') + '>' +
                'Read PV from devices on this Zap ' +
                help('Pull generation from inverters Zap already talks to. Leave this off when a native inverter driver owns PV, so Combined does not count the same array twice.') +
                '</label>' +
                '<label class="drv-read-battery" style="margin-top:8px;display:flex;align-items:center;gap:6px;font-weight:normal">' +
                '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.config.read_battery"' +
                (lcfg.read_battery ? ' checked' : '') + '>' +
                'Read battery from devices on this Zap ' +
                help('Telemetry only. Zap never writes a setpoint. Leave this off when a native battery driver owns the same pack.') +
                '</label>'
              : '') +
            '<div class="drv-local-creds" data-drv-lua="' + escHtml(d.lua || '') + '"' + (localCreds ? '' : ' hidden') + '>' +
              '<label style="margin-top:8px">Username ' + help('Username for the device\'s local API (HTTP Basic auth). For NIBE this is the account the pump generates on its own screen when you enable the Local REST API (installer menu 7.5) — no myUplink account and no app are involved.') + '</label>' +
              '<input type="text" autocomplete="off" data-path="drivers.' + idx + '.config.username" value="' + escHtml(lcfg.username || '') + '" placeholder="local-api-user">' +
            '</div>' +
            '<label class="drv-disable-pv" data-drv-lua="' + escHtml(d.lua || '') + '" style="margin-top:8px;display:none;align-items:center;gap:6px;font-weight:normal">' +
              '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.config.disable_pv"' +
              (lcfg.disable_pv ? ' checked' : '') + '>' +
              'Disable PV readings ' +
              help('Use this gateway for the P1 meter only. When another driver already owns PV aggregation, set this so the two drivers don\'t double-count generation.') +
            '</label>' +
            '<label class="drv-disable-battery" data-drv-lua="' + escHtml(d.lua || '') + '" style="margin-top:8px;display:none;align-items:center;gap:6px;font-weight:normal">' +
              '<input type="checkbox" data-checkbox-path="drivers.' + idx + '.config.disable_battery"' +
              (lcfg.disable_battery ? ' checked' : '') + '>' +
              'Disable battery readings ' +
              help('Turn this on when another driver reports the same physical battery. It removes the duplicate battery and prevents Combined from counting its power twice.') +
            '</label>' +
            '<div class="drv-local-creds" data-drv-lua="' + escHtml(d.lua || '') + '"' + (localCreds ? '' : ' hidden') + '>' +
              '<label style="margin-top:8px">Certificate fingerprint (SHA-256) ' + help('Pin the device\'s self-signed HTTPS certificate by its SHA-256 fingerprint. Read it off the device itself: openssl s_client -connect <ip>:8443 | openssl x509 -noout -fingerprint -sha256 (the myUplink app shows the same value as "fingeravtryck", if you happen to use it). 64 hex chars; colons and case are ignored. Leave empty for normal certificate verification.') + '</label>' +
              '<input type="text" autocomplete="off" data-path="drivers.' + idx + '.capabilities.http.tls_pin_sha256" value="' + escHtml(pin) + '" placeholder="73d1ac81…bd9bf4eb (64 hex)" style="font-family:var(--mono);font-size:0.78rem">' +
            '</div>' +
            '</fieldset>';
        }
        if (isApiCredsDriver) {
          // OAuth2 authorization-code drivers (e.g. MyUplink). Numbered
          // setup steps + the exact Callback URL, then Client Identifier +
          // Client Secret rendered together with the SAME labels as the
          // MyUplink portal (so the two values don't get swapped). The
          // secret is masked (never echoed into the DOM); Connect completes
          // the one-time browser consent and the refresh_token is stored
          // server-side, flipping the badge to Connected.
          var acfg = d.config || {};
          // refresh_token is a config_secret: when saved it round-trips as a
          // masked placeholder (non-empty string), so a non-empty value here
          // means "consent completed".
          var connected = typeof acfg.refresh_token === 'string' && acfg.refresh_token !== '';
          var connBadge = connected
            ? '<span class="creds-badge creds-saved">✓ Connected</span>'
            : '<span class="creds-badge creds-missing">⚠ Not connected</span>';
          var secretSaved = typeof acfg.client_secret === 'string' && acfg.client_secret !== '';
          var secretBadge = secretSaved
            ? '<span class="creds-badge creds-saved">✓ Saved</span>'
            : '<span class="creds-badge creds-missing">⚠ Not saved</span>';
          var callbackURL = location.origin + '/api/oauth/myuplink/callback';
          // Field labels mirror the MyUplink portal exactly ("Client
          // Identifier" / "Client Secret") and sit together — same as the
          // portal's Credentials box — so the two values don't get swapped.
          html += '<fieldset><legend>MyUplink connection</legend>' +
            '<ol style="color:var(--fg-muted);font-size:0.78rem;line-height:1.6;margin:0 0 12px;padding-left:1.2em">' +
            '<li>Open the <a href="https://dev.myuplink.com/apps" target="_blank" rel="noopener" style="color:var(--accent-e)">MyUplink developer portal</a> → <b>Apps</b> → <b>Create new app</b>.</li>' +
            '<li>Set <b>Callback Url</b> to the address shown below (copy it exactly).</li>' +
            '<li>Copy the app\'s <b>Client Identifier</b> and <b>Client Secret</b> into the matching fields below.</li>' +
            '<li><b>Save</b> these settings, then click <b>Connect to MyUplink</b> and sign in.</li>' +
            '</ol>' +
            '<label>Callback URL ' + help('Paste this exact string into the "Callback Url" field of your MyUplink app. It must match the address you use to reach FTW.') + '</label>' +
            '<input type="text" class="myuplink-callback-url" value="' + escHtml(callbackURL) + '" readonly onclick="this.select()" style="font-family:var(--mono);font-size:0.8rem">' +
            '<label style="margin-top:8px">Client Identifier ' + help('The "Client Identifier" from your MyUplink app (a UUID like xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx). NOT the secret.') + '</label>' +
            '<input type="text" data-path="drivers.' + idx + '.config.client_id" value="' + escHtml(acfg.client_id || '') + '" placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx">' +
            '<label style="margin-top:8px">Client Secret ' + secretBadge + ' ' + help('The "Client Secret" from your MyUplink app. Stored masked; leave empty to keep the saved value.') + '</label>' +
            '<input type="password" autocomplete="off" data-path="drivers.' + idx + '.config.client_secret" value="" placeholder="' + (secretSaved ? '•••••••• (leave empty to keep)' : 'paste Client Secret') + '">' +
            '<label style="margin-top:8px">OAuth scope ' + help('Advanced. Default is WRITESYSTEM READSYSTEM offline_access because MyUplink can reject read-only authorization. The driver remains read-only. Use READSYSTEM offline_access only if your MyUplink app accepts it.') + '</label>' +
            '<input type="text" data-path="drivers.' + idx + '.config.oauth_scope" value="' + escHtml(acfg.oauth_scope || '') + '" placeholder="WRITESYSTEM READSYSTEM offline_access">' +
            '<div style="margin-top:12px;display:flex;gap:10px;align-items:center;flex-wrap:wrap">' +
            '<button class="btn-add myuplink-connect-btn" type="button" data-driver-idx="' + idx + '" data-driver-name="' + escHtml(d.name || '') + '">Connect to MyUplink</button>' +
            connBadge +
            '<span class="myuplink-connect-status" data-driver-idx="' + idx + '" style="font-size:0.82rem;color:var(--text-dim)"></span>' +
            '</div>' +
            // Manual fallback: when the automatic redirect can't reach this
            // device (or the portal rejected an http LAN
            // callback), the operator copies the redirected URL from the
            // address bar and pastes it here. The Pi exchanges the code over
            // its own outbound HTTPS, so no inbound callback is needed.
            '<details style="margin-top:10px">' +
            '<summary style="cursor:pointer;font-size:0.8rem;color:var(--text-dim)">Not redirected back? Paste the URL instead</summary>' +
            '<p style="color:var(--text-dim);font-size:0.72rem;margin:6px 0">After signing in at MyUplink, copy the full address from your browser\'s address bar and paste it here if the page did not return to FTW.</p>' +
            '<input type="text" class="myuplink-manual-url" data-driver-idx="' + idx + '" placeholder=".../api/oauth/myuplink/callback?code=...&amp;state=..." style="font-family:var(--mono);font-size:0.78rem">' +
            '<button class="btn-add myuplink-manual-btn" type="button" data-driver-idx="' + idx + '" style="margin-top:6px">Complete connection</button>' +
            '</details>' +
            '</fieldset>';
        }
        html += connectionFieldset(d, catalogEntry, idx, help, escHtml);
        // Slot for catalog-declared config_secrets (e.g. sonnen Auth-Token).
        // Filled by the after() pass once /api/drivers/catalog has resolved.
        html += '<div class="drv-secrets-slot" data-driver-idx="' + idx + '"></div>';
        // Slot for a catalog-declared opt-in write path. Empty markup until
        // the after() pass sees the driver declare one, which is deliberate:
        // an inert hidden fieldset would still have its inputs captured on
        // save, writing a write-block into the config of every driver that
        // has no write path at all.
        html += '<div class="drv-write-slot" data-driver-idx="' + idx + '"></div>';
        if (isCloudDriver) {
          var cfg = d.config || {};
          var hasPw = d.has_password === true;
          var pwBadge = hasPw
            ? '<span class="creds-badge creds-saved">✓ Saved</span>'
            : '<span class="creds-badge creds-missing">⚠ Not saved</span>';
          html += '<fieldset><legend>Cloud credentials</legend>' +
            '<div class="field-row"><div>' +
            '<label>Email ' + help('Account email for the cloud service.') + '</label>' +
            '<input type="text" data-path="drivers.' + idx + '.config.email" value="' + escHtml(cfg.email || '') + '">' +
            '</div><div>' +
            '<label>Password ' + pwBadge + '</label>' +
            '<input type="password" data-path="drivers.' + idx + '.config.password" value="" ' +
              'placeholder="' + (hasPw ? '•••••••• (leave empty to keep)' : 'enter password') + '">' +
            '</div></div>' +
            '<div class="field-row" style="align-items:flex-end"><div style="flex:1">' +
            '<label>Charger ' + help('Click Connect to load chargers from your account.') + '</label>' +
            '<select id="ev-charger-select-' + idx + '" data-path="drivers.' + idx + '.config.serial">' +
            (cfg.serial
              ? '<option value="' + escHtml(cfg.serial) + '" selected>' + escHtml(cfg.serial) + '</option>'
              : '<option value="">(not connected)</option>') +
            '</select>' +
            '</div><div>' +
            '<button class="btn-add ev-connect-btn" type="button" data-driver-idx="' + idx + '">Connect</button>' +
            '</div></div>' +
            '<span id="ev-connect-status-' + idx + '" style="font-size:0.8rem;color:var(--text-dim)"></span>' +
            '</fieldset>';
        }
        html += '<div class="driver-test-panel">' +
          '<button class="btn-add driver-test-btn" type="button" data-driver-idx="' + idx + '">Check connection</button>' +
          '<span class="driver-test-status" data-driver-idx="' + idx + '"></span>' +
          '<div class="driver-test-output" data-driver-idx="' + idx + '" hidden></div>' +
          '</div>';
        html += '</div>';
      });
      html += '</div>';
      return html;
    },
    after: function (ctx) {
      var config = ctx.config;
      var bodyEl = ctx.bodyEl;
      var escHtml = ctx.escHtml;
      var help = ctx.help;

      // Live readings, so the card says "Connected · reading grid, solar &
      // battery" instead of a driver version. A missing status leaves
      // "Not read yet".
      apiFetch("/api/status").then(function (r) {
        return r && r.ok ? r.json() : null;
      }).then(function (status) {
        var live = (status && status.drivers) || {};
        bodyEl.querySelectorAll("[data-device-status]").forEach(function (el) {
          var name = el.getAttribute("data-device-status");
          var line = statusLine(live[name]);
          el.textContent = line.text;
          el.className = "device-status-pill is-" + line.state;
        });
      }).catch(function () {});

      bodyEl.querySelectorAll(".device-meter-choice input").forEach(function (input) {
        input.addEventListener("change", function () {
          var any = false;
          bodyEl.querySelectorAll(".device-meter-choice input").forEach(function (box) {
            if (box.checked) any = true;
          });
          var callout = document.getElementById("device-meter-callout");
          if (callout) callout.hidden = any;
        });
      });
      var driverLab = bodyEl.querySelector("[data-driver-lab]");
      if (driverLab && S.mountDriverLab) S.mountDriverLab(driverLab, apiFetch);

      function moduleOptions(slot) {
        var versions = slot.querySelector(".drv-module-versions");
        return {
          driverName: slot.dataset.driverName,
          overridden: versions && versions.dataset.source === "local",
          runningSource: versions && versions.dataset.source,
          runningVersion: versions && versions.dataset.runningVersion,
          logicalPath: versions && versions.dataset.logicalPath,
          versionsEl: versions,
          headlineEl: slot.querySelector(".drv-module-headline"),
          detailEl: slot.querySelector(".drv-module-detail"),
          readOnlyEl: slot.querySelector(".drv-module-readonly"),
          readOnlyNoteEl: slot.querySelector(".drv-module-readonly-note"),
          onPathChanged: function (previous, next) {
            config.drivers.forEach(function (driver, idx) {
              if (driver.name !== slot.dataset.driverName || driver.lua !== previous) return;
              driver.lua = next;
              var input = bodyEl.querySelector('[data-path="drivers.' + idx + '.lua"]');
              if (input && input.value === previous) input.value = next;
            });
            var meta = slot.parentElement.querySelector(".device-meta");
            if (meta && previous) meta.textContent = meta.textContent.replace(previous, next);
            slot.dataset.drvLua = next;
          }
        };
      }

      // The full test reply, in the shared words of device-flow.js.
      function renderProbeOutput(res) {
        return flow().probeHTML(res, escHtml);
      }

      // Driver catalog picker — fetch async, render into select.
      function syncCatalogProfilePicker() {
        var picker = document.getElementById("driver-catalog-picker");
        var wrap = document.getElementById("driver-catalog-profile-wrap");
        var profileSelect = document.getElementById("driver-catalog-profile");
        if (!picker || !wrap || !profileSelect) return;
        var chosen = picker.options[picker.selectedIndex];
        var entry = chosen ? { id: chosen.dataset.id, version: chosen.dataset.version } : null;
        var profiles = configProfilesFor(entry);
        wrap.hidden = profiles.length === 0;
        // A list refresh with the same driver chosen keeps the chosen profile;
        // its default carries another Unit ID.
        var keptProfile = profileSelect.value;
        profileSelect.innerHTML = "";
        profiles.forEach(function (profile) {
          var opt = document.createElement("option");
          opt.value = profile.value;
          opt.textContent = profile.label + " · Unit ID " + profile.unitId;
          profileSelect.appendChild(opt);
        });
        if (profiles.some(function (profile) { return profile.value === keptProfile; })) {
          profileSelect.value = keptProfile;
        }
      }

      function populateCatalogPicker(entries, channel) {
        var sel = document.getElementById("driver-catalog-picker");
        if (!sel) return;
        // Channel drivers can join after the operator has chosen a card.
        var kept = sel.value;
        sel.innerHTML = "";
        if (entries.length === 0) {
          sel.innerHTML = "<option value=''>(no drivers found)</option>";
          return;
        }
        // Nothing is chosen until the operator chooses. A select takes its
        // first option on its own, which with cards means one sits silently
        // outlined and Add would fetch a driver nobody asked for.
        sel.appendChild(document.createElement("option"));
        entries.forEach(function (e) {
          var opt = document.createElement("option");
          opt.value = e.path;
          var protoLabel = (e.protocols || []).join("+");
          opt.textContent = (e.name || e.filename) + "  —  " + (e.manufacturer || "?") + "  [" + protoLabel + "]" + (e.version ? "  v" + e.version : "");
          opt.dataset.protocols = protoLabel;
          opt.dataset.capabilities = JSON.stringify(e.capabilities || []);
          opt.dataset.id = e.id || "";
          opt.dataset.version = e.version || "";
          // "release" runs the bundled file; "stable" and "beta" are fetched
          // from the signed channel when the device is added.
          opt.dataset.channel = e.channel || channel || "release";
          opt.dataset.repositoryId = e.repository_id || "";
          opt.dataset.httpHosts = (e.http_hosts || []).join(",");
          opt.dataset.connectionHost = (e.connection_defaults && e.connection_defaults.host) || "";
          opt.dataset.connPort = (e.connection_defaults && e.connection_defaults.port) || "";
          opt.dataset.readOnly = e.read_only ? "true" : "false";
          sel.appendChild(opt);
        });
        if (kept) sel.value = kept;
        S.catalogEntries = entries;
        renderCatalogCards(entries);
        syncCatalogProfilePicker();
      }

      function renderCatalogCards(entries) {
        var host = document.getElementById("driver-catalog-results");
        var search = document.getElementById("driver-catalog-search");
        var picker = document.getElementById("driver-catalog-picker");
        if (!host || !picker) return;

        var query = (search && search.value || "").trim();
        var choices = S.chargerSetup ? entries.filter(function (entry) {
          return (entry.capabilities || []).indexOf('ev') >= 0;
        }) : entries;
        var matches = flow().search(choices, query);

        host.textContent = "";
        if (matches.length === 0) {
          var empty = document.createElement("div");
          empty.className = "drv-version-detail";
          empty.textContent = "No driver matches “" + query + "”. " +
            "Try the manufacturer, or the model printed on the unit.";
          host.appendChild(empty);
          return;
        }

        matches.forEach(function (e) {
          host.appendChild(catalogCard(e, picker, host, entries));
        });
      }

      function catalogCard(e, picker, host, entries) {
        return flow().card(e, {
          chosen: picker.value === e.path,
          // Choosing a charger needs its name, not a list of DER kinds.
          hideCapabilities: !!S.chargerSetup,
          onChoose: function () {
            picker.value = e.path;
            // The rest of the form listens to the select, so tell it the value
            // moved rather than only setting it.
            picker.dispatchEvent(new Event("change", {bubbles: true}));
            renderCatalogCards(entries);
          }
        });
      }

      apiFetch("/api/drivers/catalog").then(function (r) { return r.json(); }).then(function (data) {
        rememberRunBy(data);
        var entries = (data && data.entries) || [];
        // Capability-driven reveal: show the Disable-PV checkbox only
        // on drivers whose catalog entry advertises BOTH meter and pv.
        // Other drivers can't double-count generation, so the toggle
        // would be meaningless. Looking up by `d.lua` ties the UI to
        // what the driver itself declares, not a hard-coded list.
        var byLua = {};
        entries.forEach(function (e) { if (e && e.path) byLua[e.path] = e; });
        // Cache by-lua so the synchronous render pass can detect
        // catalog-driven driver kinds (e.g. "vehicle") on re-renders
        // without waiting for the fetch to resolve again.
        S.catalogByLua = byLua;
        bodyEl.querySelectorAll(".driver-module-status").forEach(function (slot) {
          var entry = byLua[slot.getAttribute("data-drv-lua")];
          if (!entry) return;
          var source = entry.source || "bundled";
          var version = entry.installed_version || entry.version || "unknown";
          var summary = runningSummary(entry);
          // What is running, in words: which version, where the file came
          // from, and how well tested it is. The catalog has carried
          // verification_status all along and this view never showed it, so an
          // operator could update onto an untested driver without being told.
          var html = '<span class="creds-badge drv-module-headline">' + escHtml(summary.headline) + '</span>' +
            ' <span class="drv-module-detail">' + escHtml(summary.detail) + '</span>';
          // Always present, hidden when it does not apply, so a switch can
          // show or hide it: whether a driver may control anything differs
          // between versions of the same driver.
          html += ' <span class="creds-badge drv-module-readonly"' +
            (entry.read_only ? '' : ' style="display:none"') + '>reads only</span>';
          // Versions is the one place a driver version is seen and changed.
          // Nothing here announces a newer one: a new driver does not light
          // up, the owner looks when they want to and picks.
          html += ' <button class="btn-add drv-module-versions" type="button" data-driver-id="' +
            escHtml(entry.id) + '" data-source="' + escHtml(source) + '" data-running-version="' +
            escHtml(version) + '" data-logical-path="' + escHtml(entry.path) + '">Versions</button>';
          // A driver is one Lua file and the repository is the source of
          // truth, but from here there was no way to read the code that is
          // running -- so a fix for someone's inverter stayed on their machine.
          html += ' <button class="btn-add drv-module-source" type="button" data-driver-id="' +
            escHtml(entry.id) + '">Source</button>';
          html += ' <span class="drv-module-action"></span>';
          // A charger, battery, car or heat pump that FTW only reads says so
          // in words, with the driver's own reason. Present but hidden for
          // other drivers, so a version switch can show it.
          var readOnly = readOnlyNote(entry);
          html += '<p class="drv-module-readonly-note read-only-note" role="note"' + (readOnly ? '' : ' hidden') + '>' +
            escHtml(readOnlySentence(readOnly)) + '</p>';
          html += '<div class="drv-module-versions-panel" style="display:none;margin-top:6px"></div>';
          html += '<div class="drv-module-source-panel" style="display:none;margin-top:6px"></div>';
          slot.innerHTML = html;
          if (S.tieLabels) S.tieLabels(slot);
        });
        bodyEl.querySelectorAll(".drv-module-versions").forEach(function (btn) {
          btn.addEventListener("click", function () {
            var panel = btn.parentElement.querySelector(".drv-module-versions-panel");
            if (!panel) return;
            if (panel.style.display !== "none") { panel.style.display = "none"; return; }
            panel.style.display = "block";
            panel.textContent = "Loading versions…";
            var id = btn.dataset.driverId;
            apiFetch("/api/device_repository/drivers/" + encodeURIComponent(id) + "/versions")
              .then(function (r) {
                return r.json().then(function (body) {
                  if (!r.ok) throw new Error(body.error || "could not list versions");
                  return body;
                });
              })
              .then(function (body) {
                renderVersionPicker(panel, id, body, moduleOptions(btn.parentElement));
              })
              .catch(function (err) { panel.textContent = err.message; });
          });
        });
        bodyEl.querySelectorAll(".drv-module-source").forEach(function (btn) {
          btn.addEventListener("click", function () {
            var panel = btn.parentElement.querySelector(".drv-module-source-panel");
            if (!panel) return;
            if (panel.style.display !== "none") { panel.style.display = "none"; return; }
            panel.style.display = "block";
            panel.textContent = "Loading source…";
            var id = btn.dataset.driverId;
            apiFetch("/api/drivers/" + encodeURIComponent(id) + "/source")
              .then(function (r) {
                return r.json().then(function (body) {
                  if (!r.ok) throw new Error(body.error || "could not read the driver");
                  return body;
                });
              })
              .then(function (body) { renderDriverSource(panel, body); })
              .catch(function (err) { panel.textContent = err.message; });
          });
        });
        bodyEl.querySelectorAll(".drv-profile-slot").forEach(function (slot) {
          var dIdx = parseInt(slot.getAttribute("data-driver-idx"), 10);
          var d = config.drivers[dIdx];
          if (!d || !d.lua) return;
          var entry = byLua[d.lua];
          var profiles = configProfilesFor(entry);
          if (profiles.length === 0) return;
          var current = (d.config && d.config.profile) || profiles[0].value;
          var fs = '<fieldset><legend>Driver profile</legend>' +
            '<label>Register profile ' + help('Choose the register map for this GoodWe model. Changing the profile also fills its usual Unit ID; you can edit that ID before saving.') + '</label>' +
            '<select class="drv-profile-select" data-driver-idx="' + dIdx + '" data-path="drivers.' + dIdx + '.config.profile">';
          profiles.forEach(function (profile) {
            fs += '<option value="' + escHtml(profile.value) + '"' + (profile.value === current ? ' selected' : '') + '>' +
              escHtml(profile.label + " · Unit ID " + profile.unitId) + '</option>';
          });
          fs += '</select></fieldset>';
          slot.innerHTML = fs;
          if (S.tieLabels) S.tieLabels(slot);
          var select = slot.querySelector(".drv-profile-select");
          if (select) ctx.rememberFieldValue(select);
          if (select) select.addEventListener("change", function () {
            var selected = profileByValue(profiles, select.value);
            var unitInput = bodyEl.querySelector('[data-path="drivers.' + dIdx + '.capabilities.modbus.unit_id"]');
            if (selected && unitInput) unitInput.value = String(selected.unitId);
          });
        });
        // Populate per-driver secret inputs (api_token, etc.) using the
        // catalog's config_secrets list. Each input uses the standard
        // data-path="drivers.<idx>.config.<key>" so the settings shell
        // saves it back into config.drivers[idx].config[key] like any
        // other form field. Empty existing values render as empty
        // password inputs; the `has_<key>` mirror for masked-saved
        // semantics is intentionally not modeled here — operators can
        // re-enter the token if they need to rotate it.
        bodyEl.querySelectorAll(".drv-secrets-slot").forEach(function (slot) {
          var dIdx = parseInt(slot.getAttribute("data-driver-idx"), 10);
          var d = config.drivers[dIdx];
          if (!d || !d.lua) return;
          var entry = byLua[d.lua];
          var secrets = (entry && entry.config_secrets) || [];
          var dcfg = d.config || {};
          if (flow().connectionKind(d, entry) === 'myenergi_zappi') {
            secrets = secrets.filter(function (key) { return key !== 'api_key'; });
          }
          // OAuth apicreds drivers (client_id/client_secret) render the
          // Client Secret in their own "MyUplink connection" fieldset, and
          // the refresh_token is managed by the Connect flow — never hand-
          // entered. Drop both from the generic Secrets section so the
          // secret isn't duplicated and a confusing "Refresh Token" input
          // doesn't appear.
          var isApiCreds = Object.prototype.hasOwnProperty.call(dcfg, 'client_id') ||
                           Object.prototype.hasOwnProperty.call(dcfg, 'client_secret');
          if (isApiCreds) {
            secrets = secrets.filter(function (k) {
              return k !== 'client_secret' && k !== 'refresh_token';
            });
          }
          // VAG v0.2.0+ renders email/password in its dedicated fieldset.
          // Cookie is retained in config as a legacy fallback for older
          // Core/driver versions, but it is not part of the normal UI.
          // Do not delete or overwrite an already saved cookie here.
          var isVAG = (d.lua || '').indexOf('vag_vehicle.lua') >= 0 ||
            !!(entry && entry.id === 'vag_vehicle');
          if (isVAG) {
            secrets = secrets.filter(function (k) { return k !== 'cookie'; });
          }

          // Cloud credentials already render config.password. A second
          // Secrets field bound to the same path (Easee, Zaptec) saves
          // whichever input is read last and shows the wrong hint.
          if (bodyEl.querySelector('[data-path="drivers.' + dIdx + '.config.password"]')) {
            secrets = secrets.filter(function (k) { return k !== 'password'; });
          }
          if (secrets.length === 0) return;
          var fs = '<fieldset><legend>Secrets</legend>';
          secrets.forEach(function (key) {
            // Title-case, keep the raw key for the data-path attribute.
            // BOTH go through ctx.escHtml — config_secrets ultimately
            // comes from driver-authored Lua and a hostile/malformed
            // key containing < or > would otherwise be parsed as
            // markup when we innerHTML this fieldset. Same for the
            // value-readback branch (paranoia: the masked placeholder
            // is server-controlled, but a downstream change might
            // make this user-controlled).
            var label = key.replace(/_/g, " ").replace(/\b\w/g, function (c) { return c.toUpperCase(); });
            // Render the input EMPTY regardless of stored value — the
            // value coming back from /api/config is the masked
            // placeholder anyway (api masks driver config_secrets on
            // GET), but inserting any value into a `value=""` attribute
            // exposes it in the DOM/HTML. Mirror the cloud-password
            // pattern instead: empty input + saved/missing badge.
            // config_secrets come back masked: a non-empty value means the api
            // sent the placeholder (e.g. api_token). For the "password" key the
            // api blanks config.password but sets the driver-level has_password
            // flag, so honour that too — otherwise a saved password reads as unset.
            var saved = (typeof dcfg[key] === "string" && dcfg[key] !== "") ||
                        (key === "password" && d.has_password === true);
            var badge = saved
              ? '<span class="creds-badge creds-saved">✓ Set — not shown here</span>'
              : '<span class="creds-badge creds-missing">⚠ Not set</span>';
            var placeholder = saved
              ? "•••••••• (leave empty to keep)"
              : "Paste from device web UI";
            fs +=
              '<label>' + escHtml(label) + ' ' + badge + '</label>' +
              '<input type="password" autocomplete="off" ' +
              'data-path="drivers.' + dIdx + '.config.' + escHtml(key) + '" ' +
              'value="" placeholder="' + escHtml(placeholder) + '">';
          });
          fs += '</fieldset>';
          slot.innerHTML = fs;
          if (S.tieLabels) S.tieLabels(slot);
        });
        // Opt-in write paths the installed driver declares. See
        // fillWriteSlot: nothing is rendered for a driver that declares none.
        bodyEl.querySelectorAll(".drv-write-slot").forEach(function (slot) {
          var dIdx = parseInt(slot.getAttribute("data-driver-idx"), 10);
          var d = config.drivers[dIdx];
          if (!d || !d.lua) return;
          fillWriteSlot(slot, d, byLua[d.lua], {idx: dIdx, help: help, escHtml: escHtml});
        });
        bodyEl.querySelectorAll(".drv-disable-pv").forEach(function (lbl) {
          var lua = lbl.getAttribute("data-drv-lua") || "";
          if (lua.indexOf("zap.lua") >= 0) return;
          var entry = lua && byLua[lua];
          if (!entry) return;
          var caps = entry.capabilities || [];
          if (caps.indexOf("meter") >= 0 && caps.indexOf("pv") >= 0) {
            lbl.style.display = "flex";
          }
        });
        bodyEl.querySelectorAll(".drv-disable-battery").forEach(function (lbl) {
          var lua = lbl.getAttribute("data-drv-lua") || "";
          if (lua.indexOf("zap.lua") >= 0) return;
          var entry = lua && byLua[lua];
          if (!entry) return;
          var caps = entry.capabilities || [];
          if (caps.indexOf("meter") >= 0 && caps.indexOf("battery") >= 0) {
            lbl.style.display = "flex";
          }
        });
        bodyEl.querySelectorAll(".driver-battery-capacity").forEach(function (wrap) {
          var lua = wrap.getAttribute("data-drv-lua");
          var entry = lua && byLua[lua];
          var caps = (entry && entry.capabilities) || [];
          var show = caps.indexOf("battery") >= 0 && !(entry && entry.read_only);
          wrap.hidden = !show;
          wrap.style.display = show ? "" : "none";
        });
        bodyEl.querySelectorAll(".device-display-name").forEach(function (el) {
          var card = el.closest && el.closest(".device-item");
          var idx = card ? parseInt(card.getAttribute("data-device-idx"), 10) : -1;
          var driver = config.drivers && config.drivers[idx];
          if (!driver) return;
          el.textContent = displayName(driver, byLua[driver.lua]);
        });
        bodyEl.querySelectorAll(".device-meter-choice").forEach(function (lbl) {
          var lua = lbl.getAttribute("data-drv-lua") || "";
          var entry = lua && byLua[lua];
          if (!entry) return;
          var input = lbl.querySelector && lbl.querySelector("input");
          var show = driverMeasuresGrid(entry) || (input && input.checked);
          lbl.hidden = !show;
          if (lbl.style) lbl.style.display = show ? "" : "none";
        });
        var useMeter = document.getElementById("device-meter-use");
        if (useMeter && noSiteMeter(config.drivers)) {
          var pick = -1;
          (config.drivers || []).forEach(function (driver, i) {
            if (pick >= 0) return;
            if (driverMeasuresGrid(byLua[driver.lua])) pick = i;
          });
          if (pick >= 0) {
            useMeter.hidden = false;
            useMeter.textContent = "Turn on grid measurement for " + displayName(config.drivers[pick], byLua[config.drivers[pick].lua]);
            useMeter.onclick = function () {
              ctx.captureCurrentTab();
              config.drivers.forEach(function (driver, i) { driver.is_site_meter = i === pick; });
              ctx.renderTab("devices");
            };
          }
        }
        // Local-API credential fields (username + cert pin) reveal only for
        // drivers whose catalog declares apicreds — done post-fetch so a first
        // render before the catalog resolves doesn't drop them.
        bodyEl.querySelectorAll(".drv-local-creds").forEach(function (wrap) {
          var lua = wrap.getAttribute("data-drv-lua");
          var entry = lua && byLua[lua];
          var caps = (entry && entry.capabilities) || [];
          wrap.hidden = caps.indexOf("apicreds") < 0;
        });
        populateCatalogPicker(entries, "release");
        // Every driver in the signed channel joins the list without a click.
        // This reads the box's own copy, which Core refreshes once a day.
        fetchCatalog("/api/device_repository/catalog").then(function (data) {
          addChannelEntries(channelEntries(data, "stable"));
        }).catch(function () {});
      });

      // The guide's network scan. Use picks the driver the scan recognised;
      // otherwise the owner picks it, and Add selected takes the address.
      var scanBtn = document.getElementById("device-scan");
      if (scanBtn) scanBtn.addEventListener("click", function () {
        var statusEl = document.getElementById("device-scan-status");
        var resultsEl = document.getElementById("device-scan-results");
        statusEl.textContent = "Scanning your network…";
        resultsEl.hidden = true;
        scanBtn.disabled = true;
        flow().scan(apiFetch).then(function (found) {
          if (!found.length) {
            statusEl.textContent = "Nothing found. Find your device below.";
            return;
          }
          statusEl.textContent = found.length === 1 ? "1 device found." : found.length + " devices found.";
          resultsEl.textContent = "";
          found.forEach(function (d) {
            var row = document.createElement("div");
            row.className = "scan-found";
            var text = document.createElement("span");
            text.textContent = flow().scanLabel(d);
            var use = document.createElement("button");
            use.type = "button";
            use.className = "btn-add";
            use.textContent = "Use";
            use.addEventListener("click", function () { useScanned(d); });
            row.appendChild(text);
            row.appendChild(use);
            resultsEl.appendChild(row);
          });
          resultsEl.hidden = false;
        }).catch(function (err) {
          statusEl.textContent = "The scan failed: " + err.message + ". Find your device below.";
        }).finally(function () { scanBtn.disabled = false; });
      });

      function useScanned(d) {
        S.scanPick = d;
        var forEl = document.getElementById("device-scan-for");
        var where = (d.hostname || d.ip) + ":" + d.port;
        var entry = flow().scanEntry(S.catalogEntries || [], d);
        var picker = document.getElementById("driver-catalog-picker");
        if (entry && picker) {
          picker.value = entry.path;
          picker.dispatchEvent(new Event("change", {bubbles: true}));
          // Narrow the list to the chosen driver, so its card shows chosen.
          var search = document.getElementById("driver-catalog-search");
          if (search) search.value = entry.name || flow().title(entry);
          renderCatalogCards(S.catalogEntries || []);
          forEl.textContent = "Add selected adds " + flow().title(entry) + " at " + where + ".";
        } else {
          forEl.textContent = "Choose the driver for " + where + " below, then Add selected.";
        }
        forEl.hidden = false;
      }

      // Filtering happens over the catalog already fetched, so typing costs
      // nothing and there is no debounce to get wrong.
      var catalogSearch = document.getElementById("driver-catalog-search");
      if (catalogSearch) catalogSearch.addEventListener("input", function () {
        renderCatalogCards(S.catalogEntries || []);
      });

      // The release carries a set of drivers; the signed channel has more.
      // They join the same list, marked by where they come from, and nothing
      // changes until one is added. Versions of a driver already listed are
      // not added here; those are chosen per device under Versions.
      function channelEntries(data, channel) {
        return ((data && data.entries) || []).map(function (candidate) {
          var signed = (candidate && candidate.driver) || {};
          return Object.assign({}, signed.metadata || {}, {
            id: signed.id,
            path: signed.path,
            filename: signed.filename,
            version: signed.version,
            read_only: signed.read_only,
            channel: channel,
            repository_id: candidate.repository_id || ""
          });
        });
      }
      // Adds the channel drivers the list lacks and returns them.
      function addChannelEntries(candidates) {
        var listed = S.catalogEntries || [];
        var known = {};
        listed.forEach(function (e) { known[e.id] = true; known[e.filename] = true; });
        var added = [];
        candidates.forEach(function (e) {
          if (!e.id || known[e.id] || known[e.filename]) return;
          known[e.id] = true;
          known[e.filename] = true;
          added.push(e);
        });
        if (added.length) populateCatalogPicker(listed.concat(added), "release");
        return added;
      }
      function fetchCatalog(path) {
        return apiFetch(path).then(function (r) {
          return r.json().then(function (body) { if (!r.ok) throw new Error(body.error || "driver catalog failed"); return body; });
        });
      }
      var moreDrivers = document.getElementById("driver-catalog-more");
      if (moreDrivers) moreDrivers.addEventListener("click", function () {
        var status = document.getElementById("driver-catalog-more-status");
        moreDrivers.disabled = true;
        if (status) status.textContent = "Checking the signed channels…";
        // Either channel can be unreachable; what the other one lists still
        // counts.
        Promise.allSettled([
          fetchCatalog("/api/device_repository/catalog"),
          fetchCatalog("/api/device_repository/catalog?channel=beta")
        ]).then(function (settled) {
          var failed = settled.filter(function (r) { return r.status !== "fulfilled"; });
          if (failed.length === settled.length) throw failed[0].reason;
          var results = settled.map(function (r) { return r.status === "fulfilled" ? r.value : null; });
          var added = addChannelEntries(channelEntries(results[0], "stable").concat(channelEntries(results[1], "beta")));
          var beta = added.filter(function (e) { return e.channel === "beta"; }).length;
          var parts = [];
          if (added.length > beta) parts.push((added.length - beta) + " from the driver channel");
          if (beta) parts.push(beta + " in testing, marked beta");
          // The reason is what lets an owner, or whoever helps them, fix it.
          var note = failed.length ? " " + (results[1] ? "The driver channel" : "The beta channel") +
            " failed: " + ((failed[0].reason && failed[0].reason.message) || "no answer") + "." : "";
          if (status) status.textContent = (added.length === 0
            ? "The list already has every signed driver."
            : "Added " + parts.join(" and ") + ".") + note;
        }).catch(function (err) {
          if (status) status.textContent = err.message;
          moreDrivers.disabled = false;
        });
      });

      var catalogPicker = document.getElementById("driver-catalog-picker");
      if (catalogPicker) catalogPicker.addEventListener("change", syncCatalogProfilePicker);

      var btn = document.getElementById("driver-catalog-add");
      if (btn) btn.addEventListener("click", function () {
        var sel = document.getElementById("driver-catalog-picker");
        var nameEl = document.getElementById("driver-catalog-name");
        if (!sel || !sel.value) {
          // Doing nothing silently reads as a broken button.
          var results = document.getElementById("driver-catalog-results");
          if (results) {
            var say = results.querySelector(".drv-catalog-hint") ||
              results.insertBefore(document.createElement("div"), results.firstChild);
            say.className = "drv-catalog-hint drv-version-detail";
            say.textContent = "Pick a device above first.";
          }
          return;
        }
        ctx.captureCurrentTab();
        var chosen = sel.options[sel.selectedIndex];
        var name = (nameEl.value || "").trim() || chosen.dataset.id || ("driver-" + config.drivers.length);
        var entry = (S.catalogEntries || []).filter(function (e) { return e.path === sel.value; })[0] ||
          (S.catalogByLua || {})[sel.value];
        if (!entry) return;
        var profileSelect = document.getElementById("driver-catalog-profile");
        // The same driver block the setup guide adds, from device-flow.js.
        var driver = flow().newDriver(entry, { name: name, profile: profileSelect && profileSelect.value });
        // A device chosen from the scan arrives with the address it answered on.
        if (S.scanPick) {
          flow().setAddress(driver, entry, { host: flow().scanHost(S.scanPick), port: S.scanPick.port });
          S.scanPick = null;
        }
        if (defaultSiteMeter(entry, config.drivers, S.chargerSetup)) driver.is_site_meter = true;
        var finishAdd = function () {
          config.drivers.push(driver);
          if (S.chargerSetup) S.chargerSetupPending = driver.name;
          ctx.renderTab("devices");
          revealAddedDevice(config.drivers.length - 1);
        };
        var fromChannel = chosen.dataset.channel === "beta" || chosen.dataset.channel === "stable";
        if (!fromChannel) {
          finishAdd();
          return;
        }
        btn.disabled = true;
        btn.textContent = "Fetching the signed driver…";
        apiFetch("/api/device_repository/drivers/" + encodeURIComponent(chosen.dataset.id) + "/install", {
          method: "POST", headers: {"Content-Type":"application/json"},
          body: JSON.stringify(chosen.dataset.channel === "beta"
            ? {channel: "beta", version: chosen.dataset.version}
            : {repository_id: chosen.dataset.repositoryId, version: chosen.dataset.version})
        }).then(function (r) {
          return r.json().then(function (body) { if (!r.ok) throw new Error(body.error || "driver install failed"); return body; });
        }).then(finishAdd).catch(function (err) {
          window.alert("Driver install failed: " + err.message);
          btn.disabled = false;
          btn.textContent = "+ Add selected";
        });
      });

      var continueCharging = document.getElementById('charger-setup-continue');
      if (continueCharging) {
        bodyEl.querySelectorAll('.device-meta,.driver-module-status,.device-core-row').forEach(function (element) { element.hidden = true; element.style.display = 'none'; });
        var name = document.getElementById('driver-catalog-name');
        if (name) name.placeholder = 'e.g. garage';
        var picker = document.getElementById('driver-catalog-picker');
        if (picker) picker.closest('fieldset').querySelectorAll(':scope > p').forEach(function (paragraph) { paragraph.hidden = true; });
        var pendingIndex = (config.drivers || []).findIndex(function (device) { return device.name === S.chargerSetupPending; });
        var connectionInput = bodyEl.querySelector('[data-path="drivers.' + pendingIndex + '.config.email"]') || bodyEl.querySelector('[data-path="drivers.' + pendingIndex + '.config.host"]');
        var connectionBox = connectionInput && connectionInput.closest('fieldset');
        if (connectionBox) {
          connectionBox.appendChild(continueCharging);
          connectionBox.appendChild(document.getElementById('charger-setup-status'));
        }
      }
      if (continueCharging) continueCharging.addEventListener('click', function () {
        ctx.captureCurrentTab();
        var charger = (config.drivers || []).find(function (device) { return device.name === S.chargerSetupPending; });
        var status = document.getElementById('charger-setup-status');
        if (!charger) { status.textContent = 'Choose your charger below first.'; return; }
        var entry = catalogEntryForLua(charger.lua);
        var connection = charger.config || {};
        var chargerError = flow().connectionError(charger, entry);
        if (chargerError) { status.textContent = chargerError; return; }
        var knownCharger = flow().connectionKind(charger, entry);
        if (!knownCharger && Object.prototype.hasOwnProperty.call(connection, 'email') && (!connection.email || !connection.serial)) {
          status.textContent = 'Connect your account and choose the charger first.';
          return;
        }
        if (!knownCharger && Object.prototype.hasOwnProperty.call(connection, 'host') && !connection.host) {
          status.textContent = 'Enter your charger’s address first.';
          return;
        }
        continueCharging.disabled = true;
        status.textContent = 'Saving the charger connection…';
        ctx.saveConfig().then(function () {
          S.chargerSetup = false;
          S.chargerSetupPending = null;
          ctx.navigateTab('loadpoints');
        }).catch(function (error) {
          status.textContent = 'Connection not saved: ' + error.message + '. Try again.';
          continueCharging.disabled = false;
        });
      });

      // Cloud-driver Connect buttons.
      bodyEl.querySelectorAll(".ev-connect-btn").forEach(function (connectBtn) {
        connectBtn.addEventListener("click", function () {
          var dIdx = connectBtn.dataset.driverIdx;
          var statusEl = document.getElementById("ev-connect-status-" + dIdx);
          var sel = document.getElementById("ev-charger-select-" + dIdx);
          var emailInput = bodyEl.querySelector('[data-path="drivers.' + dIdx + '.config.email"]');
          var pwInput = bodyEl.querySelector('[data-path="drivers.' + dIdx + '.config.password"]');
          var email = emailInput ? emailInput.value : "";
          var pw = pwInput ? pwInput.value : "";
          if (!email) { if (statusEl) statusEl.textContent = "Enter email first"; return; }
          if (statusEl) statusEl.textContent = "Connecting...";
          connectBtn.disabled = true;
          var dCfg = config && config.drivers ? config.drivers[dIdx] : null;
          var provider = "easee";
          if (dCfg && typeof dCfg.lua === "string" && dCfg.lua !== "") {
            provider = dCfg.lua
              .replace(/^.*[\\/]/, "")
              .replace(/\.lua$/i, "")
              .replace(/_cloud$/i, "");
            if (!provider) provider = "easee";
          }
          apiFetch("/api/ev/chargers", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ provider: provider, email: email, password: pw }),
          }).then(function (r) {
            if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || "HTTP " + r.status); });
            return r.json();
          }).then(function (chargers) {
            if (!sel || !Array.isArray(chargers) || chargers.length === 0) {
              if (statusEl) statusEl.textContent = "No chargers found";
              return;
            }
            var d = config.drivers[dIdx];
            var current = (d && d.config && d.config.serial) || "";
            sel.innerHTML = "";
            chargers.forEach(function (ch) {
              var opt = document.createElement("option");
              opt.value = ch.id;
              opt.textContent = ch.id + (ch.name ? "  —  " + ch.name : "");
              if (ch.id === current) opt.selected = true;
              sel.appendChild(opt);
            });
            var selected = sel.value;
            if (d && d.config) d.config.serial = selected;
            if (config.ev_charger) config.ev_charger.serial = selected;
            sel.onchange = function () {
              if (d && d.config) d.config.serial = sel.value;
              if (config.ev_charger) config.ev_charger.serial = sel.value;
            };
            if (statusEl) statusEl.textContent = chargers.length + (S.chargerSetup ? " charger(s) found. Choose Continue to charging to save the connection." : " charger(s) found");
          }).catch(function (e) {
            if (statusEl) statusEl.textContent = "Error: " + e.message;
          }).finally(function () {
            connectBtn.disabled = false;
          });
        });
      });

      // Tesla "Verify connection" buttons. Issues a backend probe
      // against the configured proxy IP + VIN and renders the result
      // inline. Backend handles SSRF hardening — the UI just collects
      // the two fields and displays the response.
      bodyEl.querySelectorAll(".tesla-verify-btn").forEach(function (vbtn) {
        vbtn.addEventListener("click", function () {
          var dIdx = vbtn.dataset.driverIdx;
          var statusEl = bodyEl.querySelector('.tesla-verify-status[data-driver-idx="' + dIdx + '"]');
          var ipInput = bodyEl.querySelector('[data-path="drivers.' + dIdx + '.config.ip"]');
          var vinInput = bodyEl.querySelector('[data-path="drivers.' + dIdx + '.config.vin"]');
          var ip = ipInput ? ipInput.value.trim() : "";
          var vin = vinInput ? vinInput.value.trim() : "";
          if (!ip || !vin) {
            if (statusEl) statusEl.textContent = "Enter Proxy IP + VIN first";
            return;
          }
          if (statusEl) { statusEl.textContent = "Verifying…"; statusEl.style.color = "var(--text-dim)"; }
          vbtn.disabled = true;
          apiFetch("/api/drivers/verify_tesla", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ ip: ip, vin: vin }),
          }).then(function (r) {
            return r.json().then(function (j) { return { ok: r.ok, status: r.status, body: j }; });
          }).then(function (res) {
            if (!statusEl) return;
            if (res.ok && res.body && res.body.ok) {
              var soc = res.body.soc_pct != null ? Math.round(res.body.soc_pct) + "%" : "?";
              var lim = res.body.charge_limit_pct != null ? Math.round(res.body.charge_limit_pct) + "%" : "?";
              var st = res.body.charging_state || "";
              statusEl.style.color = "var(--live)";
              statusEl.textContent = "✓ SoC " + soc + " · limit " + lim + (st ? " · " + st : "");
            } else {
              statusEl.style.color = "var(--alarm)";
              statusEl.textContent = "✗ " + ((res.body && res.body.error) || "verification failed");
            }
          }).catch(function (e) {
            if (statusEl) {
              statusEl.style.color = "var(--alarm)";
              statusEl.textContent = "✗ " + e.message;
            }
          }).finally(function () {
            vbtn.disabled = false;
          });
        });
      });

      // MyUplink (and any OAuth authorization-code apicreds driver): open the
      // provider consent in a new tab. /start reads the SAVED client_id, so
      // the operator must save the row first; we pass the browser's own
      // callback URL (location.origin) so the server does not need to infer it.
      // The refresh_token lands server-side; the operator
      // reloads to see the badge flip to Connected.
      bodyEl.querySelectorAll(".myuplink-connect-btn").forEach(function (cbtn) {
        cbtn.addEventListener("click", function () {
          var dIdx = cbtn.dataset.driverIdx;
          var name = cbtn.dataset.driverName || "";
          var statusEl = bodyEl.querySelector('.myuplink-connect-status[data-driver-idx="' + dIdx + '"]');
          function setStatus(msg, color) {
            if (statusEl) { statusEl.textContent = msg; statusEl.style.color = color || "var(--text-dim)"; }
          }
          if (!name) { setStatus("Save the driver name first", "var(--alarm)"); return; }
          setStatus("Opening MyUplink…");
          cbtn.disabled = true;
          var redirectURI = location.origin + "/api/oauth/myuplink/callback";
          var qs = "?driver=" + encodeURIComponent(name) +
            "&redirect_uri=" + encodeURIComponent(redirectURI);
          apiFetch("/api/oauth/myuplink/start" + qs)
            .then(function (r) { return r.json().then(function (j) { return { ok: r.ok, body: j }; }); })
            .then(function (res) {
              if (!res.ok || !res.body || !res.body.authorize_url) {
                setStatus("✗ " + ((res.body && res.body.error) || "could not start consent — save Client ID + Secret first"), "var(--alarm)");
                return;
              }
              window.open(res.body.authorize_url, "_blank");
              setStatus("Complete the consent in the new tab. If it returns here, reload; if not, paste the URL below.", "var(--fg)");
            })
            .catch(function (e) { setStatus("✗ " + e.message, "var(--alarm)"); })
            .finally(function () { cbtn.disabled = false; });
        });
      });

      // Manual fallback: exchange a pasted redirect URL (carries code + state)
      // server-side. Works on any origin since the Pi exchanges the code over
      // outbound HTTPS — no inbound callback required.
      bodyEl.querySelectorAll(".myuplink-manual-btn").forEach(function (mbtn) {
        mbtn.addEventListener("click", function () {
          var dIdx = mbtn.dataset.driverIdx;
          var input = bodyEl.querySelector('.myuplink-manual-url[data-driver-idx="' + dIdx + '"]');
          var statusEl = bodyEl.querySelector('.myuplink-connect-status[data-driver-idx="' + dIdx + '"]');
          function setStatus(msg, color) {
            if (statusEl) { statusEl.textContent = msg; statusEl.style.color = color || "var(--text-dim)"; }
          }
          var url = input ? input.value.trim() : "";
          if (!url) { setStatus("Paste the redirect URL first", "var(--alarm)"); return; }
          setStatus("Completing…");
          mbtn.disabled = true;
          apiFetch("/api/oauth/myuplink/exchange", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ redirect_url: url }),
          })
            .then(function (r) { return r.json().then(function (j) { return { ok: r.ok, body: j }; }); })
            .then(function (res) {
              if (res.ok && res.body && res.body.status === "connected") {
                setStatus("✓ Connected — reload to refresh the badge.", "var(--live)");
              } else {
                setStatus("✗ " + ((res.body && res.body.error) || "exchange failed"), "var(--alarm)");
              }
            })
            .catch(function (e) { setStatus("✗ " + e.message, "var(--alarm)"); })
            .finally(function () { mbtn.disabled = false; });
        });
      });

      // Generic driver probe. Runs the current row's unsaved config through a
      // short-lived backend driver instance and dumps live readings/metrics
      // inline so the operator can verify host, credentials, and protocol.
      bodyEl.querySelectorAll(".driver-test-btn").forEach(function (testBtn) {
        testBtn.addEventListener("click", function () {
          var dIdx = testBtn.dataset.driverIdx;
          var statusEl = bodyEl.querySelector('.driver-test-status[data-driver-idx="' + dIdx + '"]');
          var outputEl = bodyEl.querySelector('.driver-test-output[data-driver-idx="' + dIdx + '"]');
          ctx.captureCurrentTab();
          var driver = config.drivers && config.drivers[dIdx];
          if (!driver) return;
          var chargerError = flow().connectionError(driver, catalogEntryForLua(driver.lua));
          if (chargerError && statusEl) {
            statusEl.textContent = chargerError;
            statusEl.className = "driver-test-status error";
            if (outputEl) outputEl.hidden = true;
            return;
          }
          if (statusEl) {
            statusEl.textContent = "Testing...";
            statusEl.className = "driver-test-status";
          }
          if (outputEl) {
            outputEl.hidden = false;
            outputEl.innerHTML = '<div class="driver-test-empty">Waiting for live values...</div>';
          }
          testBtn.disabled = true;
          flow().test(driver, apiFetch).then(function (body) {
            if (statusEl) {
              statusEl.textContent = body.ok ? "Connected" : "Failed";
              statusEl.className = "driver-test-status " + (body.ok ? "ok" : "error");
            }
            if (outputEl) {
              outputEl.hidden = false;
              outputEl.innerHTML = renderProbeOutput(body);
              // What the driver says to turn on at the device, beside the error.
              var hint = body.ok ? "" : flow().setupHint(catalogEntryForLua(driver.lua));
              if (hint) outputEl.innerHTML += '<div class="driver-test-hint">' + escHtml(hint) + '</div>';
            }
          }).catch(function (e) {
            if (statusEl) {
              statusEl.textContent = "Failed";
              statusEl.className = "driver-test-status error";
            }
            if (outputEl) {
              outputEl.hidden = false;
              outputEl.innerHTML = '<div class="driver-test-error">' + escHtml(e.message) + '</div>';
            }
          }).finally(function () {
            testBtn.disabled = false;
          });
        });
      });

      // Auto-sync capabilities.http.allowed_hosts from the configured
      // Proxy IP. Without this, a fresh tesla driver gets allowed_hosts=[]
      // (set by catalog-add) and every host.http_get call returns
      // "host not in allowed_hosts" — driver never reaches the proxy
      // and watchdog flips it stale. Strip any ":port" suffix; the
      // allowlist is matched on hostname only.
      bodyEl.querySelectorAll(".tesla-ip-input").forEach(function (inp) {
        function syncAllowedHosts() {
          var dIdx = inp.dataset.driverIdx;
          var d = config.drivers[dIdx];
          if (!d || !d.capabilities) return;
          if (!d.capabilities.http) d.capabilities.http = { allowed_hosts: [] };
          var ip = (inp.value || "").trim();
          var bare = ip.split(":")[0];
          d.capabilities.http.allowed_hosts = bare ? [bare] : [];
        }
        inp.addEventListener("input", syncAllowedHosts);
        inp.addEventListener("blur", syncAllowedHosts);
      });

      // Add/remove-device buttons.
      var addMqtt = document.getElementById("add-mqtt");
      var addModbus = document.getElementById("add-modbus");
      function revealAddedDevice(idx) {
        var card = bodyEl.querySelector('.device-item[data-device-idx="' + idx + '"]');
        if (!card) return;
        card.style.outline = "2px solid var(--accent, #888)";
        card.style.scrollMargin = "1rem";
        if (card.scrollIntoView) card.scrollIntoView({ block: "center" });
        var field = card.querySelector(
          '[data-path="drivers.' + idx + '.config.email"],' +
          '[data-path="drivers.' + idx + '.config.hub_serial"],' +
          '[data-path="drivers.' + idx + '.config.host"],' +
          '[data-path="drivers.' + idx + '.config.ip"],' +
          '[data-path="drivers.' + idx + '.capabilities.mqtt.host"],' +
          '[data-path="drivers.' + idx + '.capabilities.modbus.host"]'
        );
        if (field && field.focus) field.focus();
        window.setTimeout(function () { card.style.outline = ""; }, 4000);
      }
      if (addMqtt) addMqtt.addEventListener("click", function () {
        ctx.captureCurrentTab();
        config.drivers.push({
          name: "new-device-" + (config.drivers.length + 1),
          lua: "drivers/new.lua",
          is_site_meter: false,
          battery_capacity_wh: 0,
          mqtt: { host: "", port: 1883, username: "", password: "" },
        });
        ctx.renderTab("devices");
        revealAddedDevice(config.drivers.length - 1);
      });
      if (addModbus) addModbus.addEventListener("click", function () {
        ctx.captureCurrentTab();
        config.drivers.push({
          name: "new-device-" + (config.drivers.length + 1),
          lua: "drivers/new.lua",
          is_site_meter: false,
          battery_capacity_wh: 0,
          modbus: { host: "", port: 502, unit_id: 1 },
        });
        ctx.renderTab("devices");
        revealAddedDevice(config.drivers.length - 1);
      });
      bodyEl.querySelectorAll("[data-remove-idx]").forEach(function (rmBtn) {
        rmBtn.addEventListener("click", function () {
          var idx = parseInt(rmBtn.dataset.removeIdx);
          ctx.captureCurrentTab();
          config.drivers.splice(idx, 1);
          ctx.renderTab("devices");
        });
      });
    },
  };
})();
