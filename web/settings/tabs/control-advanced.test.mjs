// Settings → Control puts the plain choices first and the control-loop
// tuning under a closed Advanced section. A box with tuned values must not
// have them out of sight: Advanced opens and each one says so.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("./control.js", import.meta.url), "utf8");

function render(config) {
  const sandbox = { window: {} };
  vm.runInNewContext(source, sandbox);
  const types = {};
  const get = (obj, path, dflt) => {
    let node = obj;
    for (const part of path.split(".")) { if (node == null) return dflt; node = node[part]; }
    return node == null ? dflt : node;
  };
  const html = sandbox.window.FTWSettings.tabs.control.render({
    config,
    field: (label, path, type) => { types[path] = type; return "<label>" + label + '</label><input data-path="' + path + '">'; },
    help: () => "",
    escHtml: String,
    getByPath: get,
  });
  return { html, types };
}

const advancedAt = (html) => html.indexOf('<details id="control-advanced"');

test("plain choices come first and the tuning sits in a closed Advanced", () => {
  const { html } = render({ site: { name: "Home", gain: 0.5, slew_rate_w: 3000, grid_tolerance_w: 42 }, fuse: { max_amps: 20 } });
  const at = advancedAt(html);
  assert.ok(at > 0, "Advanced section exists");
  assert.match(html, /<details id="control-advanced"[^>]*>/);
  assert.doesNotMatch(html.match(/<details id="control-advanced"[^>]*>/)[0], /\sopen\b/);
  for (const path of ["site.name", "site.time_zone", "fuse.max_amps"]) {
    assert.ok(html.indexOf('data-path="' + path + '"') < at, path + " is a plain choice");
  }
  for (const path of ["site.gain", "site.slew_rate_w", "site.smoothing_alpha", "site.grid_target_w",
    "site.control_interval_s", "site.watchdog_timeout_s", "site.pv_surplus_absorb_soc_cap"]) {
    assert.ok(html.indexOf('data-path="' + path + '"') > at, path + " is under Advanced");
  }
  assert.ok(html.indexOf('data-checkbox-path="site.troubleshooting_mode"') > at);
  assert.doesNotMatch(html, /Changed from default|changed from default/);
});

test("a tuned value opens Advanced and is marked", () => {
  const { html } = render({ site: { gain: 0.8, slew_rate_w: 500 }, fuse: {} });
  assert.match(html, /<details id="control-advanced"[^>]*\sopen>/);
  assert.match(html, /2 changed from default/);
  const marks = html.match(/>Changed from default</g) || [];
  assert.equal(marks.length, 2);
  assert.match(html, /PI gain\s+<span class="changed-mark">Changed from default<\/span>/);
});

test("troubleshooting mode on counts as changed", () => {
  const { html } = render({ site: { troubleshooting_mode: true }, fuse: {} });
  assert.match(html, /<details id="control-advanced"[^>]*\sopen>/);
});

test("the absorber cap is a percent, stored as a fraction", () => {
  const { html, types } = render({ site: { pv_surplus_absorb_soc_cap: 0.88 }, fuse: {} });
  assert.equal(types["site.pv_surplus_absorb_soc_cap"], "percent");
  assert.doesNotMatch(html, /0–1/);
  assert.match(html, /<details id="control-advanced"[^>]*\sopen>/);
});
