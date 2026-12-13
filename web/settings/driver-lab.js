(function () {
  "use strict";

  // The owner's view of what connected assistants staged and run. The
  // assistant asks in chat before each step; this view shows the drafts and
  // lets the owner end, keep or discard them.
  var POLL_MS = 3000;
  var trialStates = {
    checking: "Starting",
    running: "Running, no readings yet",
    observed: "Running with fresh readings",
    kept: "Kept as the device's local driver",
    ended: "Ended",
  };
  var LIVE = ["checking", "running", "observed"];

  function node(parent, tag, text, className) {
    var child = document.createElement(tag);
    if (text) child.textContent = text;
    if (className) child.className = className;
    parent.appendChild(child);
    return child;
  }

  function button(parent, text) {
    var child = node(parent, "button", text, "btn-add");
    child.type = "button";
    return child;
  }

  function countdown(ms) {
    var left = Math.max(0, Math.round((ms - Date.now()) / 1000));
    return Math.floor(left / 60) + ":" + (left % 60 < 10 ? "0" : "") + (left % 60);
  }

  function value(item) {
    if (item.name) return item.name + " · " + item.value + (item.unit ? " " + item.unit : "");
    return item.kind + " · " + Math.round(item.power_w) + " W";
  }

  function liveTrial(draft) {
    return !!draft.temporary_trial && LIVE.indexOf(draft.temporary_trial.state) >= 0;
  }

  function mount(panel, apiFetch) {
    var details = node(panel, "details");
    node(details, "summary", "Assistant driver drafts");
    var body = node(details, "div", null, "driver-lab-body");
    node(body, "p", "A trial runs with this device's real settings. FTW hides its passwords in what the assistant sees, " +
      "but the draft could still reveal them, and an assistant with setup access can read backups. Let only an assistant you trust run trials.");
    var status = node(body, "p");
    status.setAttribute("role", "status");
    var list = node(body, "div");
    var drafts = [];
    var timer = null;
    var busy = false;
    var seen = false;
    // Set once FTW says this view is not for this user: no more requests.
    // A 401 only means not signed in yet, so signing in clears it.
    var stopped = false;
    var signedOut = false;
    // Polls redraw the list; a source the owner opened stays open. The list
    // carries no source: it is fetched once, when the owner opens it.
    var reading = new Set();
    var sources = new Map();

    function open() {
      return panel.isConnected && !document.hidden && !panel.closest("[hidden], .hidden");
    }

    function schedule() {
      window.clearTimeout(timer);
      timer = null;
      if (stopped || !drafts.some(liveTrial) || !details.open || !open()) return;
      timer = window.setTimeout(function () {
        timer = null;
        if (open()) request({action: "list"});
      }, POLL_MS);
    }

    async function request(payload, question) {
      if (stopped || busy || (question && !window.confirm(question))) return;
      busy = true;
      window.clearTimeout(timer);
      try {
        var response = await apiFetch("/api/driver-lab/review", {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify(payload),
        });
        if (payload.action === "list" && [401, 403, 404].indexOf(response.status) >= 0) {
          stopped = true;
          signedOut = response.status === 401;
          panel.hidden = true;
          return;
        }
        var reply = await response.json();
        if (!response.ok) throw new Error(reply.error || "FTW could not complete the request.");
        status.textContent = "";
        if (payload.action !== "list") {
          busy = false;
          return request({action: "list"});
        }
        drafts = reply.drafts || [];
        panel.hidden = drafts.length === 0;
        // A running trial changes a device's driver: show it without a click.
        if (!seen && drafts.some(liveTrial)) details.open = true;
        seen = true;
        render();
      } catch (error) {
        status.textContent = error.message || "FTW could not complete the request.";
      } finally {
        busy = false;
        schedule();
      }
    }

    async function loadSource(draft, key, pre) {
      if (sources.has(key)) {
        pre.textContent = sources.get(key);
        return;
      }
      pre.textContent = "Loading…";
      try {
        var response = await apiFetch("/api/driver-lab/review", {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify({action: "source", id: draft.id, sha256: draft.sha256}),
        });
        var reply = await response.json();
        if (!response.ok || typeof reply.source !== "string") {
          throw new Error(reply.error || "FTW could not read this draft.");
        }
        sources.set(key, reply.source);
        pre.textContent = reply.source;
      } catch (error) {
        pre.textContent = error.message || "FTW could not read this draft.";
      }
    }

    function render() {
      list.replaceChildren();
      drafts.forEach(function (draft) {
        var exact = {id: draft.id, sha256: draft.sha256};
        var item = node(list, "section", null, "driver-lab-draft");
        node(item, "p", draft.id + " · " + (draft.assistant || "assistant") + " · " +
          (draft.state === "uploading" ? draft.received_bytes + "/" + draft.size_bytes + " bytes" : draft.size_bytes + " bytes"));
        node(item, "p", "SHA-256 " + draft.sha256);
        var trial = draft.temporary_trial;
        var live = liveTrial(draft);
        if (trial) {
          var line = trial.device + " · " + (trialStates[trial.state] || trial.state);
          if (live) line += " · reverts in " + countdown(trial.expires_at_ms);
          node(item, "p", line);
          var values = (trial.readings || []).concat(trial.metrics || []);
          if (values.length) {
            var readings = node(item, "ul");
            readings.setAttribute("aria-label", "Trial readings");
            values.forEach(function (reading) { node(readings, "li", value(reading)); });
          }
          if (trial.last_error) node(item, "p", "Last error: " + trial.last_error);
        }
        if (draft.test) {
          node(item, "p", "Read-only test on " + draft.test.device + ": " +
            (draft.test.passed ? "passed" : (draft.test.message || draft.test.problem || "failed")));
        }
        if (draft.state !== "uploading") {
          var code = node(item, "details");
          var key = draft.id + "@" + draft.sha256;
          node(code, "summary", "Lua source");
          var source = node(code, "pre");
          source.tabIndex = 0;
          source.setAttribute("aria-label", "Lua source of " + draft.id);
          code.open = reading.has(key);
          if (code.open) loadSource(draft, key, source);
          code.addEventListener("toggle", function () {
            if (code.open) {
              reading.add(key);
              loadSource(draft, key, source);
            } else {
              reading.delete(key);
            }
          });
        }
        if (live) {
          button(item, "Revert now").addEventListener("click", function () {
            request(Object.assign({action: "revert"}, exact));
          });
          button(item, "Keep").addEventListener("click", function () {
            request(Object.assign({action: "keep"}, exact),
              "Keep this Lua as the driver for " + trial.device + "? It stays after the trial and after a restart, " +
              "and it can write to the device, even if the driver it replaces could only read.");
          });
        } else if (draft.state !== "testing") {
          button(item, "Discard").addEventListener("click", function () {
            request(Object.assign({action: "discard"}, exact));
          });
        }
      });
    }

    details.addEventListener("toggle", function () {
      if (details.open) request({action: "list"});
      else window.clearTimeout(timer);
    });
    // The page raises this once the owner signs in.
    if (typeof window.addEventListener === "function") {
      window.addEventListener("ftw-owner-ready", function () {
        if (!signedOut || !panel.isConnected) return;
        stopped = false;
        signedOut = false;
        request({action: "list"});
      });
    }
    request({action: "list"});
  }

  window.FTWSettings = window.FTWSettings || {};
  window.FTWSettings.mountDriverLab = mount;
})();
