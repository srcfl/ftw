(function () {
  "use strict";

  var POLL_MS = 2000;
  var MAX_POLLS = 22;
  var states = {
    uploading: "Uploading",
    ready: "Ready to review",
    testing: "Waiting for a fresh MQTT message",
    passed: "Read-only test passed",
    failed: "Test failed",
    invalid: "Invalid draft",
  };

  function node(parent, tag, text) {
    var child = document.createElement(tag);
    if (text) child.textContent = text;
    parent.appendChild(child);
    return child;
  }

  function button(parent, text) {
    var child = node(parent, "button", text);
    child.type = "button";
    child.className = "btn-add";
    return child;
  }

  function select(parent, id, label) {
    node(parent, "label", label).htmlFor = id;
    var child = node(parent, "select");
    child.id = id;
    return child;
  }

  function option(parent, value, label) {
    node(parent, "option", label).value = value;
  }

  function sameDraft(a, b) {
    return a && b && a.id === b.id && a.sha256 === b.sha256;
  }

  function readReply(reply, expected) {
    var draft = reply.draft || reply;
    if (!sameDraft(draft, expected) || typeof draft.source !== "string") {
      throw new Error("FTW returned a different draft. Refresh and review it again.");
    }
    return draft;
  }

  function draftLabel(draft) {
    var progress = draft.state === "uploading" ? " (" + draft.received_bytes + "/" + draft.size_bytes + " bytes)" : "";
    return draft.id + " · " + (states[draft.state] || "Unknown state") + progress;
  }

  function download(draft) {
    var url = URL.createObjectURL(new Blob([draft.source], {type: "text/plain;charset=utf-8"}));
    var link = document.createElement("a");
    link.href = url;
    link.download = "ftw-assistant-" + draft.sha256.replace(/[^a-f0-9]/gi, "").slice(0, 12) + ".lua";
    link.click();
    window.setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
  }

  function mount(panel, apiFetch, editorForProbe, settingsForProbe) {
    var details = node(panel, "details");
    var summary = node(details, "summary", "Assistant driver drafts");
    var body = node(details, "div");
    body.className = "driver-lab-body";
    var status = node(body, "p");
    status.setAttribute("role", "status");
    var refresh = button(body, "Refresh drafts");
    var authorization = node(body, "div");
    authorization.hidden = true;
    var authorizedUntil = node(authorization, "p");
    var revoke = button(authorization, "Stop assistant follow-up tests");
    var workspace = node(body, "div");
    var picker = select(workspace, "driver-lab-draft", "Draft");
    var draftInfo = node(workspace, "div");
    var review = button(draftInfo, "Review Lua source");
    var discard = button(draftInfo, "Discard draft");
    var inspected = node(draftInfo, "div");
    var hash = node(inspected, "p");
    var source = node(inspected, "pre");
    source.tabIndex = 0;
    source.setAttribute("aria-label", "Reviewed Lua source");
    var target = select(inspected, "driver-lab-target", "Configured MQTT device");
    node(inspected, "label", "MQTT state topic").htmlFor = "driver-lab-topic";
    var stateTopic = node(inspected, "input");
    stateTopic.id = "driver-lab-topic";
    stateTopic.type = "text";
    stateTopic.autocomplete = "off";
    stateTopic.maxLength = 256;
    node(inspected, "p", "The test reads one fresh MQTT message. The assistant receives the readings and diagnostics that the Lua draft produces from that message. Choose a topic you want to share.");
    var grant = node(inspected, "label");
    var allowFollowups = node(grant, "input");
    allowFollowups.type = "checkbox";
    node(grant, "span", " Let this assistant repeat read tests for 15 minutes");
    var test = button(inspected, "Run read-only test");
    var evidence = node(draftInfo, "div");
    var result = node(evidence, "p");
    var readings = node(evidence, "ul");
    readings.setAttribute("aria-label", "Read-only test readings");
    var chargerSettings = button(evidence, "Open charger settings");
    var settingsHint = node(evidence, "p", "Use Test connection on the charger. When the readings look right, use Save to apply your settings.");
    var handoff = button(evidence, "Download reviewed Lua");
    handoff.hidden = true;
    var openEditor = button(evidence, "Open reviewed Lua in editor");
    openEditor.hidden = true;
    var next = node(evidence, "p");
    next.hidden = true;

    var drafts = [];
    var targets = [];
    var current = null;
    var preview = null;
    var approvedTarget = null;
    var busy = false;
    var timer = null;
    var pollsLeft = MAX_POLLS;

    function open() {
      return details.open && panel.isConnected && !document.hidden && !panel.closest(".hidden");
    }

    function exactTopic() {
      var topic = stateTopic.value;
      return topic && topic === topic.trim() && !topic.startsWith("$") && !/[+#\0]/.test(topic);
    }

    function refreshControls() {
      var isTesting = current && current.state === "testing";
      var reviewed = sameDraft(current, preview);
      var canTest = reviewed && ["ready", "passed", "failed"].indexOf(current.state) >= 0;
      refresh.disabled = busy;
      revoke.disabled = busy;
      picker.disabled = busy;
      workspace.hidden = drafts.length === 0;
      draftInfo.hidden = !current;
      review.disabled = busy || !current || current.state === "uploading" || current.state === "invalid";
      discard.disabled = busy || !current || isTesting;
      inspected.hidden = !reviewed;
      target.disabled = busy || isTesting || targets.length === 0;
      stateTopic.disabled = busy || isTesting || !approvedTarget;
      test.disabled = busy || !canTest || !approvedTarget || !exactTopic();
      allowFollowups.disabled = test.disabled;
      handoff.hidden = !current || current.state !== "passed" || !current.probe;
      handoff.disabled = busy || !reviewed;
      chargerSettings.hidden = handoff.hidden || !settingsForProbe || !settingsForProbe(current.probe);
      settingsHint.hidden = chargerSettings.hidden;
      openEditor.hidden = handoff.hidden || !editorForProbe || !editorForProbe(current.probe);
      openEditor.disabled = handoff.disabled;
      if (handoff.hidden) next.hidden = true;
    }

    function showEvidence() {
      var probe = current && current.probe;
      var fixture = current && current.fixture_result;
      var parts = [];
      if (current) {
        if (fixture && current.state === "testing") parts.push("Running the built-in HTTP sample on this box");
        else parts.push(states[current.state] || "Unknown state");
        if (current.error) parts.push(current.error);
      }
      if (fixture?.runtime === "ftw_lua") {
        parts.push("Executed in FTW on this box using synthetic MyUplink HTTP responses");
      }
      if (probe) {
        parts.push(probe.target + " · " + probe.topic);
        var observed = new Date(probe.observed_at_ms);
        if (Number.isFinite(observed.getTime())) parts.push("MQTT received " + observed.toLocaleString());
        if (probe.runtime === "ftw_lua") parts.push("Executed in FTW on this box");
        parts.push("Check charger control separately.");
      }
      result.textContent = parts.join(" · ");
      readings.replaceChildren();
      var values = probe && Array.isArray(probe.readings) ? probe.readings : [];
      var metrics = Array.isArray(fixture?.result?.metrics) ? fixture.result.metrics : [];
      readings.hidden = values.length === 0 && metrics.length === 0;
      values.forEach(function (reading) {
        if (!Number.isFinite(reading.power_w)) return;
        var facts = [reading.power_w.toLocaleString() + " W reported by draft"];
        if (typeof reading.connected === "boolean") facts.push(reading.connected ? "Cable connected" : "Cable disconnected");
        if (typeof reading.charging === "boolean") facts.push(reading.charging ? "Charging" : "Idle");
        node(readings, "li", facts.join(" · "));
      });
      metrics.forEach(function (metric) {
        if (Number.isFinite(metric.value)) {
          node(readings, "li", metric.name + " · " + metric.value.toLocaleString() + " " + metric.unit);
        }
      });
    }

    function showCurrent(draft) {
      if (!sameDraft(draft, current)) {
        preview = null;
        approvedTarget = null;
        allowFollowups.checked = false;
        target.value = "";
        stateTopic.value = "";
        hash.textContent = "";
        source.textContent = "";
        next.hidden = true;
      }
      current = draft;
      showEvidence();
      refreshControls();
    }

    function showAuthorization(reply) {
      authorization.hidden = reply.authorized !== true;
      var until = new Date(reply.authorization_expires_at_ms);
      authorizedUntil.textContent = Number.isFinite(until.getTime())
        ? "Assistant follow-up tests allowed until " + until.toLocaleTimeString() + "."
        : "Assistant follow-up tests allowed.";
    }

    function applyList(reply) {
      drafts = Array.isArray(reply.drafts) ? reply.drafts : [];
      targets = Array.isArray(reply.targets) ? reply.targets : [];
      var selected = drafts.findIndex(function (draft) { return sameDraft(draft, current); });
      var targetIndex = targets.findIndex(function (item) {
        return approvedTarget && item.name === approvedTarget.name && item.topic === approvedTarget.topic;
      });
      picker.replaceChildren();
      option(picker, "", "Choose a draft");
      drafts.forEach(function (draft, index) { option(picker, String(index), draftLabel(draft)); });
      picker.value = selected < 0 ? "" : String(selected);
      target.replaceChildren();
      option(target, "", targets.length ? "Choose a device" : "No configured MQTT devices");
      targets.forEach(function (item, index) { option(target, String(index), item.name); });
      target.value = targetIndex < 0 ? "" : String(targetIndex);
      approvedTarget = targetIndex < 0 ? null : targets[targetIndex];
      if (!approvedTarget) {
        stateTopic.value = "";
        allowFollowups.checked = false;
      }
      summary.textContent = drafts.length ? "Assistant driver drafts (" + drafts.length + ")" : "Assistant driver drafts";
      showCurrent(selected < 0 ? null : drafts[selected]);
      if (Object.prototype.hasOwnProperty.call(reply, "authorized")) showAuthorization(reply);
      status.textContent = drafts.length ? "" : "No assistant driver drafts.";
    }

    function schedulePoll() {
      window.clearTimeout(timer);
      timer = null;
      if (!open() || !drafts.some(function (draft) { return draft.state === "testing"; })) return;
      if (pollsLeft <= 0) {
        status.textContent = "Still waiting for the result. Refresh drafts to check again.";
        return;
      }
      timer = window.setTimeout(function () {
        timer = null;
        if (!open()) return;
        pollsLeft--;
        load();
      }, POLL_MS);
    }

    async function request(action, argumentsForAction, apply) {
      if (busy) return;
      busy = true;
      window.clearTimeout(timer);
      status.textContent = "";
      refreshControls();
      try {
        var response = await apiFetch("/api/driver-lab/review", {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify(Object.assign({action: action}, argumentsForAction)),
        });
        if (action === "list" && [401, 403, 404].indexOf(response.status) >= 0) {
          panel.hidden = true;
          details.open = false;
          return;
        }
        var reply = await response.json();
        if (!response.ok) throw new Error(reply.error || "FTW could not complete the request.");
        panel.hidden = false;
        apply(reply);
      } catch (error) {
        panel.hidden = false;
        status.textContent = error.message || "FTW could not complete the request.";
      } finally {
        busy = false;
        refreshControls();
        schedulePoll();
      }
    }

    function load() {
      return request("list", {}, applyList);
    }

    function reload() {
      pollsLeft = MAX_POLLS;
      load();
    }

    function identity() {
      return {id: current.id, sha256: current.sha256};
    }

    details.addEventListener("toggle", function () {
      if (open()) reload();
      else window.clearTimeout(timer);
    });
    refresh.addEventListener("click", reload);
    revoke.addEventListener("click", function () {
      request("revoke", {}, function (reply) {
        showAuthorization(reply);
        status.textContent = "Assistant follow-up tests stopped.";
      });
    });
    picker.addEventListener("change", function () { showCurrent(drafts[picker.value] || null); });
    target.addEventListener("change", function () {
      approvedTarget = targets[target.value] || null;
      stateTopic.value = approvedTarget ? approvedTarget.topic : "";
      allowFollowups.checked = false;
      refreshControls();
    });
    stateTopic.addEventListener("input", function () {
      allowFollowups.checked = false;
      refreshControls();
    });
    review.addEventListener("click", function () {
      var exact = identity();
      request("read", exact, function (reply) {
        preview = readReply(reply, exact);
        hash.textContent = "Source SHA-256 " + preview.sha256;
        source.textContent = preview.source;
      });
    });
    test.addEventListener("click", function () {
      if (!sameDraft(current, preview) || !approvedTarget || !exactTopic()) return;
      var exact = identity();
      var approval = Object.assign({}, exact, {target: approvedTarget.name, topic: stateTopic.value});
      if (allowFollowups.checked) approval.allow_followups = true;
      request("test", approval, function (reply) {
        if (!sameDraft(reply.draft, exact)) throw new Error("FTW returned a different draft. Refresh and review it again.");
        pollsLeft = MAX_POLLS;
        allowFollowups.checked = false;
        var index = drafts.findIndex(function (draft) { return sameDraft(draft, exact); });
        drafts[index] = reply.draft;
        picker.options[index + 1].textContent = draftLabel(reply.draft);
        showCurrent(reply.draft);
      });
    });
    chargerSettings.addEventListener("click", function () {
      var show = current && current.state === "passed" && settingsForProbe && settingsForProbe(current.probe);
      if (show) show();
    });
    openEditor.addEventListener("click", function () {
      var exact = identity();
      request("handoff", exact, function (reply) {
        var tested = readReply(reply, exact);
        var edit = editorForProbe(tested.probe);
        if (!edit) throw new Error("The tested device is no longer available in the local editor.");
        edit(tested);
      });
    });
    handoff.addEventListener("click", function () {
      var exact = identity();
      request("handoff", exact, function (reply) {
        download(readReply(reply, exact));
        next.textContent = "Review the file in the local driver editor before applying it. For charger control, use FTW’s supported charger settings and approve control separately.";
        next.hidden = false;
      });
    });
    discard.addEventListener("click", function () {
      var exact = identity();
      if (!window.confirm("Discard this assistant draft?")) return;
      request("discard", exact, function () {
        applyList({drafts: drafts.filter(function (draft) { return !sameDraft(draft, exact); }), targets: targets});
        status.textContent = "Draft discarded.";
      });
    });
    load();
  }

  (window.FTWSettings = window.FTWSettings || {tabs: {}}).mountDriverLab = mount;
})();
