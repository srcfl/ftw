import { plannedEVWatts } from "./ev-plan.js";
import { fillPlanSoC } from "./plan-soc.js";
import { planNowWords } from "./control-feedback.js";
import { offGridActive, offGridView } from "./offgrid.js";
import "./power-words.js";

// The same size-and-word rule as the rest of the page.
const powerWords = globalThis.ftwPowerWords;

function formatClock(tsMs) {
  const date = new Date(tsMs);
  return `${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}

// A plan that ends at midnight ends with that day: "Sat 24:00", not "Sun 00:00".
function formatPlanEnd(tsMs) {
  const date = new Date(tsMs);
  const weekday = (ms) => new Date(ms).toLocaleDateString(undefined, { weekday: "short" });
  if (date.getHours() === 0 && date.getMinutes() === 0) return `${weekday(tsMs - 1)} 24:00`;
  return `${weekday(tsMs)} ${formatClock(tsMs)}`;
}

function readableReason(reason) {
  if (!reason) return "Balancing expected energy use and supply";
  const known = {
    scheduled: "Regular schedule refresh",
    manual: "You requested a fresh plan",
    "reactive-pv": "Solar production changed more than expected",
    "reactive-load": "Home use changed more than expected",
    surplus_only_disabled: "EV surplus-only charging was changed",
    loadpoint_schedule_changed: "An EV schedule was changed",
    loadpoint_target_changed: "An EV charge target was changed",
  };
  if (known[reason]) return known[reason];
  const text = String(reason).replace(/[_-]+/g, " ").trim();
  return text.charAt(0).toUpperCase() + text.slice(1);
}

function actionLabel(action, hasBattery = true) {
  if (!action) return "Hold current operation";
  if (plannedEVWatts(action) > 100) {
    return `Charge EV at ${(plannedEVWatts(action) / 1000).toFixed(1)} kW`;
  }
  if ((action.pv_limit_w || 0) > 0) {
    return `Limit solar output to ${(action.pv_limit_w / 1000).toFixed(1)} kW`;
  }
  if ((action.battery_w || 0) > 100) {
    return `Charge battery at ${(action.battery_w / 1000).toFixed(1)} kW`;
  }
  if ((action.battery_w || 0) < -100) {
    return `Use battery at ${(Math.abs(action.battery_w) / 1000).toFixed(1)} kW`;
  }
  return hasBattery ? "Keep the battery steady" : "No change planned";
}

function fractionOrNull(value) {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0 || value > 1.001) return null;
  return Math.min(1, value);
}

// undefined: this slot does not name chargers, so loadpoint_soc is the one car.
// false: more than one car is charging, so one percent would pick a car.
function chargingEvId(action) {
  const power = action && action.loadpoint_power_w;
  if (!power || typeof power !== "object" || Array.isArray(power)) return undefined;
  const charging = Object.entries(power)
    .filter(([, watts]) => Number(watts) > 100)
    .map(([id]) => id);
  if (charging.length === 1) return charging[0];
  if (charging.length > 1) return false;
  return undefined;
}

function evSocFrac(action, id) {
  if (!action || id === false) return null;
  const byId = action.loadpoint_soc_by_id;
  const named = byId && typeof byId === "object" && !Array.isArray(byId);
  if (typeof id === "string") return named ? fractionOrNull(byId[id]) : null;
  if (named) {
    const values = Object.values(byId).map(fractionOrNull).filter((value) => value != null);
    if (values.length === 1) return values[0];
    if (values.length > 1) return null;
  }
  return fractionOrNull(action.loadpoint_soc);
}

// Planned SoC of the car the next step charges. Home-battery soc on the
// same slot is a different battery.
function carChargeForecast(actions, next) {
  if (!next || plannedEVWatts(next) <= 100) return null;
  const id = chargingEvId(next);
  const nextSoc = evSocFrac(next, id);
  if (nextSoc == null) return null;
  let finalSoc = null;
  for (const action of actions) {
    const soc = evSocFrac(action, id);
    if (soc != null) finalSoc = soc;
  }
  return { nextSoc, finalSoc };
}

function batteryIsPresent(status, actions, plan) {
  if (Number.isFinite(status.bat_soc)) return true;
  const drivers = status.drivers || {};
  if (Object.values(drivers).some((driver) => (
    driver && (driver.bat_w != null || driver.bat_soc != null)
  ))) {
    return true;
  }
  // A plan for a home without a battery still fills soc with 0.
  if (plan && plan.capacity_wh === 0) return false;
  return actions.some((action) => Number.isFinite(action && action.soc));
}

// Whether the Plan card should talk about a home battery at all.
export function batteryPresent(status = {}, plan = null) {
  const actions = plan && Array.isArray(plan.actions) ? plan.actions : [];
  return batteryIsPresent(status || {}, actions, plan);
}

function socPercent(frac) {
  if (!Number.isFinite(frac)) return null;
  return frac * 100;
}

export function unavailablePlannerCopy(reason) {
  const known = {
    "no-battery-capacity": {
      label: "Cannot plan",
      action: "Planning needs a controllable battery",
      nextStep: "Add a battery in Devices, or pick a manual strategy",
      why: "No battery with a known capacity is available to schedule",
      detail: "The planner starts only when at least one battery reports capacity",
      summary: "Cannot plan — no controllable battery",
    },
    "no-price-provider": {
      label: "Cannot plan",
      action: "Planning needs electricity prices",
      nextStep: "Set a price zone in Settings → Price",
      why: "No price source is configured",
      detail: "The planner uses prices to decide when to charge and discharge",
      summary: "Cannot plan — no electricity prices",
    },
    "planner-not-started": {
      label: "Cannot plan yet",
      action: "Prices are saved. Restart FTW to start planning",
      nextStep: "Restart when Settings asks, or from Settings → System",
      why: "The price source is saved. This run of FTW started before it was set",
      detail: "A restart builds the planner with the prices you saved",
      summary: "Cannot plan yet — restart FTW",
    },
    "planner-disabled": {
      label: "Planner off",
      action: "Planning is turned off",
      nextStep: "Use the plan turns it on",
      why: "The planner is turned off",
      detail: "Use the plan turns it on",
      summary: "Planner is turned off",
    },
  };
  return known[reason] || {
    label: "Cannot plan",
    action: "Planning cannot run right now",
    nextStep: "Check Settings → Planner, a battery, and a price zone",
    why: "A planning strategy is selected, but the planner is not running",
    detail: "The planner did not start, so no schedule is being dispatched",
    summary: "Cannot plan — planner is not running",
  };
}

function batterySocNow(status, hasBattery, detail) {
  if (!hasBattery) return null;
  return {
    label: Number.isFinite(status.bat_soc)
      ? `${(status.bat_soc * 100).toFixed(0)}% now`
      : "Live value unavailable",
    detail,
  };
}

// Set up to only measure (control_suspended_reason measurement_only): FTW
// reads every device and commands none, whatever the plan or mode says.
function measuringBrief(status, hasBattery) {
  return {
    state: { key: "measuring", label: "Measuring", tone: "idle" },
    next: {
      action: "FTW only measures",
      time: "Turn on control in Settings → Control",
    },
    reason: "FTW reads your devices and sends them no commands",
    constraint: "Control is off until you turn it on",
    forecast: {
      label: "No plan forecast",
      detail: "FTW plans once it controls",
    },
    soc: batterySocNow(status, hasBattery, "Expected charge needs control"),
    planner: {
      label: "Control off",
      detail: "Turn on control in Settings → Control",
    },
  };
}

function manualBrief(status, hasBattery) {
  return {
    state: { key: "manual", label: "Manual", tone: "idle" },
    next: {
      action: "Manual control is active",
      time: "Use the plan to create a schedule",
    },
    reason: hasBattery ? "Planning is not controlling the battery" : "The planner is off",
    constraint: "FTW safety limits still apply to manual control",
    forecast: {
      label: "No plan forecast",
      detail: "Live readings continue without a forward schedule",
    },
    soc: batterySocNow(status, hasBattery, "Expected charge needs an active plan"),
    planner: {
      label: "Planner off",
      detail: "Use the plan turns it on",
    },
  };
}

// While the box still learns how this home uses and makes energy, the plan
// says so where it explains its forecast. Core owns that state
// (GET /api/loadmodel and /api/pvmodel → learning.status).
const LEARNING_LINE = "FTW learns your home over the first days.";

// True while either forecast model is still in its first period. A model
// that is off, unreadable or ready says nothing.
export function forecastStillLearning(...models) {
  return models.some((model) => {
    const status = model && model.enabled && model.learning && model.learning.status;
    return status === "cold_start" || status === "learning";
  });
}

function blockedBrief(status, hasBattery, reason) {
  const copy = unavailablePlannerCopy(reason);
  return {
    state: { key: "blocked", label: copy.label, tone: "warn" },
    next: {
      action: copy.action,
      time: copy.nextStep,
    },
    reason: copy.why,
    constraint: "No schedule is being dispatched",
    forecast: {
      label: "No plan forecast",
      detail: "Planning cannot run until this is fixed",
    },
    soc: batterySocNow(status, hasBattery, "Expected charge needs an active plan"),
    planner: {
      label: "Cannot plan",
      detail: copy.detail,
    },
  };
}

function preparingBrief(status, hasBattery) {
  return {
    state: { key: "preparing", label: "Preparing", tone: "warn" },
    next: {
      action: "Preparing the first plan",
      time: "FTW needs current price and forecast data",
    },
    reason: "Gathering enough data to plan safely",
    constraint: "No schedule is being dispatched",
    forecast: {
      label: "Inputs pending",
      detail: "Price and energy forecasts are still loading",
    },
    soc: hasBattery
      ? {
          label: Number.isFinite(status.bat_soc)
            ? `${(status.bat_soc * 100).toFixed(0)}% now`
            : "Live value unavailable",
          detail: "No planned charge path yet",
        }
      : null,
    planner: {
      label: "Waiting",
      detail: "No plan has passed validation yet",
    },
  };
}

function failedBrief(status, hasBattery, error) {
  return {
    state: { key: 'blocked', label: 'Cannot plan', tone: 'warn' },
    next: { action: 'Planning could not finish', time: 'Fix the cause below, then try Replan' },
    reason: error,
    constraint: 'No new schedule is being dispatched; FTW safety limits still apply',
    forecast: { label: 'No accepted plan', detail: 'Planning stopped before a usable schedule was produced' },
    soc: batterySocNow(status, hasBattery, 'No planned charge path yet'),
    planner: { label: 'Cannot plan', detail: error },
  };
}

export function derivePlanBrief({
  enabled = false,
  unavailableReason = "",
  plan = null,
  status = {},
  now = Date.now(),
  socOpts = {},
  planning = {},
  learning = false,
  starting = false,
} = {}) {
  fillPlanSoC(plan, socOpts);
  const actions = plan && Array.isArray(plan.actions) ? plan.actions : [];
  const hasBattery = batteryIsPresent(status, actions, plan);
  const offGrid = offGridView(status);
  if (offGridActive(status) && offGrid) {
    return {
      state: { key: "suspended", label: offGrid.plan, tone: "warn" },
      next: { action: offGrid.planDetail, time: offGrid.mode },
      reason: offGrid.text,
      constraint: "",
      forecast: { label: offGrid.plan, detail: offGrid.planDetail },
      soc: batterySocNow(status, hasBattery, offGrid.planDetail),
      planner: { label: offGrid.plan, detail: offGrid.text },
    };
  }
  if (status.control_suspended_reason === "measurement_only") return measuringBrief(status, hasBattery);
  const plannerMode = String(status.mode || "").startsWith("planner_");

  if (!enabled) {
    // A missing price source or battery stops planning in any mode, and
    // "Use the plan" cannot fix it, so the card says what is missing.
    const blocked = unavailableReason === "no-price-provider" || unavailableReason === "no-battery-capacity" || unavailableReason === "planner-not-started";
    if (plannerMode || blocked) return blockedBrief(status, hasBattery, unavailableReason);
    return manualBrief(status, hasBattery);
  }
  // Just after the owner started the plan, the box's first try often waits
  // for the drivers' first readings and retries within seconds. Until then
  // it is still preparing; the error shows as the reason it waits.
  const waitingFirst = starting && !actions.length;
  if (planning.error && !planning.replanning && !waitingFirst) return failedBrief(status, hasBattery, planning.error);
  const warningList = Array.isArray(planning.warnings) ? planning.warnings : [];
  const warnings = warningList.join(' ');
  if (!actions.length) {
    const brief = preparingBrief(status, hasBattery);
    if (warnings) brief.constraint = warnings;
    if (waitingFirst && planning.error) brief.constraint = planning.error;
    if (learning) brief.forecast.learning = LEARNING_LINE;
    return brief;
  }

  const solver = plan.solver || {};
  // Just after a start the control loop takes a new plan on its next tick;
  // until then the plan is ready, not old.
  const taking = starting && Boolean(status.plan_stale);
  const stale = Boolean(status.plan_stale) && !taking;
  // The household asked for forecast caution and this plan uses the point
  // forecast instead. The planning warnings say why.
  //
  // While the box still learns the home it has no measured forecast errors,
  // so caution takes its margin from wide priors. On a first plan the
  // cautious alternative then often fails replay (it covers load that the
  // point forecast does not expect with battery energy that would be sold),
  // and the box keeps the valid point plan. That is no fault of the plan
  // that runs, and the learning line already says the forecast is new, so
  // the card does not raise it as a warning then.
  const cautionQuiet = Boolean(plan.caution_off) && learning;
  const cautionOff = Boolean(plan.caution_off) && !cautionQuiet;
  const cautionWarnings = plan.caution_off
    ? warningList.filter((warning) => /^Forecast caution\b/.test(warning))
    : [];
  const visibleWarnings = warningList.filter((warning) => !cautionWarnings.includes(warning)).join(' ');
  const plannerActive = String(status.mode || "").startsWith("planner_");
  const state = stale
    ? { key: "stale", label: "Fallback active", tone: "warn" }
    : solver.fallback
      ? { key: "fallback", label: "Built-in plan active", tone: "warn" }
      : cautionOff
        ? { key: "caution_off", label: "Plan without extra forecast margin", tone: "warn" }
        : plannerActive && !taking
          ? { key: "active", label: "Plan active", tone: "active" }
          : { key: "ready", label: "Plan ready", tone: "idle" };

  const live = actions.find((action) => (
    now >= action.slot_start_ms &&
    now < action.slot_start_ms + action.slot_len_min * 60_000
  ));
  const meaningful = (action) => (
    Math.abs(action.battery_w || 0) > 100 ||
    plannedEVWatts(action) > 100 ||
    (action.pv_limit_w || 0) > 0
  );
  const futureMeaningful = actions.find((action) => (
    action.slot_start_ms >= now && meaningful(action)
  ));
  const next = live && meaningful(live)
    ? live
    : futureMeaningful ||
      live ||
      actions.find((action) => action.slot_start_ms >= now) ||
      actions[actions.length - 1];
  const isNow = next === live;
  const nextEnd = next && next.slot_start_ms + next.slot_len_min * 60_000;

  const clamps = (status.dispatch || []).filter((dispatch) => dispatch.clamped);
  // Say nothing while nothing adjusts the plan; a line that reports no
  // adjustment is one more sentence to read on every normal day.
  const cautionCopy = "The plan uses the forecast without an extra margin for forecast errors. Battery and grid limits still apply.";
  let constraint = cautionOff ? cautionCopy : "";
  if (clamps.length) {
    // A limit is normal control, not a fault: say what FTW holds the device
    // at, in plain words. It often shows for a moment when the mode changes.
    const held = clamps
      .map((dispatch) => {
        const w = Number(dispatch.target_w) || 0;
        const name = dispatch.driver || "a device";
        return Math.abs(w) < 50 ? `${name} still` : `${name} at ${powerWords.formatPower(w, "battery")}`;
      })
      .join(", ");
    constraint = `For now FTW holds ${held} to keep within the battery's or the home's limits.`;
  } else if (stale) {
    constraint = "The schedule is old, so FTW is using safe live balancing";
  }
  if (cautionOff && (clamps.length || stale)) constraint = cautionCopy + ' ' + constraint;
  if (visibleWarnings) constraint = visibleWarnings + ' ' + constraint;

  const finalAction = actions[actions.length - 1];
  // The plan reaches as far as the published prices, and says how far.
  const forecast = {
    label: cautionOff ? "Expected solar and home use" : "Published prices",
    detail: finalAction
      ? `Plan until ${formatPlanEnd(finalAction.slot_start_ms + (finalAction.slot_len_min || 15) * 60_000)}`
      : "The plan reaches as far as the published prices",
  };
  if (cautionOff) {
    forecast.detail = `FTW will try to include the extra margin when it replans. ${forecast.detail}`;
  }
  if (learning) forecast.learning = LEARNING_LINE;
  // Expected charge follows the next step. Charging the car reports that
  // car's planned SoC. The home battery on the same slot (start SoC in
  // the header) is a different number — a car at 76% must not read as
  // 24% after the next charge.
  const evStep = next && plannedEVWatts(next) > 100;
  const car = carChargeForecast(actions, next);
  const where = car ? " in the car" : (evStep ? " in the home battery" : "");
  const nextFrac = car ? car.nextSoc : (next ? next.soc : null);
  const finalFrac = car ? car.finalSoc : (finalAction ? finalAction.soc : null);
  const nextSocPct = socPercent(nextFrac);
  const finalSocPct = socPercent(finalFrac);
  const soc = (hasBattery || car)
    ? {
        label: nextSocPct != null
          ? `${nextSocPct.toFixed(0)}%${where} after next step`
          : "—",
        detail: finalSocPct != null
          ? `${finalSocPct.toFixed(0)}%${where} at the end of the plan`
          : (car ? "No car charge forecast for the rest of the plan" : "No battery forecast available"),
      }
    : null;

  const solverName = [solver.engine, solver.backend].filter(Boolean).join(" / ") ||
    "FTW planner";

  // When the batteries are not doing what this quarter planned, the card
  // says what they do and why. It must not read "Charging, now" over a
  // battery that discharges.
  const offPlan = planNowWords(status.plan_now);

  return {
    state: offPlan && state.key === "active"
      ? { key: "off_plan", label: "Not as planned", tone: "idle" }
      : state,
    next: offPlan
      ? { label: "Now", action: offPlan.now, time: offPlan.plan }
      : {
          action: actionLabel(next, hasBattery),
          time: next
            ? isNow
              ? `Now, until ${formatClock(nextEnd)}`
              : `At ${formatClock(next.slot_start_ms)}`
            : "No action inside the current horizon",
        },
    // A home without a battery has nothing to explain about a quiet step.
    reason: offPlan
      ? [offPlan.why, offPlan.then].filter(Boolean).join(" ")
      : (!hasBattery && next && !meaningful(next) ? "" : readableReason(next && next.reason)),
    constraint,
    warningDetails: cautionOff ? cautionWarnings.join('\n\n') : '',
    forecast,
    soc,
    planner: {
      label: solver.fallback ? "Built-in fallback" : solverName,
      detail: solver.fallback
        ? readableReason(solver.fallback_reason || "Primary solver unavailable")
        : solver.status
          ? `Plan result: ${readableReason(solver.status)}`
          : "Plan passed FTW validation",
    },
  };
}
