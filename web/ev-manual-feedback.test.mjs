import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const source = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
const manual = source.slice(
  source.indexOf('function buildManualChargeSection'),
  source.indexOf('function sliderHeader'),
);
const statusText = source.slice(
  source.indexOf('function manualStatusText'),
  source.indexOf('function renderEvPlanStatus'),
);

// After Charge now the operator must always know what is happening (#1002).
// Field report 2026-09-05: the tab said "Charging at 16 A" a tenth of a
// second after the click, the Easee cloud takes 5–15 s to act, nothing on
// screen moved, and the operator removed the charger to charge by hand.

test('the status line follows the charger through every state', () => {
  for (const state of ['sent', 'accepted', 'charging', 'not_drawing', 'stalled', 'limited', 'unavailable', 'pausing', 'paused']) {
    assert.match(statusText, new RegExp(`case "${state}":`));
  }
  assert.match(statusText, /Waiting for the charger/);
  assert.match(statusText, /Waiting for the car to start drawing/);
  assert.match(statusText, /but the car is not drawing/);
  assert.match(statusText, /The charger has not acted on/);
  assert.match(statusText, /Site power limits cap this charge/);
  // The charger's own words are part of the sentence.
  assert.match(statusText, /Charger reports: " \+ m\.charger_reason/);
  // Elapsed time comes from the box's since_ms, not from click time.
  assert.match(statusText, /m\.since_ms/);
});

// srcfl/ftw#1948: the charger held 12 A while its load balancing allowed
// 0 A. The line names the load balancing instead of blaming the car.
test('a start held by load balancing names it, then reports the failure', () => {
  const fn = new Function('formatW', 'evFmtElapsed', 'evIsPaused', statusText + '; return manualStatusText;')(
    w => `${(w / 1000).toFixed(1)} kW`, () => '3 min', () => false);
  const lp = {manual_active: true, manual: {active: true, state: 'accepted', requested_a: 12, commanded_a: 12, since_ms: 1,
    load_balancer_a: 0, charger_reason: 'limited by dynamic charger current'}};
  assert.equal(fn(lp), 'The charger holds 12 A, but its load balancing allows 0 A, too little for the car to start (3 min). ' +
    'It raises the current slowly once the home uses less, which can take up to 15 minutes. ' +
    'Continues until the car stops drawing, you return to the plan, or unplug.');
  const failed = {...lp, manual: {...lp.manual, state: 'not_drawing'}};
  assert.equal(fn(failed), 'The charger’s load balancing still allows only 0 A, so the car has not started (3 min). ' +
    'Compare its settings with FTW’s main fuse setting.');
  // Without that report the words stay as they were.
  const plain = {...failed, manual: {...failed.manual, load_balancer_a: undefined}};
  assert.match(fn(plain), /^Charger offers 12 A but the car is not drawing \(3 min\)\. Charger reports:/);
  assert.match(fn({...lp, manual: {...lp.manual, load_balancer_a: null}}), /^Charger reports a 12 A limit\./);
});

test('the manual controls follow every poll', () => {
  assert.match(manual, /return \{ el: box, update: update \};/);
  assert.match(source, /manual\.update\(nextLp, d\);/);
  assert.match(source, /evControlsEl\.update\(matched, d\);/);
});

test("a refused Start reads as a failure with the server's reason", () => {
  assert.match(manual, /if \(r\.ok\) return r;/);
  assert.match(manual, /\.then\(failOn\)/);
  assert.match(manual, /"Request not confirmed: " \+ \(\(e && e\.message\) \|\| "try again"\)/);
  assert.doesNotMatch(manual, /"Charging at " \+ a \+ " A until the car is full/);
});

test('the plan strip uses the same sentence while a manual charge runs', () => {
  const strip = source.slice(
    source.indexOf('function renderEvPlanStatus'),
    source.indexOf('// EV modal sub-elements held across refreshes'),
  );
  assert.match(strip, /manualStatusText\(lp, d\)/);
});

const describeManual = new Function('formatW', 'evFmtElapsed', statusText + '; return manualStatusText;')(
  w => `${w} W`, ms => `${Math.floor(ms / 1000)} s`,
);
const lp = { manual_active: true, current_power_w: 0, manual: { active: true, requested_a: 16, commanded_a: 16 } };
test('an accepted limit at zero watts never claims that the car is charging', () => {
  const words = describeManual({ ...lp, manual: { ...lp.manual, state: 'accepted' } });
  assert.match(words, /Charger reports a 16 A limit/);
  assert.match(words, /Waiting for the car/);
  assert.doesNotMatch(words, /Charging at/);
});
test('a stale report overrides previously positive charging power', () => {
  const words = describeManual({ ...lp, current_power_w: 11000, manual: { ...lp.manual, state: 'unavailable' } });
  assert.match(words, /out of date/);
  assert.doesNotMatch(words, /Charging at/);
});
test('charging reported without a power reading stays explicit', () => {
  const words = describeManual({ ...lp, manual: { ...lp.manual, state: 'charging' } });
  assert.match(words, /Waiting for a power reading/);
  assert.doesNotMatch(words, /Charging at 0/);
});
test('an estimated release target remains visible while waiting', () => {
  const words = describeManual({ ...lp, manual_release_soc: 0.8, manual: { ...lp.manual, state: 'sent' } });
  assert.match(words, /estimated 80 % target/);
  assert.doesNotMatch(words, /Charging at/);
});


test('pause status waits for the charger before claiming it stopped', () => {
  const waiting = describeManual({ ...lp, manual: { ...lp.manual, state: 'pausing', requested_a: 0, requested_w: 0 }, current_power_w: 11000 });
  assert.match(waiting, /Waiting for the charger to stop/);
  assert.doesNotMatch(waiting, /Paused by you/);
  const paused = describeManual({ ...lp, manual: { ...lp.manual, state: 'paused', requested_a: 0, requested_w: 0 } });
  assert.match(paused, /Paused by you/);
  assert.match(paused, /until you resume the plan/);
});


test('a hold below 6 A a phase says it gets no order', () => {
  const words = describeManual({ ...lp, manual: { ...lp.manual, state: 'limited', limit_reason: 'below_phase_minimum', commanded_a: 0 } });
  assert.match(words, /Not charging/);
  assert.match(words, /6 A on each phase/);
  assert.doesNotMatch(words, /Site power limits/);
});


test('a charger limit does not blame the main fuse', () => {
  const words = describeManual({ ...lp, manual: { ...lp.manual, state: 'limited', limit_reason: 'charger_limit', commanded_a: 10 } });
  assert.match(words, /The charger limits this request to 10 A/);
  assert.doesNotMatch(words, /Main fuse/);
});


test('an unconfirmed charger or connection asks for a choice without claiming a stop', () => {
  const words = describeManual({ manual_restore_unconfirmed: true, manual_active: false });
  assert.match(words, /Confirm how to continue charging/);
  assert.match(words, /could not confirm the charger or connection/);
  assert.doesNotMatch(words, /after restart|[Pp]aused|stopped/);
  assert.match(manual, /Pause charging to request a stop/);
  assert.doesNotMatch(words, /Paused by you/);
});
test('a lower requested current keeps actual old power visible until it arrives', () => {
  const words = describeManual({ ...lp, current_power_w: 11000, manual: { ...lp.manual, state: 'sent', requested_a: 6 } });
  assert.match(words, /confirm the new limit/);
  assert.match(words, /Still charging at 11000 W/);
});


test('failed hold persistence stays visible until the box reports recovery', () => {
  const strip = source.slice(source.indexOf('function renderEvPlanStatus'), source.indexOf('// Keep controls mounted while polling'));
  const render = new Function('document', 'manualStatusText', strip + '; return renderEvPlanStatus;')(
    { createElement: () => ({ style: {} }) }, describeManual,
  );
  const paused = { ...lp, plugged_in: true, manual_save_error: true, manual: { ...lp.manual, state: 'paused', requested_a: 0, requested_w: 0 } };
  assert.match(render(paused).textContent, /Paused by you/);
  assert.match(render(paused).textContent, /This choice is active now, but could not be saved for restart. FTW is retrying/);
  assert.doesNotMatch(render({ ...paused, manual_save_error: false }).textContent, /could not be saved/);
  // Returning to the plan also changes the persisted choice: a failed clear
  // must remain visible even though there is no active hold anymore.
  assert.match(render({ ...paused, manual_active: false }).textContent, /could not be saved for restart/);
});


test('pending manual save is distinct from an actual write failure', () => {
  const strip = source.slice(source.indexOf('function renderEvPlanStatus'), source.indexOf('// Keep controls mounted while polling'));
  const render = new Function('document', 'manualStatusText', strip + '; return renderEvPlanStatus;')(
    { createElement: () => ({ style: {} }) }, describeManual,
  );
  const paused = { ...lp, plugged_in: true, manual_save_pending: true,
    manual: { ...lp.manual, state: 'paused', requested_a: 0, requested_w: 0 } };
  assert.match(render(paused).textContent, /Saving it for restart/);
  assert.doesNotMatch(render(paused).textContent, /could not be saved/);
  assert.doesNotMatch(render({ ...paused, manual_save_pending: false }).textContent, /Saving it/);
  assert.match(render({ ...paused, manual_save_error: true }).textContent, /could not be saved/);
});


test('ten amp positive clamp remains distinct from zero delivery with reason 78', () => {
 const manual = {active:true,state:'not_drawing',requested_a:15,commanded_a:10,limit_reason:'fuse_limit',charger_reason:'limited by dynamic charger current'};
 const words = describeManual({manual_active:true,current_power_w:0,manual});
 assert.match(words,/Charger offers 10 A but the car is not drawing/);
 assert.match(words,/limited by dynamic charger current/);
 assert.doesNotMatch(words,/Main fuse|charging resumes on its own/);
 const limited=describeManual({manual_active:true,current_power_w:0,manual:{...manual,state:'limited'}});
 assert.match(limited,/Site power limits cap this charge at 10 A/);
});

test('start/stop names the missing step separately from the site limit', () => {
  const words = reason => describeManual({ ...lp, fixed_charge: { required_w: 11040 },
    manual: { ...lp.manual, state: 'limited', limit_reason: reason, requested_w: 11520, commanded_a: 0 } });
  assert.match(words('charger_limit'), /at least 11040 W/);
  assert.match(words('fuse_limit'), /site power limit.*11520 W/);
  assert.match(words('import_limit'), /import limit.*11520 W/);
  assert.match(words('site_meter_stale'), /stale/);
});

// A start/stop charger that balances its own load has the whole step as its
// order and sets its own current, so the line never calls that a shortfall.
test('a charger that balances its own load says it sets its own current', () => {
  const fn = new Function('formatW', 'evFmtElapsed', 'evIsPaused', statusText + '; return manualStatusText;')(
    w => `${(w / 1000).toFixed(1)} kW`, () => '3 min', () => false);
  const lp = {manual_active: true, current_power_w: 5500,
    fixed_charge: {amps: 16, phases: 3, required_w: 11040, step_w: 11520, own_load_balancing: true, start_w: 4140},
    manual: {active: true, state: 'charging', requested_a: 16, requested_w: 11520, commanded_a: 16, since_ms: 1}};
  assert.match(fn(lp), /^Charging at 5\.5 kW — the charger sets its own current, up to 16 A\./);
  lp.current_power_w = 0;
  lp.manual.state = 'accepted';
  assert.match(fn(lp), /^The charger may run, up to 16 A\. It starts by itself when the home leaves it enough current \(3 min\)\./);
  Object.assign(lp.manual, {state: 'limited', limit_reason: 'fuse_limit'});
  assert.match(fn(lp), /charger’s lowest current, 4140 W/);
  lp.manual.limit_reason = 'import_limit';
  assert.match(fn(lp), /import limit for the full 11520 W step/);
  // Core leaves start_w out while it counts the whole step.
  lp.fixed_charge = {...lp.fixed_charge, start_w: undefined};
  lp.manual.limit_reason = 'fuse_limit';
  assert.match(fn(lp), /site power limit for the full 11520 W step/);
  lp.manual.state = 'charging';
  lp.current_power_w = 5500;
  assert.match(fn(lp), /the charger sets its own current/);
  lp.manual.state = 'limited';
  lp.current_power_w = 0;
  lp.fixed_charge = {...lp.fixed_charge, own_load_balancing: undefined};
  assert.match(fn(lp), /site power limit for the full 11520 W step/);
});

// Self (manual) follows the raw grid meter: the battery covers the car too.
test('the car panel says when Self (manual) lets the battery cover the car', () => {
  const boost = source.slice(source.indexOf('function buildEvBoostView'), source.indexOf('function evIsPaused'));
  assert.match(boost, /Self \(manual\) is on: the home battery also covers the car/);
  assert.match(boost, /statusNow\.mode === "self_consumption" && !coverOn && !solarOnly/);
  assert.match(boost, /solarOnly = !!\(lpNow && lpNow\.surplus_only && !lpNow\.manual_active\)/);
});
