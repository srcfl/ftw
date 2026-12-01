// connect.js — the box's own page for letting an assistant in. Its paths are
// relative, so it works below Home Assistant's ingress prefix as well.
//
// An assistant's connection page at FTW Cloud links here, to
// /connect#code=ABCDEFGH&back=<that page>. The owner signs in, or chooses the
// house password on a new box, sees which assistant asks for what, and
// chooses Allow. That one choice turns on FTW Cloud when it is off and lets
// the assistant in for reading and setup; control stays off until the owner
// allows it later. Then the browser goes back to the connection page, which
// sends it on to the assistant. Without a code the page says how to start a
// connection in an assistant.
(function () {
  'use strict';

  var DAY_S = 24 * 3600;
  var DEFAULT_S = 90 * DAY_S;
  var CLOUD_ORIGIN = 'https://cloud.ftw.energy';

  // ---- logic, without the page (tested in connect.test.mjs) ----

  // The code and the way back, from the fragment the connection page wrote.
  function parseFragment(hash) {
    var params = new URLSearchParams(String(hash || '').replace(/^#/, ''));
    var code = String(params.get('code') || '').toUpperCase().replace(/[\s-]/g, '');
    return { code: /^[A-Z0-9]{8}$/.test(code) ? code : '', back: params.get('back') || '' };
  }

  // The way back only ever leads to the connection page this box's FTW
  // Cloud serves: a link someone else wrote cannot send the browser on.
  function safeBack(back, lookup) {
    try {
      var b = new URL(back), l = new URL(lookup);
      if (b.origin !== l.origin || b.protocol !== 'https:') return '';
      return /^\/oauth\/requests\/[A-Za-z0-9_-]{8,64}\/connect$/.test(b.pathname) && !b.search && !b.hash ? b.href : '';
    } catch (e) {
      return '';
    }
  }

  // FTW Cloud's address for assistants, on the host this box links to.
  function mcpAddress(lookup) {
    var origin = CLOUD_ORIGIN;
    try { origin = new URL(lookup).origin; } catch (e) { /* keep the default */ }
    return origin + '/mcp?profile=public';
  }

  function claudeLink(address) {
    return 'https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=FTW&connectorUrl=' +
      encodeURIComponent(address);
  }

  // What Allow grants: everything the offer reads, and setup when it asks
  // for it, for 90 days or less. Control ops wait for the owner's own yes.
  function grantFor(view, registry, box) {
    var write = (registry && registry.writeScopes) || [];
    var calls = (registry && registry.callScopes) || [];
    var scopes = (view.scopes || []).filter(function (s) {
      return write.indexOf(s) < 0 || calls.indexOf(s) >= 0;
    });
    var longestMs = Number(((box && box.longestMs) || {})[view.role || 'agent']);
    var longest = longestMs > 0 ? Math.floor(longestMs / 1000) : 30 * DAY_S;
    var ttlS = Math.min(DEFAULT_S, longest, Math.floor(Number(view.ttlS) || DEFAULT_S));
    var perMin = Number(view.caps && view.caps.perMin) || 0;
    return { scopes: scopes.sort(), ops: [], caps: { holdS: 0, maxW: 0, perMin: perMin }, ttlS: ttlS };
  }

  function setsUp(scopes, registry) {
    var calls = (registry && registry.callScopes) || [];
    return (scopes || []).some(function (s) { return calls.indexOf(s) >= 0; });
  }

  function cloudReady(cloud) {
    return !!cloud && cloud.link === 'on' && !cloud.statisticsOnly && !!cloud.cloudTermsAccepted;
  }

  window.FTWConnect = {
    parseFragment: parseFragment, safeBack: safeBack, mcpAddress: mcpAddress,
    claudeLink: claudeLink, grantFor: grantFor, setsUp: setsUp, cloudReady: cloudReady,
  };
  if (typeof document === 'undefined' || !document.getElementById('connect-busy')) return;

  // ---- the page ----

  var $ = function (id) { return document.getElementById(id); };
  var request = parseFragment(location.hash);
  var state = {};

  function show(id) {
    ['connect-busy', 'connect-add', 'connect-password', 'connect-offer', 'connect-done'].forEach(function (s) {
      $(s).hidden = s !== id;
    });
  }
  function busy(text) { $('connect-busy-text').textContent = text; show('connect-busy'); }
  function problem(text) {
    var e = $('connect-error');
    e.textContent = text || '';
    e.hidden = !text;
  }

  function readJSON(r) { return r.json().catch(function () { return {}; }); }
  function get(path) {
    return fetch(path, { cache: 'no-store' }).then(function (r) {
      return readJSON(r).then(function (body) { return { ok: r.ok, status: r.status, body: body }; });
    }).catch(function () { return { ok: false, status: 0, body: {} }; });
  }
  function post(path, body) {
    return fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
      .then(function (r) { return readJSON(r).then(function (b) { return { ok: r.ok, status: r.status, body: b }; }); });
  }

  function load() {
    return Promise.all([get('api/agents'), get('api/auth/status'), get('api/cloud'), get('api/cloud/stats-policy')])
      .then(function (got) {
        state.agents = got[0];
        state.auth = got[1].ok ? got[1].body : null;
        state.cloud = got[2].ok ? got[2].body : null;
        state.policy = got[3].ok ? got[3].body : null;
      });
  }

  // What has to happen before a code can be looked up, or null.
  function blocker() {
    var a = state.agents;
    if (a.status === 503) return { text: 'Assistants reach this box over the same link as the FTW app, and it is off. Turn on "Let the FTW app connect to this box" under Settings → FTW app, then try again.' };
    if (!a.ok) return { text: 'The box did not answer. Reload this page in a moment.' };
    var auth = state.auth || {};
    if (!auth.home_assistant && (!auth.lan_auth || !auth.configured)) return { password: 'choose' };
    var box = a.body.box || {};
    if (!box.widen) return { password: 'signin' };
    if (!box.offers || !box.lookup) return { text: 'This version of FTW cannot let assistants in yet. Update it under More → Version.' };
    if (box.clock !== 'ok') return { clock: true };
    return null;
  }

  function askPassword(kind) {
    var choose = kind === 'choose';
    $('connect-password-title').textContent = choose ? 'Choose a house password' : 'Sign in to your box';
    $('connect-password-lede').textContent = choose
      ? 'It protects this box on your network. Keep it somewhere safe.'
      : 'Type the house password you chose for this box.';
    $('connect-pw').autocomplete = choose ? 'new-password' : 'current-password';
    $('connect-pw-again-row').hidden = !choose;
    show('connect-password');
    $('connect-pw').focus();
    $('connect-password-form').onsubmit = function (e) {
      e.preventDefault();
      var pw = $('connect-pw').value;
      if (!pw) return;
      if (choose && pw !== $('connect-pw-again').value) { problem('The two passwords are not the same.'); return; }
      problem('');
      $('connect-pw-go').disabled = true;
      post(choose ? 'api/auth/password' : 'api/auth/login', choose ? { enabled: true, password: pw } : { password: pw })
        .then(function (r) {
          $('connect-pw-go').disabled = false;
          if (!r.ok) {
            problem(r.status === 401 ? 'That is not the house password. After five wrong tries, wait 30 seconds.'
              : (r.body.error || 'The box refused. Try again.'));
            return;
          }
          $('connect-pw').value = '';
          $('connect-pw-again').value = '';
          start();
        })
        .catch(function () { $('connect-pw-go').disabled = false; problem('The box did not answer. Try again.'); });
    };
  }

  function showAdd() {
    var box = (state.agents.body && state.agents.body.box) || {};
    var address = mcpAddress(box.lookup);
    $('connect-address').value = address;
    $('connect-claude').href = claudeLink(address);
    $('connect-copy').onclick = function () {
      var input = $('connect-address');
      var done = function () { $('connect-copy').textContent = 'Copied'; };
      var bySelection = function () {
        input.focus(); input.select();
        try { if (document.execCommand('copy')) done(); } catch (e) { /* stays selected */ }
      };
      if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(address).then(done, bySelection);
      else bySelection();
    };
    show('connect-add');
  }

  function lookUp() {
    var box = state.agents.body.box;
    busy('Asking FTW Cloud for the request…');
    return fetch(box.lookup + '?code=' + encodeURIComponent(request.code), {
      cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer',
    })
      .catch(function () { return { ok: false, status: 0 }; })
      .then(function (r) {
        if (!r.ok) {
          throw new Error(r.status === 404
            ? 'This request is no longer waiting: it was used or ran out after ten minutes. Connect again from your assistant.'
            : r.status === 429 ? 'Too many tries. Wait a minute, then reload this page.'
              : 'FTW Cloud did not answer. Check that the box is online, then reload this page.');
        }
        return r.json();
      })
      .then(function (found) {
        if (found.status && found.status !== 'pending') throw new Error('This request is ' + String(found.status).slice(0, 20) + '. Connect again from your assistant.');
        if (!found.offer) throw new Error('FTW Cloud sent no request for that code.');
        return post('api/agents/offer', { offer: found.offer }).then(function (r) {
          if (!r.ok) throw new Error(r.body.error || 'The box refused the request.');
          state.offer = found.offer;
          state.view = r.body;
          showOffer();
        });
      })
      .catch(function (e) { show(''); problem(e.message || String(e)); });
  }

  function clientName(v) {
    return String(v.client || 'The assistant').replace(/["“”]/g, '').slice(0, 64);
  }

  function showOffer() {
    var v = state.view, registry = state.agents.body.registry || {};
    var name = clientName(v);
    var setup = setsUp(v.scopes, registry);
    $('connect-offer-title').textContent = 'Let ' + name + (setup ? ' set up and read your home?' : ' read your home?');
    $('connect-offer-who').textContent = v.verified
      ? 'A client FTW Cloud knows' + (v.clientHost ? ', from ' + v.clientHost : '') + '.'
      : 'FTW Cloud does not know this client: the name is what it calls itself. Allow it only if you just connected it.';
    $('connect-offer-who').className = v.verified ? 'quiet' : 'warn';
    var rights = $('connect-offer-rights');
    rights.textContent = '';
    [['Read power, plans, history and settings', true],
      ['Save the setup you confirm in the chat, and restart to apply it', setup],
      ['Control your equipment only after you allow it separately', true]].forEach(function (r) {
      if (!r[1]) return;
      var li = document.createElement('li');
      li.textContent = r[0];
      rights.appendChild(li);
    });
    $('connect-offer-cloud').hidden = cloudReady(state.cloud);
    show('connect-offer');
    $('connect-allow').focus();
  }

  function allow() {
    var v = state.view, list = state.agents.body;
    var grant = grantFor(v, list.registry, list.box);
    $('connect-allow').disabled = true;
    problem('');
    var cloudFirst = cloudReady(state.cloud) ? Promise.resolve() : (function () {
      if (!state.policy || !state.policy.cloud_policy) return Promise.reject(new Error('The box could not say which FTW Cloud terms apply. Reload this page.'));
      return post('api/cloud/grant', { scopes: state.policy.cloud_scopes, policy: state.policy.cloud_policy })
        .then(function (r) { if (!r.ok) throw new Error(r.body.error || 'The box could not turn on FTW Cloud.'); });
    })();
    cloudFirst
      .then(function () {
        return post('api/agents', { offer: state.offer, scopes: grant.scopes, ops: grant.ops, caps: grant.caps, ttlS: grant.ttlS });
      })
      .then(function (r) {
        if (!r.ok) throw new Error(r.body.error || 'The box refused. Connect again from your assistant.');
        var back = safeBack(request.back, list.box.lookup);
        $('connect-done-title').textContent = 'Allowed';
        $('connect-done-text').textContent = back
          ? 'Going back to ' + clientName(v) + '…'
          : 'Go back to ' + clientName(v) + ': it continues by itself. You can close this page.';
        show('connect-done');
        if (back) setTimeout(function () { location.replace(back); }, 700);
      })
      .catch(function (e) { $('connect-allow').disabled = false; problem(e.message || String(e)); });
  }

  $('connect-allow').onclick = allow;
  $('connect-not-now').onclick = function () {
    $('connect-done-title').textContent = 'Not allowed';
    $('connect-done-text').textContent = 'Nothing changed. You can close this page.';
    show('connect-done');
  };

  // A new box sets its clock over the internet; give it a minute.
  var clockTries = 0;
  function start() {
    problem('');
    busy('Checking the box…');
    load().then(function () {
      var b = blocker();
      if (b && b.password) { askPassword(b.password); return; }
      if (b && b.clock && clockTries++ < 24) {
        busy('The box is setting its clock over the internet…');
        setTimeout(start, 5000);
        return;
      }
      if (b) { show(''); problem(b.clock ? 'The box\'s clock is not set. Check that it is online, then reload this page.' : b.text); return; }
      if (!request.code) { showAdd(); return; }
      lookUp();
    });
  }
  start();
})();
