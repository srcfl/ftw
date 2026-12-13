import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { offGridForceConfirm, offGridCopy } from './offgrid.js';

const source = readFileSync(new URL('./app.js', import.meta.url), 'utf8');

function slice(from, to) {
  const start = source.indexOf(from);
  const end = source.indexOf(to, start);
  assert.ok(start >= 0 && end > start, `slice ${from}`);
  return source.slice(start, end);
}

const commandSrc = slice('function v2xCommand', 'function renderDriverActions');
const confirmSrc = slice('function offGridForceConfirmed', '// ---------------------------------------------------------------------');
const clickSrc = slice('var v2xBtn = ev.target.closest("[data-v2x-action]")', 'v2xBtn.disabled = true;');

test('the forced-charge question names the unknown inverter limit and the risk', () => {
  const en = offGridForceConfirm('dc2', '3.0 kW', 'en');
  assert.match(en, /dc2/);
  assert.match(en, /3\.0 kW/);
  assert.match(en, /maximum output/);
  assert.match(en, /you take the risk/);
  assert.match(en, /overload the inverter/);
  assert.match(en, /battery/);
  const sv = offGridForceConfirm('dc2', '3.0 kW', 'sv');
  assert.match(sv, /maxeffekt/);
  assert.match(sv, /tar du risken/);
  assert.match(sv, /överbelasta växelriktaren/);
  assert.match(sv, /batteriet/);
  // The banner and status texts carry no such warning.
  for (const lang of ['en', 'sv']) {
    const copy = offGridCopy(lang);
    for (const key of ['text', 'forced']) {
      assert.doesNotMatch(copy[key]('x'), /risk|maxeffekt|maximum output/);
    }
  }
});

function makeCommand() {
  const sent = [];
  const apiFetch = (url, opts) => {
    sent.push({ url, body: JSON.parse(opts.body) });
    return Promise.resolve({ ok: true, json: () => Promise.resolve({ status: 'ok' }) });
  };
  const v2xCommand = new Function('apiFetch', 'parseResponseError', commandSrc + '; return v2xCommand;')(apiFetch, () => Promise.resolve(''));
  return { sent, v2xCommand };
}

test('force_off_grid is sent only when the forced charge was confirmed', async () => {
  const { sent, v2xCommand } = makeCommand();
  await v2xCommand('dc2', 3000);
  await v2xCommand('dc2', 0);
  await v2xCommand('dc2', 3000, true);
  assert.equal('force_off_grid' in sent[0].body, false);
  assert.equal('force_off_grid' in sent[1].body, false);
  assert.equal(sent[2].body.force_off_grid, true);
});

test('cancelling the question sends nothing', () => {
  const asked = [];
  const run = (answer, hasCopy = true) => {
    const window = {
      ftwOffGridForceConfirm: hasCopy ? (name, power) => `force ${name} ${power}` : undefined,
      confirm: (text) => { asked.push(text); return answer; },
    };
    return new Function('window', confirmSrc + '; return offGridForceConfirmed;')(window)('dc2', '3.0 kW');
  };
  assert.equal(run(false), false);
  assert.equal(run(true), true);
  assert.deepEqual(asked, ['force dc2 3.0 kW', 'force dc2 3.0 kW']);
  // Without the off-grid copy loaded the UI never forces a charge.
  assert.equal(run(true, false), false);
  assert.equal(asked.length, 2);
});

test('the question is asked only for an off-grid charge, before anything is sent', () => {
  assert.match(clickSrc, /v2xAction === "charge" && powerW > 0 && document\.body\.classList\.contains\("is-offgrid"\)/);
  assert.match(clickSrc, /if \(!offGridForceConfirmed\(v2xName, formatW\(powerW\)\)\) return;/);
  assert.ok(source.indexOf('v2xCommand(v2xName, powerW, forceOffGrid)') > source.indexOf('if (!offGridForceConfirmed(v2xName'));
  // Only the V2X panel and the EV Charge now button ask it.
  assert.equal(source.split('offGridForceConfirmed(').length - 1, 3);
  assert.equal(source.split('ftwOffGridForceConfirm').length - 1, 2);
});

// A tiny DOM, enough for buildManualChargeSection.
function fakeElement(tag) {
  const el = {
    tagName: tag, style: {}, children: [], listeners: {}, attrs: {}, hidden: false, disabled: false,
    textContent: '', value: '', type: '',
    appendChild(child) { this.children.push(child); return child; },
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
    cloneNode() { return fakeElement(tag); },
    click() { for (const fn of this.listeners.click || []) fn({}); },
  };
  return el;
}

function findButton(root, text) {
  const stack = [root];
  while (stack.length) {
    const el = stack.pop();
    if (el.tagName === 'button' && el.textContent === text) return el;
    stack.push(...el.children);
  }
  throw new Error(`no button ${text}`);
}

const manualSrc = slice('function evChargeNowTopW', 'function sliderHeader');

function mountManual({ offGrid, answer }) {
  const writes = [];
  const asked = [];
  const document = {
    createElement: fakeElement,
    body: { classList: { contains: (c) => c === 'is-offgrid' && offGrid } },
  };
  const window = {
    ftwOffGridForceConfirm: (name, power) => offGridForceConfirm(name, power, 'sv'),
    confirm: (text) => { asked.push(text); return answer; },
  };
  const evWrite = (path, opts) => {
    writes.push({ path, method: opts.method, body: opts.body ? JSON.parse(opts.body) : null });
    return Promise.resolve({ ok: true, json: () => Promise.resolve({}) });
  };
  const build = new Function('document', 'window', 'evWrite', 'refreshEvModalAfterWrite', 'evIsPaused',
    confirmSrc + manualSrc + '; return buildManualChargeSection;')(document, window, evWrite, () => {}, () => false);
  const lp = { id: 'garage', driver_name: 'easee', phases: 3, voltage_v: 230, min_charge_w: 1380, max_charge_w: 11000 };
  const section = build(lp);
  return { section, writes, asked, charge: findButton(section.el, 'Charge now'), pause: findButton(section.el, 'Pause charging') };
}

test('off the grid, EV Charge now asks first and forces the start through /api/ev/command', async () => {
  const m = mountManual({ offGrid: true, answer: true });
  m.charge.click();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(m.asked.length, 1);
  assert.match(m.asked[0], /easee/);
  assert.match(m.asked[0], /maxeffekt/);
  assert.match(m.asked[0], /tar du risken/);
  assert.deepEqual(m.writes, [{ path: '/api/ev/command', method: 'POST', body: { action: 'ev_start', driver: 'easee', force_off_grid: true } }]);
});

test('off the grid, cancelling EV Charge now sends nothing', async () => {
  const m = mountManual({ offGrid: true, answer: false });
  m.charge.click();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(m.asked.length, 1);
  assert.deepEqual(m.writes, []);
  assert.equal(m.charge.disabled, false);
});

test('on the grid, EV Charge now asks nothing and keeps the manual hold', async () => {
  const m = mountManual({ offGrid: false, answer: true });
  m.charge.click();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(m.asked.length, 0);
  assert.equal(m.writes.length, 1);
  assert.equal(m.writes[0].path, '/api/loadpoints/garage/manual_hold');
  assert.equal('force_off_grid' in m.writes[0].body, false);
});

test('off the grid, Pause asks nothing and sends no force', async () => {
  const m = mountManual({ offGrid: true, answer: true });
  m.pause.click();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(m.asked.length, 0);
  assert.equal(m.writes.length, 1);
  assert.equal(m.writes[0].path, '/api/loadpoints/garage/manual_hold');
  assert.equal(m.writes[0].body.power_w, 0);
});
