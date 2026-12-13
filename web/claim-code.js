// The claim code (ADR 0014). While a new box has no owner it waits for its
// owner on FTW Cloud, and the owner types this code when their assistant
// asks. The welcome page and Settings → Access show it, with a switch for
// the claim link. Settings also starts the claim over.
//
// GET /api/claim answers only on the home network. It names the code while
// the box has no owner, or to its owner: signed in, or on the box itself.
// To change the claim of a box with an owner, the page signs in first
// (lan-auth.js). A box without the route shows nothing.
(function (window, document) {
  "use strict";
  if (window.FTWClaim) return;

  var WAITING = "The box waits for its owner on FTW Cloud. Type this code when your assistant asks.";
  var RETIRED = "The code on the box's label no longer works.";

  function clockText(ms) {
    return new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }

  // view is what the page says about GET /api/claim's answer.
  function view(info, nowMs) {
    if (!info) return null;
    var retired = info.labelRetired ? RETIRED : "";
    if (info.owner) {
      var say = info.owner === "password" ?
        "This box has a house password, so it has an owner and takes no claim." :
        "This box has an owner, so it takes no claim.";
      if (info.code) say += " Keep the code: on your home network it proves the box is yours.";
      return { code: info.code || "", owner: true, retired: retired, say: say };
    }
    var out = { code: info.code || "", link: !!info.link, canSwitch: !!info.reachable, retired: retired };
    if (!info.reachable) {
      out.say = "This box cannot take a claim now: its FTW app link or FTW Cloud is off.";
    } else if (!info.link) {
      out.say = "The claim link is off. Turn it on to set the box up with your assistant.";
    } else if (info.lockedUntilMs && info.lockedUntilMs > nowMs) {
      out.say = "Five wrong codes were tried. The box takes no claim until " + clockText(info.lockedUntilMs) + ".";
    } else {
      out.say = WAITING;
    }
    return out;
  }

  function el(tag, attrs, text) {
    var node = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) {
      if (k === "className") node.className = attrs[k];
      else node.setAttribute(k, attrs[k]);
    });
    if (text) node.textContent = text;
    return node;
  }

  function send(method, path, body) {
    return window.fetch(path, {
      method: method,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body || {}),
      cache: "no-store",
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || "HTTP " + r.status);
        return answer;
      });
    });
  }

  // draw fills slot from the box's answer. opts.label names the code where
  // nothing else does; opts.reset offers the reset; opts.onlyCode shows the
  // block only while the box waits for its owner.
  function draw(slot, info, opts) {
    var v = view(info, Date.now());
    slot.textContent = "";
    slot.hidden = !v || !!(opts.onlyCode && (!v.code || v.owner));
    if (slot.hidden) return;
    if (v.code) {
      if (opts.label) slot.appendChild(el("p", { className: "claim-label" }, "Claim code"));
      slot.appendChild(el("p", { className: "claim-code mono", "aria-label": "Claim code " + v.code.split("").join(" ") }, v.code));
    }
    if (v.retired) slot.appendChild(el("p", { className: "claim-say" }, v.retired));
    slot.appendChild(el("p", { className: "claim-say", role: "status" }, v.say));
    var note = el("p", { className: "claim-note", "aria-live": "polite" });
    if (v.canSwitch) {
      var label = el("label", { className: "claim-switch" });
      var box = el("input", { type: "checkbox" });
      box.checked = v.link;
      box.addEventListener("change", function () {
        box.disabled = true;
        send("PUT", "/api/claim/link", { on: box.checked }).then(function (answer) {
          draw(slot, answer, opts);
        }).catch(function (e) {
          box.checked = !box.checked;
          box.disabled = false;
          note.textContent = "Could not change the claim link: " + e.message;
        });
      });
      label.appendChild(box);
      label.appendChild(document.createTextNode(" Wait for my assistant on FTW Cloud"));
      slot.appendChild(label);
    }
    if (opts.reset) {
      var reset = el("button", { type: "button", className: "btn-ghost" }, "Remove every assistant and make a new code");
      reset.addEventListener("click", function () {
        if (!window.confirm("Remove every assistant's access and make a new claim code? The old code stops working.")) return;
        reset.disabled = true;
        send("POST", "/api/claim/reset", {}).then(function (answer) {
          draw(slot, answer, opts);
          if (opts.onReset) opts.onReset();
        }).catch(function (e) {
          reset.disabled = false;
          note.textContent = "Could not start the claim over: " + e.message;
        });
      });
      slot.appendChild(reset);
    }
    slot.appendChild(note);
  }

  // mount reads the claim and draws it into slot, or leaves slot hidden.
  function mount(slot, opts) {
    opts = opts || {};
    if (!slot) return Promise.resolve(null);
    slot.hidden = true;
    return window.fetch("/api/claim", { cache: "no-store" }).then(function (r) {
      if (!r.ok) return null;
      return r.json();
    }).then(function (info) {
      if (info) draw(slot, info, opts);
      return info;
    }).catch(function () { return null; });
  }

  window.FTWClaim = { mount: mount, view: view, WAITING: WAITING, RETIRED: RETIRED };
})(window, document);
