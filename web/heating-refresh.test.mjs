import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./heating.js', import.meta.url), 'utf8');

function loadHeatingHarness(overrides = {}) {
  const section = { hidden: false };
  const grid = overrides.grid || { innerHTML: '' };
  const context = {
    document: {
      readyState: 'loading',
      addEventListener() {},
      head: { appendChild() {} },
      createElement() { return {}; },
      getElementById(id) {
        if (overrides.noRefreshDom && id === 'heating-section') return null;
        if (id === 'heating-section') return section;
        if (id === 'heating-grid') return grid;
        return null;
      },
    },
    fetch: overrides.fetch || (() => Promise.resolve({ json: () => Promise.resolve({}) })),
    console,
  };
  const instrumented = source.replace(
    '  if (document.readyState === \'loading\') {',
    '  globalThis.__ftwHeatingTest = { refresh, onGridClick };\n\n  if (document.readyState === \'loading\') {'
  );
  assert.notEqual(instrumented, source, 'heating test hook anchor moved');
  vm.runInNewContext(instrumented, context);
  return { api: context.__ftwHeatingTest, section, grid };
}

test('a heat pump card offers no control, whatever an older driver declares', async () => {
  const grid = { innerHTML: '' };
  const { api } = loadHeatingHarness({
    grid,
    fetch(path) {
      if (path === '/api/drivers') return Promise.resolve({ json: () => Promise.resolve({ heat: {} }) });
      if (path === '/api/drivers/heat') {
        return Promise.resolve({ json: () => Promise.resolve({
          metrics: [{ name: 'hp_power_w', value: 900 }, { name: 'hp_z1_heat_offset', value: 1 }],
          controls: [{ id: 'set_heat_curve_offset', input: { type: 'number', min: -3, max: 3, step: 1 } }],
        }) });
      }
      return Promise.resolve({ json: () => Promise.resolve({ points: [] }) });
    },
  });
  await api.refresh();
  assert.doesNotMatch(source, /\/control'/, 'heating.js must not call a driver control route');
  assert.match(grid.innerHTML, /data-hp-driver="heat"/, 'the card should render');
  assert.doesNotMatch(grid.innerHTML, /ftw-hpc|Release|set_heat_curve_offset/);
});

test('a pump that reports few metrics shows only those tiles', async () => {
  const grid = { innerHTML: '' };
  const { api } = loadHeatingHarness({
    grid,
    fetch(path) {
      if (path === '/api/drivers') return Promise.resolve({ json: () => Promise.resolve({ heisha: {} }) });
      if (path === '/api/drivers/heisha') {
        // What a HeishaMon reports: no NIBE sensors, no lifetime counters.
        return Promise.resolve({ json: () => Promise.resolve({
          metrics: [
            { name: 'hp_power_w', value: 850 },
            { name: 'hp_outdoor_temp_c', value: -2.5 },
            { name: 'hp_outlet_temp_c', value: 34 },
            { name: 'hp_inlet_temp_c', value: 29 },
            { name: 'hp_target_temp_c', value: 35 },
          ],
        }) });
      }
      return Promise.resolve({ json: () => Promise.resolve({ points: [] }) });
    },
  });
  await api.refresh();
  const html = grid.innerHTML;
  assert.match(html, /data-hp-driver="heisha"/, 'the card should render');
  assert.doesNotMatch(html, />—</, 'no tile without a value');
  const tiles = [...html.matchAll(/ftw-hp-tile-label">([^<]*)/g)].map((m) => m[1].trim());
  assert.deepEqual(tiles, ['Compressor', 'Outdoor']);
  const groups = [...html.matchAll(/ftw-hp-group-title">([^<]*)/g)].map((m) => m[1]);
  assert.deepEqual(groups, ['Power &amp; electrical', 'Temperatures']);
});

test('a refresh requested during an active cycle runs after it settles', async () => {
  let releaseFirst;
  let calls = 0;
  const detailCalls = [];
  const first = new Promise((resolve) => { releaseFirst = resolve; });
  const { api } = loadHeatingHarness({
    fetch(path) {
      calls += 1;
      if (calls === 1) return first;
      if (path === '/api/drivers/heat') {
        detailCalls.push(path);
        return Promise.resolve({ json: () => Promise.resolve({ metrics: [{ name: 'hp_power_w', value: 1 }] }) });
      }
      return Promise.resolve({ json: () => Promise.resolve({ points: [] }) });
    },
  });

  api.refresh();
  api.refresh();
  assert.equal(calls, 1, 'second request should queue while the first is active');
  releaseFirst({ json: () => Promise.resolve({ heat: {} }) });
  for (let i = 0; i < 20 && detailCalls.length < 2; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  // The first cycle fetches the detail once for discovery and once for the
  // render; the queued cycle adds the third detail fetch.
  assert.equal(detailCalls.length, 3, 'queued request should run after the first cycle');
});

