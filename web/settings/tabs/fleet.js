// Settings → FTW app → Statistics: whether this box shares them, what the
// hourly reports carry, and the message it adds to FTW's fleet totals. They
// are part of FTW Cloud and nothing else (Fredrik, 28 November 2026), so there
// is no switch here: FTW Cloud on shares them, without Cloud nothing is sent.
//
// This tab is not a privacy policy. A policy is a promise; this screen shows
// the fleet report's payload, built by the same call the sender uses, so somebody
// deciding whether to leave it on can read what leaves rather than trust a
// paragraph about it. The whole design in go/internal/fleetping rests on the
// claim being checkable here.
//
// Three consequences for this file:
//
//   - the rows are built from the payload's own keys, never from a list kept
//     here. If the box ever started sending a field it should not, this screen
//     shows it instead of quietly dropping it;
//   - the exact JSON body is printed underneath the readable version, because
//     a friendly rendering is a rendering, and this is the one place where the
//     literal bytes are the point;
//   - the paragraph names every field and concedes what the message cannot
//     hide. It is the one part of this screen that can go stale without
//     anything breaking, so a test holds the count in it to the number of
//     fields the box sends.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  // Labels for the fields the payload carries today. A field with no label
  // here is shown under its own name — see the note above.
  var LABELS = {
    ftw_version: "FTW version",
    channel: "Release channel",
    drivers: "Driver types",
    battery_kwh: "Battery size",
    price_zone: "Price zone",
    install_age: "Time since install",
    plan_solve: "Slowest plan, last day",
    plan_fallbacks: "Fallback plans, last day",
    driver_errors: "Failed driver reads, last day",
    update: "Newest update, last week",
  };

  // The health fields, each a few words wide.
  var HEALTH = {
    plan_solve: { none: "no plan", "0-1s": "under a second", "1-5s": "one to five seconds", "5s+": "five seconds or more" },
    plan_fallbacks: { none: "no plan", "0": "none", "1-3": "one to three", "4+": "four or more" },
    driver_errors: { none: "too few reads to say", "0": "none", "0-1%": "under 1 in 100", "1%+": "1 in 100 or more" },
    update: { none: "none", ok: "succeeded", failed: "failed" },
  };

  var BATTERY = {
    none: "no battery",
    "0-5": "under 5 kWh",
    "5-15": "5 to 15 kWh",
    "15-30": "15 to 30 kWh",
    "30+": "over 30 kWh",
  };

  var AGE = {
    unknown: "not known",
    "0-1m": "under a month",
    "1-6m": "one to six months",
    "6-12m": "six to twelve months",
    "1y+": "over a year",
  };

  function describe(key, value) {
    if (Array.isArray(value)) return value.length ? value.join(", ") : "none";
    if (key === "battery_kwh" && BATTERY[value]) return BATTERY[value];
    if (key === "install_age" && AGE[value]) return AGE[value];
    if (HEALTH[key] && HEALTH[key][value]) return HEALTH[key][value];
    if (value === "unknown") return "not known";
    return String(value);
  }

  // payloadRows turns the payload into what the table shows. Driven by the
  // payload's keys, so nothing the box sends can be missing from this screen.
  // `schema` is dropped: it names the message format, not the household.
  function payloadRows(payload) {
    if (!payload || typeof payload !== "object") return [];
    return Object.keys(payload)
      .filter(function (key) { return key !== "schema"; })
      .map(function (key) {
        return { key: key, label: LABELS[key] || key, value: describe(key, payload[key]) };
      });
  }

  // whereLine says what happens to the message underneath it. Branched on the
  // switch, because "Sent to https://… once a day" printed under a ping that
  // is switched off is a claim this screen cannot keep — and not making claims
  // it cannot keep is the only reason this tab exists.
  //
  // Which is why the send time is described and not sold. It is a random walk
  // in six-hour steps, so it takes about four days to work its way round the
  // clock, and until then one box's arrival times are still loosely related.
  function whereLine(body) {
    var endpoint = (body && body.endpoint) || "nowhere";
    var handling = body && body.ftw_relay
      ? " FTW Cloud adds the report to that day's totals, then drops it and does not save the source address. These are reports, not unique boxes."
      : " This box uses a custom collector. FTW cannot say what that service stores or whether it counts unique boxes.";
    if (body && body.enabled) {
      return "Sent to " + endpoint +
        ", once a day, at a time that moves from day to day — it takes a few days to work its way round the clock." +
        handling;
    }
    return "Nothing is sent. This is the message that would go to " + endpoint +
      ", once a day, with FTW Cloud on." + handling;
  }

  // shareLine says whether this box shares statistics now. Only FTW Cloud
  // under the current terms does.
  function shareLine(status) {
    if (!status) return "Could not read whether this box uses FTW Cloud.";
    if (status.statistics) return "On, as part of FTW Cloud. Turning FTW Cloud off stops them.";
    if (status.statisticsNeedTerms) {
      return "Off. FTW Cloud runs under earlier terms, which did not include statistics.";
    }
    return "Off. This box does not use FTW Cloud, so nothing is sent.";
  }

  function row(label, value) {
    var el = document.createElement("div");
    el.className = "fleet-ping-row";

    var name = document.createElement("span");
    name.className = "fleet-ping-label";
    name.textContent = label;
    el.appendChild(name);

    var val = document.createElement("span");
    val.className = "fleet-ping-value";
    val.textContent = value;
    el.appendChild(val);

    return el;
  }

  function paint(body) {
    var slot = document.getElementById("fleet-ping-payload");
    if (!slot) return;
    slot.textContent = "";

    var rows = payloadRows(body && body.payload);
    if (rows.length === 0) {
      var none = document.createElement("p");
      none.className = "hint";
      none.textContent = "This box has nothing to send yet.";
      slot.appendChild(none);
      return;
    }
    rows.forEach(function (r) { slot.appendChild(row(r.label, r.value)); });

    var where = document.createElement("p");
    where.className = "hint";
    where.textContent = whereLine(body);
    slot.appendChild(where);

    var exact = document.createElement("pre");
    exact.className = "fleet-ping-json";
    exact.textContent = JSON.stringify(body.payload, null, 2);
    slot.appendChild(exact);
  }

  // refreshShare reads from /api/cloud whether this box shares statistics.
  function refreshShare() {
    var note = document.getElementById("statistics-share-note");
    if (!note) return;
    fetch("/api/cloud")
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (status) { note.textContent = shareLine(status); })
      .catch(function () { note.textContent = shareLine(null); });
  }

  function refresh() {
    var slot = document.getElementById("fleet-ping-payload");
    if (!slot) return;
    fetch("/api/fleet-ping")
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (body) {
        if (!body) {
          slot.textContent = "";
          var err = document.createElement("p");
          err.className = "hint";
          err.textContent = "Fleet statistics are not running on this box, so there is nothing to show.";
          slot.appendChild(err);
          return;
        }
        paint(body);
      })
      .catch(function () {
        slot.textContent = "";
        var err = document.createElement("p");
        err.className = "hint";
        err.textContent = "Could not reach the box.";
        slot.appendChild(err);
      });
  }

  // The FTW app and statistics share a settings page: both come with FTW
  // Cloud. Keep this as a reusable panel instead of a tab so the payloads and
  // privacy wording stay in one place.
  S.fleetPing = {
    _pure: { payloadRows: payloadRows, describe: describe, whereLine: whereLine, shareLine: shareLine },

    // Saving the config does not change the answer, but the payload under it
    // is built from the config, so read both again.
    afterSave: function () { refresh(); refreshShare(); },

    render: function () {
      setTimeout(function () {
        refreshShare();
        refresh();
      }, 0);

      return (
        "<fieldset><legend>Statistics</legend>" +
        '<p id="statistics-share-note" class="fleet-share-state" role="status">Checking…</p>' +
        '<p class="hint">With FTW Cloud on, this box sends hourly reports, which Sourceful links to your ' +
        "Cloud home for 48 hours so it can delete them, and one daily report with no box id, shown below. " +
        "They are part of FTW Cloud's terms.</p>" +
        '<h4 class="fleet-report-title">Hourly reports</h4>' +
        '<p class="hint">Each carries the energy this box recorded in one closed hour: grid import and export, ' +
        "solar generation, battery charge and discharge, and vehicle charge and discharge. It also carries " +
        "the battery size, the solar size and the battery and charger power limits set on this box. The " +
        "values are rounded to 10 Wh or 10 W. They go over the box's own link to FTW Cloud.</p>" +
        '<h4 class="fleet-report-title">Daily fleet report</h4>' +
        '<p class="hint">The fleet report carries ten things once a day: its ' +
        "FTW version, its release channel, the kinds of device it talks to, " +
        "roughly how much battery, its price zone, roughly how old the " +
        "install is, and four rough marks of how it ran: how slow its slowest " +
        "plan of the last day was, how many plans fell back, how often its " +
        "drivers failed to read, and whether its newest update of the last week " +
        "failed. Nothing else — no id, no key, no serial, no site name, no " +
        "counter, no timestamp — so nothing in the message says which box sent " +
        "it. The message itself cannot prove how many unique boxes sent reports.</p>" +
        '<p class="hint fleet-ping-limits">Two limits, plainly. Those ten things still describe ' +
        "you: a beta box in a small price zone with a big battery may be the " +
        "only one of its kind. And the receiving service sees the address during " +
        "the request, the way any website does. What it keeps depends on the " +
        "endpoint shown below. Here is the whole message, as this box would send it right now.</p>" +
        '<div id="fleet-ping-payload"></div>' +
        "</fieldset>"
      );
    },
  };
})();
