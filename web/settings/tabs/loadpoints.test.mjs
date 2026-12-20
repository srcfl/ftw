// node --test web/settings/tabs/loadpoints.test.mjs

import { describe, it } from "node:test";
import assert from "node:assert/strict";

globalThis.window = {};
await import("./loadpoints.js");
const { carChoices, evDriverNames, ocppChargerIds, ocppStateLabel, ocppSection, ocppServerForm,
  steerLabel, vehiclesSection, vehicleForIdentifier, parseIdentifiers } =
  globalThis.window.FTWSettings.tabs.loadpoints._pure;

const escHtml = (s) =>
  String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

describe("charger driver dropdown sources", () => {
  it("includes OCPP charge points alongside catalog EV drivers", () => {
    // No catalog primed → no Lua drivers; OCPP ids must still appear.
    const names = evDriverNames({ drivers: [{ name: "easee", lua: "drivers/easee_cloud.lua" }] }, {
      enabled: true,
      chargers: [{ id: "garage-left" }, { id: "garage-right" }],
    });
    assert.deepEqual(names, ["garage-left", "garage-right"]);
  });

  it("does not duplicate an id that is both a driver and a charge point", () => {
    const status = { chargers: [{ id: "garage" }, { id: "garage" }] };
    assert.deepEqual(ocppChargerIds(status), ["garage", "garage"]);
    assert.deepEqual(evDriverNames({ drivers: [] }, status), ["garage"]);
  });

  it("offers each outlet of a charger with two or more", () => {
    const status = { chargers: [
      { id: "box", connectors: [{ connector: 1, address: "box:1" }, { connector: 2, address: "box:2" }] },
      { id: "single", connectors: [{ connector: 1, address: "single:1" }] },
    ] };
    assert.deepEqual(ocppChargerIds(status), ["box", "box:1", "box:2", "single"]);
    assert.deepEqual(evDriverNames({ drivers: [] }, status), ["box", "box:1", "box:2", "single"]);
  });

  it("survives a missing or disabled OCPP status", () => {
    assert.deepEqual(evDriverNames({ drivers: [] }, null), []);
    assert.deepEqual(evDriverNames({ drivers: [] }, { enabled: false }), []);
  });
});

describe("charger control capability", () => {
  it("keeps unknown distinct from telemetry-only", () => {
    assert.equal(steerLabel({ steerable: true }), "smart charging");
    assert.equal(steerLabel({ steerable: false }), "telemetry only");
    assert.equal(steerLabel({}), "not reported");
  });

  it("warns only when a charger reported no smart charging", () => {
    const warn = /telemetry only<\/b> answered FTW/;
    const withMeterOnly = ocppSection({
      enabled: true, port: 8887, path: "/",
      chargers: [{ id: "dumb", online: true, steerable: false, feature_profiles: "Core" }],
    }, "ftw.lan", escHtml, []);
    assert.match(withMeterOnly, /telemetry only/);
    assert.match(withMeterOnly, warn);
    // The raw answer is kept as a tooltip for whoever needs the detail.
    assert.match(withMeterOnly, /title="Core"/);

    const allSteerable = ocppSection({
      enabled: true, port: 8887, path: "/",
      chargers: [{ id: "good", online: true, steerable: true, feature_profiles: "Core,SmartCharging" }],
    }, "ftw.lan", escHtml, []);
    assert.match(allSteerable, /smart charging/);
    assert.doesNotMatch(allSteerable, warn);

    const unprobed = ocppSection({
      enabled: true, port: 8887, path: "/",
      chargers: [{ id: "quiet", online: true }],
    }, "ftw.lan", escHtml, []);
    assert.match(unprobed, /not reported/);
    assert.doesNotMatch(unprobed, warn);
  });
});

describe("vehicle profiles", () => {
  const vehicles = [
    { id: "leaf", name: "Nissan Leaf", identifiers: ["04A2B3C4", "aa:bb:cc:dd:ee:ff"] },
    { id: "model3", identifiers: ["DEADBEEF"] },
  ];

  it("matches identifiers case-insensitively and trimmed", () => {
    assert.equal(vehicleForIdentifier(vehicles, "  aa:BB:cc:DD:ee:FF ").id, "leaf");
    assert.equal(vehicleForIdentifier(vehicles, "deadbeef").id, "model3");
    assert.equal(vehicleForIdentifier(vehicles, "unknown"), null);
    assert.equal(vehicleForIdentifier(vehicles, ""), null);
    assert.equal(vehicleForIdentifier(null, "x"), null);
  });

  it("parses comma-separated identifiers", () => {
    assert.deepEqual(parseIdentifiers(" 04A2B3C4 , aa:bb , ,"), ["04A2B3C4", "aa:bb"]);
    assert.deepEqual(parseIdentifiers(""), []);
  });

  it("shows a matched profile name in the charger table, raw id otherwise", () => {
    const status = {
      enabled: true, port: 8887, path: "/",
      chargers: [
        { id: "garage", online: true, vehicle_id: "04A2B3C4" },
        { id: "street", online: true, vehicle_id: "FEEDF00D" },
      ],
    };
    const html = ocppSection(status, "ftw.lan", escHtml, vehicles);
    assert.match(html, /Nissan Leaf/);
    assert.match(html, /FEEDF00D/);
    assert.match(html, /no profile/);
  });

  it("renders vehicle cards with policy toggles", () => {
    const html = vehiclesSection({
      vehicles: [{
        id: "leaf", name: "Nissan Leaf", capacity_wh: 40000,
        identifiers: ["04A2B3C4"], surplus_only: true, target_soc: 0.80,
      }],
    }, escHtml, () => "");
    assert.match(html, /Nissan Leaf/);
    assert.match(html, /data-checkbox-path="vehicles\.0\.surplus_only" checked/);
    assert.match(html, /vehicles\.0\.target_soc/);
    // Shown in percent; Save divides by 100.
    assert.match(html, /data-unit-scale="0\.01" data-path="vehicles\.0\.target_soc" value="80"/);
    assert.match(html, /Target charge \(%\)/);
    assert.doesNotMatch(html, /0–1/);
    assert.match(html, /04A2B3C4/);
    assert.match(html, /new-vehicle-add/);
  });
});

describe("charger state labels", () => {
  it("distinguishes the session from the vehicle", () => {
    assert.equal(ocppStateLabel({ online: false }), "offline");
    assert.equal(ocppStateLabel({ online: true }), "online, no vehicle");
    assert.equal(ocppStateLabel({ online: true, connected: true }), "vehicle plugged");
    assert.equal(ocppStateLabel({ online: true, connected: true, charging: true }), "charging");
  });
});

describe("OCPP section", () => {
  it("lets the operator turn a disabled server on, rather than sending them to config.yaml", () => {
    const html = ocppSection({ enabled: false, chargers: [] }, "192.168.1.209", escHtml, [], {});
    assert.match(html, /Set up OCPP/);
    assert.doesNotMatch(html, /data-path="ocpp\.password"/);
    assert.doesNotMatch(html, /data-checkbox-path="ocpp\.enabled"/);
  });

  it("offers the server settings when it is already on", () => {
    const html = ocppSection(
      { enabled: true, port: 8887, path: "/", chargers: [] },
      "ftw.lan", escHtml, [],
      { ocpp: { enabled: true, port: 8887, port_v201: 8888, username: "ftw" } },
    );
    assert.match(html, /data-checkbox-path="ocpp\.enabled"[^>]*checked/);
    assert.match(html, /data-path="ocpp\.port_v201" value="8888"/);
    assert.match(html, /data-path="ocpp\.username" value="ftw"/);
  });

  it("shows the dial-in URL and the DHCP reservation advice when enabled", () => {
    const html = ocppSection({ enabled: true, port: 8887, path: "/", chargers: [] }, "ftw.lan", escHtml);
    assert.match(html, /ws:\/\/ftw\.lan:8887\//);
    assert.match(html, /DHCP reservation/);
    assert.match(html, /No OCPP charger has connected yet/);
  });

  it("shows both address forms, with a placeholder and never the stored password", () => {
    const html = ocppSection(
      { enabled: true, port: 8887, path: "/", chargers: [] },
      "ftw.lan", escHtml, [],
      { ocpp: { enabled: true, username: "ftw", password: "the-real-secret" } },
    );
    assert.match(html, /<code>ws:\/\/ftw\.lan:8887\/&lt;charger-name&gt;<\/code>/);
    assert.match(html, /no password field takes <code>ws:\/\/ftw\.lan:8887\/&lt;password&gt;\/&lt;charger-name&gt;<\/code>/);
    assert.doesNotMatch(html, /the-real-secret/);
  });

  it("marks an unadopted charger as pending and explains the quarantine", () => {
    const html = ocppSection({
      enabled: true, port: 8887, path: "/",
      chargers: [{ id: "intruder", online: true, power_w: 7200, pending: true }],
    }, "ftw.lan", escHtml);
    assert.match(html, /intruder/);
    assert.match(html, /· pending/);
    assert.match(html, /ignores their telemetry/);
    assert.match(html, /FTW saves and adds it to the site/);
  });

  it("shows no quarantine note when every charger is adopted", () => {
    const html = ocppSection({
      enabled: true, port: 8887, path: "/",
      chargers: [{ id: "bench-dawn", online: true }],
    }, "ftw.lan", escHtml);
    assert.doesNotMatch(html, /· pending/);
    assert.doesNotMatch(html, /ignores their telemetry/);
  });

  it("renders a connected charger with hardware, dialect and power", () => {
    const html = ocppSection({
      enabled: true, port: 8887, port_v201: 8888, path: "/",
      chargers: [{
        id: "bench-dawn", online: true, connected: true, charging: true,
        power_w: 7400, session_wh: 1500, version: "1.6",
        vendor: "Charge Amps", model: "Dawn",
      }],
    }, "ftw.lan", escHtml);
    assert.match(html, /bench-dawn/);
    assert.match(html, /Charge Amps Dawn/);
    assert.match(html, /charging/);
    assert.match(html, /7\.4 kW/);
    assert.match(html, /1\.50 kWh/);
    assert.match(html, /2\.0\.1: port 8888/);
  });
});

describe("OCPP server form", () => {
  it("creates the fields even when the config has never had an ocpp section", () => {
    const html = ocppServerForm({}, escHtml);
    assert.match(html, /data-checkbox-path="ocpp\.enabled"/);
    // Defaults an operator would otherwise have to go and look up.
    assert.match(html, /data-path="ocpp\.port" value="8887"/);
    assert.match(html, /data-path="ocpp\.path" value="\/"/);
    // The username default is a real value, not a placeholder: validation
    // requires it when the server is enabled, so a field that only hinted
    // "ftw" made every first enable fail with a 400.
    assert.match(html, /data-path="ocpp\.username" value="ftw"/);
  });

  it("never renders the stored password back into the page", () => {
    const html = ocppServerForm({ ocpp: { password: "the-real-secret" } }, escHtml);
    assert.doesNotMatch(html, /the-real-secret/);
    // Blank means "keep the stored one", so the placeholder has to say so.
    assert.match(html, /data-path="ocpp\.password" value=""/);
    assert.match(html, /placeholder="unchanged"/);
  });

  it("shows an empty bind as every interface rather than inventing 0.0.0.0", () => {
    const html = ocppServerForm({ ocpp: {} }, escHtml);
    assert.match(html, /data-path="ocpp\.bind" value=""/);
    assert.match(html, /placeholder="every interface"/);
  });

  it("escapes values it puts back into the page", () => {
    const html = ocppServerForm({ ocpp: { username: '"><script>x</script>' } }, escHtml);
    assert.doesNotMatch(html, /<script>/);
  });
});


describe("first charger connection", () => {
  const settings = window.FTWSettings;
  const render = config => settings.tabs.loadpoints.render({ config, escHtml, help: () => '' });
  it("offers a connection action instead of an empty Add form", () => {
    settings.ocppStatus = { enabled: false, chargers: [] };
    const html = render({ drivers: [], loadpoints: [] });
    assert.match(html, /id="connect-charger"/);
    assert.doesNotMatch(html, /id="new-lp-add"/);
    assert.doesNotMatch(html, /ctek_hybrid|EV-capable driver/);
    assert.match(html, /Save OCPP connection settings/);
    assert.match(html, /Save car profiles/);
  });
  it("does not offer an unsaved connection as a usable charger", () => {
    settings.catalogByLua = { 'drivers/easee.lua': { capabilities: ['ev'] } };
    const config = { drivers: [{ name: 'easee', lua: 'drivers/easee.lua' }], loadpoints: [] };
    settings.chargerSetupPending = 'easee';
    assert.doesNotMatch(render(config), /id="new-lp-add"/);
    settings.chargerSetupPending = null;
    assert.match(render(config), /id="new-lp-add"/);
    assert.match(render(config), /value="easee" selected/);
  });
});

describe("redraw when the tab's requests answer", () => {
  const settings = window.FTWSettings;
  const tab = settings.tabs.loadpoints;
  const flush = () => new Promise(resolve => setImmediate(resolve));
  const reply = body => ({ ok: true, json: async () => body });

  // Opens the tab on a box with no charger, so the Add charger form is
  // absent, and redraws the way the Settings shell does.
  async function openTab({ answers, showing = true, catalog = {}, openOcpp = false }) {
    const previousDocument = globalThis.document;
    const previousFetch = globalThis.fetch;
    settings.ocppStatus = undefined;
    settings._ocppStatusRaw = undefined;
    settings.catalogByLua = catalog;
    settings.chargerSetupPending = null;
    const config = { drivers: [{ name: "easee", lua: "drivers/easee.lua" }], loadpoints: [] };
    const renders = [];
    let html = "";
    // The two collapsible sections, OCPP first; a redraw closes both.
    let details = [{ open: openOcpp }, { open: false }];
    const ctx = {
      config, escHtml, help: () => "",
      bodyEl: { querySelectorAll: selector => (selector === "details" ? details : []) },
      captureCurrentTab() {},
      renderTab(name) {
        renders.push(name);
        html = tab.render(ctx);
        details = [{ open: false }, { open: false }];
        tab.after(ctx);
      },
    };
    try {
      globalThis.document = {
        getElementById: id => (showing && id === "charger-save-status" ? {} : null),
        querySelector: () => null,
      };
      globalThis.fetch = async path => (answers[path] ? reply(answers[path]) : { ok: false });
      html = tab.render(ctx);
      tab.after(ctx);
      for (let i = 0; i < 5; i++) await flush();
      return { html, renders, details };
    } finally {
      globalThis.document = previousDocument;
      globalThis.fetch = previousFetch;
    }
  }

  it("shows the OCPP answer on the first open", async () => {
    const off = { enabled: false, chargers: [] };
    const { html, renders } = await openTab({ answers: { "/api/ocpp/chargers": off } });
    assert.deepEqual(renders, ["loadpoints"]);
    assert.doesNotMatch(html, /Checking the OCPP server/);
    assert.match(html, /Set up OCPP/);
  });

  it("lists a pending OCPP charger on the first open", async () => {
    const on = { enabled: true, port: 8887, path: "/", chargers: [{ id: "go-e", online: true, pending: true }] };
    const { html } = await openTab({ answers: { "/api/ocpp/chargers": on } });
    assert.match(html, /<code>go-e<\/code>/);
    assert.match(html, /<option value="go-e"[^>]*>go-e \(OCPP\)<\/option>/);
  });

  it("offers a catalog EV driver once the catalog answers", async () => {
    const entries = [{ path: "drivers/easee.lua", capabilities: ["ev"] }];
    const { html, renders } = await openTab({ catalog: null, answers: { "/api/drivers/catalog": { entries } } });
    assert.deepEqual(renders, ["loadpoints"]);
    assert.match(html, /id="new-lp-add"/);
  });

  it("keeps the OCPP section open when its answer redraws the tab", async () => {
    const off = { enabled: false, chargers: [] };
    const { renders, details } = await openTab({ openOcpp: true, answers: { "/api/ocpp/chargers": off } });
    assert.deepEqual(renders, ["loadpoints"]);
    assert.deepEqual(details.map(d => d.open), [true, false]);
  });

  it("does not redraw a tab the user has left, and shows the answer on return", async () => {
    const off = { enabled: false, chargers: [] };
    const { renders } = await openTab({ showing: false, answers: { "/api/ocpp/chargers": off } });
    assert.deepEqual(renders, []);
    assert.match(tab.render({ config: { loadpoints: [] }, escHtml, help: () => "" }), /Set up OCPP/);
  });
});

describe("the car a charger is for", () => {
  const settings = window.FTWSettings;
  const cars = [{ id: "a".repeat(32), name: "Volvo" }, { id: "b".repeat(32), name: "<Tesla>" }];
  const shown = (value, list) => carChoices(value, list).map(o => (o.selected ? "*" : "") + o.label);

  it("offers any car, each car by name and visitors", () => {
    assert.deepEqual(shown(undefined, cars), ["*Any car", "Volvo", "<Tesla>", "Visitors"]);
    assert.deepEqual(shown("b".repeat(32), cars), ["Any car", "Volvo", "*<Tesla>", "Visitors"]);
    assert.deepEqual(shown("visitors", cars), ["Any car", "Volvo", "<Tesla>", "*Visitors"]);
    assert.deepEqual(carChoices("visitors", cars).map(o => o.value), ["", "a".repeat(32), "b".repeat(32), "visitors"]);
  });

  it("keeps a removed car's id selected so the saved setting shows", () => {
    const gone = "c".repeat(32);
    assert.deepEqual(shown(gone, cars), ["Any car", "Volvo", "<Tesla>", "*Removed car", "Visitors"]);
    assert.equal(carChoices(gone, cars).find(o => o.selected).value, gone);
    assert.deepEqual(shown(gone, undefined), ["Any car", "*Saved car", "Visitors"]);
    assert.deepEqual(shown(gone, []), ["Any car", "*Removed car", "Visitors"]);
  });

  it("renders one select per charger on the car path, names escaped", () => {
    settings.catalogByLua = { "drivers/ctek.lua": { capabilities: ["ev"] } };
    settings.chargerCars = cars;
    try {
      const html = settings.tabs.loadpoints.render({ config: {
        drivers: [{ name: "ctek1", lua: "drivers/ctek.lua" }, { name: "ctek2", lua: "drivers/ctek.lua" }],
        loadpoints: [{ id: "c1", driver_name: "ctek1", car: "a".repeat(32) }, { id: "c2", driver_name: "ctek2", car: "visitors" }],
      }, escHtml, help: () => "" });
      assert.match(html, /<label>Car /);
      assert.match(html, new RegExp('<select data-path="loadpoints\\.0\\.car" data-lp-car="0"><option value="">Any car</option><option value="a{32}" selected>Volvo</option>'));
      assert.match(html, /<select data-path="loadpoints\.1\.car" data-lp-car="1">.*<option value="visitors" selected>Visitors<\/option><\/select>/);
      assert.match(html, /&lt;Tesla&gt;/);
      assert.doesNotMatch(html, /<Tesla>/);
    } finally {
      settings.chargerCars = undefined;
    }
  });
});

describe("charger save corrections", () => {
  it("shows the server warning and keeps the corrected steps for later saves", async () => {
    const handlers = new Map();
    const input = {
      dataset: { path: 'loadpoints.0.allowed_steps_w__str' },
      value: '0, 4800, 11100',
      addEventListener(name, fn) {
        handlers.set(name, [...(handlers.get(name) || []), fn]);
      },
    };
    const status = { textContent: '', setAttribute() {} };
    const inline = { textContent: '' };
    const nodes = { 'settings-status': status, 'charger-save-status': inline };
    const config = { loadpoints: [{ id: 'Easee', max_charge_w: 11000, allowed_steps_w: [0, 4800, 11000] }] };
    const corrected = [{ ...config.loadpoints[0], allowed_steps_w: [0, 4800, 11000] }];
    const warning = 'Charger "Easee": charging steps above the 11000 W limit were reduced to 11000 W.';
    const previousDocument = globalThis.document;
    const previousFetch = globalThis.fetch;
    const saves = [];
    const response = body => ({ ok: true, json: async () => body });
    try {
      globalThis.document = {
        getElementById: id => nodes[id] || null,
        querySelector: () => input,
      };
      globalThis.fetch = async () => ({ ok: false });
      window.FTWSettings.catalogByLua = {};
      window.FTWSettings.tabs.loadpoints.after({
        config,
        bodyEl: { querySelectorAll: selector => selector.includes('data-path') ? [input] : [] },
        captureCurrentTab() {},
        apiFetch: async (path, opts) => {
          if (opts && opts.method === 'POST') {
            saves.push(JSON.parse(opts.body));
            return response({ warnings: [warning], loadpoints: corrected });
          }
          return response({ loadpoints: [] });
        },
      });
      for (const fn of handlers.get('change')) fn();
      await new Promise(resolve => setImmediate(resolve));
      assert.deepEqual(saves[0].loadpoints[0].allowed_steps_w, [0, 4800, 11100]);
      assert.deepEqual(config.loadpoints[0].allowed_steps_w, [0, 4800, 11000]);
      assert.equal(input.value, '0, 4800, 11000');
      assert.equal(status.className, 'settings-status warning');
      assert.ok(status.textContent.includes(warning));
      assert.ok(inline.textContent.includes(warning));
      for (const fn of handlers.get('change')) fn();
      await new Promise(resolve => setImmediate(resolve));
      assert.deepEqual(saves[1].loadpoints[0].allowed_steps_w, [0, 4800, 11000]);
    } finally {
      globalThis.document = previousDocument;
      globalThis.fetch = previousFetch;
    }
  });
});

describe('start/stop charger settings', () => {
  const tab = window.FTWSettings.tabs.loadpoints;
  const fixed = { amps: 16, phases: 3, required_w: 11040, step_w: 11520 };
  const lp = { id: 'Home', driver_name: 'zappi', min_charge_w: 4140, max_charge_w: 11000,
    phase_mode: '3p', allowed_steps_w: [0, 11000] };
  function render(profile, point = lp) {
    return tab.render({ config: { drivers: [{ name: 'zappi', lua: 'drivers/home_assistant_charger.lua' }],
      fixed_chargers: { zappi: profile }, loadpoints: [point] }, escHtml, help: () => '' });
  }
  it('offers a review without rewriting an existing limit', () => {
    const html = render(fixed);
    assert.match(html, /Orders below 11040 W/);
    assert.match(html, /Review 11520 W step/);
    assert.match(html, /max_charge_w" value="11000"/);
    assert.deepEqual(lp.allowed_steps_w, [0, 11000]);
    assert.doesNotMatch(render(undefined), /Review .* W step/);
  });
  it('does not replace a valid legacy step or propose an impossible one', () => {
    assert.match(render(fixed, { ...lp, min_charge_w: 11040, max_charge_w: 11040, allowed_steps_w: [0, 11040] }), /reserves 11040 W/);
    assert.doesNotMatch(render({ ...fixed, setup_problem: 'Too large' }), /Review 11520/);
    assert.match(render({ ...fixed, problem: 'Check the current' }), /Check the current/);
    const own = render({ ...fixed, own_load_balancing: true, start_w: 4140 },
      { ...lp, min_charge_w: 11040, max_charge_w: 11040, allowed_steps_w: [0, 11040] });
    assert.match(own, /balances its own load, up to 16 A per phase on 3 phases/);
    assert.match(own, /plan counts on 11040 W\. FTW starts it when 4140 W fits under the main fuse, or the whole step while a peak import limit is set/);
    assert.doesNotMatch(own, /FTW reserves/);
  });
});

it('reviews the fixed step, cancels cleanly and saves the confirmed limits together', async () => {
  const prior = { document: globalThis.document, fetch: globalThis.fetch };
  const button = () => ({
    children: [], setAttribute() {}, appendChild(el) { this.children.push(el); },
    addEventListener(name, fn) { this[name] = fn; }, remove() {}, focus() {},
  });
  const review = { ...button(), dataset: { fixedStep: '0' }, after(el) { this.dialog = el; } };
  const config = {
    fixed_chargers: { mqtt: { amps: 16, phases: 3, required_w: 11040, step_w: 11520 } },
    loadpoints: [{ id: 'Home', driver_name: 'mqtt', min_charge_w: 4140, max_charge_w: 11000, phase_mode: '3p' }],
  };
  const before = structuredClone(config);
  const saves = [];
  try {
    globalThis.document = { getElementById: () => null, createElement: button, querySelector: () => null };
    globalThis.fetch = async () => ({ ok: false });
    window.FTWSettings.tabs.loadpoints.after({
      config, bodyEl: { querySelectorAll: key => key === '[data-fixed-step]' ? [review] : [] },
      renderTab() {}, captureCurrentTab() {},
      apiFetch: async (path, opts) => {
        if (opts.method === 'POST') saves.push(opts);
        return { ok: true, headers: { get: () => '"42"' }, json: async () => structuredClone(before) };
      },
    });
    review.click();
    review.dialog.children.find(el => el.textContent === 'Cancel').click();
    assert.deepEqual(config, before);
    assert.equal(saves.length, 0);
    review.click();
    review.dialog.children.find(el => el.textContent === 'Apply 11520 W step').click();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(saves.length, 1);
    assert.equal(saves[0].headers['If-Match'], '"42"');
    assert.deepEqual(JSON.parse(saves[0].body).loadpoints[0], { ...before.loadpoints[0],
      min_charge_w: 11520, max_charge_w: 11520, allowed_steps_w: [0, 11520] });
  } finally {
    Object.assign(globalThis, prior);
  }
});

it('adds a start/stop charger at the site limit only after review, without changing the site', async () => {
  const prior = { document: globalThis.document, fetch: globalThis.fetch };
  const button = () => ({
    children: [], setAttribute() {}, appendChild(el) { this.children.push(el); }, after(el) { this.dialog = el; },
    addEventListener(name, fn) { this[name] = fn; }, remove() {}, focus() {},
  });
  const add = button();
  const elements = { 'new-lp-add': add, 'new-lp-id': { value: '' }, 'new-lp-driver': { value: 'mqtt' }, 'new-lp-status': {} };
  const config = {
    fuse: { max_amps: 16, voltage: 230, phases: 3 },
    drivers: [{ name: 'mqtt', lua: 'drivers/home_assistant_charger.lua' }],
    fixed_chargers: { mqtt: { amps: 16, phases: 3, required_w: 11040, step_w: 11040, site_max_w: 11040 } },
    loadpoints: [],
  };
  const before = structuredClone(config);
  const saves = [];
  const tab = window.FTWSettings.tabs.loadpoints;
  try {
    globalThis.document = { getElementById: id => elements[id] || null, createElement: button, querySelector: () => null };
    globalThis.fetch = async () => ({ ok: false });
    tab.after({
      config, bodyEl: { querySelectorAll: () => [], querySelector: () => null },
      renderTab() {}, captureCurrentTab() {},
      apiFetch: async (path, opts) => {
        if (opts.method === 'POST') saves.push(JSON.parse(opts.body));
        return { ok: true, headers: { get: () => '"42"' }, json: async () => opts.method === 'POST' ? {} : structuredClone(before) };
      },
    });
    const f = config.fixed_chargers.mqtt;
    f.setup_problem = 'Too large for this site';
    add.click();
    assert.equal(elements['new-lp-status'].textContent, f.setup_problem);
    assert.equal(add.dialog, undefined);
    delete f.setup_problem;
    add.click();
    assert.match(add.dialog.children[0].textContent, /16 A per phase on 3 phases/);
    assert.match(add.dialog.children[0].textContent, /Other loads may keep the charger waiting/);
    assert.deepEqual(config, before);
    assert.equal(saves.length, 0);
    add.dialog.children.find(el => el.textContent === 'Add start/stop charger').click();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(saves.length, 1);
    assert.deepEqual(saves[0].fuse, before.fuse);
    assert.deepEqual(saves[0].loadpoints, [{ id: 'mqtt', driver_name: 'mqtt', phase_mode: '3p',
      min_charge_w: 11040, max_charge_w: 11040, allowed_steps_w: [0, 11040], vehicle_capacity_wh: 60000 }]);
    const html = tab.render({ config, escHtml, help: () => '' });
    assert.match(html, /full site limit/);
    assert.match(html, /<details><summary>Battery and power settings<\/summary>.*allowed_steps_w__str.*<\/details>/s);
    assert.doesNotMatch(html, /Review 11040 W/);
    assert.match(elements['new-lp-status'].textContent, /Charger settings saved/);
  } finally {
    Object.assign(globalThis, prior);
  }
});

describe('local charging summary', () => {
  const { chargerSummary } = window.FTWSettings.tabs.loadpoints._pure;
  const now = 1770000000000;
  const row = { driver_name: 'PRIVATE', id: 'Home', charger: { available: true, reason: 'sensitive device log' },
    power_updated_at_ms: now - 2400, current_power_w: 0, commanded_known: true, commanded_w: 0,
    manual: { active: true, requested_w: 11040 }, charger_check: { code: 'fuse_limit',
      message: 'Waiting for the full step.', next: 'FTW checks again automatically.' } };
  it('distinguishes request, command and measurement and skips identifying data', () => {
    const report = chargerSummary(row, 'v0.189.1-beta.1', now);
    assert.match(report, /Waiting for the full step.*FTW checks again.*Manual request 11040 W.*FTW command 0 W.*Measured 0 W, 2 s ago.*v0.189.1-beta.1/s);
    assert.doesNotMatch(report, /PRIVATE|Home|sensitive/);
  });
  it('does not imply a measured zero from a missing or stale value', () => {
    for (const extra of [{ power_updated_at_ms: now - 91000 }, { charger: { available: false } },
      { current_power_w: null }, { control_feedback: { readings_fresh: false } }, { power_updated_at_ms: now + 6000 }]) {
      const report = chargerSummary({ ...row, ...extra, commanded_known: false }, 'PRIVATE', now);
      assert.match(report, /No fresh charging measurement/);
      assert.doesNotMatch(report, /Measured|FTW command 0 W|PRIVATE/);
    }
  });
});
