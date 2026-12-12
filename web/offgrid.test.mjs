import test from 'node:test';
import assert from 'node:assert/strict';
import {offGridActive, offGridView, offGridLines} from './offgrid.js';

const fox = {
  grid_state: {state: 'off_grid', reports: [{driver: 'foxess', state: 'off_grid'}]},
  control_held: 'off_grid',
  bat_soc: 0.96,
  drivers: {
    foxess: {
      status: 'fault',
      observe_only: true,
      bat_soc: 0.96,
      metrics: [
        {name: 'eps_l1_v', value: 233},
        {name: 'eps_l1_a', value: 1.4},
        {name: 'eps_l1_w', value: 128},
        {name: 'eps_l2_v', value: 229},
        {name: 'eps_l2_a', value: 5.6},
        {name: 'eps_l2_w', value: 1216},
        {name: 'eps_l3_v', value: 230},
        {name: 'eps_l3_a', value: 1.9},
        {name: 'eps_l3_w', value: 255},
        {name: 'eps_w', value: 1609},
        {name: 'eps_hz', value: 50.01},
        {name: 'house_load_w', value: 1609},
      ],
    },
  },
};

test('off-grid names FoxESS and shows EPS, house load, Hz and battery', () => {
  const view = offGridView(fox);
  assert.equal(view.title, 'OFF-GRID');
  assert.equal(view.text, 'Off-grid: FoxESS is controlling the site. FTW only monitors and holds the chargers at 0 W.');
  assert.equal(view.plan, 'Plan paused');
  assert.equal(view.inverter, 'FoxESS');
  assert.equal(view.soc, 0.96);
  assert.equal(view.houseLoadW, 1609);
  assert.equal(view.hz, 50.01);
  assert.equal(view.epsW, 1609);
  assert.deepEqual(view.phases.map(p => p.phase), ['L1', 'L2', 'L3']);
  assert.equal(view.phases[1].a, 5.6);
  const lines = offGridLines(view);
  assert.match(lines[0], /FoxESS is controlling the site/);
  assert.match(lines[0], /holds the chargers at 0 W/);
  assert.match(lines.join('\n'), /L1 233 V · 1.4 A · 128 W/);
  assert.match(lines.join('\n'), /L2 229 V · 5.6 A · 1216 W/);
  assert.match(lines.join('\n'), /House 1609 W/);
  assert.match(lines.join('\n'), /50.01 Hz/);
  assert.match(lines.join('\n'), /Battery 96%/);
});

test('unknown after the latch stays off-grid, and boot unknown does not', () => {
  assert.equal(offGridActive({grid_state: {state: 'unknown'}, control_held: 'off_grid'}), true);
  const held = offGridView({grid_state: {state: 'unknown'}, control_held: 'off_grid', bat_soc: 0.5});
  assert.equal(held.text, 'Off-grid: The inverter is controlling the site. FTW only monitors and holds the chargers at 0 W.');
  assert.equal(offGridView({grid_state: {state: 'unknown'}}), null);
  assert.equal(offGridView({grid_state: {state: 'on_grid', reports: [{driver: 'foxess', state: 'on_grid'}]}}), null);
});

test('Swedish copy names ödrift and does not say the plan is running', () => {
  const view = offGridView(fox, 'sv');
  assert.equal(view.title, 'ÖDRIFT');
  assert.match(view.text, /ÖDRIFT \(off-grid\): FoxESS styr anläggningen/);
  assert.match(view.text, /håller laddarna på 0 W/);
  assert.equal(view.plan, 'Planen är pausad');
  assert.equal(offGridView({
    mode: 'planner_arbitrage',
    control_authority: 'inverter',
    control_suspended_reason: 'off_grid',
    plan_now: {status: 'suspended', why: 'off_grid'},
  }, 'en').plan, 'Plan paused');
});

test('debounced off_grid shows the banner even without the latch field', () => {
  const view = offGridView({grid_state: {state: 'off_grid', reports: [{driver: 'foxess_h3', state: 'off_grid'}]}});
  assert.equal(view.inverter, 'FoxESS');
});

test('a forced charge is named, in English and Swedish, and the banner stays', () => {
  const status = {...fox, off_grid_forced: ['easee'], control_authority: 'inverter'};
  const view = offGridView(status, 'en');
  assert.equal(view.forced, 'Charging off the grid on your request: easee.');
  assert.equal(offGridLines(view)[1], 'Charging off the grid on your request: easee.');
  assert.equal(offGridView(status, 'sv').forced, 'Laddar i ödrift på din begäran: easee.');
  assert.equal(offGridView(fox, 'en').forced, '');
  assert.equal(offGridView({off_grid_forced: ['easee']}), null);
});
