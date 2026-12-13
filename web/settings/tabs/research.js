// Settings → FTW app → Research: the owner's own yes to sending research
// episodes to research.ftw.energy (go/internal/research). Off until the
// owner turns it on, with or without FTW Cloud. Turning it off stops the
// uploads; the days sent stay, unless the box began sharing before that rule
// (stop_deletes). "Show one day" prints the episode the box would send, built
// by the same code the uploads use, so the owner can read what leaves.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  function dayText(iso) {
    if (!iso) return "";
    var d = new Date(iso + "T12:00:00");
    return isNaN(d) ? iso : d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  }

  // stateLine is the fact at the top: on or off, and how far the uploads
  // have come.
  function stateLine(st) {
    if (!st) return "Could not read the research choice from the box.";
    if (!st.sharing) {
      if (st.deletes_pending > 0) return "Off. Deleting what was sent…";
      return st.allowed ? "Off." : "Off. A partner controls this site.";
    }
    if (!st.allowed) return "Paused: a partner controls this site.";
    var n = st.sent_episodes || 0;
    var line = "On. " + n + (n === 1 ? " day sent" : " days sent");
    line += st.backfill_done ? ". All older days are in." : ". Older days are still going.";
    if (st.last_error) line += " Last try failed: " + st.last_error;
    return line;
  }

  // stopWords is what the stop button and its question say. A box that
  // does not say stop_deletes is older and deletes on stop.
  function stopWords(st) {
    if (!st || st.stop_deletes !== false) {
      return { button: "Stop and delete…", confirm: "Stop sharing and delete everything this box has sent to research?" };
    }
    var confirm = "Stop sharing?\n\nDays already sent stay with research.";
    if (st.research_id) {
      confirm += " To have them deleted, email this id to support@sourceful.energy: " + st.research_id +
        ". Note it first, because the box forgets it when you stop.";
    }
    return { button: "Stop sharing…", confirm: confirm };
  }

  // previewRows sums up one episode in a few rows above its JSON.
  function previewRows(ep) {
    if (!ep) return [];
    var keys = function (o) { return o ? Object.keys(o).length : 0; };
    var cell = ep.site && ep.site.weather_cell;
    var bat = ep.site && ep.site.battery;
    return [
      ["Day", dayText(new Date(ep.start_ms + 12 * 3600 * 1000).toISOString().slice(0, 10))],
      ["Slots", "96 × 15 min, " + Math.round((ep.coverage ? ep.coverage.load : 0) * 100) + " % with load"],
      ["Forecasts", keys(ep.forecast_issues) + " of 24 hours"],
      ["Plans", keys(ep.plans) + " of 24 hours"],
      ["Battery", bat && bat.capacity_wh ? (bat.capacity_wh / 1000).toFixed(1) + " kWh" : "none"],
      ["Drivers", ep.site && ep.site.drivers && ep.site.drivers.length ? ep.site.drivers.join(", ") : "none"],
      ["Weather square", cell ? cell.south_deg + "–" + (cell.south_deg + cell.height_deg) + "° N, " + cell.west_deg + "–" + (cell.west_deg + cell.width_deg) + "° E" : "none"],
      ["Id", ep.episode_id],
    ];
  }

  function row(label, value) {
    var el = document.createElement("div");
    el.className = "fleet-ping-row";
    var name = document.createElement("span");
    name.className = "fleet-ping-label";
    name.textContent = label;
    var val = document.createElement("span");
    val.className = "fleet-ping-value";
    val.textContent = value;
    el.appendChild(name);
    el.appendChild(val);
    return el;
  }

  function paint(st) {
    var note = document.getElementById("research-state");
    var button = document.getElementById("research-toggle");
    var id = document.getElementById("research-id");
    if (note) note.textContent = stateLine(st);
    if (id) {
      id.hidden = !(st && st.sharing && st.research_id);
      id.textContent = id.hidden ? "" : "Research id " + st.research_id;
    }
    if (!button) return;
    var stop = stopWords(st);
    button.hidden = !st;
    button.disabled = !!st && !st.sharing && !st.allowed;
    button.textContent = st && st.sharing ? stop.button : "Share with research";
    button.className = st && st.sharing ? "btn-ghost" : "btn-send";
    button.dataset.sharing = st && st.sharing ? "1" : "";
    button.dataset.confirm = st && st.sharing ? stop.confirm : "";
  }

  function refresh() {
    return fetch("/api/research/share")
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(paint)
      .catch(function () { paint(null); });
  }

  function toggle() {
    var button = document.getElementById("research-toggle");
    var on = !(button && button.dataset.sharing);
    if (!on && !window.confirm((button && button.dataset.confirm) || stopWords(null).confirm)) return;
    if (button) button.disabled = true;
    fetch("/api/research/share", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ sharing: on }),
    })
      .then(function (r) {
        return r.json().then(function (body) {
          if (!r.ok) throw new Error((body && body.error) || "The box did not take the choice.");
          paint(body);
        });
      })
      .catch(function (e) {
        var note = document.getElementById("research-state");
        if (note) note.textContent = e.message || String(e);
        if (button) button.disabled = false;
      });
  }

  function preview() {
    var slot = document.getElementById("research-preview-body");
    if (!slot || slot.dataset.loaded) return;
    slot.dataset.loaded = "1";
    slot.textContent = "Building…";
    fetch("/api/research/share/preview")
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (body) {
        slot.textContent = "";
        if (!body || !body.episode) {
          var p = document.createElement("p");
          p.className = "hint";
          p.textContent = body && body.reason ? "No full day to show yet: " + body.reason + "." : "Could not build a day.";
          slot.appendChild(p);
          return;
        }
        previewRows(body.episode).forEach(function (r) { slot.appendChild(row(r[0], r[1])); });
        var exact = document.createElement("pre");
        exact.className = "fleet-ping-json research-json";
        exact.textContent = JSON.stringify(body.episode, null, 1);
        slot.appendChild(exact);
      })
      .catch(function () {
        slot.textContent = "Could not reach the box.";
        delete slot.dataset.loaded;
      });
  }

  S.research = {
    _pure: { stateLine: stateLine, previewRows: previewRows, stopWords: stopWords },
    afterSave: function () { refresh(); },
    render: function () {
      setTimeout(function () {
        var button = document.getElementById("research-toggle");
        if (button) button.addEventListener("click", toggle);
        var details = document.getElementById("research-preview");
        if (details) details.addEventListener("toggle", function () { if (details.open) preview(); });
        refresh();
      }, 0);
      return (
        "<fieldset><legend>Research</legend>" +
        '<p id="research-state" class="fleet-share-state" role="status">Checking…</p>' +
        '<p id="research-id" class="hint" hidden></p>' +
        '<p class="hint">Sends every day this box holds, then each new day, to research.ftw.energy: ' +
        "load, solar, prices, the box's forecasts and plans, the meters, battery and fuse size, " +
        "driver types and a weather square of about 55 km. Under a random id; no name, address or serial. " +
        "Stopping ends the uploads.</p>" +
        '<p><button type="button" id="research-toggle" class="btn-send" hidden>Share with research</button></p>' +
        '<details id="research-preview"><summary>Show one day</summary><div id="research-preview-body"></div></details>' +
        "</fieldset>"
      );
    },
  };
})();
