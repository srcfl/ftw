import test from 'node:test';
import assert from 'node:assert/strict';
import {batteryFloorLines, batteryFloorLinesFor, batteryFloorsView, backupHours, backupLine, fmtDuration, fmtPct, fullChargeLine, socBandLine} from './battery-floors.js';
import {offGridView, offGridLines} from './offgrid.js';

// The levels are whatever Core reports. These fixtures use arbitrary ones;
// the view must show exactly those and never a number of its own.

function status(on, off, extra = {}) {
  return {
    battery_floors: {inv: {on_grid: on, off_grid: off}},
    backup: {usable_wh: 8000, complete: true, discharge_efficiency: 0.9},
    ...extra,
  };
}
const inv = (fract, cfg) => ({source: 'inverter', fract, config_fract: cfg ?? null, mismatch: cfg != null && Math.abs(cfg - fract) > 0.005});

for (const [on, off] of [[0.25, 0.05], [0.41, 0.12], [0.0, 0.0], [0.375, 0.085]]) {
  test(`shows the reported levels ${on}/${off} with their source`, () => {
    const lines = batteryFloorLines(status(inv(on), inv(off)), 1000, 'sv');
    assert.ok(lines[0].includes(fmtPct(on)), lines[0]);
    assert.ok(lines[0].includes('från växelriktaren'));
    assert.ok(lines[1].includes(fmtPct(off)), lines[1]);
    assert.ok(lines[1].includes('Min-SoC i ödrift'));
  });
}

test('percent keeps a decimal only when there is one', () => {
  assert.equal(fmtPct(0.25), '25 %');
  assert.equal(fmtPct(0.375), '37.5 %');
  assert.equal(fmtPct(null), '');
});

test('config source is labelled, and an unknown level shows no number', () => {
  const v = batteryFloorsView(status({source: 'config', fract: 0.18}, {source: 'unknown', fract: null}), 'sv');
  assert.equal(v[0].onGrid.text, 'Min-SoC på nät: 18 % · från config');
  assert.equal(v[0].offGrid.text, 'Min-SoC i ödrift: okänt');
  assert.equal(v[0].offGrid.fract, null);
  const en = batteryFloorsView(status({source: 'config', fract: 0.18}, {source: 'unknown'}), 'en');
  assert.equal(en[0].offGrid.text, 'Min charge off grid: unknown');
});

test('a source with no number is unknown, not zero', () => {
  const v = batteryFloorsView(status({source: 'inverter'}, {source: 'config', fract: 'x'}), 'en');
  assert.equal(v[0].onGrid.source, 'unknown');
  assert.equal(v[0].offGrid.source, 'unknown');
});

test('unknown on-grid level says what FTW keeps working to, from Core', () => {
  for (const used of [0.07, 0.2]) {
    const v = batteryFloorsView(status({source: 'unknown', fract: null, in_use_fract: used}, {source: 'unknown'}), 'sv');
    assert.ok(v[0].onGrid.text.includes(`FTW räknar med ${fmtPct(used)}`), v[0].onGrid.text);
  }
});

test('a config that differs from the inverter is noted and the inverter wins', () => {
  const lines = batteryFloorLines(status(inv(0.27, 0.15), inv(0.06, 0.06)), 500, 'sv');
  assert.ok(lines.some(l => l === 'Config säger 15 %; växelriktarens värde gäller.'), lines.join('|'));
  assert.equal(lines.filter(l => l.startsWith('Config säger')).length, 1);
});

test('several batteries are listed per driver', () => {
  const st = {battery_floors: {a: {on_grid: inv(0.2), off_grid: inv(0.04)}, b: {on_grid: inv(0.33), off_grid: inv(0.09)}}};
  const lines = batteryFloorLines(st, null, 'en');
  assert.ok(lines[0].startsWith('a: ') && lines[2].startsWith('b: '), lines.join('|'));
});

test('backup hours = usable energy x efficiency / load', () => {
  assert.equal(backupHours({usable_wh: 8000, complete: true, discharge_efficiency: 0.9}, 1200), 6);
  assert.equal(backupHours({usable_wh: 5000, complete: true, discharge_efficiency: 1}, 250), 20);
});

test('no backup time unless complete and the load is real', () => {
  assert.equal(backupHours({usable_wh: 8000, complete: false, discharge_efficiency: 0.9}, 1000), null);
  assert.equal(backupHours({usable_wh: 8000, complete: true, discharge_efficiency: 0.9}, 0), null);
  assert.equal(backupHours({usable_wh: 8000, complete: true, discharge_efficiency: 0.9}, null), null);
  assert.equal(backupHours({usable_wh: 8000, complete: true}, 1000), null);
});

test('backup line: energy, time, load, and that solar is not counted', () => {
  assert.equal(backupLine(status(inv(0.2), inv(0.1), {backup: {usable_wh: 7200, complete: true, discharge_efficiency: 0.5}}), 1200, 'sv'),
    'Backup ner till min-SoC i ödrift: 7.2 kWh · ca 3 h vid 1200 W, utan sol');
  assert.equal(backupLine({backup: {usable_wh: 7200, complete: true, discharge_efficiency: 0.5}}, 1200, 'en'),
    'Backup down to the off-grid minimum: 7.2 kWh · about 3 h at 1200 W, solar not counted');
});

test('incomplete backup reads unknown with no number', () => {
  const line = backupLine({backup: {usable_wh: 4000, complete: false, discharge_efficiency: 0.9}}, 1000, 'sv');
  assert.equal(line, 'Backup: okänt (min-SoC i ödrift saknas)');
  assert.ok(!/\d/.test(line));
});

test('nothing is shown for a status without floors or backup', () => {
  assert.deepEqual(batteryFloorLines({}, 100, 'sv'), []);
  assert.equal(backupLine({}, 100, 'sv'), '');
});

test('durations', () => {
  assert.equal(fmtDuration(0.5, 'en'), '30 min');
  assert.equal(fmtDuration(7.5, 'sv'), '7 h 30 min');
  assert.equal(fmtDuration(60, 'en'), '2 d 12 h');
  assert.equal(fmtDuration(-1, 'en'), '');
});

test('the off-grid banner carries the levels and the backup at the house load', () => {
  const st = {
    control_held: 'off_grid',
    drivers: {inv: {status: 'ok', metrics: [{name: 'house_load_w', value: 800}]}},
    ...status(inv(0.31, 0.15), inv(0.08, 0.08)),
    backup: {usable_wh: 6000, complete: true, discharge_efficiency: 1},
  };
  const lines = offGridLines(offGridView(st, 'sv'));
  assert.ok(lines.some(l => l === 'Min-SoC i ödrift: 8 % · från växelriktaren'), lines.join('|'));
  assert.ok(lines.some(l => l.includes('ca 7 h 30 min vid 800 W')), lines.join('|'));
});

test('a soc band says the floor, the range and the target, in English and Swedish', () => {
  const floor = {soc_bands: {bands: [{id: 'week'}], effective_floor_soc: 0.4, effective_ceiling_soc: null, short_wh: 1200}};
  const en = batteryFloorLines(status(inv(0.1), inv(0.05), floor), 1000, 'en');
  assert.ok(en.some((l) => l.includes('Planning floor: 40 %') && l.includes('1.2 kWh')), en.join('|'));
  assert.equal(socBandLine(status(inv(0.1), inv(0.05), floor), 'sv'), 'Planens min-SoC: 40 % · Planen saknar 1.2 kWh');
  const range = {soc_bands: {bands: [{id: 'upgrade'}], effective_floor_soc: 0.5, effective_ceiling_soc: 0.6}};
  assert.equal(socBandLine(range, 'en'), 'SoC band: 50 %–60 %');
  assert.equal(socBandLine(range, 'sv'), 'SoC-band: 50 %–60 %');
  const target = {soc_bands: {bands: [{id: 'park'}], effective_floor_soc: 0.6, effective_ceiling_soc: 0.6}};
  assert.equal(socBandLine(target, 'en'), 'SoC target: 60 %');
  assert.equal(socBandLine(target, 'sv'), 'SoC-mål: 60 %');
});

test('off grid the whole band is released', () => {
  const released = {soc_bands: {bands: [{id: 'storm'}], effective_floor_soc: 0, effective_ceiling_soc: null, released: true}};
  assert.equal(socBandLine(released, 'en'), 'SoC band released while off grid');
  assert.equal(socBandLine(released, 'sv'), 'SoC-banden är släppt i ödrift');
  assert.equal(socBandLine({}, 'en'), '');
});

test('the banner does not change for a status without floors', () => {
  const lines = offGridLines(offGridView({control_held: 'off_grid', drivers: {}}, 'en'));
  assert.ok(!lines.some(l => /Min charge|Backup/.test(l)));
});

test('a full charge says what it does or waits for', () => {
  const at = (day, h) => new Date(2026, 11, day, h).getTime();
  const now = at(14, 20);
  const H = 3600e3;
  const line = (full, lang = 'en') => fullChargeLine({hold_ms: 2 * H, ...full}, lang, now);
  assert.equal(line({state: 'planned', from_ms: at(15, 2), until_ms: at(15, 5)}), 'Full charge planned 15 Dec 02:00–05:00');
  assert.equal(line({state: 'planned', from_ms: at(14, 21), until_ms: at(15, 0)}, 'sv'), 'Fulladdning planerad 21:00–00:00');
  assert.equal(line({state: 'charging'}), 'Charging to full now');
  assert.equal(line({state: 'holding', held_ms: H / 2}), 'Kept full until 21:30');
  assert.equal(line({state: 'retry', reached_soc: 0.853, retry_ms: at(16, 9)}), 'Full charge stopped at 85.3 %. New try 16 Dec');
  assert.equal(line({state: 'not_due'}), '');
  for (const state of ['looking', 'no_hours', 'no_plan']) {
    assert.match(line({state}), /^Full charge due\. /);
    assert.match(line({state}, 'sv'), /^Dags för fulladdning\. /);
  }
});

test('the card stays quiet until a full charge is due; Settings gives the dates', () => {
  const day = 24 * 3600e3;
  const last = new Date(2026, 11, 14, 3).getTime();
  const full = {driver: 'inv', state: 'not_due', last_full_ms: last, due_ms: last + 14 * day, hold_ms: 1};
  const st = {...status(inv(0.1), inv(0.05)), full_charge: [full]};
  assert.ok(!batteryFloorLines(st, 1000, 'en').some((l) => /full/i.test(l)));
  assert.equal(batteryFloorLinesFor(st, 'inv', 'en').at(-1), 'Last full 14 Dec · next by 28 Dec');
  full.state = 'no_plan';
  assert.ok(batteryFloorLines(st, 1000, 'en').some((l) => l.startsWith('Full charge due.')));
  assert.deepEqual(batteryFloorLinesFor(st, 'inv', 'en').slice(-2),
    ['Full charge due. It needs a mode that follows the plan', 'Last full 14 Dec']);
  assert.ok(!batteryFloorLinesFor(st, 'other', 'en').some((l) => /full/i.test(l)));
});
