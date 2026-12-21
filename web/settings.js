// Settings modal shell — owns the lifecycle (open/close, fetch, save,
// tab switching) and exposes a registry so each tab can live in its own
// file under /web/settings/tabs/*.js. Tab files register themselves
// into window.FTWSettings.tabs at load time; the shell looks them up
// whenever renderTab is called.
//
// Contract for a tab file:
//
//   (function () {
//     var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
//     S.tabs = S.tabs || {};
//     S.tabs.<name> = {
//       render:    function (ctx) { return htmlString; },
//       after:     function (ctx) { /* optional post-render hook */ },
//       afterSave: function ()    { /* optional post-save hook */ },
//     };
//   })();
//
// ctx is built fresh on each render and exposes the shell's helpers
// (field, selectField, help, escHtml, getByPath, setByPath,
// captureCurrentTab, rememberFieldValue, renderTab, bodyEl, config).
(function () {
  "use strict";

  var modal = document.getElementById("settings-modal");
  var openBtn = document.getElementById("settings-btn");
  var closeBtn = document.getElementById("settings-close");
  var saveBtn = document.getElementById("settings-save");
  var statusEl = document.getElementById("settings-status");
  var tabsEl = document.getElementById("settings-tabs");
  var bodyEl = document.getElementById("settings-body");

  if (!modal || !openBtn) return;

  // A tab may write the config itself, as Chargers does. Every accepted write
  // moves the revision the next Save must name in If-Match. A write built on
  // another revision holds changes currentConfig lacks, so Save must get a 409.
  function apiFetch(path, opts) {
    return fetch(path, opts).then(function (r) {
      if (path === "/api/config" && opts && opts.method === "POST" && r.ok && r.headers && r.headers.get &&
          ((opts.headers && opts.headers["If-Match"]) || null) === configETag) {
        configETag = r.headers.get("ETag");
      }
      return r;
    });
  }

  // Expose the registry namespace immediately so tab files that load
  // before or after this shell can register idempotently.
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  var currentConfig = null;
  var configETag = null;
  var currentTab = "control";
  var fieldValues = new WeakMap();
  var returnFocus = null;

  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  modal.setAttribute("aria-label", "Settings");

  openBtn.addEventListener("click", function () {
    // More delegates to the header button, so remember the focused opener
    // before the async config request instead of using the click target.
    var opener = document.activeElement;
    apiFetch("/api/config")
      .then(function (r) {
        if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || ("HTTP " + r.status)); });
        configETag = r.headers && r.headers.get ? r.headers.get("ETag") : null;
        return r.json();
      })
      .then(function (cfg) {
        currentConfig = cfg;
        modal.classList.remove("hidden");
        renderTab(currentTab);
        setStatus("");
        returnFocus = opener;
        closeBtn.focus();
      })
      .catch(function (e) {
        // The status line sits inside the closed dialog.
        alert("Could not open Settings: " + e.message);
      });
  });

  // Another card can open Settings on one tab, as the Plan card's
  // "Fine-tune in Settings" does for Planner.
  function markTabs(tab) {
    tabsEl.querySelectorAll("button").forEach(function (button) {
      var on = button.dataset.tab === tab;
      button.classList.toggle("active", on);
      if (button.setAttribute) button.setAttribute("aria-selected", on ? "true" : "false");
      if (on && button.scrollIntoView) {
        button.scrollIntoView({ inline: "center", block: "nearest" });
      }
    });
  }

  S.open = function (tab) {
    if (tab && S.tabs[tab]) currentTab = tab;
    markTabs(currentTab);
    openBtn.click();
  };

  // A first-run restart returns to the existing local owner controls. No
  // URL parameter can approve a grant, accept terms or save a password.
  if (window.location && new URLSearchParams(window.location.search).get("setup") === "assistant") {
    window.addEventListener("load", function () {
      var url = new URL(window.location.href);
      url.searchParams.delete("setup");
      window.history.replaceState(null, "", url.pathname + url.search + url.hash);
      S.open("access");
    }, {once: true});
  }

  function closeSettings() {
    modal.classList.add("hidden");
    if (returnFocus && returnFocus.isConnected && returnFocus.getClientRects().length) {
      returnFocus.focus();
    }
    returnFocus = null;
  }

  closeBtn.addEventListener("click", closeSettings);
  modal.addEventListener("click", function (e) {
    if (e.target === modal) closeSettings();
  });
  // Scope this to Settings so a separate dialog can own its keyboard input.
  modal.addEventListener("keydown", function (e) {
    if (modal.classList.contains("hidden") || e.defaultPrevented) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closeSettings();
      return;
    }
    if (e.key !== "Tab") return;
    var controls = Array.from(modal.querySelectorAll("button, a[href], input, select, textarea, summary, [tabindex]"))
      .filter(function (el) {
        // Closed details can still report layout boxes for their contents.
        for (var parent = el.parentElement; parent && parent !== modal; parent = parent.parentElement) {
          if (parent.tagName === "DETAILS" && !parent.open) {
            var summary = parent.querySelector(":scope > summary");
            if (!summary || !summary.contains(el)) return false;
          }
        }
        return el.tabIndex >= 0 && !el.matches(":disabled") && el.getClientRects().length &&
          getComputedStyle(el).visibility !== "hidden";
      });
    var first = controls[0], last = controls[controls.length - 1];
    if (first && ((e.shiftKey && document.activeElement === first) ||
        (!e.shiftKey && document.activeElement === last))) {
      e.preventDefault();
      (e.shiftKey ? last : first).focus();
    }
  });

  tabsEl.addEventListener("click", function (e) {
    if (e.target.tagName === "BUTTON" && e.target.dataset.tab) {
      navigateTab(e.target.dataset.tab);
    }
  });

  function navigateTab(tab) {
    captureCurrentTab();
    currentTab = tab;
    markTabs(tab);
    renderTab(tab);
  }

  saveBtn.addEventListener("click", function () { saveSettings().catch(function () {}); });

  function saveSettings() {
    // Save is the moment a shown choice becomes the stored one. Switching
    // tabs still leaves an untouched default out of the document.
    captureCurrentTab(true);
    // A device given by its .local name is reached only when its driver may
    // use FTW's own answer for the name. Saving Devices turns that on for
    // each such device, as the guide does when one is added. Only there:
    // the names on screen are the owner's, and a save elsewhere changes
    // nothing about how a device is found.
    var deviceFlow = window.FTWDeviceFlow;
    if (currentTab === "devices" && deviceFlow && currentConfig && Array.isArray(currentConfig.drivers)) {
      currentConfig.drivers.forEach(deviceFlow.trustLocalName);
    }
    setStatus("Saving...");
    var headers = { "Content-Type": "application/json" };
    if (configETag) headers["If-Match"] = configETag;
    return prepareSetupConnection().then(function () { return apiFetch("/api/config", {
      method: "POST",
      headers: headers,
      body: JSON.stringify(currentConfig),
    }); })
      .then(function (r) {
        if (!r.ok) return r.json().then(function (j) { throw new Error(j.error || ("HTTP " + r.status)); });
        return r.json();
      })
      .then(function (res) {
        if (res && currentConfig) currentConfig.fixed_chargers = res.fixed_chargers || {};
        var warnings = res && Array.isArray(res.warnings) ? res.warnings : [];
        var reasons = (res && res.restart_reasons) || [];
        var needsRestart = !!(res && res.restart_required);
        // Prices and the planner are built once, at startup. A homeowner
        // who just saved them should not have to find a restart button.
        var autoRestart = needsRestart && restartsOnSave(reasons);
        var savedText = autoRestart
          ? "Saved. Restarting FTW…"
          : needsRestart
            ? "Saved. Restart FTW to apply it."
            : "Saved ✓" + (warnings.length ? " " + warnings.join(" ") : "");
        setStatus(savedText, needsRestart || warnings.length ? "warning" : "success");
        if (!warnings.length && !needsRestart) setTimeout(function () {
          if (statusEl.textContent === savedText) setStatus("");
        }, 2000);
        // A tab that shows what the box says about itself, rather than what
        // the form holds, is stale from here until it asks again.
        var saved = S.tabs[currentTab];
        if (saved && saved.afterSave) {
          try { saved.afterSave(); } catch (e) { console.error("tab afterSave:", currentTab, e); }
        }
        // Server tells us when the change touched a section that the
        // configreload watcher can't apply in flight (state.path,
        // api.port, …). Surface that as a dialog so the operator
        // doesn't walk away thinking their change took effect when
        // it didn't. Almost every field is hot-reloaded; the dialog
        // is meant to fire rarely.
        if (needsRestart) {
          showRestartModal(reasons, autoRestart);
        }
        return res;
      })
      .catch(function (e) {
        setStatus("Save failed: " + e.message, "error");
        throw e;
      });
  }

  function prepareSetupConnection() {
    if (!currentConfig || !currentConfig.setup || currentConfig.setup.measurement_only) return Promise.resolve();
    return apiFetch("/api/setup/connection", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({fuse: currentConfig.fuse})})
      .then(function (r) { return r.json().then(function (body) { if (!r.ok) throw new Error(body.error || "Could not check the electricity connection."); return body; }); })
      .then(function (review) {
        if (!currentConfig.setup.connection_confirmed || currentConfig.setup.connection_digest !== review.connection_digest) {
          // An old confirmation no longer matches; drop it so Control
          // shows the check button again.
          currentConfig.setup.connection_confirmed = false;
          navigateTab("control");
          throw new Error("Review the electricity connection and confirm the shown values under Equipment control, then save again.");
        }
      });
  }

  // ---- Restart-required modal ----

  // Price and planner wiring are constructed at startup. Those saves
  // restart on their own. Anything else (the port, the database) still
  // asks first.
  function restartsOnSave(reasons) {
    if (!reasons.length) return false;
    return reasons.every(function (reason) {
      var text = String(reason);
      return text.indexOf("price.provider") === 0 || text.indexOf("planner.enabled") === 0;
    });
  }

  // The restart list is for the person who just saved, not for a log.
  function plainRestartReason(reason) {
    var text = String(reason || "");
    if (text.indexOf("price.provider") === 0) {
      return "Electricity prices are saved. Planning uses them after FTW restarts.";
    }
    if (text.indexOf("planner.enabled") === 0) {
      return "The planner change is saved. It takes effect after FTW restarts.";
    }
    return text;
  }

  function showRestartModal(reasons, auto) {
    var modalEl = document.getElementById("restart-modal");
    var listEl = document.getElementById("restart-reasons");
    var laterBtn = document.getElementById("restart-later");
    var nowBtn = document.getElementById("restart-now");
    var progressEl = document.getElementById("restart-progress");
    var progressTextEl = document.getElementById("restart-progress-text");
    if (!modalEl || !listEl || !laterBtn || !nowBtn) return;
    // A second save response must not reset an open or pending prompt.
    if (!modalEl.classList.contains("hidden")) return;

    var dialogEl = modalEl.querySelector(".modal-content");
    dialogEl.setAttribute("role", "dialog");
    dialogEl.setAttribute("aria-modal", "true");
    dialogEl.setAttribute("aria-label", "Restart required");
    dialogEl.setAttribute("tabindex", "-1");
    progressEl.setAttribute("role", "status");

    listEl.innerHTML = "";
    if (reasons.length === 0) {
      var li = document.createElement("li");
      li.textContent = "(no specific reason reported)";
      li.style.color = "var(--text-dim)";
      listEl.appendChild(li);
    } else {
      reasons.forEach(function (reason) {
        var li = document.createElement("li");
        li.textContent = plainRestartReason(reason);
        listEl.appendChild(li);
      });
    }

    progressEl.classList.add("hidden");
    progressTextEl.textContent = "Restarting…";
    nowBtn.disabled = false;
    laterBtn.disabled = false;
    modalEl.classList.remove("hidden");

    var restartOpener = document.activeElement;
    // The restart prompt sits above Settings. Keep all other body children
    // out of keyboard navigation and the accessibility tree until it closes.
    var background = Array.from(document.body.children).filter(function (el) {
      return el !== modalEl && !el.contains(modalEl) && !el.inert;
    });
    background.forEach(function (el) { el.inert = true; });
    laterBtn.focus();
    function closeRestart() {
      if (laterBtn.disabled) return;
      modalEl.classList.add("hidden");
      modalEl.onkeydown = null;
      background.forEach(function (el) { el.inert = false; });
      if (restartOpener && restartOpener.isConnected) restartOpener.focus();
    }
    laterBtn.onclick = closeRestart;
    nowBtn.onclick = function () { triggerRestart(dialogEl, nowBtn, laterBtn, progressEl, progressTextEl); };
    if (auto) {
      triggerRestart(dialogEl, nowBtn, laterBtn, progressEl, progressTextEl);
      return;
    }
    modalEl.onkeydown = function (e) {
      if (e.defaultPrevented) return;
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        closeRestart();
      } else if (e.key === "Tab") {
        e.preventDefault();
        var buttons = [laterBtn, nowBtn].filter(function (button) { return !button.disabled; });
        var index = buttons.indexOf(document.activeElement);
        var next = index < 0 ? (e.shiftKey ? buttons.length - 1 : 0) :
          (index + (e.shiftKey ? -1 : 1) + buttons.length) % buttons.length;
        (buttons[next] || dialogEl).focus();
      }
    };
  }

  // statusEl is optional. Settings → System passes its own line; the
  // restart dialog passes its progress text.
  S.restartNow = function (statusEl) {
    if (statusEl) statusEl.textContent = "Restarting FTW…";
    return apiFetch("/api/restart", { method: "POST" }).then(function (r) {
      if (!r.ok) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          throw new Error(j.error || ("HTTP " + r.status));
        });
      }
      if (statusEl) statusEl.textContent = "Waiting for FTW to come back…";
      setTimeout(function () { pollHealth(statusEl); }, 1500);
    }).catch(function (e) {
      if (statusEl) statusEl.textContent = "Restart failed: " + e.message;
      throw e;
    });
  };

  function triggerRestart(dialogEl, nowBtn, laterBtn, progressEl, progressTextEl) {
    nowBtn.disabled = true;
    laterBtn.disabled = true;
    progressEl.classList.remove("hidden");
    if (dialogEl && dialogEl.focus) dialogEl.focus();
    S.restartNow(progressTextEl).catch(function (e) {
      nowBtn.disabled = false;
      laterBtn.disabled = false;
      progressEl.classList.add("hidden");
      alert("Restart failed: " + e.message);
      if (laterBtn.focus) laterBtn.focus();
    });
  }

  function pollHealth(progressTextEl) {
    var startedAt = Date.now();
    var TIMEOUT_MS = 90 * 1000; // ~90 s; a restart can be slow on a Pi.
    function tick() {
      // Cache-bust so an intermediate proxy can't lie about reachability.
      apiFetch("/api/health?_=" + Date.now(), { cache: "no-store" })
        .then(function (r) {
          if (r.ok) {
            progressTextEl.textContent = "Reloading…";
            // Hard reload so any new static assets (post-update) are
            // picked up.
            setTimeout(function () { window.location.reload(); }, 400);
            return;
          }
          throw new Error("HTTP " + r.status);
        })
        .catch(function () {
          if (Date.now() - startedAt > TIMEOUT_MS) {
            progressTextEl.textContent = "Service is taking longer than usual — reload manually when it's back.";
            return;
          }
          setTimeout(tick, 1000);
        });
    }
    tick();
  }

  function setStatus(msg, kind) {
    statusEl.textContent = msg || "";
    statusEl.className = "settings-status" + (kind ? " " + kind : "");
    statusEl.setAttribute("role", kind === "warning" || kind === "error" ? "alert" : "status");
  }

  // Async tabs register a field when they insert it, before the user can edit it.
  // Ties each label to the field written right after it
  // (<label>Port</label><input>), so a click on the words focuses the
  // field and a screen reader names it. A label that holds its control or
  // already names one is left alone. Runs again on parts drawn later.
  var tiedLabels = 0;
  function tieLabels(root) {
    if (!root || !root.querySelectorAll) return;
    root.querySelectorAll("label:not([for])").forEach(function (label) {
      if (label.querySelector("input, select, textarea")) return;
      var field = label.nextElementSibling;
      if (!field || !/^(INPUT|SELECT|TEXTAREA)$/.test(field.tagName)) return;
      if (field.type === "hidden") return;
      if (!field.id) field.id = "settings-field-" + (++tiedLabels);
      label.htmlFor = field.id;
    });
  }
  S.tieLabels = tieLabels;

  function rememberFieldValue(input) {
    fieldValues.set(input, input.dataset.checkboxPath ? input.checked : input.value);
  }

  function fieldValue(input, defaultValue) {
    // Late inputs can also use their DOM default; selects have no defaultValue.
    return fieldValues.has(input) ? fieldValues.get(input) : defaultValue;
  }

  function captureCurrentTab(persistShown) {
    var inputs = bodyEl.querySelectorAll("[data-path]");
    // A price section never saved holds no choice of the owner's yet, so the
    // tariff the form shows is stored too. Core does not keep a stored 0, so
    // an unset tariff on a saved section may be the owner's 0 and stays.
    var priceNeverSaved = !getByPath(currentConfig, "price.provider", "");
    inputs.forEach(function (input) {
      var path = input.dataset.path;
      var shown = input.value;
      var untouched = fieldValue(input, input.defaultValue) === shown;
      if (untouched) {
        // An untouched control keeps what is already stored. Price is the
        // exception, and only when Save is pressed on that tab: an empty
        // provider is drawn as Sourceful, and skipping that select leaves
        // price.provider empty after Save. Visiting Price must not write it.
        if (!persistShown || currentTab !== "price" || shown === "") return;
        var stored = getByPath(currentConfig, path, undefined);
        var missing = stored == null || stored === "";
        var priceChoice = path === "price.provider" || path === "price.zone" || path === "price.currency" ||
          (path === "price.grid_tariff_ore_kwh" && priceNeverSaved);
        if (!missing || !priceChoice) return;
      }
      var val = input.type === "number" || input.dataset.valueType === "number" ? parseFloat(input.value) : input.value;
      // A blank number is unset, so Core uses its default. Saving 0 instead
      // gave a battery a 0 % charge ceiling.
      if (input.type === "number" && isNaN(val)) val = null;
      else if (input.type === "number" && input.dataset.unitScale) {
        // Rounded so 57 % stores 0.57, not 0.5700000000000001.
        val = Math.round(val * parseFloat(input.dataset.unitScale) * 1e9) / 1e9;
      }
      // Preserve a stored password when the user hasn't typed over it.
      if (input.type === "password" && val === "" && getByPath(currentConfig, path, "")) return;
      setByPath(currentConfig, path, val);
      fieldValues.set(input, input.value);
    });
    bodyEl.querySelectorAll("[data-checkbox-path]").forEach(function (input) {
      if (fieldValue(input, input.defaultChecked) === input.checked) return;
      setByPath(currentConfig, input.dataset.checkboxPath, input.checked);
      fieldValues.set(input, input.checked);
    });
  }

  // A path is "a.b.c", or an array of keys when a key is a name that may hold
  // a dot. data-path holds an array as JSON.
  function pathParts(path) {
    if (Array.isArray(path)) return path;
    return path.charAt(0) === "[" ? JSON.parse(path) : path.split(".");
  }

  function pathAttr(path) {
    return escHtml(Array.isArray(path) ? JSON.stringify(path) : path);
  }

  function setByPath(obj, path, val) {
    var parts = pathParts(path);
    var node = obj;
    for (var i = 0; i < parts.length - 1; i++) {
      if (!node[parts[i]]) node[parts[i]] = {};
      node = node[parts[i]];
    }
    node[parts[parts.length - 1]] = val;
  }

  function getByPath(obj, path, dflt) {
    var parts = pathParts(path);
    var node = obj;
    for (var i = 0; i < parts.length; i++) {
      if (node == null) return dflt;
      node = node[parts[i]];
    }
    return node == null ? dflt : node;
  }

  function help(text) {
    return '<span class="help" data-help="' + escHtml(text) + '" title="' + escHtml(text) + '">?</span>';
  }

  // type "percent" is for a level Core stores as a 0–1 fraction: the owner
  // reads and types percent, and Save divides by 100 again.
  function field(label, path, type, dflt, helpText) {
    var val = getByPath(currentConfig, path, dflt);
    var extra = "";
    if (type === "percent") {
      type = "number";
      extra = ' step="any" min="0" max="100" data-unit-scale="0.01"';
      if (val != null && val !== "" && isFinite(val)) val = Math.round(Number(val) * 10000) / 100;
    }
    return '<label>' + label + (helpText ? ' ' + help(helpText) : '') + '</label>' +
      '<input type="' + type + '"' + extra + ' data-path="' + pathAttr(path) + '" value="' + escHtml(val == null ? "" : String(val)) + '">';
  }

  // An option is a value, or [value, the words shown for it].
  function selectField(label, path, options, dflt, helpText) {
    var val = getByPath(currentConfig, path, dflt);
    var values = options.map(function (o) { return Array.isArray(o) ? o[0] : o; });
    // A stored value that is none of the options would show the first one,
    // and an unchanged save would never store it. Show the default instead.
    if (values.indexOf(val) < 0) val = dflt;
    var opts = options.map(function (o, i) {
      var shown = Array.isArray(o) ? o[1] : o;
      return '<option value="' + values[i] + '"' + (values[i] === val ? ' selected' : '') + '>' + escHtml(shown) + '</option>';
    }).join("");
    return '<label>' + label + (helpText ? ' ' + help(helpText) : '') + '</label>' +
      '<select data-path="' + pathAttr(path) + '">' + opts + '</select>';
  }

  // The tabs put this inside quoted attributes as well as text.
  function escHtml(s) {
    return String(s == null ? "" : s).replace(/&/g, "&amp;").replace(/</g, "&lt;")
      .replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&#39;");
  }

  function renderTab(tab) {
    var hadBodyFocus = bodyEl.contains(document.activeElement);
    // Access and Cars change nothing in the config: each of their buttons
    // asks the box.
    saveBtn.hidden = tab === "loadpoints" || tab === "access" || tab === "cars" || (tab === "devices" && !!S.chargerSetup);
    saveBtn.style.display = saveBtn.hidden ? "none" : "";
    var def = S.tabs[tab];
    if (!def) {
      bodyEl.innerHTML = '<p style="color:var(--text-dim)">Unknown tab: ' + escHtml(tab) + '</p>';
      return;
    }
    var ctx = {
      config: currentConfig,
      bodyEl: bodyEl,
      field: field,
      selectField: selectField,
      help: help,
      escHtml: escHtml,
      getByPath: getByPath,
      setByPath: setByPath,
      captureCurrentTab: captureCurrentTab,
      rememberFieldValue: rememberFieldValue,
      renderTab: renderTab,
      navigateTab: navigateTab,
      saveConfig: saveSettings,
      apiFetch: apiFetch,
    };
    var html = "";
    try {
      html = (def.render ? def.render(ctx) : "") || "";
    } catch (e) {
      html = '<p style="color:var(--alarm)">Render error: ' + escHtml(e.message) + '</p>';
      console.error("tab render:", tab, e);
    }
    bodyEl.innerHTML = html;
    bodyEl.querySelectorAll("[data-path]").forEach(rememberFieldValue);

    // Generic handler for data-checkbox-path — shared across every tab.
    bodyEl.querySelectorAll("[data-checkbox-path]").forEach(function (cb) {
      rememberFieldValue(cb);
      cb.addEventListener("change", function () {
        setByPath(currentConfig, cb.dataset.checkboxPath, cb.checked);
      });
    });

    if (def.after) {
      try { def.after(ctx); } catch (e) { console.error("tab after:", tab, e); }
    }
    tieLabels(bodyEl);
    // In-tab actions can replace their own focused button while rendering.
    if (hadBodyFocus && !modal.contains(document.activeElement)) {
      (tabsEl.querySelector("button.active") || closeBtn).focus();
    }
  }
})();
