// Words for Core's answer to "Are we in control?". Core owns every verdict:
// status, severity, evidence and reason. This module only picks words, marks
// and receipt rows for them. The app copies this file byte for byte, so it
// stays free of DOM and window access.

const num = value => typeof value === 'number' && Number.isFinite(value);

export function controlRows(value) {
  if (!Array.isArray(value)) return [];
  return value.filter(row => row && typeof row === 'object' && typeof row.driver === 'string' &&
    typeof row.status === 'string' && typeof row.reason === 'string');
}

export function controlPower(watts) {
  if (!num(watts)) return 'unknown';
  const size = Math.abs(watts);
  if (size < 1) return '0 W';
  return size >= 1000 ? `${(size / 1000).toFixed(1)} kW` : `${Math.round(size)} W`;
}

const NOUNS = {battery: 'battery', ev: 'charger', v2x_charger: 'charger', pv: 'solar inverter', device: 'device'};
const noun = row => NOUNS[row.kind] || 'device';
const percent = soc => num(soc) ? `${Math.round(soc * 100)}%` : 'its current level';
const amps = value => num(value) ? `${Math.round(value)} A` : 'the current';
const clock = ms => num(ms) && ms > 0 ? new Date(ms).toLocaleTimeString([], {hour: '2-digit', minute: '2-digit'}) : '';
const capital = text => text.charAt(0).toUpperCase() + text.slice(1);
const balancer = row => row.make ? `${row.make}’s load balancing` : 'The charger’s load balancing';
// Core's LoadBalancerRaiseWait and MinStartCurrentA (go/internal/loadpoint).
const BALANCER_WAIT = '15 minutes', START_A = 6;
// The driver says the charger's load balancing leaves less than a car starts
// on, and neither the pilot nor a lower setting on the charger says otherwise.
const balancerHolds = row => row.limited_by === 'load_balancer' && num(row.limit_a) && row.limit_a < START_A &&
  !(num(row.pilot_a) && row.pilot_a >= START_A) && !(num(row.offered_a) && num(row.requested_a) && row.offered_a + 0.5 < row.requested_a);

// Site convention: positive power is drawn into the site, so a battery or car
// charges and solar is negative.
function doing(row, watts) {
  if (row.kind === 'pv') return 'producing';
  if (!num(watts) || Math.abs(watts) < 100) return 'idle';
  return watts > 0 ? 'charging' : 'discharging';
}

export function controlFlow(row, watts) {
  if (!num(watts)) return 'unknown';
  if (row.kind === 'pv') return `${controlPower(watts)} solar`;
  if (Math.abs(watts) < 100) return row.kind === 'ev' ? 'no charging' : 'idle';
  return `${controlPower(watts)} ${watts > 0 ? 'charge' : 'discharge'}`;
}

function target(row) {
  if (!num(row.sent_w)) return 'the new target';
  return row.kind === 'pv' ? `a ${controlPower(row.sent_w)} cap` : controlFlow(row, row.sent_w);
}

function source(row) {
  if (row.mode === 'manual') return 'as you asked';
  if (row.mode === 'solar') return 'from spare solar';
  // A battery's row says "as planned" only when Core says it is.
  if (row.kind === 'battery') return row.on_plan === true ? 'as planned' : 'as FTW asked';
  if (row.mode === 'plan' || String(row.mode || '').startsWith('planner')) return 'as planned';
  return 'as FTW asked';
}

const STATUS_TITLES = {
  following: 'Following FTW', waiting: 'Waiting', limited: 'Limited', not_following: 'Not following',
  no_contact: 'No contact', not_controlled: 'Not controlled by FTW',
};

// A reason title replaces the status word when the word alone says too little.
const REASON_TITLES = {
  waiting_response: 'Adjusting', no_command: 'No command yet', not_connected: 'No car connected',
  no_plan_budget: 'Waiting for the plan', pv_surplus_pause: 'Waiting for spare solar', wake_kick: 'Starting the charger',
  vehicle_complete: 'Car is full', vehicle_limit_completion: 'Car reached its limit', vehicle_not_requesting: 'Car not taking power',
  vehicle_declined: 'Car stopped charging',
  battery_full: 'Battery full', battery_nearly_full: 'Battery nearly full', battery_nearly_empty: 'Battery nearly empty',
  battery_limit: 'Limited by the battery', learned_limit: 'At its usual limit', device_standby: 'On standby',
  core_limit: 'Limited by FTW', fuse_limit: 'Limited by the main fuse', fuse_cooldown: 'Waiting after a site power limit',
  import_limit: 'Limited by the hourly import limit',
  charger_limit: 'Limited by FTW’s charger setting', device_limit: 'Charger limit', offered_current_lower: 'Charger offers less current',
  load_balancer_limit: 'Limited by the charger’s load balancing', charger_pilot_limit: 'Limited by the charger',
  load_balancer_wait: 'Waiting for load balancing',
  own_load_balancing: 'Charging at its own current', own_load_balancing_wait: 'Waiting for the charger',
  charger_pilot_stale: 'Waiting for current pilot data',
  one_phase: 'Charging on one phase', below_phase_minimum: 'Below 6 A a phase',
  battery_calibrating: 'Calibrating',
  device_fault: 'Device fault', telemetry_stale: 'No fresh readings', readings_lost: 'Lost control',
  command_failed: 'Commands failing', command_unconfirmed: 'Command not confirmed', default_failed: 'Cannot hand back control',
  response_unknown: 'No power reading', observe_only: 'Monitoring only', disabled: 'Disabled', device_control: 'Own control',
  site_meter_stale: 'Paused for safety', site_phase_currents_stale: 'Paused for safety',
  off_grid: 'Off the grid', off_grid_forced: 'Charging off the grid',
};

function sentence(row) {
  const name = noun(row), actual = row.actual_w;
  switch (row.reason) {
    case 'power_observed': case 'plan': case 'manual_hold': case 'pv_surplus': case 'idle': {
      const now = doing(row, actual);
      return now === 'idle' ? `Idle ${source(row)}.` : `${capital(now)} ${controlPower(actual)} ${source(row)}.`;
    }
    case 'solar_below_ceiling': return `Producing ${controlPower(actual)}, below ${target(row)}.`;
    case 'vehicle_complete': return 'Not charging: the car reports that it is full.';
    case 'vehicle_limit_completion': return 'Not charging: the car reached its own charge limit.';
    case 'vehicle_not_requesting': return 'The car is not asking for power right now.';
    case 'vehicle_declined': return 'The charger reports that the car has finished or paused charging. This does not confirm its battery level or charge limit.';
    case 'waiting_response': return `Moving to ${target(row)}. The ${name} usually responds within ${row.kind === 'ev' ? 'two minutes' : '15 seconds'}.`;
    case 'no_command': return 'FTW has not sent a command since it started.';
    case 'not_connected': return 'Plug in a car to charge.';
    case 'no_plan_budget': return 'The plan has no charging in this period.';
    case 'pv_surplus_pause': return 'Charging starts when there is enough spare solar.';
    case 'wake_kick': return 'FTW is waking the charger.';
    case 'battery_full': return `FTW paused charging at ${percent(row.battery_soc)}. Charging resumes at ${percent(row.charge_resume_soc)} or lower; discharging works as normal.`;
    case 'battery_nearly_full': return `Taking ${controlPower(actual)} of ${controlPower(row.sent_w)} at ${percent(row.battery_soc)}. A battery charges slower when it is nearly full.`;
    case 'battery_nearly_empty': return `Giving ${controlPower(actual)} of ${controlPower(row.sent_w)} at ${percent(row.battery_soc)}. A battery limits discharge when it is nearly empty.`;
    case 'battery_limit': return batteryLimit(row);
    case 'learned_limit': return learnedLimit(row);
    case 'device_standby': return `Asked for ${target(row)}, but the ${name} reports that it is on standby or starting up.`;
    case 'core_limit': return `FTW’s safety limits set the target to ${target(row)}.`;
    case 'fuse_limit': return `FTW lowered the rate to ${target(row)} to protect the main fuse.`;
    case 'import_limit': return `FTW lowered the rate to ${target(row)} to keep this hour’s grid import within its limit.`;
    case 'fuse_cooldown': return 'FTW waits a moment after a site power limit before it raises the rate.';
    case 'charger_limit': return 'The charger limit in FTW’s settings caps the rate.';
    case 'below_phase_minimum': return 'Not charging: the request is below 6 A on each phase, and no charger runs lower.';
    case 'device_limit': return `The charger’s own limit is ${amps(row.device_limit_a)}, below the ${amps(row.requested_a)} FTW asked for.`;
    case 'offered_current_lower': return num(row.limit_a) && !(num(row.offered_a) && num(row.requested_a) && row.offered_a + 0.5 < row.requested_a)
      ? `The charger lets the car take ${amps(row.limit_a)}, below the ${amps(row.requested_a)} FTW asked for.`
      : `The charger offers ${amps(row.offered_a)}, below the ${amps(row.requested_a)} FTW asked for.`;
    case 'charger_pilot_stale': return `Charging at ${controlPower(actual)} against ${target(row)}. Waiting for a fresh pilot reading to explain the difference.`;
    case 'charger_pilot_limit': return `The charger signals ${amps(row.pilot_a)} to the car. FTW asked for ${amps(row.requested_a)}; measured charging is ${controlPower(actual)}. The internal limiting cause is unknown.`;
    case 'load_balancer_limit': return `${row.make ? `${row.make} limits the charger to ${amps(row.limit_a)} (its load balancing)`
      : `The charger’s load balancing limits it to ${amps(row.limit_a)}`}. FTW asked for ${amps(row.requested_a)}; the car takes ${controlPower(actual)}.`;
    case 'load_balancer_wait': return `${balancer(row)} allows ${amps(row.limit_a)}, too little for the car to start. FTW asked for ${amps(row.requested_a)}.`;
    case 'own_load_balancing': return `Charging ${controlPower(actual)}. The charger balances its own load and sets its own current, up to ${controlPower(row.sent_w)}.`;
    case 'own_load_balancing_wait': return 'The charger may run, but gives no power now. It balances its own load and starts when the home leaves it enough current.';
    case 'one_phase': return `The car charges on ${row.charging_phase || 'one phase'} only${num(row.charging_phase_max_w) ? `, at most ${controlPower(row.charging_phase_max_w)}` : ''}. FTW plans with what it takes.`;
    case 'power_below_target': case 'power_above_target': return evPowerWarning(row) || `Asked for ${target(row)}, delivering ${controlPower(actual)}.`;
    case 'power_wrong_direction': return `Asked for ${target(row)}, but it is ${doing(row, actual)} ${controlPower(actual)}.`;
    case 'no_power_response': return evPowerWarning(row) || `Asked for ${target(row)}, but it delivers no power.`;
    case 'power_while_idle': return `Asked to stay idle, but it is ${doing(row, actual)} ${controlPower(actual)}.`;
    case 'setpoint_changed': return `The ${name} reports a target of ${controlFlow(row, row.readback_w)}, not the ${target(row)} FTW sent.`;
    case 'battery_calibrating': return 'The battery is calibrating its charge level. FTW waits for calibration to finish before controlling it.';
    case 'device_fault': return row.device_reason ? `The ${name} reports a fault: ${row.device_reason}.` : `The ${name} reports a fault that stops control.`;
    case 'telemetry_stale': return `FTW has no fresh readings from the ${name}.`;
    case 'readings_lost': return clock(row.observed_at_ms)
      ? `No usable readings from the ${name} since ${clock(row.observed_at_ms)}. FTW cannot see what its commands do.`
      : `No usable readings from the ${name}. FTW cannot see what its commands do.`;
    case 'command_failed': return `The last command to the ${name} failed. FTW keeps trying.`;
    case 'command_unconfirmed': return `The last command timed out. It may still have reached the ${name}.`;
    case 'default_failed': return `FTW could not return the ${name} to its own mode, so it sends no other commands until it can.`;
    case 'response_unknown': return `FTW has no power reading from the ${name} to compare with its command.`;
    case 'observe_only': return `FTW reads this ${name} but does not control it.`;
    case 'disabled': return 'This device is disabled in FTW’s settings.';
    case 'device_control': return `The ${name} runs its own mode. FTW is not sending commands.`;
    case 'site_meter_stale': return 'FTW stopped control because the grid meter readings are out of date.';
    case 'site_phase_currents_stale': return 'FTW stopped control because it lacks fresh phase currents for the main fuse check.';
    case 'off_grid': return row.kind === 'ev'
      ? 'The house is off the grid. The inverter’s own backup runs it, and FTW holds the charger at 0 W until the grid is back.'
      : `The house is off the grid. The inverter’s own backup runs it, and FTW sends the ${name} nothing until the grid is back.`;
    case 'off_grid_forced': return `Charging ${controlPower(actual)} off the grid on your request. FTW does not know how much the inverter can give.`;
    default: return `The box reports “${row.reason}”, which this version cannot describe.`;
  }
}

// A battery takes charge and gives discharge.
const takes = row => num(row.sent_w) && row.sent_w < 0 ? 'give' : 'take';
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const day = ms => num(ms) && ms > 0 ? `${new Date(ms).getDate()} ${MONTHS[new Date(ms).getMonth()]}` : '';

// A limit the device reports now: the battery's own, or its inverter's grid
// headroom in the order's direction (limit_w is the headroom left).
const inverterLimit = row => row.reason === 'battery_limit' && (row.limit_kind === 'inverter_import' || row.limit_kind === 'inverter_export');
function batteryLimit(row) {
  if (inverterLimit(row)) {
    const more = num(row.limit_w) && row.limit_w >= 1 ? `only ${controlPower(row.limit_w)} more` : 'no more';
    const grid = row.limit_kind === 'inverter_import' ? `take ${more} from the grid` : `send ${more} to the grid`;
    return `The inverter reports that it can ${grid} now. FTW asked for ${target(row)}.`;
  }
  return !num(row.limit_w) ? `The battery reports a limit below ${num(row.sent_w) ? `the ${target(row)}` : 'what'} FTW asked for.`
    : row.limit_w < 1 ? `The battery reports that it cannot ${takes(row)} power now. FTW asked for ${target(row)}.`
    : `The battery reports that it can ${takes(row)} at most ${controlPower(row.limit_w)} now. FTW asked for ${target(row)}.`;
}

// A limit the battery has shown on more than one day, so its shortfall is
// what it does, not a fault. Core says what holds it.
function learnedLimit(row) {
  const seen = num(row.limit_seen) && day(row.limit_since_ms)
    ? ` FTW has seen this ${row.limit_seen} time${row.limit_seen === 1 ? '' : 's'} since ${day(row.limit_since_ms)}.` : '';
  const earlier = num(row.limit_earlier_w) ? ` Earlier it was ${controlPower(row.limit_earlier_w)}.` : '';
  const room = num(row.limit_room_w) ? `, which leaves ${controlPower(row.limit_room_w)} for the battery` : '';
  const now = num(row.limit_w) ? ` (${controlPower(row.limit_w)} now)` : '';
  if (row.limit_kind === 'battery_current' ? !num(row.limit_a) : !num(row.limit_w)) return `The battery is at a limit it has shown before.${seen}`;
  switch (row.limit_kind) {
    case 'grid_import': return `The inverter takes at most ${controlPower(row.limit_w)} from the grid${room}.${seen}${earlier}`;
    case 'grid_export': return `The inverter sends at most ${controlPower(row.limit_w)} to the grid${room}.${seen}${earlier}`;
    case 'battery_current': return `The battery ${takes(row)}s at most ${amps(row.limit_a)}${now}.${seen}${earlier}`;
    default: return `The battery ${takes(row)}s at most ${controlPower(row.limit_w)}.${seen}${earlier}`;
  }
}

function evPowerWarning(row) {
  if (row.kind !== 'ev' || !row.readings_fresh ||
      !num(row.requested_a) || !num(row.pilot_a) || !num(row.actual_w)) return '';
  const request = `FTW asked for ${amps(row.requested_a)}`;
  const pilot = `the charger signalled ${amps(row.pilot_a)} to the car`;
  return `${request} and ${pilot}. Measured charging: ${controlPower(row.actual_w)}.`;
}

function nextStep(row) {
  const name = noun(row);
  const reported = row.kind === 'ev' && row.readings_fresh === true && typeof row.device_reason === 'string'
    ? row.device_reason.trim() : '';
  const chargerReport = reported ? `The charger reports: ${reported}.` : '';
  switch (row.reason) {
    case 'no_power_response':
      if (balancerHolds(row)) return `${balancer(row)} still allows only ${amps(row.limit_a)}. Compare its settings with FTW’s main fuse setting.`;
      return chargerReport || `The ${name} has not said why. Check its app or display.`;
    case 'power_below_target':
      return chargerReport || `The ${name} has not said why. Check its app or display.`;
    case 'power_above_target': case 'power_wrong_direction': case 'power_while_idle':
      return `The ${name} has not said why. Check its app or display.`;
    case 'vehicle_declined': return 'Check the car’s charge limit and schedule.';
    case 'setpoint_changed': return 'Another app or controller may be changing it.';
    case 'device_fault': return `Check the ${name}.`;
    case 'device_standby': return `It usually starts again by itself. If it stays on standby, check the ${name}’s app or display.`;
    case 'telemetry_stale': case 'readings_lost': case 'command_failed': case 'default_failed':
      return `Check the ${name}’s connection.`;
    case 'site_meter_stale': case 'site_phase_currents_stale': return 'Check the grid meter’s connection.';
    case 'device_limit': return [chargerReport, 'Raise the limit in the charger’s app if you want faster charging.'].filter(Boolean).join(' ');
    case 'below_phase_minimum': return 'Ask for 6 A or more, or set the charger’s phase mode to auto if it can switch to one phase.';
    case 'offered_current_lower': return [chargerReport, 'Check the charger’s load balancing and limits.'].filter(Boolean).join(' ');
    case 'charger_pilot_limit': return 'Check Available energy in the charger’s app for the active limit.';
    case 'load_balancer_limit': return 'If this happens often, compare the charger’s load balancing settings with FTW’s main fuse setting.';
    case 'load_balancer_wait': return `It raises the current slowly once the home uses less, which can take up to ${BALANCER_WAIT}. FTW reports a problem if the car has not started by then.`;
    case 'own_load_balancing_wait': return `FTW reports a problem if the car has not started within ${BALANCER_WAIT}.`;
    case 'observe_only': return 'Turn on control in the device settings if you want FTW to steer it.';
    default: return '';
  }
}

function proofLine(row) {
  if (row.evidence === 'confirmed' && clock(row.confirmed_at_ms)) return `The grid meter confirmed this at ${clock(row.confirmed_at_ms)}.`;
  if (row.evidence === 'measured' && row.status === 'following') return `Based on the ${noun(row)}’s own readings.`;
  return '';
}

// One answer per device function: a title, one sentence and, when the owner
// can act, the next step. Tone follows Core's severity and status.
function planBattery(watts, charge, discharge, rest) {
  if (Math.abs(watts) < 100) return rest;
  return `${watts > 0 ? charge : discharge} ${controlPower(watts)}`;
}

function planNowWhy(p) {
  const pair = (subject, actual, planned, source) => num(actual) && num(planned) ? `${subject} ${controlPower(actual)}; ${source} said ${controlPower(planned)}.` : '';
  switch (p.why) {
    case 'less_solar': case 'more_solar': return pair('The sun gives', p.pv_w, p.planned_pv_w, 'the forecast');
    case 'more_home': case 'less_home': return pair('The home uses', p.load_w, p.planned_load_w, 'the forecast');
    case 'more_car': case 'less_car': return pair('The car takes', p.ev_w, p.planned_ev_w, 'the plan');
    case 'manual': return 'You are holding the battery by hand.';
    case 'device': return REASON_TITLES[p.device_reason] ? `${REASON_TITLES[p.device_reason]}.` : 'The battery cannot follow the plan right now.';
    default: return 'FTW follows what the home and the sun do now, not the forecast.';
  }
}

function planNowThen(p) {
  if (!/^(less|more)_(solar|home|car)$/.test(p.why || '')) return '';
  const now = p.battery_w, planned = p.planned_battery_w;
  if (now <= -100) return planned > -100 || Math.abs(now) > Math.abs(planned) ? 'The battery covers the home, so you buy less.' : 'The battery gives only what the home needs.';
  if (now >= 100) return 'The battery charges with what is left over.';
  return planned > 0 ? 'Nothing is left over to charge with.' : 'The battery rests.';
}

// What the batteries do now beside what the plan meant, and why, when Core
// says they differ. Null when they do not. Core decides; this only words it.
export function planNowWords(value) {
  if (!value || value.status !== 'off_plan' || !num(value.battery_w) || !num(value.planned_battery_w)) return null;
  return {
    now: capital(planBattery(value.battery_w, 'charging', 'discharging', 'idle')),
    plan: `The plan said: ${planBattery(value.planned_battery_w, 'charge', 'discharge', 'rest')}`,
    why: planNowWhy(value),
    then: planNowThen(value),
  };
}

export function controlStatus(row, live = true) {
  if (!live) return {title: 'Status not current', text: 'FTW has not reported for a while.', proof: '', next: 'Waiting for a fresh report.', tone: 'stale'};
  const title = (inverterLimit(row) && 'Limited by the inverter') || REASON_TITLES[row.reason] || STATUS_TITLES[row.status] || 'Checking';
  const tone = row.severity === 'alarm' ? 'alarm' : row.severity === 'warning' ? 'warning' : row.status === 'following' ? 'ok' : 'neutral';
  return {title, text: sentence(row), proof: proofLine(row), next: nextStep(row), tone};
}

const CONFIRMATION = {
  no_site_meter: ['No grid meter to compare with', 'none'],
  independent_source_unknown: ['The grid meter is not a separate sensor', 'none'],
  not_controlling: ['Not needed while FTW does not control it', 'none'],
  device_response_unconfirmed: ['Waits for the device’s measured response', 'wait'],
  waiting_for_meter: ['Waiting for fresh grid meter readings', 'wait'],
  no_baseline: ['Waiting for a clear change to compare', 'wait'],
  readings_not_aligned: ['Waiting for readings close enough in time', 'wait'],
  flows_changing: ['Other loads changed at the same time', 'wait'],
  site_change_differs: ['The grid change did not match; another load may have changed', 'wait'],
  no_clear_change: ['The change was too small to compare', 'wait'],
};

function modeName(mode) {
  if (mode === 'manual') return 'manual';
  if (mode === 'solar') return 'solar only';
  if (mode === 'plan' || String(mode || '').startsWith('planner')) return 'plan';
  return String(mode || 'FTW').replace(/_/g, ' ');
}

// The receipt shows how FTW knows: each step with its value and state
// (done, wait, fail or none).
export function controlReceipt(row, live = true) {
  const steps = [];
  const at = ms => clock(ms) ? ` · ${clock(ms)}` : '';
  const sent = row.sent_w, asked = row.requested_w;
  if (num(asked) && num(sent) && Math.abs(asked - sent) > Math.max(50, Math.abs(sent) * 0.02)) {
    steps.push({step: 'Asked', value: `${controlFlow(row, asked)} · ${modeName(row.mode)}`, state: 'done'});
  }
  steps.push({step: 'Sent', value: num(sent) ? `${controlFlow(row, sent)}${at(row.command_at_ms)}` : 'No command', state: num(sent) ? 'done' : 'none'});
  const failed = ['command_failed', 'command_unconfirmed', 'default_failed'].includes(row.reason);
  const accepted = ['accepted', 'measured', 'confirmed'].includes(row.evidence);
  steps.push({step: 'Accepted',
    value: failed ? REASON_TITLES[row.reason] : accepted
      ? (live && num(row.readback_w) ? `The ${noun(row)} reports target ${controlFlow(row, row.readback_w)}` : 'The driver took the command')
      : num(sent) ? 'Waiting for the driver' : '—',
    state: failed ? 'fail' : accepted ? 'done' : num(sent) ? 'wait' : 'none'});
  const measured = ['measured', 'confirmed'].includes(row.evidence);
  steps.push({step: 'Measured',
    value: !live ? 'Not current' : measured ? `${controlFlow(row, row.actual_w)}${at(row.observed_at_ms)}`
      : row.readings_fresh === false ? 'No fresh readings' : num(sent) ? 'Waiting for fresh readings' : '—',
    state: !live ? 'none' : measured ? 'done' : row.readings_fresh === false && num(sent) ? 'fail' : num(sent) ? 'wait' : 'none'});
  const change = row.site_evidence && row.site_evidence.device_change_w;
  const [why, state] = CONFIRMATION[row.site_confirmation] || ['Waiting for a clear change to compare', 'wait'];
  steps.push({step: 'Confirmed',
    value: !live ? 'Not current' : row.evidence === 'confirmed'
      ? `The grid meter matched ${num(change) ? `a ${controlPower(change)} change` : 'the change'}${at(row.confirmed_at_ms)}`
      : why,
    state: !live ? 'none' : row.evidence === 'confirmed' ? 'done' : state});
  return steps;
}

// Changes in words, never a bare sign: positive power is drawn into the site.
function deviceChange(row, watts) {
  if (row.kind === 'pv') return `${controlPower(watts)} ${watts < 0 ? 'more' : 'less'} solar`;
  if (row.kind === 'ev') return `${controlPower(watts)} ${watts < 0 ? 'less' : 'more'} charging`;
  return `${controlPower(watts)} toward ${watts < 0 ? 'discharge' : 'charge'}`;
}
const gridChange = watts => `${controlPower(watts)} toward ${watts < 0 ? 'export' : 'import'}`;
const drawnChange = watts => `${controlPower(watts)} ${watts < 0 ? 'less' : 'more'} drawn`;

// Numbers for experts and support.
export function controlNumbers(row, live = true) {
  if (!live) return [];
  const values = [];
  if (num(row.battery_soc)) values.push(['Battery charge', percent(row.battery_soc)]);
  if (num(row.tolerance_w)) values.push(['Response tolerance', `±${controlPower(row.tolerance_w)}`]);
  if (num(row.requested_a)) values.push(['Requested current', amps(row.requested_a)]);
  if (num(row.pilot_a)) values.push(['Actual pilot current', amps(row.pilot_a)]);
  if (num(row.dynamic_limit_a)) values.push(['Dynamic current setting', amps(row.dynamic_limit_a)]);
  else if (num(row.offered_a)) values.push(['Reported current setting', amps(row.offered_a)]);
  if (num(row.device_limit_a)) values.push(['Charger limit', amps(row.device_limit_a)]);
  // limit_a is a charger's limit, or a battery's learned current limit.
  if (num(row.limit_a)) values.push([row.kind === 'battery' ? 'Battery current limit'
    : row.limited_by === 'load_balancer' ? 'Load balancing allows' : 'Charger lets the car take', amps(row.limit_a)]);
  const e = row.site_evidence;
  if (e && typeof e === 'object') {
    for (const [label, key] of [['Grid before', 'grid_before_w'], ['Grid after', 'grid_after_w']]) {
      if (num(e[key])) values.push([label, `${controlPower(e[key])} ${e[key] < 0 ? 'export' : 'import'}`]);
    }
    for (const [label, key, words] of [['Device change', 'device_change_w', w => deviceChange(row, w)], ['Grid change', 'grid_change_w', gridChange],
      ['Other measured change', 'other_change_w', drawnChange], ['Unexplained change', 'unexplained_change_w', drawnChange]]) {
      if (num(e[key])) values.push([label, words(e[key])]);
    }
    if (num(e.samples) && e.samples > 0) values.push(['Compared', `${e.samples} readings over ${Math.round(e.window_s)} s`]);
    if (num(e.tolerance_w) && e.tolerance_w > 0) values.push(['Match tolerance', `±${controlPower(e.tolerance_w)}`]);
    if (Array.isArray(e.unmeasured_flows) && e.unmeasured_flows.length) {
      const kinds = {battery: 'battery', ev: 'car charger', v2x_charger: 'car charger', pv: 'solar', meter: 'meter'};
      values.push(['Left in the background', e.unmeasured_flows.filter(v => typeof v === 'string')
        .map(v => { const [driver, kind] = v.split(':'); return kinds[kind] ? `${driver} (${kinds[kind]})` : driver; }).join(', ')]);
    }
    if (num(e.max_skew_ms) && e.samples > 0) values.push(['Largest time gap', `${Math.round(e.max_skew_ms)} ms`]);
  }
  return values;
}

export function controlCurve(row, live = true) {
  const trace = row.site_evidence?.trace;
  if (!live || !Array.isArray(trace) || trace.length < 3 || trace.length > 64) return null;
  if (!trace.every(p => p && num(p.at_ms) && num(p.device_change_w) && num(p.adjusted_site_change_w))) return null;
  const start = trace[0].at_ms, span = trace[trace.length - 1].at_ms - start;
  if (span <= 0 || trace.some((p, i) => i > 0 && p.at_ms <= trace[i - 1].at_ms)) return null;
  const scale = Math.max(500, ...trace.flatMap(p => [Math.abs(p.device_change_w), Math.abs(p.adjusted_site_change_w)]));
  const line = key => trace.map(p => `${(10 + (p.at_ms - start) / span * 260).toFixed(1)},${(55 - p[key] / scale * 40).toFixed(1)}`).join(' ');
  return {device: line('device_change_w'), site: line('adjusted_site_change_w'),
    label: `Measured changes over ${Math.round(span / 1000)} seconds. Device: solid line. Grid after other measured flows: dashed line.`,
    scale: controlPower(scale), duration: `${Math.round(span / 1000)} s`};
}

// Rows for one bubble or device sheet. A combined bubble includes every device.
export function controlForPlanet(value, planet = {}) {
  const name = planet.id?.startsWith('agg-') ? '' : planet.name;
  return controlRows(value).filter(row => (!name || row.driver === name) &&
    (!planet.role || row.kind === planet.role || row.kind === 'device' || planet.role === 'ev' && row.kind === 'v2x_charger'));
}

export function controlSummary(value, live = true) {
  const rows = controlRows(value);
  if (!live) return {title: 'Status not current', tone: 'stale'};
  const count = (n, one, many) => `${n} ${n === 1 ? one : many}`;
  const alarms = rows.filter(row => row.severity === 'alarm').length;
  const warnings = rows.filter(row => row.severity === 'warning').length;
  if (alarms) return {title: `${count(alarms, 'device needs', 'devices need')} attention now`, tone: 'alarm'};
  if (warnings) return {title: `${count(warnings, 'device needs', 'devices need')} a look`, tone: 'warning'};
  const controlled = rows.filter(row => row.status !== 'not_controlled');
  if (!controlled.length) return {title: 'FTW controls no device right now', tone: 'neutral'};
  return {title: 'Yes, FTW is in control', tone: 'ok'};
}

// Overview marks stay off while all is well. Only Core's warning and alarm
// severities draw one; a device that stopped reporting keeps its bubble.
export function withControlMarks(planets, value, live = true) {
  const result = planets.map(p => ({...p}));
  const corners = {battery: 'top-right', ev: 'bottom-right', pv: 'top-left', v2x_charger: 'bottom-right'};
  const titles = {battery: 'BATTERY', pv: 'SOLAR', ev: 'EV CHARGER'};
  for (const row of controlRows(value)) {
    const role = row.kind === 'v2x_charger' ? 'ev' : row.kind;
    let planet = result.find(p => p.name === row.driver && (row.kind === 'device' || p.role === role));
    if (!planet) {
      if (!corners[row.kind]) continue;
      planet = {id: `control-${row.kind}-${row.driver}`, name: row.driver, role, corner: corners[row.kind],
        title: titles[role], kw: 0, toHub: false, color: 'var(--fg-muted)', sub: 'no data', placeholder: true};
      result.push(planet);
    }
    if (live && row.readings_fresh === false && row.status !== 'not_controlled') {
      Object.assign(planet, {placeholder: true, kw: 0, sub: 'no data', color: 'var(--fg-muted)'});
    }
    if (row.status !== 'not_controlled') planet.clickable = true;
    if (!live || !['warning', 'alarm'].includes(row.severity)) continue;
    const mark = {tone: row.severity, label: controlStatus(row).title};
    if (!planet.controlMark || mark.tone === 'alarm' && planet.controlMark.tone !== 'alarm') planet.controlMark = mark;
  }
  return result;
}
