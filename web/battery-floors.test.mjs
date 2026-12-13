import test from 'node:test';
import assert from 'node:assert/strict';
import {batteryFloorLines, batteryFloorsView, backupHours, backupLine, fmtDuration, fmtPct, reserveWindowLine} from './battery-floors.js';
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

test('a reserve window says the planning floor, in English and Swedish', () => {
  const extra = {
    reserve_windows: {
      windows: [{id: 'week', soc: 0.4}],
      effective_floor_soc: 0.4,
      short_wh: 1200,
    },
  };
  const en = batteryFloorLines(status(inv(0.1), inv(0.05), extra), 1000, 'en');
  assert.ok(en.some((l) => l.includes('Planning floor: 40 %') && l.includes('1.2 kWh')), en.join('|'));
  const sv = reserveWindowLine(status(inv(0.1), inv(0.05), extra), 'sv');
  assert.equal(sv, 'Planens min-SoC: 40 % · Planen saknar 1.2 kWh');
});

test('off grid the planning floor is released, and a future window is only counted', () => {
  const released = {reserve_windows: {windows: [{id: 'storm'}], effective_floor_soc: 0, released: true}};
  assert.equal(reserveWindowLine(status(inv(0.1), inv(0.05), released), 'en'), 'Planning floor released while off grid');
  assert.equal(reserveWindowLine(status(inv(0.1), inv(0.05), released), 'sv'), 'Planens min-SoC är släppt i ödrift');
  const later = {reserve_windows: {windows: [{id: 'a'}, {id: 'b'}], effective_floor_soc: 0}};
  assert.equal(reserveWindowLine({reserve_windows: later.reserve_windows}, 'sv'), '2 reservfönster');
  assert.equal(reserveWindowLine({}, 'en'), '');
});

test('the banner does not change for a status without floors', () => {
  const lines = offGridLines(offGridView({control_held: 'off_grid', drivers: {}}, 'en'));
  assert.ok(!lines.some(l => /Min charge|Backup/.test(l)));
});
