import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import vm from 'node:vm';

const html = readFileSync(new URL('./setup.html', import.meta.url), 'utf8');
// The page loads the shared words and the shared device flow before the
// guide, so the harness does too.
const source = ['./driver-control.js', './device-flow.js', './setup.js']
  .map(file => readFileSync(new URL(file, import.meta.url), 'utf8')).join('\n');

// Run the wizard's real navigation and save handlers. Initial field values
// come from the HTML so a changed default also changes the posted config.
// replies maps a path to the JSON the box answers with. globals adds to the
// page's window, such as Home Assistant's flag.
function wizard(search = '', zonesFail = false, catalog = [], replies = {}, globals = {}) {
  const elements = {}, requests = [];
  function element(attrs = '', tag = '') {
    const attr = name => attrs.match(new RegExp('\\b' + name + '="([^"]*)"'))?.[1];
    const handlers = {}, classes = new Set();
    let markup = '', id = '', value = attr('value') ?? '';
    const el = {
      tag, checked: /\bchecked\b/.test(attrs), style: {}, handlers, dataset: {},
      hidden: /\bhidden\b/.test(attrs), open: false, textContent: '', children: [], disabled: false,
      get id() { return id; },
      set id(v) { id = v; elements[v] = el; },
      get value() {
        if (tag === 'select' && value === '' && el.children.length && !el.children.some(c => c.value === '')) return el.children[0].value;
        return value;
      },
      set value(v) { value = String(v); },
      get options() { return el.children; },
      get className() { return [...classes].join(' '); },
      set className(v) { classes.clear(); String(v).split(/\s+/).filter(Boolean).forEach(c => classes.add(c)); },
      classList: { add: c => classes.add(c), remove: c => classes.delete(c), contains: c => classes.has(c) },
      addEventListener(event, fn) { (handlers[event] ??= []).push(fn); },
      fire(event) { for (const fn of handlers[event] ?? []) fn.call(el); },
      click() { el.fire('click'); },
      focus() { el.focused = true; },
      setAttribute(name, v) { el[name] = v; },
      set innerHTML(v) { markup = v; el.children = []; if (tag === 'select') value = ''; },
      get innerHTML() { return markup || el.textContent.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;'); },
      appendChild(child) {
        el.children.push(child);
        if (tag === 'select' && (child.selected || el.children.length === 1)) value = child.value;
        return child;
      },
      checkValidity() {
        if (!value) return !/\brequired\b/.test(attrs);
        const n = Number(value), step = attr('step');
        return Number.isFinite(n) && (attr('min') == null || n >= Number(attr('min'))) &&
          (attr('max') == null || n <= Number(attr('max'))) && (step !== '1' || Number.isInteger(n));
      },
      // Every text node below this one, as a reader sees it.
      text() { return [el.textContent, ...el.children.map(c => c.text())].join(' '); },
    };
    return el;
  }
  for (const match of html.matchAll(/<([a-z][a-z0-9-]*)\b([^>]*\bid="([^"]+)"[^>]*)>/g)) {
    element(match[2], match[1]).id = match[3];
  }
  for (const match of html.matchAll(/<select\b[^>]*id="([^"]+)"[^>]*>([\s\S]*?)<\/select>/g)) {
    for (const o of match[2].matchAll(/<option\b([^>]*)>([^<]*)/g)) {
      const opt = element(o[1], 'option');
      opt.value = o[1].match(/value="([^"]*)"/)?.[1] ?? '';
      opt.textContent = o[2];
      opt.selected = /\bselected\b/.test(o[1]);
      elements[match[1]].appendChild(opt);
    }
  }
  // A reply with __status answers with that HTTP status, as Core's 422 does.
  // A reply with __etag carries that ETag, as Core's settings answers do.
  const reply = body => {
    const status = (body && body.__status) || 200;
    const etag = (body && body.__etag) || null;
    return Promise.resolve({ ok: status < 400, status, headers: { get: name => (name === 'ETag' ? etag : null) }, json: async () => body });
  };
  const sandbox = {
    location: { search }, scrollTo() {}, URLSearchParams, setTimeout() {}, console,
    document: {
      getElementById: id => elements[id] ?? null, createElement: tag => element('', tag),
      querySelectorAll: selector => selector === '.step' ? Object.entries(elements).filter(([id]) => /^step-\d+$/.test(id)).map(([, el]) => el) : [],
    },
    fetch(path, opts) {
      requests.push({ path, opts });
      if (zonesFail && path === '/api/prices/zones') return Promise.reject(new Error('offline'));
      if (path === '/api/drivers/catalog') return reply({ entries: catalog });
      if (path in replies) {
        const body = typeof replies[path] === 'function' ? replies[path](opts) : replies[path];
        if (body && typeof body.then === 'function') return body;
        return reply(body);
      }
      return reply(path === '/api/prices/zones' ? { zones: [
        { country: 'Sweden', code: 'SE3', currency: 'SEK', name: 'SE3 — Stockholm' },
        { country: 'Sweden', code: 'SE4', currency: 'SEK', name: 'SE4 — Malmö' },
        { country: 'Belgium', code: 'BE', currency: 'EUR' },
      ] } : {});
    },
  };
  Object.assign(sandbox, globals);
  sandbox.window = sandbox;
  vm.runInNewContext(source, sandbox);
  const posts = path => requests.filter(r => r.opts?.method === 'POST' && r.path === path);
  return { elements, requests, go: sandbox.goStep, save: sandbox.saveConfig, sandbox,
    choose(id, value, event = 'change') { elements[id].value = value; elements[id].fire(event); },
    posted: () => JSON.parse(posts('/api/config')[0].opts.body),
    saved: () => posts('/api/config').length > 0,
    tests: () => posts('/api/drivers/test').map(r => JSON.parse(r.opts.body)),
    visible: n => elements['step-' + n].classList.contains('visible'),
    // The catalog card for a driver id, as the owner sees it.
    card: id => elements['catalog-results'].children.find(c => c.children[0].textContent === catalog.find(e => e.id === id).name),
  };
}
const settled = () => new Promise(resolve => setImmediate(resolve));

describe('setup electricity connection', () => {
  it('requires the main fuse instead of silently saving 16 A', () => {
    const rig = wizard('?step=2');
    assert.equal(rig.elements['fuse-amps'].value, '');
    rig.go(3);
    assert.equal(rig.visible(2), true);
    assert.equal(rig.elements['connection-error'].hidden, false);
    rig.save();
    assert.equal(rig.saved(), false);
  });

  for (const choice of ['3', '1']) {
    it('saves ' + choice + ' phases at 230 V and the entered fuse rating', async () => {
      const rig = wizard('?step=2');
      await settled(); // the box's settings are read first
      rig.choose('site-connection', choice);
      rig.elements['fuse-amps'].value = '20';
      rig.go(3);
      assert.equal(rig.visible(3), true);
      rig.save();
      assert.deepEqual(rig.posted().fuse, { phases: Number(choice), voltage: 230, max_amps: 20 });
    });
  }

  it('shows help for an unknown connection and blocks navigation/save', () => {
    const rig = wizard('?step=2');
    rig.elements['fuse-amps'].value = '20';
    rig.choose('site-connection', 'unknown');
    assert.match(rig.elements['connection-help'].textContent, /network operator/);
    rig.go(3);
    rig.save();
    assert.equal(rig.visible(2), true);
    assert.equal(rig.saved(), false);
    rig.choose('site-connection', '1');
    rig.go(3);
    assert.equal(rig.visible(3), true);
  });

  for (const amps of ['', '0', '-1', '101', '1.5', 'NaN']) {
    it('rejects invalid fuse rating ' + JSON.stringify(amps) + ' even from a review deep link', () => {
      const rig = wizard('?step=8');
      rig.elements['fuse-amps'].value = amps;
      rig.save();
      assert.equal(rig.visible(2), true);
      assert.equal(rig.saved(), false);
    });
  }

  it('keeps custom values across country changes, back/forward and save', async () => {
    const rig = wizard('?step=2');
    await settled();
    rig.elements['fuse-amps'].value = '25';
    rig.choose('site-connection', 'custom');
    rig.choose('fuse-phases', '2');
    rig.choose('fuse-voltage', '240', 'input');
    rig.choose('price-country', 'Belgium');
    assert.equal(rig.elements['site-connection'].value, 'custom');
    assert.match(rig.elements['connection-help'].textContent, /240 V/);
    rig.go(3); rig.go(2); rig.go(5); rig.save();
    assert.deepEqual(rig.posted().fuse, { phases: 2, voltage: 240, max_amps: 25 });
    assert.equal(rig.posted().price.currency, 'EUR');
    assert.match(rig.elements['review-content'].innerHTML, /Custom connection.*240 V/);
  });

  it('only restores 230 V when a standard connection is explicitly selected', () => {
    const rig = wizard('?step=2');
    rig.choose('fuse-voltage', '400', 'input');
    assert.equal(rig.elements['site-connection'].value, 'custom');
    rig.choose('price-country', 'Norway');
    assert.equal(rig.elements['fuse-voltage'].value, '400');
    rig.choose('site-connection', '3');
    assert.equal(rig.elements['fuse-voltage'].value, '230');
    assert.match(rig.elements['connection-help'].textContent, /without neutral/);
  });

  it('rejects an empty expert voltage and opens the field with an explanation', () => {
    const rig = wizard('?step=8');
    rig.elements['fuse-amps'].value = '20';
    rig.choose('fuse-voltage', '', 'input');
    rig.save();
    assert.equal(rig.visible(2), true);
    assert.equal(rig.elements['connection-advanced'].open, true);
    assert.equal(rig.saved(), false);
  });

  it('keeps the Swedish fallback usable if the country lookup fails', async () => {
    const rig = wizard('?step=2', true);
    await settled();
    rig.elements['fuse-amps'].value = '16';
    rig.choose('price-zone', 'SE4');
    rig.save();
    assert.equal(rig.posted().price.zone, 'SE4');
    assert.deepEqual(rig.posted().fuse, { phases: 3, voltage: 230, max_amps: 16 });
  });
});

describe('setup price area', () => {
  it('chooses no area for the owner and saves no SE3 they never picked', async () => {
    const rig = wizard('?step=2');
    await settled();
    assert.equal(rig.elements['price-zone'].value, '');
    assert.equal(rig.elements['price-zone-group'].hidden, false, 'Sweden has four areas, so it asks');
    rig.elements['fuse-amps'].value = '20';
    rig.go(5);
    assert.match(rig.elements['review-content'].innerHTML, /no price area/);
    assert.match(rig.elements['review-content'].innerHTML, /No price area\. FTW will not fetch prices/);
    rig.save();
    assert.equal(rig.posted().price, undefined, 'a provider without an area would run on SE3');
  });

  it('asks nothing in a country with one area', async () => {
    const rig = wizard('?step=2');
    await settled();
    rig.choose('price-country', 'Belgium');
    assert.equal(rig.elements['price-zone'].value, 'BE');
    assert.equal(rig.elements['price-zone-group'].hidden, true);
    rig.elements['fuse-amps'].value = '20';
    rig.go(5);
    assert.doesNotMatch(rig.elements['review-content'].innerHTML, /No price area/);
    rig.save();
    assert.deepEqual(rig.posted().price, { provider: 'sourceful', zone: 'BE', currency: 'EUR' });
  });

  it('names the chosen area on the review', async () => {
    const rig = wizard('?step=2');
    await settled();
    rig.choose('price-zone', 'SE4');
    rig.elements['fuse-amps'].value = '20';
    rig.go(5);
    assert.match(rig.elements['review-content'].innerHTML, /price area SE4 · Malmö/);
  });
});

describe('setup planner on a new box', () => {
  it('starts planning and does not sell from the battery', async () => {
    const rig = wizard('?step=2');
    await settled();
    rig.elements['fuse-amps'].value = '20';
    rig.save();
    assert.deepEqual(rig.posted().planner, { enabled: true, battery_export: 'not_allowed' });
  });
});

// A box that waits for its owner on FTW Cloud (ADR 0014) has started empty
// with no owner. The wizard asks it for the house password, as it asks a new
// box, and sets it on its own route before the settings.
describe('setup on a box that waits for its owner', () => {
  const claim = info => ({ FTWClaim: { mount: () => Promise.resolve(info) } });

  it('sets the house password first, then saves the settings', async () => {
    const rig = wizard('?step=2', false, [], {
      '/api/config': opts => (opts?.method === 'POST' ? { status: 'ok' } : { __etag: '"4"' }),
      '/api/auth/password': { status: 'ok', lan_auth: true, __etag: '"5"' },
    }, claim({ code: '7K2PQ-9XM4D', link: true, waiting: true, reachable: true }));
    await settled();
    rig.elements['fuse-amps'].value = '20';
    rig.save();
    assert.equal(rig.saved(), false, 'no password, no save');
    rig.elements['house-password'].value = 'a long house password';
    rig.elements['house-password-confirm'].value = 'a long house password';
    rig.save();
    await settled();
    const posts = rig.requests.filter(r => r.opts?.method === 'POST').map(r => r.path);
    assert.deepEqual(posts, ['/api/auth/password', '/api/config']);
    assert.deepEqual(JSON.parse(rig.requests.find(r => r.path === '/api/auth/password').opts.body),
      { enabled: true, password: 'a long house password' });
    assert.equal(rig.posted().house_password, undefined);
    // The password moved the settings on; the save names the new revision.
    assert.equal(rig.requests.find(r => r.opts?.method === 'POST' && r.path === '/api/config').opts.headers['If-Match'], '"5"');
  });

  it('asks no password of a box with an owner', async () => {
    const rig = wizard('?step=2', false, [], {}, claim({ owner: 'password', link: true, reachable: true }));
    await settled();
    rig.elements['fuse-amps'].value = '20';
    rig.save();
    assert.equal(rig.saved(), true);
    assert.equal(rig.requests.some(r => r.path === '/api/auth/password'), false);
  });
});

// Settings' device flow in the guide: find the driver, give the address,
// and test the device when it is added.
const SUNGROW = { id: 'sungrow', name: 'Sungrow SH Hybrid Inverter', manufacturer: 'Sungrow', filename: 'sungrow.lua',
  path: 'drivers/sungrow.lua', protocols: ['modbus'], capabilities: ['meter', 'pv', 'battery'],
  connection_defaults: { port: 502, unit_id: 1 }, tested_models: ['SH10RT'],
  setup_hint: "Turn on Modbus TCP in the inverter's settings." };
const HUAWEI = { id: 'huawei', name: 'Huawei SUN2000', manufacturer: 'Huawei', filename: 'huawei.lua',
  path: 'drivers/huawei.lua', protocols: ['modbus'], capabilities: ['meter', 'pv', 'battery'], read_only: true,
  connection_defaults: { port: 502, unit_id: 1 } };
const SDM630 = { id: 'sdm630', name: 'Eastron SDM630', manufacturer: 'Eastron', filename: 'sdm630.lua',
  path: 'drivers/sdm630.lua', protocols: ['modbus'], capabilities: ['meter'], read_only: true };
const ZAP = { id: 'zap', name: 'Sourceful Zap', manufacturer: 'Sourceful', filename: 'zap.lua', path: 'drivers/zap.lua',
  protocols: ['http'], capabilities: ['meter', 'pv', 'battery'], read_only: true,
  connection_defaults: { host: 'zap.local', port: 80 } };
const EASEE = { id: 'easee_cloud', name: 'Easee Cloud', manufacturer: 'Easee', filename: 'easee_cloud.lua',
  path: 'drivers/easee_cloud.lua', protocols: ['http'], capabilities: ['ev'], http_hosts: ['api.easee.com'],
  config_secrets: ['password'] };
const SMA_PV = { id: 'sma_pv', name: 'SMA PV inverter', manufacturer: 'SMA', filename: 'sma_pv.lua',
  path: 'drivers/sma_pv.lua', protocols: ['modbus'], capabilities: ['pv'], read_only: true,
  unit_ids: [1, 3], connection_defaults: { port: 502, unit_id: 3 } };
const SOLAREDGE_PV = { id: 'solaredge_pv', name: 'SolarEdge PV', manufacturer: 'SolarEdge', filename: 'solaredge_pv.lua',
  path: 'drivers/solaredge_pv.lua', protocols: ['modbus'], capabilities: ['pv', 'pv-curtail'], connection_defaults: { port: 502, unit_id: 1 } };
const CTEK_HYBRID = { id: 'ctek_hybrid', name: 'CTEK Chargestorm (Modbus + MQTT)', manufacturer: 'CTEK', filename: 'ctek_hybrid.lua',
  path: 'drivers/ctek_hybrid.lua', protocols: ['modbus', 'mqtt'], capabilities: ['ev'], connection_defaults: { port: 502, unit_id: 1 } };
const HA_CHARGER = { id: 'home_assistant_charger', name: 'Charger (Home Assistant MQTT)',
  path: 'drivers/home_assistant_charger.lua', protocols: ['mqtt'], capabilities: ['ev'] };
const ZAPPI = { id: 'myenergi_zappi', name: 'myenergi Zappi', path: 'drivers/myenergi_zappi.lua',
  protocols: ['http'], capabilities: ['ev'], http_hosts: ['*.myenergi.net'], config_secrets: ['api_key'] };
const HA_CAR = { id: 'home_assistant_vehicle', name: 'Vehicle (Home Assistant MQTT)', read_only: true,
  path: 'drivers/home_assistant_vehicle.lua', protocols: ['mqtt'], capabilities: ['vehicle'] };
const TESLAMATE = { id: 'teslamate_vehicle', name: 'TeslaMate', read_only: true,
  path: 'drivers/teslamate_vehicle.lua', protocols: ['mqtt'], capabilities: ['vehicle'] };
const CATALOG = [SUNGROW, HUAWEI, SDM630, ZAP, EASEE, SMA_PV, SOLAREDGE_PV, CTEK_HYBRID, HA_CHARGER, ZAPPI, HA_CAR, TESLAMATE];
const flush = async () => { for (let i = 0; i < 6; i++) await settled(); };
const tags = card => card.children.find(c => c.className === 'drv-catalog-tags').children.map(t => t.textContent);

async function devicesStep(replies = {}, globals = {}) {
  const rig = wizard('?step=2', false, CATALOG, replies, globals);
  await settled();
  rig.elements['fuse-amps'].value = '20';
  rig.choose('price-zone', 'SE3');
  rig.go(3);
  await flush();
  return rig;
}

describe('setup devices — one flow with Settings', () => {
  it('accepts a saved Home Assistant charger with a legacy MQTT broker block', async () => {
    const rig = await devicesStep();
    const flow = rig.sandbox.FTWDeviceFlow;
    const driver = { lua: HA_CHARGER.path, mqtt: { host: 'core-mosquitto', port: 1883 },
      config: { state_topic: 'ftw/state', command_topic: 'ftw/command', max_a: 16 } };
    assert.equal(flow.connectionError(driver), '');
    driver.capabilities = { mqtt: { host: '' } };
    assert.match(flow.connectionError(driver), /Enter the MQTT broker host/);
  });

  it('tests a Home Assistant charger with distinct MQTT topics and typed settings', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'ev', smoothed_w: 0 }] } });
    rig.card('home_assistant_charger').click();
    rig.elements['dev-host'].value = 'core-mosquitto';
    rig.elements['dev-mqtt-username'].value = 'charger-user';
    rig.elements['dev-mqtt-password'].value = 'mqtt-password';
    rig.elements['dev-charger-state_topic'].value = 'ftw/charger/zappi/state';
    rig.elements['dev-charger-command_topic'].value = 'ftw/charger/zappi/state';
    rig.elements['dev-charger-max_a'].value = '16';
    rig.elements['dev-charger-phases'].value = '1';
    rig.elements['dev-charger-on_off'].checked = true;
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /two different MQTT topics/);
    rig.elements['dev-charger-command_topic'].value = 'ftw/charger/zappi/command';
    rig.elements['dev-charger-max_a'].value = '5';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /whole number from 6 to 80/);
    assert.deepEqual(rig.tests(), []);
    rig.elements['dev-charger-max_a'].value = '16';
    rig.sandbox.addDevice();
    await flush();
    const driver = rig.tests()[0];
    assert.deepEqual(driver.capabilities.mqtt, { host: 'core-mosquitto', port: 1883, username: 'charger-user', password: 'mqtt-password' });
    assert.deepEqual(driver.config, { state_topic: 'ftw/charger/zappi/state', command_topic: 'ftw/charger/zappi/command',
      max_a: 16, phases: 1, on_off: true, own_load_balancing: false });
    assert.match(rig.elements['device-list'].text(), /Connected · charger 0 W/);
  });

  it('offers own load balancing with its conditions, to a driver that knows it', async () => {
    const rig = await devicesStep();
    const flow = rig.sandbox.FTWDeviceFlow;
    const keys = version => flow.connectionFields({ lua: 'drivers/home_assistant_charger.lua' }, { id: 'home_assistant_charger', version })
      .map(field => field.key);
    assert.ok(keys('0.2.0').includes('own_load_balancing'));
    assert.ok(!keys('0.1.0').includes('own_load_balancing'));
    const field = flow.connectionFields({ lua: 'drivers/myenergi_zappi.lua' }).find(f => f.key === 'own_load_balancing');
    assert.match(field.note, /clamp on the main supply/);
    assert.match(field.note, /at least 1 A below FTW’s main fuse/);
    const driver = { lua: 'drivers/home_assistant_charger.lua', capabilities: { mqtt: { host: 'b' } },
      config: { state_topic: 'a', command_topic: 'b', max_a: 16, own_load_balancing: true } };
    assert.match(flow.connectionError(driver), /Start and stop only/);
    driver.config.on_off = true;
    assert.equal(flow.connectionError(driver), '');
  });

  it('asks for the topic and the VIN of a car from Home Assistant', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'vehicle', smoothed_w: 0, soc: 0.62 }] } });
    rig.card('home_assistant_vehicle').click();
    rig.elements['dev-host'].value = 'core-mosquitto';
    rig.elements['dev-mqtt-username'].value = 'car-user';
    rig.elements['dev-mqtt-password'].value = 'mqtt-password';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /Enter the MQTT topic/);
    rig.elements['dev-charger-topic'].value = 'ftw/vehicle/#';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /without \+ or #/);
    rig.elements['dev-charger-topic'].value = 'ftw/vehicle/my-car/state';
    rig.elements['dev-charger-vin'].value = '5YJ3E1EA1KF';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /Enter the car’s VIN/);
    assert.deepEqual(rig.tests(), []);
    rig.elements['dev-charger-vin'].value = '5YJ3E1EA1KF000000';
    rig.elements['dev-charger-make'].value = 'Tesla';
    rig.sandbox.addDevice();
    await flush();
    const driver = rig.tests()[0];
    assert.deepEqual(driver.capabilities.mqtt, { host: 'core-mosquitto', port: 1883, username: 'car-user', password: 'mqtt-password' });
    assert.deepEqual(driver.config, { topic: 'ftw/vehicle/my-car/state', vin: '5YJ3E1EA1KF000000', make: 'Tesla' });
    assert.match(rig.elements['device-list'].text(), /Connected · car 62 %/);
  });

  it('asks for the VIN of a car from TeslaMate, which numbers its cars', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [] } });
    rig.card('teslamate_vehicle').click();
    rig.elements['dev-host'].value = '192.168.1.10';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /Enter the car’s VIN/);
    rig.elements['dev-charger-vin'].value = '5YJ3E1EA1KF000000';
    rig.elements['dev-charger-car_id'].value = '2';
    rig.sandbox.addDevice();
    await flush();
    assert.deepEqual(rig.tests()[0].config, { vin: '5YJ3E1EA1KF000000', car_id: 2 });
  });

  it('tests a direct Zappi with its hub serial and API key', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'ev', smoothed_w: 0 }] } });
    rig.card('myenergi_zappi').click();
    assert.equal(rig.elements['dev-find-chargers'], undefined);
    assert.equal(rig.elements['dev-secret-api_key'], undefined);
    assert.equal(rig.elements['dev-charger-api_key'].type, 'password');
    rig.elements['dev-charger-hub_serial'].value = '01234567';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /Enter the myenergi API key/);
    assert.deepEqual(rig.tests(), []);
    rig.elements['dev-charger-api_key'].value = 'sample-key';
    rig.elements['dev-charger-serial'].value = '12345432';
    rig.elements['dev-charger-phases'].value = '3';
    rig.elements['dev-charger-host'].value = 'https://s20.myenergi.net';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /hostname without a URL or port/);
    rig.elements['dev-charger-host'].value = 's20.myenergi.net';
    rig.sandbox.addDevice();
    await flush();
    assert.deepEqual(rig.tests()[0].config, { hub_serial: '01234567', api_key: 'sample-key', serial: '12345432', phases: 3,
      own_load_balancing: false, host: 's20.myenergi.net' });
  });

  it('lists the catalog as cards, with the setup hint and reads only', async () => {
    const rig = await devicesStep();
    assert.equal(rig.visible(3), true);
    assert.match(rig.card('sungrow').text(), /Turn on Modbus TCP in the inverter's settings\./);
    assert.ok(!tags(rig.card('sungrow')).includes('reads only'), 'unstated read_only is unknown: say nothing');
    assert.ok(tags(rig.card('huawei')).includes('reads only'), 'a read-only hybrid says so');
    assert.ok(!tags(rig.card('sdm630')).includes('reads only'), 'a meter is only ever read');
    rig.choose('catalog-search', 'SH10RT', 'input');
    assert.deepEqual(rig.elements['catalog-results'].children.map(c => c.children[0].textContent), ['Sungrow SH Hybrid Inverter']);
  });

  it('asks only the address; the driver knows the port and Unit ID', async () => {
    const rig = await devicesStep();
    rig.card('sungrow').click();
    assert.equal(rig.elements['device-form'].hidden, false);
    assert.equal(rig.elements['device-hint'].textContent, "Turn on Modbus TCP in the inverter's settings.");
    assert.equal(rig.elements['dev-port'].value, '502');
    assert.equal(rig.elements['dev-unit'].value, '1');
    assert.equal(rig.elements['dev-site-meter'].checked, true, 'the first meter measures the home');
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].textContent, /Enter the device address/);
    assert.equal(rig.tests().length, 0);
  });

  it('adds a device only after its test reads it', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [
      { type: 'meter', smoothed_w: 1200 }, { type: 'pv', smoothed_w: 3400 }, { type: 'battery', smoothed_w: -500, soc: 0.52 }] } });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.1.20';
    rig.elements['dev-battery'].value = '9.6';
    rig.sandbox.addDevice();
    assert.match(rig.elements['device-test'].innerHTML, /Testing the connection/);
    await flush();
    const tested = rig.tests()[0];
    assert.deepEqual(tested.capabilities, { modbus: { host: '192.168.1.20', port: 502, unit_id: 1 } });
    assert.equal(tested.lua, 'drivers/sungrow.lua');
    assert.equal(rig.elements['device-form'].hidden, true);
    assert.match(rig.elements['device-list'].text(), /Connected · grid 1\.2 kW in · solar 3\.4 kW · battery 52 %/);
    rig.go(4); rig.go(5);
    assert.match(rig.elements['review-content'].innerHTML, /Connected/);
    rig.save();
    const [driver] = rig.posted().drivers;
    assert.deepEqual(driver, { name: 'sungrow', lua: 'drivers/sungrow.lua', is_site_meter: true, battery_capacity_wh: 9600,
      capabilities: { modbus: { host: '192.168.1.20', port: 502, unit_id: 1 } } });
  });

  it('saves a new site meter before it turns control on', async () => {
    const rig = await devicesStep({
      '/api/drivers/test': { ok: true, readings: [
        { type: 'meter', smoothed_w: 1100 }, { type: 'pv', smoothed_w: 0 }, { type: 'battery', smoothed_w: -200, soc: 0.09 }] },
      '/api/config': (opts) => {
        if (opts && opts.method === 'POST') return { status: 'ok' };
        return { setup: { measurement_only: true }, app_link: { enabled: true }, site: { name: 'Keep' }, drivers: [] };
      },
      '/api/setup/plan': (opts) => (opts && opts.method === 'POST' ? { state: 'working' } : { state: 'on' }),
    });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.68.120';
    rig.elements['dev-battery'].value = '15';
    rig.sandbox.addDevice();
    await flush();
    rig.go(4); rig.go(5);
    rig.save();
    await flush();
    const saved = rig.posted();
    assert.equal(saved.setup.measurement_only, true, 'the first save keeps control off');
    assert.equal(saved.app_link.enabled, true, 'a paired app stays linked');
    assert.equal(saved.drivers[0].is_site_meter, true);
    assert.equal(saved.drivers[0].capabilities.modbus.host, '192.168.68.120');
    assert.equal(saved.drivers[0].battery_capacity_wh, 15000);
    const plan = rig.requests.find(r => r.path === '/api/setup/plan' && r.opts && r.opts.method === 'POST');
    const body = JSON.parse(plan.opts.body);
    assert.equal(body.confirmed, true);
    assert.equal(body.batteries.sungrow, 15000);
    assert.equal(body.fuse_a, 20);
    assert.equal(rig.elements['save-success'].style.display, 'block');
    assert.equal(rig.elements['save-success-detail'].textContent, '', 'control on leaves the starting sentence');
  });

  it('does not say control started when the plan check drops', async () => {
    let polls = 0;
    const rig = await devicesStep({
      '/api/drivers/test': { ok: true, readings: [
        { type: 'meter', smoothed_w: 1100 }, { type: 'pv', smoothed_w: 0 }, { type: 'battery', smoothed_w: -200, soc: 0.09 }] },
      '/api/config': (opts) => {
        if (opts && opts.method === 'POST') return { status: 'ok' };
        return { setup: { measurement_only: true }, drivers: [] };
      },
      '/api/setup/plan': (opts) => {
        if (opts && opts.method === 'POST') return { state: 'working' };
        polls += 1;
        if (polls === 1) return Promise.reject(new Error('offline'));
        return { state: 'on' };
      },
    }, { setTimeout: fn => fn() });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.68.120';
    rig.elements['dev-battery'].value = '15';
    rig.sandbox.addDevice();
    await flush();
    rig.go(4); rig.go(5);
    rig.save();
    for (let i = 0; i < 8; i++) await flush();
    assert.equal(polls, 2, 'a dropped check is asked again');
    assert.equal(rig.elements['save-success'].style.display, 'block');
    assert.equal(rig.elements['save-success-detail'].textContent, '', 'only a later on answer counts as started');
  });

  it('keeps reading when the plan never answers, and names Settings → Control', async () => {
    const rig = await devicesStep({
      '/api/drivers/test': { ok: true, readings: [
        { type: 'meter', smoothed_w: 1100 }, { type: 'pv', smoothed_w: 0 }, { type: 'battery', smoothed_w: -200, soc: 0.09 }] },
      '/api/config': (opts) => {
        if (opts && opts.method === 'POST') return { status: 'ok' };
        return { setup: { measurement_only: true }, drivers: [] };
      },
      '/api/setup/plan': (opts) => {
        if (opts && opts.method === 'POST') return { state: 'working' };
        return Promise.reject(new Error('offline'));
      },
    }, { setTimeout: fn => fn() });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.68.120';
    rig.elements['dev-battery'].value = '15';
    rig.sandbox.addDevice();
    await flush();
    rig.go(4); rig.go(5);
    rig.save();
    for (let i = 0; i < 50; i++) await flush();
    assert.equal(rig.elements['save-success'].style.display, 'block');
    assert.match(rig.elements['save-success-detail'].textContent, /Control stays off/);
    assert.match(rig.elements['save-success-detail'].textContent, /Settings → Control/);
    assert.doesNotMatch(rig.elements['save-success-detail'].textContent, /FTW is starting/);
  });

  it('names Settings → Control when there is no battery FTW can command', async () => {
    const rig = await devicesStep({
      '/api/drivers/test': { ok: true, readings: [
        { type: 'meter', smoothed_w: 400 }, { type: 'pv', smoothed_w: 0 }, { type: 'battery', smoothed_w: 0, soc: 0.4 }] },
      '/api/config': (opts) => {
        if (opts && opts.method === 'POST') return { status: 'ok' };
        return { setup: { measurement_only: true }, drivers: [] };
      },
    });
    rig.card('huawei').click();
    rig.elements['dev-host'].value = '192.168.1.40';
    rig.sandbox.addDevice();
    await flush();
    rig.go(4); rig.go(5);
    rig.save();
    await flush();
    assert.equal(rig.posted().setup.measurement_only, true);
    assert.equal(rig.requests.some(r => r.path === '/api/setup/plan' && r.opts && r.opts.method === 'POST'), false);
    assert.match(rig.elements['save-success-detail'].textContent, /no battery FTW can command/);
    assert.match(rig.elements['save-success-detail'].textContent, /Settings → Control/);
  });

  it('tests a Modbus and MQTT charger at the one address it was given', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [] } });
    rig.card('ctek_hybrid').click();
    assert.equal(rig.elements['dev-port'].value, '502');
    rig.elements['dev-host'].value = '192.168.1.190';
    rig.sandbox.addDevice();
    await flush();
    const both = { mqtt: { host: '192.168.1.190', port: 1883 }, modbus: { host: '192.168.1.190', port: 502, unit_id: 1 } };
    assert.deepEqual(rig.tests()[0].capabilities, both, 'the test reaches the broker on the charger');
    assert.match(rig.elements['device-list'].text(), /CTEK|ctek/);
  });

  it('keeps a device that does not answer out, with the hint, until Add anyway', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: false, error: 'dial tcp 192.168.1.20:503: connect: connection refused' } });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.1.20';
    rig.elements['dev-port'].value = '503';
    rig.sandbox.addDevice();
    await flush();
    assert.equal(rig.tests()[0].capabilities.modbus.port, 503);
    const box = rig.elements['device-test'];
    assert.equal(box.hidden, false);
    assert.match(box.text(), /FTW could not read this device/);
    assert.match(box.text(), /Turn on Modbus TCP in the inverter's settings\./);
    assert.match(box.text(), /connection refused/);
    assert.equal(rig.elements['device-add'].textContent, 'Test again');
    assert.equal(rig.elements['device-add-anyway'].hidden, false);
    assert.equal(rig.elements['device-list'].children.length, 0, 'a failed device is not saved');
    rig.sandbox.addDeviceAnyway();
    assert.match(rig.elements['device-list'].text(), /Not tested: it did not answer/);
    rig.save();
    assert.equal(rig.posted().drivers[0].capabilities.modbus.port, 503);
  });

  it('uses what the scan found: the driver, the address and its port', async () => {
    const rig = await devicesStep({ '/api/scan?fingerprint=1': [
      { ip: '192.168.1.30', port: 1502, protocol: 'modbus', hostname: 'sungrow.local', matches: [{ driver: 'sungrow.lua', name: 'Sungrow SH10RT' }] }] });
    rig.sandbox.startScan();
    await flush();
    const row = rig.elements['scan-results'].children[0];
    assert.match(row.text(), /Sungrow SH10RT · sungrow\.local:1502/);
    row.children[1].click();
    assert.equal(rig.elements['device-title'].textContent, 'Sungrow SH Hybrid Inverter');
    assert.equal(rig.elements['dev-host'].value, 'sungrow.local', 'a .local name follows the device');
    assert.equal(rig.elements['dev-port'].value, '1502');
    assert.match(rig.elements['dev-host-hint'].textContent, /finds this device by name/);
  });

  // The scan prefers a device's .local name, and Core leaves such a name to
  // the system resolver unless the driver may use FTW's own answer. On a box
  // that resolver knows no .local name: Add and test said "no telemetry
  // received" for every device found by name.
  it('tests and saves a device found by its .local name so that FTW can find it', async () => {
    const rig = await devicesStep({
      '/api/scan?fingerprint=1': [
        { ip: '192.168.1.30', port: 502, protocol: 'modbus', hostname: 'sungrow.local', matches: [{ driver: 'sungrow.lua', name: 'Sungrow SH10RT' }] }],
      '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 300 }] },
    });
    rig.sandbox.startScan();
    await flush();
    rig.elements['scan-results'].children[0].children[1].click();
    assert.equal(rig.elements['dev-host'].value, 'sungrow.local');
    rig.sandbox.addDevice();
    await flush();
    const tested = rig.tests()[0].capabilities;
    assert.equal(tested.modbus.host, 'sungrow.local');
    assert.equal(tested.allow_unverified_local, true, 'the test may find the device by its name');
    rig.save();
    assert.equal(rig.posted().drivers[0].capabilities.allow_unverified_local, true, 'and so may the saved driver');
  });

  it('asks for no such permission for a device given by its address', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 300 }] } });
    rig.card('sungrow').click();
    rig.elements['dev-host'].value = '192.168.1.20';
    rig.sandbox.addDevice();
    await flush();
    assert.equal('allow_unverified_local' in rig.tests()[0].capabilities, false);
    rig.save();
    assert.equal('allow_unverified_local' in rig.posted().drivers[0].capabilities, false);
  });

  // A driver that names several Unit IDs is asked on each, and the scan
  // says where the device answered. The form takes that, not the driver's
  // usual one.
  it('uses the Unit ID the scan found the device on', async () => {
    const rig = await devicesStep({ '/api/scan?fingerprint=1': [
      { ip: '192.168.1.31', port: 502, protocol: 'modbus', matches: [{ driver: 'sma_pv.lua', name: 'SMA PV inverter', unit_id: 1 }] },
      { ip: '192.168.1.32', port: 502, protocol: 'modbus', matches: [{ driver: 'sma_pv.lua', name: 'SMA PV inverter', unit_id: 3 }] },
      { ip: '192.168.1.33', port: 502, protocol: 'modbus', matches: [{ driver: 'sma_pv.lua', name: 'SMA PV inverter' }] }] });
    rig.sandbox.startScan();
    await flush();
    const rows = rig.elements['scan-results'].children;
    rows[0].children[1].click();
    assert.equal(rig.elements['device-title'].textContent, 'SMA PV inverter');
    assert.equal(rig.elements['dev-unit'].value, '1', 'where an installer put it');
    assert.equal(rig.sandbox.FTWDeviceFlow.scanUnit({ matches: [{ driver: 'sma_pv.lua', unit_id: 3 }] }, SMA_PV), 3);
    // An older box says no Unit ID: the driver's usual one stands.
    assert.equal(rig.sandbox.FTWDeviceFlow.scanUnit({ matches: [{ driver: 'sma_pv.lua' }] }, SMA_PV), null);
    // The match is for another driver than the one being set up.
    assert.equal(rig.sandbox.FTWDeviceFlow.scanUnit({ matches: [{ driver: 'sma_pv.lua', unit_id: 3 }] }, SUNGROW), null);
    assert.equal(rig.sandbox.FTWDeviceFlow.scanUnit({ matches: [{ driver: 'sma_pv.lua', unit_id: 0 }] }, SMA_PV), null);
  });

  it('says the fixed-address tip in one calm line', async () => {
    const rig = await devicesStep();
    rig.card('sungrow').click();
    rig.choose('dev-host', '192.168.1.20', 'input');
    assert.equal(rig.elements['dev-host-hint'].textContent, 'Tip: give this device a fixed address in your router.');
  });

  it('saves Zap PV and battery reads as off, not missing', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 300 }] } });
    rig.card('zap').click();
    assert.equal(rig.elements['dev-host'].value, 'zap.local');
    assert.ok(!rig.elements['dev-battery'], 'a read-only gateway offers no battery control');
    rig.sandbox.addDevice();
    await flush();
    rig.save();
    const zap = rig.posted().drivers[0];
    assert.deepEqual(zap.config, { host: 'zap.local', read_pv: false, read_battery: false });
    assert.equal(zap.battery_telemetry_only, true);
  });

  it('adds a cloud charger as a device: sign in, pick it, test it', async () => {
    const rig = await devicesStep({
      '/api/ev/chargers': [{ id: 'EH123456', name: 'Garage' }],
      '/api/drivers/test': { ok: true, readings: [{ type: 'ev', smoothed_w: 0 }] },
    });
    rig.card('easee_cloud').click();
    assert.ok(!rig.elements['dev-site-meter'], 'a charger is never the site meter');
    rig.elements['dev-email'].value = 'owner@example.com';
    rig.elements['dev-password'].value = 'pw';
    rig.elements['dev-find-chargers'].click();
    await flush();
    const ask = rig.requests.find(r => r.path === '/api/ev/chargers');
    assert.deepEqual(JSON.parse(ask.opts.body), { provider: 'easee', email: 'owner@example.com', password: 'pw' });
    assert.equal(rig.elements['dev-serial-group'].hidden, false);
    rig.sandbox.addDevice();
    await flush();
    assert.deepEqual(rig.tests()[0].config, { email: 'owner@example.com', password: 'pw', serial: 'EH123456' });
    assert.match(rig.elements['device-list'].text(), /Connected · charger 0 W/);
  });

  it('keeps one site meter and unique names', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 1 }] } });
    for (const host of ['192.168.1.20', '192.168.1.21']) {
      rig.card('sungrow').click();
      rig.elements['dev-host'].value = host;
      rig.elements['dev-site-meter'].checked = true;
      rig.sandbox.addDevice();
      await flush();
    }
    rig.save();
    const drivers = rig.posted().drivers;
    assert.deepEqual(drivers.map(d => d.name), ['sungrow', 'sungrow_2']);
    assert.deepEqual(drivers.map(d => d.is_site_meter), [false, true]);
  });

  it('builds a hostile secret key and name as text, never markup', async () => {
    const HOSTILE = 'token" autofocus onfocus="alert(1)';
    const rig = wizard('?step=2', false, [{ id: 'sonnen', name: '<img src=x onerror=alert(1)>', path: 'drivers/sonnen.lua',
      protocols: ['http'], capabilities: ['battery'], read_only: true, connection_defaults: { host: '' }, config_secrets: [HOSTILE] }]);
    rig.elements['fuse-amps'].value = '20';
    rig.go(3);
    await flush();
    rig.elements['catalog-results'].children[0].click();
    const input = rig.elements['dev-secret-' + HOSTILE];
    assert.ok(input, 'the input is found by the raw key, set as a property');
    assert.equal(input.type, 'password');
    for (const el of Object.values(rig.elements)) {
      // Text reads back escaped; only markup could hold a live tag or handler.
      assert.doesNotMatch(el.innerHTML, /<img|onfocus=/, 'no markup carries the key or the name');
    }
    assert.equal(rig.elements['device-title'].textContent, '<img src=x onerror=alert(1)>');
  });

  // Core refuses devices with no site meter. A home with only a charger or
  // a solar-only inverter learns that on the device step, not as a 422.
  for (const [what, add] of [
    ['a charger', async rig => {
      rig.card('easee_cloud').click();
      rig.elements['dev-email'].value = 'owner@example.com';
      rig.elements['dev-password'].value = 'pw';
      rig.elements['dev-find-chargers'].click();
      await flush();
    }],
    ['a solar-only inverter', async rig => {
      rig.card('solaredge_pv').click();
      rig.elements['dev-host'].value = '192.168.1.40';
    }],
  ]) {
    it('stops at the device step with only ' + what + ', until a meter is added', async () => {
      const rig = await devicesStep({
        '/api/ev/chargers': [{ id: 'EH1', name: 'Garage' }],
        '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 5 }] },
      });
      await add(rig);
      assert.ok(!rig.elements['dev-site-meter'], 'it cannot be the site meter');
      rig.sandbox.addDevice();
      await flush();
      const line = rig.elements['site-meter-needed'];
      assert.equal(line.hidden, false);
      assert.equal(line.textContent, 'FTW needs a meter for the whole home: add your electricity meter, a P1 reader, or an inverter that measures the grid.');
      rig.go(4); rig.go(5);
      assert.match(rig.elements['review-content'].innerHTML, /FTW needs a meter for the whole home/);
      assert.equal(rig.elements['save-btn'].disabled, true);
      rig.save();
      assert.equal(rig.saved(), false, 'Start FTW never reaches Core');
      rig.go(3);
      rig.card('sdm630').click();
      rig.elements['dev-host'].value = '192.168.1.41';
      assert.equal(rig.elements['dev-site-meter'].checked, true);
      rig.sandbox.addDevice();
      await flush();
      assert.equal(rig.elements['site-meter-needed'].hidden, true);
      rig.go(4); rig.go(5);
      assert.equal(rig.elements['save-btn'].disabled, false);
      rig.save();
      assert.deepEqual(rig.posted().drivers.map(d => d.is_site_meter), [false, true]);
    });
  }

  it('lets a meter added unticked become the site meter from the list', async () => {
    const rig = await devicesStep({ '/api/drivers/test': { ok: true, readings: [{ type: 'meter', smoothed_w: 5 }] } });
    rig.card('sdm630').click();
    rig.elements['dev-host'].value = '192.168.1.41';
    rig.elements['dev-site-meter'].checked = false;
    rig.sandbox.addDevice();
    await flush();
    assert.equal(rig.elements['site-meter-needed'].hidden, false);
    const use = rig.elements['device-list'].children[0].children[0].children.find(c => c.textContent === 'Measures the whole home');
    use.click();
    assert.equal(rig.elements['site-meter-needed'].hidden, true);
    rig.save();
    assert.equal(rig.posted().drivers[0].is_site_meter, true);
  });

  it('leaves an unconfigured Home Assistant off the review', () => {
    const rig = wizard('?step=5');
    assert.equal(rig.elements['setup-progress-label'].textContent, 'Step 5 of 5 · Review');
    assert.doesNotMatch(rig.elements['review-content'].innerHTML, /1883|Home Assistant/);
    rig.elements['ha-enabled'].checked = true;
    rig.go(5);
    assert.doesNotMatch(rig.elements['review-content'].innerHTML, /1883|Home Assistant/,
      'a ticked box with no broker is not a configuration');
    rig.elements['ha-broker'].value = '192.168.1.10';
    rig.go(5);
    assert.match(rig.elements['review-content'].innerHTML, /Sends readings to the broker at 192\.168\.1\.10, port 1883/);
  });

  it("shows Core's reason in place when it refuses the settings", async () => {
    const refuse = { __status: 422, error: 'driver "x": duplicate name' };
    const rig = await devicesStep({ '/api/config': opts => (opts?.method === 'POST' ? refuse : {}) });
    rig.go(4); rig.go(5);
    rig.save();
    await flush();
    const err = rig.elements['save-error'];
    assert.equal(err.style.display, 'block');
    assert.equal(err.textContent, 'FTW could not save: driver "x": duplicate name');
    assert.equal(rig.elements['save-btn'].disabled, false);
  });

  it('has no list of chargers of its own', () => {
    const js = readFileSync(new URL('./setup.js', import.meta.url), 'utf8');
    const page = readFileSync(new URL('./setup.html', import.meta.url), 'utf8');
    assert.doesNotMatch(js + page, /ev-provider|EV_PROVIDERS|ev_charger/);
  });
});

// The welcome step on a new box: /api/auth/status answers 404 until the box
// has settings, then 200 once it has restarted. setTimeout runs at once so
// the wait for the restart takes no time. setup is the reply to the call, or
// a function that may throw as a lost reply does. With starts false the box
// never comes back.
async function assistantStep(setup, globals = {}, starts = true) {
  let started = false;
  const rig = wizard('', false, [], {
    '/api/auth/status': () => (started ? {} : { __status: 404 }),
    '/api/setup/assistant': opts => {
      const answer = typeof setup === 'function' ? setup(opts, () => { started = starts; }) : setup;
      if (!answer.__status) started = starts;
      return answer;
    },
  }, { setTimeout: fn => fn(), URL, AbortSignal, location: { search: '', href: 'http://box.local/setup' }, ...globals });
  await flush();
  rig.setups = () => rig.requests.filter(r => r.path === '/api/setup/assistant').map(r => JSON.parse(r.opts.body));
  rig.waits = () => rig.requests.filter(r => r.path === '/api/auth/status' && r.opts?.signal);
  rig.fill = password => {
    rig.sandbox.openAssistantSetup();
    rig.elements['assistant-password'].value = password;
    rig.elements['assistant-password-confirm'].value = password;
  };
  return rig;
}
const startedReply = { saved: true, restart_pending: true, next: '/?setup=assistant' };

describe('setup with ChatGPT or Claude', () => {
  it('offers one quiet link under Get started, with the form closed', async () => {
    const welcome = html.match(/<div class="step" id="step-1"[\s\S]*?<!-- Step 2/)[0];
    assert.match(welcome, /<button[^>]*class="btn-link"[^>]*id="assistant-open"[^>]*>Set up with ChatGPT or Claude instead<\/button>/);
    assert.match(welcome, /<form id="assistant-setup"[^>]*hidden/);
    assert.equal((welcome.match(/class="btn-primary"/g) || []).length, 2, 'Get started, and the button inside the closed form');
    const rig = await assistantStep(startedReply);
    assert.equal(rig.elements['assistant-open'].hidden, false);
    assert.equal(rig.elements['assistant-setup'].hidden, true);
  });

  it('shows no link on a box that already runs', async () => {
    const rig = wizard();
    await flush();
    assert.equal(rig.elements['assistant-open'].hidden, true);
  });

  it('opens a house password form with a button FTW Cloud names', async () => {
    const rig = await assistantStep(startedReply);
    rig.sandbox.openAssistantSetup();
    assert.equal(rig.elements['assistant-setup'].hidden, false);
    assert.equal(rig.elements['assistant-open']['aria-expanded'], 'true');
    assert.equal(rig.elements['assistant-password-fields'].hidden, false);
    assert.equal(rig.elements['assistant-password'].focused, true);
    assert.ok(rig.elements['assistant-password-confirm']);
    assert.match(html, /<button type="submit"[^>]*id="assistant-start"[^>]*>Start assistant setup<\/button>/);
  });

  it('starts from Enter in the form', async () => {
    const rig = await assistantStep(startedReply);
    rig.fill('kitchen door');
    rig.elements['assistant-setup'].fire('submit');
    await flush();
    assert.deepEqual(rig.setups(), [{ confirmed: true, password: 'kitchen door' }]);
  });

  it('asks for the same password twice before it calls the box', async () => {
    const rig = await assistantStep(startedReply);
    rig.sandbox.openAssistantSetup();
    rig.elements['assistant-password'].value = 'kitchen door';
    rig.elements['assistant-password-confirm'].value = 'kitchen dor';
    await rig.sandbox.startAssistantSetup();
    assert.equal(rig.setups().length, 0);
    assert.match(rig.elements['assistant-status'].textContent, /type the same one twice/);
  });

  it('starts the box with the password, then follows next', async () => {
    const rig = await assistantStep(startedReply);
    rig.fill('kitchen door');
    await rig.sandbox.startAssistantSetup();
    assert.deepEqual(rig.setups(), [{ confirmed: true, password: 'kitchen door' }]);
    const call = rig.requests.find(r => r.path === '/api/setup/assistant');
    assert.equal(call.opts.method, 'POST');
    assert.equal(call.opts.headers['Content-Type'], 'application/json');
    assert.equal(rig.elements['assistant-password'].value, '');
    assert.equal(rig.elements['assistant-password-confirm'].value, '');
    assert.equal(rig.waits().length, 1, 'each wait for the restart has its own time limit');
    assert.equal(rig.sandbox.location.href, 'http://box.local/?setup=assistant');
  });

  it('stays on the box when next points elsewhere', async () => {
    const rig = await assistantStep({ saved: true, next: '//evil.example/' });
    rig.fill('kitchen door');
    await rig.sandbox.startAssistantSetup();
    assert.equal(rig.sandbox.location.href, 'http://box.local/?setup=assistant');
  });

  it('waits for the restart when the reply is lost, in plain words', async () => {
    const rig = await assistantStep((opts, restart) => { restart(); throw new TypeError('Failed to fetch'); });
    rig.fill('kitchen door');
    await rig.sandbox.startAssistantSetup();
    assert.equal(rig.elements['assistant-status'].textContent, 'The box is restarting. Checking whether it has started…');
    assert.equal(rig.sandbox.location.href, 'http://box.local/?setup=assistant');
  });

  it('stops after 30 tries, links to the box and lets the owner try again', async () => {
    const rig = await assistantStep(startedReply, {}, false);
    rig.fill('kitchen door');
    await rig.sandbox.startAssistantSetup();
    assert.equal(rig.waits().length, 30);
    assert.equal(rig.sandbox.location.href, 'http://box.local/setup');
    assert.equal(rig.elements['assistant-status'].textContent, 'The box has not answered yet. Open the box, or try again.');
    assert.equal(rig.elements['assistant-resume'].hidden, false);
    assert.equal(rig.elements['assistant-resume'].href, 'http://box.local/?setup=assistant');
    assert.equal(rig.elements['assistant-start'].disabled, false);
  });

  for (const status of [409, 404]) {
    it('sends a box that already has settings (' + status + ') to the box', async () => {
      const rig = await assistantStep({ __status: status, error: 'existing data found at /data/state.db; refusing to overwrite' });
      rig.fill('kitchen door');
      await rig.sandbox.startAssistantSetup();
      assert.equal(rig.elements['assistant-status'].textContent, 'This box already has settings. Open the box instead.');
      assert.equal(rig.elements['assistant-resume'].hidden, false);
      assert.equal(rig.elements['assistant-resume'].href, 'http://box.local/?setup=assistant');
      assert.equal(rig.waits().length, 0);
      assert.equal(rig.sandbox.location.href, 'http://box.local/setup');
    });
  }

  it("shows Core's reason for any other refusal", async () => {
    const rig = await assistantStep({ __status: 400, error: 'password is too long' });
    rig.fill('kitchen door');
    await rig.sandbox.startAssistantSetup();
    assert.equal(rig.elements['assistant-status'].textContent, 'password is too long');
    assert.equal(rig.elements['assistant-start'].disabled, false);
    assert.equal(rig.elements['assistant-resume'].hidden, true);
  });

  it('asks no house password under Home Assistant and stays below its prefix', async () => {
    const rig = await assistantStep(startedReply, {
      FTWHomeAssistant: true,
      location: { search: '', href: 'http://ha.local:8123/api/hassio_ingress/abc/setup' },
    });
    rig.sandbox.openAssistantSetup();
    assert.equal(rig.elements['assistant-password-fields'].hidden, true);
    assert.equal(rig.elements['assistant-sign-in'].hidden, true);
    assert.equal(rig.elements['assistant-start'].focused, true);
    assert.notEqual(rig.elements['assistant-password'].focused, true);
    await rig.sandbox.startAssistantSetup();
    assert.deepEqual(rig.setups(), [{ confirmed: true }]);
    assert.equal(rig.sandbox.location.href, 'http://ha.local:8123/api/hassio_ingress/abc/?setup=assistant');
  });
});

describe('setup start and end', () => {
  it('ends with one line to the phone app in both stores and pairing', () => {
    assert.match(html, /href="https:\/\/apps\.apple\.com\/app\/ftw-energy\/id6822024949"/);
    assert.match(html, /href="https:\/\/play\.google\.com\/store\/apps\/details\?id=energy\.ftw\.app"/);
    assert.match(html, /pair it from Settings → FTW app/);
  });

  it('says an assistant can join later from Access', () => {
    const end = html.match(/<div class="step" id="step-5"[\s\S]*$/)[0];
    assert.match(end, /<p[^>]*id="assistant-later"[^>]*>You can also connect ChatGPT or Claude later, from Settings → Access\.<\/p>/);
  });

  it('uses no expert words in the guide', () => {
    const js = readFileSync(new URL('./setup.js', import.meta.url), 'utf8');
    const words = (html + js).replace(/<!--[\s\S]*?-->/g, '').replace(/\/\/.*$/gm, '');
    assert.doesNotMatch(words, /\bMPC\b|\bSoC\b|set price\.zone/);
  });
});

// More → Setup and Settings → Devices open the guide on a box that already
// runs. Start FTW then keeps what the guide does not ask about.
describe('setup run again on a box with settings', () => {
  const live = {
    site: { name: 'Villa', slew_rate_w: 1500 },
    fuse: { max_amps: 20, phases: 1, voltage: 230 },
    drivers: [{ name: 'sungrow', lua: 'drivers/sungrow.lua', is_site_meter: true,
      capabilities: { modbus: { host: '192.168.1.20', port: 502, unit_id: 1 } } }],
    price: { provider: 'sourceful', zone: 'SE4', grid_tariff_ore_kwh: 40 },
    planner: { enabled: true, battery_export: 'allowed' },
    loadpoints: [{ id: 'garage' }],
  };

  it('opens on the box\'s settings and devices, and saves them back with the rest', async () => {
    const rig = wizard('?step=2', false, CATALOG, { '/api/config': opts => (opts?.method === 'POST' ? { status: 'ok' } : { ...structuredClone(live), __etag: '"12"' }) });
    await flush();
    assert.equal(rig.elements['site-name'].value, 'Villa');
    assert.equal(rig.elements['fuse-amps'].value, '20');
    assert.equal(rig.elements['site-connection'].value, '1');
    assert.equal(rig.elements['price-zone'].value, 'SE4');
    rig.go(3);
    await flush();
    assert.match(rig.elements['device-list'].text(), /Saved on this box/);
    rig.go(4); rig.go(5);
    rig.save();
    await flush();
    const doc = rig.posted();
    assert.deepEqual(doc.loadpoints, live.loadpoints, 'chargers stay');
    assert.deepEqual(doc.planner, live.planner, 'the battery may still sell');
    assert.equal(doc.site.slew_rate_w, 1500, 'the box\'s own tuning stays');
    assert.deepEqual(doc.drivers.map(d => d.name), ['sungrow'], 'the device stays');
    assert.equal(doc.price.zone, 'SE4');
    assert.equal(doc.price.grid_tariff_ore_kwh, 40);
    assert.deepEqual(doc.fuse, live.fuse);
    // It names the revision it read, so a change made meanwhile is refused.
    assert.equal(rig.requests.find(r => r.opts?.method === 'POST' && r.path === '/api/config').opts.headers['If-Match'], '"12"');
  });

  it('saves nothing when it could not read the box\'s settings', async () => {
    const rig = wizard('?step=2', false, CATALOG, { '/api/config': opts => (opts?.method === 'POST' ? { status: 'ok' } : { __status: 401 }) });
    await flush();
    rig.elements['fuse-amps'].value = '20';
    rig.go(5);
    rig.save();
    await flush();
    assert.equal(rig.saved(), false);
    assert.match(rig.elements['save-error'].textContent, /Sign in with the house password/);
  });
});

// A new box restarts with the house password the guide set. The guide signs
// in with it, so the overview does not ask for the password just chosen.
describe('setup signs the owner in on a new box', () => {
  it('signs in with the new password once the box takes it, then opens the overview', async () => {
    let tries = 0;
    const location = { search: '', href: 'http://box.local/setup' };
    const rig = wizard('?step=2', false, [], {
      '/api/auth/status': { __status: 404 },
      '/api/config': opts => (opts?.method === 'POST' ? { status: 'ok' } : { __status: 404 }),
      '/api/auth/login': () => (++tries < 3 ? { __status: 404 } : { status: 'ok' }),
    }, { setTimeout: fn => fn(), location });
    await flush();
    rig.elements['fuse-amps'].value = '20';
    rig.elements['house-password'].value = 'first-owner-password';
    rig.elements['house-password-confirm'].value = 'first-owner-password';
    rig.save();
    await flush(); await flush();
    const logins = rig.requests.filter(r => r.path === '/api/auth/login');
    assert.equal(logins.length, 3, 'it waits for the box to come back');
    assert.deepEqual(JSON.parse(logins[2].opts.body), { password: 'first-owner-password' });
    assert.equal(location.href, '/');
    assert.doesNotMatch(html, /When the box asks, sign in/);
  });
});
