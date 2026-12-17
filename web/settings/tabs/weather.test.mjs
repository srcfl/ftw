import { readFileSync } from "node:fs";
import assert from "node:assert/strict";
import { describe, it } from "node:test";

const source = readFileSync(new URL("./weather.js", import.meta.url), "utf8");

globalThis.window = {};
await import("./weather.js");
const tab = globalThis.window.FTWSettings.tabs.weather;
const { arraysSummary } = tab._pure;

function stubCtx(weather) {
  return {
    config: { weather: weather || {} },
    field: (label, path) => "[field:" + path + "]",
    selectField: (label, path) => "[select:" + path + "]",
    help: () => "[?]",
    escHtml: (s) => String(s == null ? "" : s),
  };
}

describe("weather PV array nameplate", () => {
  it("binds Rated (W) to rated_w, not kwp", () => {
    assert.match(source, /Rated \(W\)/);
    assert.match(source, /data-field="rated_w"/);
    assert.match(source, /placeholder="12960"/);
    assert.doesNotMatch(source, /data-field="kwp"/);
    assert.match(source, /rated_w: 0/);
    assert.doesNotMatch(source, /kwp: 0/);
  });

  it("writes each array field back to the config", () => {
    const host = {};
    const saved = globalThis.document;
    globalThis.document = { getElementById: (id) => id === "pv-arrays-list" ? host : null };
    const ctx = stubCtx({ pv_arrays: [{ name: "south", kwp: 6, tilt_deg: 35, azimuth_deg: 180 }] });
    ctx.bodyEl = { querySelectorAll: () => [] };
    try {
      tab.after(ctx);
      const edit = (field, value) => host.oninput({ target: { value, dataset: { pvArr: "0", field } } });
      edit("name", "east roof");
      edit("rated_w", "7200");
      edit("tilt_deg", "27");
      edit("azimuth_deg", "90");
      edit("azimuth_deg", "");
      assert.deepEqual(ctx.config.weather.pv_arrays,
        [{ name: "east roof", tilt_deg: 27, azimuth_deg: 90, rated_w: 7200 }]);
      host.onclick({ target: { dataset: { pvArrRemove: "0" } } });
      assert.deepEqual(ctx.config.weather.pv_arrays, []);
    } finally {
      globalThis.document = saved;
    }
  });

  it("converts a leftover kwp into rated_w", () => {
    assert.match(source, /function ratedWattsFromLegacyKwp/);
    assert.match(source, /v >= 1000 \? v : v \* 1000/);
    assert.match(source, /function migrateArrayRatedW/);
    assert.match(source, /delete a\.kwp/);
  });
});

describe("weather household path", () => {
  it("summarizes measured solar vs existing arrays", () => {
    assert.equal(
      arraysSummary(0),
      "The solar production pattern is learned from measured solar.",
    );
    assert.equal(arraysSummary(1), "1 array set in config");
    assert.equal(arraysSummary(3), "3 arrays set in config");
  });

  it("keeps the map and keeps Add + orientation off the normal path", () => {
    const html = tab.render(stubCtx());
    const detailsAt = html.indexOf("<details");
    assert.ok(detailsAt > 0);
    const normal = html.slice(0, detailsAt);
    const rest = html.slice(detailsAt);
    assert.ok(normal.includes('id="weather-map"'));
    assert.ok(normal.includes("[field:weather.pv_rated_w]"));
    assert.ok(normal.includes("The solar production pattern is learned from measured solar."));
    assert.doesNotMatch(normal, /pv-array-add/);
    assert.doesNotMatch(normal, /\+ Add array/);
    assert.doesNotMatch(normal, /orientation/i);
    assert.match(rest, /<details class="engine-details"/);
    assert.doesNotMatch(html, /<details[^>]*\sopen\b/);
    assert.ok(rest.includes('id="pv-array-add"'));
    assert.ok(rest.includes("+ Add array"));
  });

  it("shows a read-only count when arrays already exist", () => {
    const html = tab.render(stubCtx({
      pv_arrays: [
        { name: "south", rated_w: 4000, tilt_deg: 35, azimuth_deg: 180 },
        { name: "east", rated_w: 2000, tilt_deg: 35, azimuth_deg: 90 },
      ],
    }));
    const normal = html.slice(0, html.indexOf("<details"));
    assert.ok(normal.includes("2 arrays set in config"));
    assert.doesNotMatch(normal, /pv-array-add/);
  });

  it("does not write observed peak AC into pv_rated_w", () => {
    assert.doesNotMatch(source, /pv_rated_w\s*=/);
    assert.doesNotMatch(source, /observed.*pv_rated_w|peak.*pv_rated_w/i);
  });
});

describe("data-source coverage under the map", () => {
  it("renders the coverage host and asks the API about the current pin", () => {
    const html = tab.render(stubCtx());
    assert.ok(html.includes('id="data-coverage"'));
    // The panel must ask for the pin being previewed, not only the saved site.
    assert.match(source, /\/api\/data-sources/);
    assert.match(source, /encodeURIComponent\(lat\)/);
    assert.match(source, /encodeURIComponent\(lon\)/);
  });

  it("keeps only the newest response while the marker is dragged", () => {
    // Coordinates change on every drag; a slow early response must not
    // overwrite a fast later one.
    assert.match(source, /var seq = \+\+coverageSeq/);
    assert.match(source, /seq !== coverageSeq/);
  });

  it("never breaks the tab when the endpoint is missing", () => {
    assert.match(source, /coverage is advisory; never break the tab/);
  });
});

// The form shows what Core runs. Without a provider Core fetches no forecast,
// and without a rated power it has none; a form that showed met_no and
// 10000 W instead never saved them when the owner accepted them (#1436).
describe("weather defaults are what Core uses", () => {
  it("shows no provider and no rated power when none is set", () => {
    const defaults = {};
    const ctx = stubCtx({ provider: "", latitude: 55.9, longitude: 13.4 });
    ctx.field = (label, path, type, dflt) => { defaults[path] = dflt; return ""; };
    ctx.selectField = (label, path, options, dflt) => { defaults[path] = dflt; return ""; };
    tab.render(ctx);
    assert.equal(defaults["weather.provider"], "none");
    assert.equal(defaults["weather.pv_rated_w"], "");
  });
});

// The map starts on a pin nobody chose. Saved, it reads as the home's place.
describe("the starting pin is not the home's place", () => {
  function open(config) {
    const inputs = [];
    const buttons = {};
    const ctx = {
      ...stubCtx(),
      config,
      field: (label, path, type, dflt) => { inputs.push(input(path, dflt)); return ""; },
      selectField: (label, path, options, dflt) => { inputs.push(input(path, dflt)); return ""; },
      bodyEl: { querySelectorAll: (selector) => {
        assert.equal(selector, '[data-path^="weather."]');
        return inputs;
      } },
    };
    globalThis.document = { getElementById: (id) => id === "pv-array-add"
      ? { addEventListener: (type, fn) => { buttons.add = fn; } } : null };
    tab.render(ctx);
    tab.after(ctx);
    return { buttons, input: (path) => inputs.find((el) => el.path === path) };
  }
  function input(path, value) {
    const handlers = [];
    return { path, value, addEventListener: (type, fn) => { if (type === "input") handlers.push(fn); },
      edit() { handlers.forEach((fn) => fn()); } };
  }

  it("leaves the config alone when the owner only looks", () => {
    for (const config of [{}, { weather: { provider: "met_no", latitude: 55.9, longitude: 13.4 } }]) {
      const before = JSON.stringify(config);
      open(config);
      assert.equal(JSON.stringify(config), before);
    }
  });

  it("stores the pin the form shows with the owner's first edit", () => {
    for (const path of ["weather.provider", "weather.latitude", "weather.longitude", "weather.pv_rated_w"]) {
      const config = {};
      open(config).input(path).edit();
      assert.deepEqual(config, { weather: { latitude: 59.3293, longitude: 18.0686 } }, path);
    }
  });

  it("keeps a stored place through an edit", () => {
    const config = { weather: { provider: "none", latitude: 55.9, longitude: 13.4 } };
    open(config).input("weather.provider").edit();
    assert.deepEqual(config, { weather: { provider: "none", latitude: 55.9, longitude: 13.4 } });
  });

  it("adds the first array to a config without weather", () => {
    const config = {};
    open(config).buttons.add();
    assert.deepEqual(config.weather, { latitude: 59.3293, longitude: 18.0686,
      pv_arrays: [{ name: "", rated_w: 0, tilt_deg: 35, azimuth_deg: 180 }] });
  });
});
