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
const confirmSrc = slice('function v2xForceConfirmed', '// ---------------------------------------------------------------------');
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
    return new Function('window', confirmSrc + '; return v2xForceConfirmed;')(window)('dc2', '3.0 kW');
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
  assert.match(clickSrc, /if \(!v2xForceConfirmed\(v2xName, formatW\(powerW\)\)\) return;/);
  assert.ok(source.indexOf('v2xCommand(v2xName, powerW, forceOffGrid)') > source.indexOf('if (!v2xForceConfirmed('));
  // Nowhere else in the dashboard asks it.
  assert.equal(source.split('v2xForceConfirmed(').length - 1, 2);
  assert.equal(source.split('ftwOffGridForceConfirm').length - 1, 2);
});
