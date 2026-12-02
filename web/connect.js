// connect.js — the box's own page for letting an assistant in. Its paths are
// relative, so it works below Home Assistant's ingress prefix as well.
//
// A new box opens it after assistant setup. The owner chooses ChatGPT,
// Claude or another assistant; the box turns on FTW Cloud and makes an
// invitation for reading and setup, and the browser takes it by way of FTW
// Cloud to the assistant. FTW Cloud's connection page in that browser then
// shows one Allow. The words to paste carry the invitation's short code, for
// an assistant that connects in another browser.
//
// An assistant's connection page at FTW Cloud may instead link here, to
// /connect#code=ABCDEFGH&back=<that page>. The owner sees which assistant
// asks for what and chooses Allow, and the browser goes back. A box with a
// house password asks for it first; a new box with nobody paired does not.
(function () {
  'use strict';

  var DAY_S = 24 * 3600;
  var DEFAULT_S = 90 * DAY_S;
  var CLAIM_MS = 15 * 60 * 1000;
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

  function base64Bytes(bytes, url) {
    var text = btoa(Array.from(bytes, function (b) { return String.fromCharCode(b); }).join(''));
    return url ? text.replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '') : text;
  }

  // What the box's invitation allows: what the box lets an agent read, and
  // setup, never control, for 90 days or less. 15 minutes to claim it.
  function inviteRequest(info, registry, box, label, id, secret) {
    var write = (registry && registry.writeScopes) || [];
    var calls = (registry && registry.callScopes) || [];
    var scopes = ((info && info.scopes) || []).filter(function (s) {
      return write.indexOf(s) < 0 || calls.indexOf(s) >= 0;
    }).sort();
    var longestMs = Number(((box && box.longestMs) || {}).agent);
    var ttlMs = Math.min(DEFAULT_S * 1000, longestMs > 0 ? longestMs : 30 * DAY_S * 1000);
    var now = Number(box && box.nowMs) || Date.now();
    var perMin = Number(info && info.caps && info.caps.perMin) || 0;
    return {
      id: base64Bytes(id, true), secret: base64Bytes(secret, false), label: label,
      scopes: scopes, ops: [], caps: { holdS: 0, maxW: 0, perMin: perMin },
      claimUntilMs: now + CLAIM_MS, expiresAtMs: now + ttlMs,
    };
  }

  // Deterministic CBOR {v, box, home, secret}, as protocol.AgentInviteCode.
  // It needs no Web Crypto, which a plain-HTTP page on the LAN lacks.
  function inviteCode(receipt, secret) {
    var box = Uint8Array.from(atob(receipt.box), function (s) { return s.charCodeAt(0); });
    var home = String(receipt.home || '');
    if (!/^[a-z2-7]{26}$/.test(home) || box.length !== 32 || secret.length !== 32) throw new Error('The box returned an invalid invitation.');
    function ascii(s) { return Array.from(s, function (c) { return c.charCodeAt(0); }); }
    return base64Bytes([0xa4, 0x61, 0x76, 1, 0x63].concat(ascii('box'), [0x58, 32], Array.from(box), [0x64], ascii('home'),
      [0x78, 26], ascii(home), [0x66], ascii('secret'), [0x58, 32], Array.from(secret)), true);
  }

  // The words to paste. The code is for a connection page in another
  // browser; in this one, the page knows the box already.
  function promptFor(target, code, address) {
    var text = 'I have a new FTW box on my home network. Connect to it with FTW' +
      (target === 'other' ? ', at ' + address + ',' : '') + ' and help me set it up.';
    return code ? text + ' If FTW Cloud asks for an invitation code, it is ' + code + '.' : text;
  }

  window.FTWConnect = {
    parseFragment: parseFragment, safeBack: safeBack, mcpAddress: mcpAddress,
    claudeLink: claudeLink, grantFor: grantFor, setsUp: setsUp, cloudReady: cloudReady,
    inviteRequest: inviteRequest, inviteCode: inviteCode, promptFor: promptFor,
  };
  if (typeof document === 'undefined' || !document.getElementById('connect-busy')) return;

  // ---- the page ----

  var $ = function (id) { return document.getElementById(id); };
  var request = parseFragment(location.hash);
  var state = {};

  function show(id) {
    ['connect-busy', 'connect-add', 'connect-prompt', 'connect-password', 'connect-offer', 'connect-done'].forEach(function (s) {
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
    var box = a.body.box || {};
    // A new box with nobody paired takes its first assistant without a
    // password; after that, widening needs one.
    if (!box.widen) return { password: auth.lan_auth && auth.configured ? 'signin' : 'choose' };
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
    $('connect-add-cloud').hidden = cloudReady(state.cloud);
    show('connect-add');
  }

  function wait(ms) { return new Promise(function (resolve) { setTimeout(resolve, ms); }); }

  function cloudOrigin() {
    try { return new URL(state.agents.body.box.lookup).origin; } catch (e) { return CLOUD_ORIGIN; }
  }

  function turnOnCloud() {
    if (cloudReady(state.cloud)) return Promise.resolve();
    if (!state.policy || !state.policy.cloud_policy) return Promise.reject(new Error('The box could not say which FTW Cloud terms apply. Reload this page.'));
    return post('api/cloud/grant', { scopes: state.policy.cloud_scopes, policy: state.policy.cloud_policy })
      .then(function (r) {
        if (!r.ok) throw new Error(r.body.error || 'The box could not turn on FTW Cloud.');
        state.cloud = Object.assign({}, state.cloud, { link: 'on', cloudTermsAccepted: true, statisticsOnly: false });
      });
  }

  // The box keeps the invitation; this page keeps its secret until FTW
  // Cloud has seen it. A retry sends the same request, which the box takes
  // once.
  function makeInvite(label) {
    var made = state.invite;
    if (made && made.code && Date.now() < made.codeUntil) return Promise.resolve(made);
    return get('api/agent-invites').then(function (info) {
      if (!info.ok) throw new Error((info.body && info.body.error) || 'This box cannot make an invitation. Update it under More → Version.');
      var secret = crypto.getRandomValues(new Uint8Array(32));
      made = { secret: secret, request: inviteRequest(info.body, state.agents.body.registry, state.agents.body.box,
        label, crypto.getRandomValues(new Uint8Array(16)), secret) };
      return saveInvite(made, 0);
    }).then(function () { return publish(made, 0); }).then(function () {
      state.invite = made;
      return made;
    });
  }

  function saveInvite(made, tries) {
    return post('api/agent-invites', made.request).then(function (r) {
      if (r.ok) { made.receipt = r.body.invitation; made.proof = inviteCode(made.receipt, made.secret); return; }
      // FTW Cloud may still be starting on the box.
      if (r.status >= 500 && tries < 15) return wait(2000).then(function () { return saveInvite(made, tries + 1); });
      throw new Error(r.body.error || 'The box could not make an invitation.');
    });
  }

  function publish(made, tries) {
    busy(tries ? 'Waiting for FTW Cloud to see the box…' : 'Getting the box ready…');
    return fetch(cloudOrigin() + '/oauth/invitations', {
      method: 'POST', credentials: 'omit', referrerPolicy: 'no-referrer',
      headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ invitation: made.proof }),
    }).catch(function () { return { ok: false, status: 0 }; }).then(function (r) {
      if (r.ok) return r.json();
      if (tries < 30) return wait(2000).then(function () { return publish(made, tries + 1); });
      throw new Error('FTW Cloud has not seen the box yet. Check that it is online, then try again.');
    }).then(function (body) {
      if (!body) return;
      if (!/^[A-HJ-NP-Z2-9]{3}-[A-HJ-NP-Z2-9]{3}$/.test(body.code || '')) throw new Error('FTW Cloud sent no code. Try again.');
      made.code = body.code;
      made.codeUntil = Math.min(Number(body.expiresAtMs) || 0, Date.now() + 10 * 60 * 1000);
    });
  }

  // FTW Cloud keeps the invitation in this browser and sends it on.
  function toAssistant(target) {
    var form = $('connect-from-box');
    form.action = cloudOrigin() + '/oauth/from-box';
    form.elements.invitation.value = state.invite.proof;
    form.elements.to.value = target;
    form.submit();
  }

  var LABELS = { chatgpt: 'ChatGPT', claude: 'Claude', other: 'An assistant' };

  function choose(target) {
    problem('');
    busy('Getting the box ready…');
    turnOnCloud()
      .then(function () { return makeInvite(LABELS[target]); })
      .then(function () {
        if (target === 'chatgpt') { busy('Opening ChatGPT…'); toAssistant('chatgpt'); return; }
        showPrompt(target);
      })
      .catch(function (e) { showAdd(); problem(e.message || String(e)); });
  }

  function copied(text) {
    var area = $('connect-prompt-text');
    area.focus();
    area.select();
    var ok = false;
    try { ok = document.execCommand('copy'); } catch (e) { /* stays selected */ }
    if (!ok && navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(text).catch(function () {});
    return ok;
  }

  function showPrompt(target) {
    var claude = target === 'claude';
    var text = promptFor(target, state.invite.code, mcpAddress(state.agents.body.box.lookup));
    $('connect-prompt-title').textContent = claude ? 'Copy this, then add FTW in Claude' : 'Copy this into your assistant';
    $('connect-prompt-lede').textContent = claude
      ? 'Claude asks to add FTW. Connect it and choose Allow, then paste this in a new chat.'
      : 'Add FTW to your assistant at the address in the text and connect it. Choose Allow on the page that opens, then paste this.';
    $('connect-prompt-text').value = text;
    var go = $('connect-prompt-go');
    go.textContent = claude ? 'Copy and open Claude' : 'Copy';
    go.onclick = function () {
      var ok = copied(text);
      if (claude) { toAssistant('claude'); return; }
      go.textContent = ok ? 'Copied' : 'Copy the selected text';
    };
    show('connect-prompt');
  }

  $('connect-chatgpt').onclick = function () { choose('chatgpt'); };
  $('connect-claude').onclick = function () { choose('claude'); };
  $('connect-other').onclick = function () { choose('other'); };
  $('connect-prompt-back').onclick = function (e) { e.preventDefault(); problem(''); showAdd(); };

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
