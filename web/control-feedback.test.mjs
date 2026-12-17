import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {controlRows, controlStatus, controlReceipt, controlNumbers, controlCurve, controlForPlanet,
  controlSummary, withControlMarks, planNowWords} from './control-feedback.js';

const row = extra => ({driver: 'bat', kind: 'battery', mode: 'planner_arbitrage', status: 'following', reason: 'power_observed',
  severity: 'info', evidence: 'measured', readings_fresh: true, sent_w: -2250, requested_w: -2250, actual_w: -2249,
  readback_w: -2250, command_at_ms: 1, observed_at_ms: 2, site_confirmation: 'device_response_unconfirmed', ...extra});

// Every reason Core can classify must have words, or the owner sees a code.
test('every reason Core emits has a title and a sentence', () => {
  const go = readFileSync(new URL('../go/internal/api/api_control_feedback.go', import.meta.url), 'utf8');
  const body = go.slice(go.indexOf('func setControlStatus'), go.indexOf('f.Status, f.Severity = status, severity'));
  const reasons = [...body.matchAll(/"([a-z_]+)"/g)].map(m => m[1])
    .filter(r => !['waiting', 'info', 'following', 'limited', 'warning', 'not_following', 'alarm', 'no_contact', 'not_controlled'].includes(r));
  assert.ok(reasons.length > 30, `found only ${reasons.length} reasons`);
  for (const reason of reasons) {
    const words = controlStatus(row({reason, status: 'waiting'}));
    assert.doesNotMatch(words.text, /cannot describe/, reason);
    assert.ok(words.title && words.title !== 'Checking', reason);
  }
});

test('the default view never shows tier numbers or internal codes', () => {
  for (const [status, reason, severity] of [['following', 'power_observed', 'info'], ['waiting', 'waiting_response', 'info'],
    ['limited', 'battery_nearly_full', 'info'], ['not_following', 'power_below_target', 'warning'],
    ['no_contact', 'readings_lost', 'alarm'], ['not_controlled', 'observe_only', 'info']]) {
    const words = controlStatus(row({status, reason, severity, evidence: 'confirmed', confirmed_at_ms: 3, battery_soc: 0.97}));
    const shown = [words.title, words.text, words.proof, words.next].join(' ');
    assert.doesNotMatch(shown, /tier|_|undefined|NaN|null/i, `${reason}: ${shown}`);
  }
});

test('the answer follows Core: following, not following and lost control', () => {
  const following = controlStatus(row({on_plan: true}));
  assert.equal(following.title, 'Following FTW');
  assert.equal(following.text, 'Discharging 2.2 kW as planned.');
  assert.equal(controlStatus(row({on_plan: false})).text, 'Discharging 2.2 kW as FTW asked.');
  assert.equal(controlStatus(row()).text, 'Discharging 2.2 kW as FTW asked.');
  assert.equal(following.tone, 'ok');
  const ignored = controlStatus(row({status: 'not_following', reason: 'no_power_response', severity: 'warning', sent_w: 3000, actual_w: 0}));
  assert.equal(ignored.title, 'Not following');
  assert.equal(ignored.text, 'Asked for 3.0 kW charge, but it delivers no power.');
  assert.match(ignored.next, /has not said why/);
  assert.equal(ignored.tone, 'warning');
  const lost = controlStatus(row({status: 'no_contact', reason: 'readings_lost', severity: 'alarm', evidence: 'accepted'}));
  assert.equal(lost.title, 'Lost control');
  assert.equal(lost.tone, 'alarm');
  assert.equal(controlStatus(row(), false).tone, 'stale');
});

test('expected limits stay calm and explain themselves', () => {
  const taper = controlStatus(row({status: 'limited', reason: 'battery_nearly_full', sent_w: 3000, actual_w: 900, battery_soc: 0.98}));
  assert.equal(taper.title, 'Battery nearly full');
  assert.equal(taper.text, 'Taking 900 W of 3.0 kW at 98%. A battery charges slower when it is nearly full.');
  assert.equal(taper.tone, 'neutral');
  const full = controlStatus(row({status: 'limited', reason: 'battery_full', sent_w: 0, actual_w: 0, battery_soc: 1, charge_resume_soc: 0.99}));
  assert.match(full.text, /paused charging at 100%\. Charging resumes at 99% or lower/);
  const car = controlStatus(row({kind: 'ev', reason: 'vehicle_complete', mode: 'plan'}));
  assert.equal(car.title, 'Car is full');
  const limit = controlStatus(row({kind: 'ev', status: 'limited', reason: 'device_limit', severity: 'warning', device_limit_a: 8, requested_a: 16}));
  assert.equal(limit.text, 'The charger’s own limit is 8 A, below the 16 A FTW asked for.');
  // Field trace, 23 Oct 2026: 15 A ordered, Easee's load balancing allowed 13 A.
  const lb = {kind: 'ev', mode: 'plan', status: 'limited', reason: 'load_balancer_limit', severity: 'info',
    sent_w: 10350, actual_w: 8850, requested_a: 15, offered_a: 15, device_limit_a: 16, limit_a: 13, limited_by: 'load_balancer'};
  const balanced = controlStatus(row({...lb, make: 'Easee'}));
  assert.equal(balanced.title, 'Limited by the charger’s load balancing');
  assert.equal(balanced.text, 'Easee limits the charger to 13 A (its load balancing). FTW asked for 15 A; the car takes 8.8 kW.');
  assert.equal(balanced.next, 'If this happens often, compare the charger’s load balancing settings with FTW’s main fuse setting.');
  assert.equal(balanced.tone, 'neutral');
  assert.equal(controlStatus(row(lb)).text, 'The charger’s load balancing limits it to 13 A. FTW asked for 15 A; the car takes 8.8 kW.');
  assert.deepEqual(controlNumbers(row(lb)).filter(([label]) => /current|offer|limit|allows/i.test(label)), [
    ['Requested current', '15 A'], ['Reported current setting', '15 A'], ['Charger limit', '16 A'], ['Load balancing allows', '13 A']]);
  // A lower current with no cause shown says what the charger does, no more.
  const unexplained = {...lb, reason: 'offered_current_lower', severity: 'warning', limited_by: undefined};
  assert.equal(controlStatus(row(unexplained)).text, 'The charger lets the car take 13 A, below the 15 A FTW asked for.');
  assert.deepEqual(controlNumbers(row(unexplained)).at(-1), ['Charger lets the car take', '13 A']);
  // A charger holding a lower order than FTW sent.
  const lower = controlStatus(row({kind: 'ev', status: 'limited', reason: 'offered_current_lower', severity: 'warning', offered_a: 12, requested_a: 15}));
  assert.equal(lower.text, 'The charger offers 12 A, below the 15 A FTW asked for.');
  // A lower held order is said first, even when the driver reports less.
  const both = controlStatus(row({kind: 'ev', status: 'limited', reason: 'offered_current_lower', severity: 'warning', offered_a: 12, limit_a: 10, requested_a: 15}));
  assert.equal(both.text, 'The charger offers 12 A, below the 15 A FTW asked for.');
  const onePhase = controlStatus(row({kind: 'ev', mode: 'plan', status: 'limited', reason: 'one_phase', severity: 'info',
    sent_w: 3680, actual_w: 3650, charging_phase: 'L1', charging_phase_max_w: 3680}));
  assert.equal(onePhase.title, 'Charging on one phase');
  assert.equal(onePhase.text, 'The car charges on L1 only, at most 3.7 kW. FTW plans with what it takes.');
  assert.equal(onePhase.next, '');
  assert.equal(onePhase.tone, 'neutral');
});

test('the receipt walks from sent to confirmed without inventing proof', () => {
  const confirmed = controlReceipt(row({evidence: 'confirmed', confirmed_at_ms: 3, site_confirmation: 'confirmed', site_evidence: {device_change_w: -836}}));
  assert.deepEqual(confirmed.map(s => [s.step, s.state]), [['Sent', 'done'], ['Accepted', 'done'], ['Measured', 'done'], ['Confirmed', 'done']]);
  assert.match(confirmed[3].value, /grid meter matched a 836 W change/);
  const limited = controlReceipt(row({requested_w: -5000, mode: 'manual'}));
  assert.deepEqual(limited[0], {step: 'Asked', value: '5.0 kW discharge · manual', state: 'done'});
  const accepted = controlReceipt(row({evidence: 'accepted', status: 'waiting', reason: 'waiting_response'}));
  assert.deepEqual(accepted.map(s => s.state), ['done', 'done', 'wait', 'wait']);
  const stale = controlReceipt(row({evidence: 'accepted', readings_fresh: false, actual_w: null}));
  assert.equal(stale[2].state, 'fail');
  const failed = controlReceipt(row({evidence: 'none', reason: 'command_failed', status: 'no_contact'}));
  assert.equal(failed[1].state, 'fail');
  const noMeter = controlReceipt(row({site_confirmation: 'independent_source_unknown'}));
  assert.deepEqual([noMeter[3].value, noMeter[3].state], ['The grid meter is not a separate sensor', 'none']);
  assert.ok(controlReceipt(row(), false).slice(2).every(s => s.value === 'Not current'));
});

test('numbers use words instead of signs and never invent zeros', () => {
  const values = Object.fromEntries(controlNumbers(row({site_evidence: {grid_before_w: -5663, grid_after_w: -6471,
    device_change_w: -836, grid_change_w: -808, other_change_w: -28, unexplained_change_w: 56, samples: 4, window_s: 15,
    unmeasured_flows: ['easee:ev'], max_skew_ms: 0}})));
  assert.equal(values['Grid before'], '5.7 kW export');
  assert.equal(values['Device change'], '836 W toward discharge');
  assert.equal(values['Grid change'], '808 W toward export');
  assert.equal(values['Unexplained change'], '56 W more drawn');
  assert.doesNotMatch(Object.values(values).join(' '), /[−-]\d|\+\d/);
  assert.equal(values['Left in the background'], 'easee (car charger)');
  const missing = Object.fromEntries(controlNumbers(row({site_evidence: {samples: 0}})));
  assert.equal(missing['Grid before'], undefined);
  assert.equal(missing['Largest time gap'], undefined);
  assert.deepEqual(controlNumbers(row(), false), []);
});

test('curve evidence expires with status and rejects invalid samples', () => {
  const trace = [0, 5000, 10000].map(at_ms => ({at_ms, device_change_w: -800, adjusted_site_change_w: -780}));
  assert.ok(controlCurve(row({site_evidence: {trace}})));
  assert.equal(controlCurve(row({site_evidence: {trace}}), false), null);
  assert.equal(controlCurve(row({site_evidence: {trace: trace.slice(0, 2)}})), null);
  assert.equal(controlCurve(row({site_evidence: {trace: [trace[0], trace[0], trace[1]]}})), null);
});

test('marks appear only when Core asks for attention', () => {
  const planets = [{name: 'bat', role: 'battery'}, {name: 'car', role: 'ev'}];
  const calm = withControlMarks(planets, [row(), row({driver: 'car', kind: 'ev', status: 'waiting', reason: 'not_connected'})]);
  assert.ok(calm.every(p => !p.controlMark));
  const marked = withControlMarks(planets, [row({status: 'not_following', reason: 'setpoint_changed', severity: 'warning'}),
    row({driver: 'car', kind: 'device', status: 'not_following', reason: 'device_fault', severity: 'alarm'})]);
  assert.deepEqual(marked.find(p => p.name === 'bat').controlMark, {tone: 'warning', label: 'Not following'});
  assert.deepEqual(marked.find(p => p.name === 'car').controlMark, {tone: 'alarm', label: 'Device fault'});
  assert.ok(withControlMarks(planets, [row({severity: 'alarm', status: 'no_contact', reason: 'readings_lost'})], false).every(p => !p.controlMark));
});

test('a silent device keeps its bubble without old watts', () => {
  const planets = withControlMarks([{name: 'a', role: 'battery', kw: 1}], [row({driver: 'a'}),
    row({driver: 'b', status: 'no_contact', reason: 'readings_lost', severity: 'alarm', readings_fresh: false, actual_w: null})]);
  const silent = planets.find(p => p.name === 'b');
  assert.equal(silent.placeholder, true);
  assert.equal(silent.kw, 0);
  assert.equal(silent.controlMark.tone, 'alarm');
  assert.equal(planets.find(p => p.name === 'a').kw, 1);
  const monitored = withControlMarks([{name: 'm', role: 'battery', kw: 2}], [row({driver: 'm', status: 'not_controlled', reason: 'observe_only', readings_fresh: false})]);
  assert.equal(monitored[0].kw, 2);
  assert.notEqual(monitored[0].clickable, true);
});

test('a sheet gets its device rows and combined bubbles keep every device', () => {
  const rows = [row(), row({driver: 'two'}), row({driver: 'car', kind: 'ev'}), row({driver: 'two', kind: 'device', reason: 'device_fault'})];
  assert.deepEqual(controlForPlanet(rows, {role: 'battery', name: 'two'}).map(r => r.kind), ['battery', 'device']);
  assert.equal(controlForPlanet(rows, {role: 'battery', id: 'agg-battery', name: '2×'}).length, 3);
  assert.equal(controlRows([{driver: 'x'}, null, row()]).length, 1);
});

test('the summary answers the question for the whole site', () => {
  assert.deepEqual(controlSummary([row()]), {title: 'Yes, FTW is in control', tone: 'ok'});
  assert.equal(controlSummary([row(), row({severity: 'warning'})]).title, '1 device needs a look');
  assert.equal(controlSummary([row({severity: 'alarm'}), row({severity: 'alarm'})]).title, '2 devices need attention now');
  assert.equal(controlSummary([row({status: 'not_controlled', reason: 'observe_only'})]).tone, 'neutral');
  assert.equal(controlSummary([row()], false).tone, 'stale');
});


test('limited positive EV offer does not explain prolonged zero delivery', () => {
 const missing=controlStatus(row({kind:'ev',status:'not_following',reason:'no_power_response',severity:'warning',requested_w:10350,sent_w:6900,actual_w:0,requested_a:15,offered_a:10,device_reason:'limited by dynamic charger current'}));
 assert.equal(missing.title,'Not following');
 assert.match(missing.text,/6.9 kW charge.*no power/);
 const capped=controlStatus(row({kind:'ev',status:'limited',reason:'fuse_limit',sent_w:6900,actual_w:6800}));
 assert.equal(capped.title,'Limited by the main fuse');
 assert.match(capped.text,/protect the main fuse/);
 const hour=controlStatus(row({kind:'ev',status:'limited',reason:'import_limit',sent_w:4140,actual_w:4100}));
 assert.equal(hour.title,'Limited by the hourly import limit');
 assert.match(hour.text,/this hour’s grid import/);
 assert.doesNotMatch(hour.text,/fuse/);
});

test('vehicle-side stop is explained without asserting full SoC or a met goal', () => {
 const s=controlStatus(row({kind:'ev',status:'waiting',reason:'vehicle_declined',severity:'info',actual_w:0,requested_w:10350}));
 assert.match(s.title,/Car stopped charging/);
 assert.match(s.text,/finished or paused/);
 assert.match(s.text,/does not confirm/);
 assert.match(s.next,/charge limit and schedule/);
 assert.equal(s.tone,'neutral');
 assert.doesNotMatch(s.text,/car is full|reached its own charge limit/);
});

test('Core’s own stop for a car that stopped asking keeps its own words', () => {
 const s=controlStatus(row({kind:'ev',status:'following',reason:'vehicle_not_requesting',severity:'info',actual_w:0,sent_w:0}));
 assert.equal(s.title,'Car not taking power');
 assert.match(s.text,/not asking for power/);
 assert.equal(s.next,'');
});

test('a confirmed lower pilot is an explained restriction with separate current values', () => {
  const r = row({kind:'ev',status:'limited',reason:'charger_pilot_limit',severity:'info',
    requested_a:15,offered_a:15,dynamic_limit_a:15,pilot_a:13,actual_w:8850,sent_w:10350});
  const words=controlStatus(r);
  assert.match(words.title,/Limited by the charger/);
  assert.match(words.text,/signals 13 A/);
  assert.match(words.text,/internal limiting cause is unknown/);
  const numbers=controlNumbers(r);
  assert.ok(numbers.some(([label,value])=>label==='Actual pilot current'&&value==='13 A'));
  assert.ok(numbers.some(([label,value])=>label==='Dynamic current setting'&&value==='15 A'));
  assert.ok(!numbers.some(([label])=>label==='Charger offer'));
});

test('the plan and what happens now, in words', () => {
  const morning = {status: 'off_plan', why: 'less_solar', battery_w: -1231, planned_battery_w: 2595, pv_w: -1392, planned_pv_w: -3814, load_w: 1230, planned_load_w: 1219, ev_w: 0, planned_ev_w: 0};
  assert.deepEqual(planNowWords(morning), {
    now: 'Discharging 1.2 kW',
    plan: 'The plan said: charge 2.6 kW',
    why: 'The sun gives 1.4 kW; the forecast said 3.8 kW.',
    then: 'The battery covers the home, so you buy less.',
  });
  assert.equal(planNowWords({...morning, status: 'as_planned'}), null);
  assert.equal(planNowWords(null), null);
  assert.equal(planNowWords({...morning, battery_w: 800}).then, 'The battery charges with what is left over.');
  assert.equal(planNowWords({...morning, battery_w: 20}).now, 'Idle');
  assert.equal(planNowWords({...morning, battery_w: 20}).then, 'Nothing is left over to charge with.');
  assert.equal(planNowWords({...morning, planned_battery_w: 0}).plan, 'The plan said: rest');
  assert.equal(planNowWords({...morning, why: 'more_home', load_w: 2500, planned_load_w: 1000}).why, 'The home uses 2.5 kW; the forecast said 1.0 kW.');
  assert.equal(planNowWords({...morning, why: 'more_car', ev_w: 3000}).why, 'The car takes 3.0 kW; the plan said 0 W.');
  assert.equal(planNowWords({...morning, why: 'manual'}).why, 'You are holding the battery by hand.');
  assert.equal(planNowWords({...morning, why: 'manual'}).then, '');
  assert.equal(planNowWords({...morning, why: 'device', device_reason: 'fuse_limit'}).why, 'Limited by the main fuse.');
  assert.equal(planNowWords({...morning, why: 'other'}).why, 'FTW follows what the home and the sun do now, not the forecast.');
  assert.equal(planNowWords({...morning, planned_battery_w: -3000, battery_w: -1000, why: 'less_home'}).then, 'The battery gives only what the home needs.');
});

// Field report, 12 Nov 2026 (srcfl/ftw#1948): FTW asked for 12 A, Easee's
// load balancing allowed 0 A on all three phases, the car did not start.
test('a start held by load balancing waits calmly, then names the cause', () => {
  const hold = {kind: 'ev', mode: 'plan', status: 'waiting', reason: 'load_balancer_wait', severity: 'info', make: 'Easee',
    sent_w: 8280, actual_w: 0, requested_a: 12, offered_a: 12, pilot_a: 0, limit_a: 0, limited_by: 'load_balancer',
    device_reason: 'limited by dynamic charger current'};
  const wait = controlStatus(row(hold));
  assert.equal(wait.title, 'Waiting for load balancing');
  assert.equal(wait.text, 'Easee’s load balancing allows 0 A, too little for the car to start. FTW asked for 12 A.');
  assert.equal(wait.next, 'It raises the current slowly once the home uses less, which can take up to 15 minutes. FTW reports a problem if the car has not started by then.');
  assert.equal(wait.tone, 'neutral');
  assert.equal(controlStatus(row({...hold, make: undefined})).text.split(',')[0], 'The charger’s load balancing allows 0 A');
  assert.deepEqual(controlNumbers(row(hold)).filter(([label]) => /current|allows/i.test(label)), [
    ['Requested current', '12 A'], ['Actual pilot current', '0 A'], ['Reported current setting', '12 A'], ['Load balancing allows', '0 A']]);
  // The words name Core's own wait.
  const go = readFileSync(new URL('../go/internal/loadpoint/load_balancer.go', import.meta.url), 'utf8');
  assert.match(go, /LoadBalancerRaiseWait = 15 \* time\.Minute/);
  assert.match(go, /MinStartCurrentA = 6\.0/);
  // Past the wait Core reports no power; the step names the load balancing.
  const failed = {...hold, status: 'not_following', reason: 'no_power_response', severity: 'warning'};
  const stuck = controlStatus(row(failed));
  assert.equal(stuck.title, 'Not following');
  assert.equal(stuck.tone, 'warning');
  assert.equal(stuck.next, 'Easee’s load balancing still allows only 0 A. Compare its settings with FTW’s main fuse setting.');
  // Without that evidence the step stays as it was.
  for (const other of [{limited_by: undefined}, {limit_a: 6}, {pilot_a: 6}, {offered_a: 10}, {limit_a: null}]) {
    assert.equal(controlStatus(row({...failed, ...other})).next, 'The charger reports: limited by dynamic charger current.', JSON.stringify(other));
  }
});

test('EV shortfalls show the reported reason without changing the verdict', () => {
  for (const reason of ['no_power_response', 'power_below_target', 'offered_current_lower', 'device_limit']) {
    const ev = row({kind: 'ev', reason, status: 'not_following', severity: 'warning', sent_w: 3680,
      actual_w: reason === 'no_power_response' ? 0 : 1400, requested_a: 16, offered_a: 6, device_limit_a: 6,
      device_reason: '  current limited by equalizer  '});
    const before = controlStatus({...ev, device_reason: undefined});
    const shown = controlStatus(ev);
    const advice = {
      device_limit: ' Raise the limit in the charger’s app if you want faster charging.',
      offered_current_lower: ' Check the charger’s load balancing and limits.',
    };
    assert.equal(shown.next, 'The charger reports: current limited by equalizer.' + (advice[reason] || ''));
    for (const key of ['title', 'text', 'tone', 'proof']) assert.equal(shown[key], before[key], `${reason}: ${key}`);
    assert.doesNotMatch(Object.values(shown).join(' '), /has not said why/);
    assert.equal(controlStatus(ev, false).title, 'Status not current');
    assert.doesNotMatch(controlStatus({...ev, readings_fresh: false}).next, /equalizer/);
    for (const missing of [undefined, null, '', '   ', 29]) {
      assert.equal(controlStatus({...ev, device_reason: missing}).next, before.next);
    }
  }
});

test('a charger reason does not explain excess power or replace a known fault', () => {
  for (const reason of ['power_above_target', 'power_wrong_direction', 'power_while_idle', 'command_failed', 'load_balancer_limit']) {
    const ev = row({kind: 'ev', reason});
    assert.deepEqual(controlStatus({...ev, device_reason: 'limited by schedule'}), controlStatus(ev));
  }
});

test('EV warnings show fresh pilot evidence with the measured charging power', () => {
  const ev = row({kind: 'ev', status: 'not_following', severity: 'warning',
    requested_a: 15, sent_w: 10350, pilot_a: 11, actual_w: 7489, reason: 'power_below_target'});
  assert.equal(controlStatus(ev).text,
    'FTW asked for 15 A and the charger signalled 11 A to the car. Measured charging: 7.5 kW.');
  const stopped = {...ev, pilot_a: 12, actual_w: 0, reason: 'no_power_response'};
  assert.equal(controlStatus(stopped).text,
    'FTW asked for 15 A and the charger signalled 12 A to the car. Measured charging: 0 W.');
  assert.equal(controlStatus(stopped).tone, 'warning');
  assert.doesNotMatch(controlStatus({...stopped, readings_fresh: false}).text, /signalled/);
  assert.doesNotMatch(controlStatus({...stopped, pilot_a: null}).text, /signalled/);
});

test('stale pilot calls for current evidence without attributing the limit', () => {
  const status = controlStatus(row({kind:'ev',status:'waiting',reason:'charger_pilot_stale',
    severity:'info',sent_w:8970,actual_w:5440}));
  assert.equal(status.title, 'Waiting for current pilot data');
  assert.match(status.text, /Waiting for a fresh pilot reading/);
});

test('off the grid: one reason, the chargers at 0 W, and a forced charge named', () => {
  const battery = controlStatus(row({status: 'not_controlled', reason: 'off_grid', severity: 'info'}));
  assert.equal(battery.title, 'Off the grid');
  assert.match(battery.text, /sends the battery nothing until the grid is back/);
  const charger = controlStatus(row({kind: 'ev', status: 'not_controlled', reason: 'off_grid', severity: 'info', sent_w: 0, actual_w: 0}));
  assert.match(charger.text, /holds the charger at 0 W/);
  const forced = controlStatus(row({kind: 'ev', status: 'following', reason: 'off_grid_forced', severity: 'info', sent_w: 6900, actual_w: 6900}));
  assert.equal(forced.title, 'Charging off the grid');
  assert.match(forced.text, /^Charging 6\.9 kW off the grid on your request\./);
  const src = readFileSync(new URL('./control-feedback.js', import.meta.url), 'utf8');
  assert.equal(src.match(/case 'off_grid':/g).length, 1, 'one sentence for off_grid');
});

test('no order below 6 A a phase says why the car gets nothing', () => {
 const below=controlStatus(row({kind:'ev',status:'limited',reason:'below_phase_minimum',severity:'warning',sent_w:0,actual_w:0}));
 assert.equal(below.title,'Below 6 A a phase');
 assert.match(below.text,/6 A on each phase/);
 assert.match(below.next,/phase mode/);
 assert.doesNotMatch(below.text,/cannot describe/);
});

test('a charger that balances its own load reads as following, and waits calmly', () => {
  const run = {kind: 'ev', mode: 'manual', status: 'following', reason: 'own_load_balancing', severity: 'info',
    sent_w: 11520, actual_w: 5500, requested_a: 16.7, offered_a: 16};
  const now = controlStatus(row(run));
  assert.equal(now.title, 'Charging at its own current');
  assert.equal(now.text, 'Charging 5.5 kW. The charger balances its own load and sets its own current, up to 11.5 kW.');
  const wait = controlStatus(row({...run, status: 'waiting', reason: 'own_load_balancing_wait', actual_w: 0}));
  assert.equal(wait.title, 'Waiting for the charger');
  assert.match(wait.text, /starts when the home leaves it enough current/);
  assert.equal(wait.next, 'FTW reports a problem if the car has not started within 15 minutes.');
  assert.equal(wait.tone, 'neutral');
});
