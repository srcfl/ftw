import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { batteryPresent, derivePlanBrief, forecastStillLearning, unavailablePlannerCopy } from "./plan-brief.js";

const now = new Date(2026, 6, 24, 10, 7, 0, 0).getTime();
const slot = (offsetMinutes, overrides = {}) => ({
  slot_start_ms: now + offsetMinutes * 60_000,
  slot_len_min: 15,
  battery_w: 0,
  loadpoint_w: 0,
  pv_limit_w: 0,
  reason: "scheduled",
  ...overrides,
});

describe("plan brief normalization", () => {
  it("shows the actual planning failure before a first plan exists", () => {
    const error = 'loadpoints[0].capacity_wh must be finite and greater than zero';
    const brief = derivePlanBrief({ enabled: true, planning: { error },
      status: { mode: 'planner_arbitrage', bat_soc: 0.84 }, now });
    assert.equal(brief.state.label, 'Cannot plan');
    assert.equal(brief.reason, error);
    assert.equal(brief.planner.detail, error);
    assert.doesNotMatch(brief.next.action, /Preparing/);
  });

  it("keeps a capped charger warning beside an active plan", () => {
    const warning = 'Charger "Easee": charging steps above the 11000 W limit were reduced to 11000 W.';
    const brief = derivePlanBrief({ enabled: true, plan: { actions: [slot(-7)] },
      planning: { warnings: [warning] }, status: { mode: 'planner_arbitrage' }, now });
    assert.equal(brief.state.key, 'active');
    assert.match(brief.constraint, /Easee.*11000 W/);
    assert.doesNotMatch(brief.constraint, /schedule is old/);
  });

  it("does not label a new pending attempt as a previous failure", () => {
    const brief = derivePlanBrief({ enabled: true, planning: { error: 'old error', replanning: true }, now });
    assert.equal(brief.state.key, 'preparing');
    assert.doesNotMatch(brief.reason, /old error/);
  });

  it("describes planner-off operation as manual and omits battery copy when absent", () => {
    const brief = derivePlanBrief({
      enabled: false,
      plan: null,
      status: { mode: "self_consumption", drivers: {} },
      now,
    });

    assert.deepEqual(brief.state, {
      key: "manual",
      label: "Manual",
      tone: "idle",
    });
    assert.equal(brief.next.action, "Manual control is active");
    // Both manual sentences name the button that actually exists on the
    // card. There is no strategy picker to send anyone to any more.
    assert.match(brief.next.time, /Use the plan/);
    assert.equal(brief.soc, null);
  });

  it("keeps the current battery charge visible while the planner is off", () => {
    const brief = derivePlanBrief({
      enabled: false,
      plan: null,
      status: { mode: "idle", bat_soc: 0.72 },
      now,
    });

    assert.equal(brief.soc.label, "72% now");
    assert.match(brief.soc.detail, /active plan/);
  });

  it("uses a preparing state before the first validated schedule exists", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: null,
      status: { mode: "planner_passive_arbitrage", bat_soc: 0.44 },
      now,
    });

    assert.equal(brief.state.key, "preparing");
    assert.equal(brief.next.action, "Preparing the first plan");
    assert.match(brief.constraint, /No schedule/);
    assert.equal(brief.forecast.label, "Inputs pending");
  });

  it("chooses the live meaningful action for an active plan", () => {
    const plan = {
      actions: [
        slot(-7, { battery_w: 2400, soc: 0.48 }),
        slot(8, { battery_w: 0, soc: 0.49 }),
      ],
      solver: { engine: "cvxpy", backend: "osqp", status: "optimal" },
    };
    const brief = derivePlanBrief({
      enabled: true,
      plan,
      status: { mode: "planner_passive_arbitrage", bat_soc: 0.46 },
      now,
    });

    assert.equal(brief.state.key, "active");
    assert.equal(brief.next.action, "Charge battery at 2.4 kW");
    assert.match(brief.next.time, /^Now, until /);
    assert.equal(brief.reason, "Regular schedule refresh");
    assert.equal(brief.constraint, "");
    assert.equal(brief.soc.label, "48% after next step");
    assert.equal(brief.planner.label, "cvxpy / osqp");
  });

  it("marks a valid schedule ready when a manual mode is currently selected", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(8)], solver: {} },
      status: { mode: "idle" },
      now,
    });

    assert.equal(brief.state.key, "ready");
    assert.equal(brief.state.label, "Plan ready");
  });

  it("makes stale-plan fallback and its safety reason explicit", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(8)], solver: {} },
      status: { mode: "planner_arbitrage", plan_stale: true },
      now,
    });

    assert.deepEqual(brief.state, {
      key: "stale",
      label: "Fallback active",
      tone: "warn",
    });
    assert.match(brief.constraint, /schedule is old/);
  });

  it("shows the Core planner as an ordinary active plan, not a fallback", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [slot(-7, { battery_w: 2400, soc: 0.48 }), slot(8)],
        solver: {
          engine: "core",
          backend: "dp",
          status: "optimal",
          soc_levels: 201,
          action_levels: 401,
        },
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.46 },
      now,
    });

    assert.equal(brief.state.key, "active");
    assert.equal(brief.state.label, "Plan active");
    assert.equal(brief.planner.label, "core / dp");
    assert.equal(brief.planner.detail, "Plan result: Optimal");
  });

  it("names the built-in solver fallback without losing its reason", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [slot(8)],
        solver: {
          fallback: true,
          fallback_reason: "worker unavailable",
        },
      },
      status: { mode: "planner_arbitrage" },
      now,
    });

    assert.equal(brief.state.key, "fallback");
    assert.equal(brief.state.label, "Built-in plan active");
    assert.equal(brief.planner.label, "Built-in fallback");
    assert.equal(brief.planner.detail, "Worker unavailable");
  });

  it("says when the plan does without the forecast caution the household chose", () => {
    const warning = "Forecast caution is invalid; using the point forecast: pv_uncertainty_w must be finite and non-negative";
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(8), slot(23)], solver: {}, caution_off: true },
      planning: { warnings: [warning] },
      status: { mode: "planner_arbitrage" },
      now,
    });

    assert.equal(brief.state.key, "caution_off");
    assert.equal(brief.state.label, "Plan without extra forecast margin");
    assert.equal(brief.state.tone, "warn");
    assert.equal(brief.forecast.label, "Expected solar and home use");
    assert.match(brief.forecast.detail, /try to include the extra margin when it replans\. Plan until /);
    assert.match(brief.constraint, /without an extra margin for forecast errors/);
    assert.match(brief.constraint, /Battery and grid limits still apply/);
    assert.doesNotMatch(brief.constraint, /pv_uncertainty_w|point forecast/);
    assert.equal(brief.warningDetails, warning);

    const kept = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(8)], solver: {} },
      status: { mode: "planner_arbitrage" },
      now,
    });
    assert.equal(kept.state.key, "active");
    assert.equal(kept.forecast.label, "Published prices");
    assert.equal(kept.warningDetails, "");
  });

  it("does not warn about the missing margin while FTW still learns the home", () => {
    // A first plan on a new box: caution takes its margin from priors and
    // its alternative fails replay, so the box runs the valid point plan.
    const caution = "Forecast caution could not retain the point plan's limits and departure goals; using the point forecast: forecast caution requires extra house load to obey site policy: slot 8 violates mode passive_arbitrage: baseline_grid_w=1720.5 grid_w=-204.5 battery_w=-1925";
    const charger = 'Charger "Easee": charging steps above the 11000 W limit were reduced to 11000 W.';
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(-7)], caution_off: true, solver: {} },
      planning: { warnings: [caution, charger] },
      status: { mode: "planner_passive_arbitrage" },
      learning: true,
      now,
    });
    assert.equal(brief.state.key, "active");
    assert.equal(brief.forecast.label, "Published prices");
    assert.doesNotMatch(brief.forecast.detail, /extra margin/);
    assert.equal(brief.forecast.learning, "FTW learns your home over the first days.");
    assert.doesNotMatch(brief.constraint, /margin|Forecast caution|baseline_grid_w/);
    assert.match(brief.constraint, /Easee.*11000 W/);
    assert.equal(brief.warningDetails, "");
  });

  it("keeps charger limits and live safety adjustments visible beside forecast details", () => {
    const caution = "Forecast caution could not retain the point plan's limits and departure goals; using the point forecast: slot 2 violates mode passive_arbitrage: baseline_grid_w=1250.331892180 grid_w=-437.616126263 battery_w=-1687.948054443";
    const charger = 'Charger "Easee": charging steps above the 11000 W limit were reduced to 11000 W.';
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(-7)], caution_off: true },
      planning: { warnings: [caution, charger] },
      status: { mode: "planner_passive_arbitrage", dispatch: [{ driver: "battery", clamped: true, target_w: 1800 }] },
      now,
    });
    assert.match(brief.constraint, /Easee.*11000 W/);
    assert.match(brief.constraint, /For now FTW holds battery at 1.8 kW charge to keep within/);
    assert.doesNotMatch(brief.constraint, /slot 2|baseline_grid_w|battery_w/);
    assert.equal(brief.warningDetails, caution);
  });

  it("explains the missing margin even when Core supplies no technical warning", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(-7)], caution_off: true },
      status: { mode: "planner_arbitrage", plan_stale: true },
      now,
    });
    assert.equal(brief.state.key, "stale");
    assert.match(brief.constraint, /without an extra margin/);
    assert.match(brief.constraint, /schedule is old/);
    assert.equal(brief.warningDetails, "");
  });

  it("surfaces active safety clamps and how far the published prices reach", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [
          slot(8),
          slot(23),
        ],
        solver: {},
      },
      status: {
        mode: "planner_arbitrage",
        dispatch: [{ driver: "battery", clamped: true, target_w: 1800 }],
      },
      now,
    });

    assert.match(brief.constraint, /For now FTW holds battery at 1.8 kW charge to keep within/);
    assert.equal(brief.forecast.label, "Published prices");
    assert.match(brief.forecast.detail, /^Plan until \S+ 10:45$/);
  });

  it("names a plan that ends at midnight by the day it ends", () => {
    // The last slot starts at 23:45, so the published prices run to midnight.
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(8), slot(818)], solver: {} },
      status: { mode: "planner_arbitrage" },
      now,
    });
    const today = new Date(now).toLocaleDateString(undefined, { weekday: "short" });
    assert.equal(brief.forecast.detail, `Plan until ${today} 24:00`);
  });

  it("does not tell a user who already picked a planner mode to pick a strategy", () => {
    const brief = derivePlanBrief({
      enabled: false,
      unavailableReason: "no-battery-capacity",
      plan: null,
      status: { mode: "planner_passive_arbitrage", bat_soc: 0.4 },
      now,
    });

    assert.equal(brief.state.key, "blocked");
    assert.equal(brief.state.label, "Cannot plan");
    assert.match(brief.next.action, /controllable battery/);
    assert.match(brief.next.time, /Devices/);
    // A house with no controllable battery is not one button away from a
    // plan, so it must not be told to press one.
    assert.doesNotMatch(brief.next.time, /Use the plan/);
    assert.doesNotMatch(brief.planner.detail, /Use the plan/);
    assert.equal(brief.soc.label, "40% now");
  });

  it("names a missing price source instead of asking for another strategy click", () => {
    const brief = derivePlanBrief({
      enabled: false,
      unavailableReason: "no-price-provider",
      status: { mode: "planner_arbitrage" },
      now,
    });

    assert.equal(brief.state.key, "blocked");
    assert.match(brief.next.action, /electricity prices/);
    assert.match(brief.next.time, /Settings → Price/);
  });

  it("reports the car's planned charge when the next step charges the EV", () => {
    // Home battery starts near 17% and ends near 10%. The car is at 76%
    // and the plan delivers about 3.8 kWh into an 86.5 kWh pack, so the
    // briefing must follow loadpoint_soc (~79% then ~80%), not soc.
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        initial_soc: 0.17,
        actions: [
          slot(68, {
            loadpoint_w: 11000,
            loadpoint_soc: 0.792,
            soc: 0.24,
            reason: "cheap_grid",
          }),
          slot(233, {
            loadpoint_w: 4400,
            loadpoint_soc: 0.804,
            soc: 0.20,
          }),
          slot(800, { soc: 0.10 }),
        ],
        solver: { engine: "native", backend: "fleet_milp_rust", status: "feasible" },
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.17 },
      now,
    });

    assert.equal(brief.next.action, "Charge EV at 11.0 kW");
    assert.equal(brief.soc.label, "79% in the car after next step");
    assert.equal(brief.soc.detail, "80% in the car at the end of the plan");
    assert.doesNotMatch(`${brief.soc.label} ${brief.soc.detail}`, /24%|10%/);
  });

  it("follows the charging car when another car's SoC is the scalar field", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [
          slot(30, {
            loadpoint_power_w: { other: 0, garage: 11000 },
            loadpoint_soc_by_id: { other: 0.40, garage: 0.792 },
            loadpoint_soc: 0.40,
            soc: 0.24,
          }),
          slot(200, {
            loadpoint_power_w: { other: 0, garage: 0 },
            loadpoint_soc_by_id: { other: 0.40, garage: 0.804 },
            loadpoint_soc: 0.40,
            soc: 0.10,
          }),
        ],
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.17 },
      now,
    });

    assert.equal(brief.soc.label, "79% in the car after next step");
    assert.equal(brief.soc.detail, "80% in the car at the end of the plan");
  });

  it("does not collapse two charging cars into one expected charge", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [
          slot(30, {
            loadpoint_power_w: { a: 7000, b: 7000 },
            loadpoint_soc_by_id: { a: 0.50, b: 0.90 },
            loadpoint_soc: 0.50,
            soc: 0.24,
          }),
        ],
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.17 },
      now,
    });

    assert.equal(brief.next.action, "Charge EV at 14.0 kW");
    assert.equal(brief.soc.label, "24% in the home battery after next step");
    assert.equal(brief.soc.detail, "24% in the home battery at the end of the plan");
  });

  it("names the home battery when an EV step has no car SoC", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [
          slot(30, { loadpoint_w: 11000, soc: 0.24 }),
          slot(800, { soc: 0.10 }),
        ],
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.17 },
      now,
    });

    assert.equal(brief.soc.label, "24% in the home battery after next step");
    assert.equal(brief.soc.detail, "10% in the home battery at the end of the plan");
  });

  it("keeps the home-battery forecast when the next step is not the car", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [
          slot(-7, { battery_w: -2400, soc: 0.48 }),
          slot(60, { loadpoint_w: 11000, loadpoint_soc: 0.80, soc: 0.40 }),
        ],
      },
      status: { mode: "planner_arbitrage", bat_soc: 0.50 },
      now,
    });

    assert.equal(brief.next.action, "Use battery at 2.4 kW");
    assert.equal(brief.soc.label, "48% after next step");
    assert.equal(brief.soc.detail, "40% at the end of the plan");
  });

  it("shows the car forecast on a site with no home battery", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: {
        actions: [slot(30, { loadpoint_w: 11000, loadpoint_soc: 0.79 })],
      },
      status: { mode: "planner_arbitrage", drivers: {} },
      now,
    });

    assert.equal(brief.soc.label, "79% in the car after next step");
    assert.equal(brief.soc.detail, "79% in the car at the end of the plan");
  });

  it("keeps the manual brief when a manual mode is selected and the planner is off", () => {
    const brief = derivePlanBrief({
      enabled: false,
      unavailableReason: "planner-disabled",
      status: { mode: "self_consumption" },
      now,
    });

    assert.equal(brief.state.key, "manual");
    assert.equal(brief.next.action, "Manual control is active");
  });

  it("never sends anyone to Settings to turn the planner on", () => {
    // "Use the plan" turns it on itself.
    for (const mode of ["self_consumption", "planner_passive_arbitrage"]) {
      const brief = derivePlanBrief({ enabled: false, unavailableReason: "planner-disabled", status: { mode }, now });
      const words = [brief.next.action, brief.next.time, brief.reason, brief.planner.detail].join(" ");
      assert.doesNotMatch(words, /Settings/, mode);
      assert.match(words, /Use the plan/, mode);
    }
    for (const field of ["nextStep", "why", "detail"]) {
      assert.doesNotMatch(unavailablePlannerCopy("planner-disabled")[field], /Settings/);
    }
  });

  it("names what is missing in a manual mode too, where a tap cannot help", () => {
    const brief = derivePlanBrief({ enabled: false, unavailableReason: "no-price-provider", status: { mode: "self_consumption" }, now });
    assert.equal(brief.state.key, "blocked");
    assert.match(brief.next.time, /Settings → Price/);
  });
});

describe("plan brief for a home without a battery", () => {
  // Energyplan plans a home with no battery and still fills soc with 0.
  const plan = { capacity_wh: 0, initial_soc: 0, actions: [slot(-5, { soc: 0, reason: "idle" }), slot(10, { soc: 0 })], solver: {} };

  it("does not talk about a battery", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_passive_arbitrage", drivers: { p1: { meter_w: 850 } } } });
    assert.equal(brief.next.action, "No change planned");
    assert.equal(brief.soc, null);
    assert.equal(batteryPresent({ drivers: { p1: { meter_w: 850 } } }, plan), false);
  });

  it("has no reason to give for a quiet step, and no battery to blame", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_passive_arbitrage" } });
    assert.equal(brief.reason, "");
    const off = derivePlanBrief({ enabled: false, unavailableReason: "planner-disabled", now, status: { mode: "self_consumption" } });
    assert.doesNotMatch(off.reason, /battery/);
  });

  it("keeps the battery when one reports, whatever the plan says", () => {
    assert.equal(batteryPresent({ bat_soc: 0.4 }, plan), true);
  });
});

describe("plan brief right after the owner starts the plan", () => {
  const error = "Waiting for an online battery with capacity and charge level";

  it("reads the box's first try as preparing, and says what it waits for", () => {
    const brief = derivePlanBrief({ enabled: true, plan: null, now, planning: { error }, starting: true,
      status: { mode: "planner_passive_arbitrage" } });
    assert.equal(brief.state.key, "preparing");
    assert.equal(brief.constraint, error);
  });

  it("calls a new plan ready, not old, until the control loop takes it", () => {
    const plan = { actions: [slot(-5), slot(10)], solver: {} };
    const status = { mode: "planner_passive_arbitrage", plan_stale: true };
    const starting = derivePlanBrief({ enabled: true, plan, now, status, starting: true });
    assert.equal(starting.state.key, "ready");
    assert.doesNotMatch(starting.constraint, /old/);
    assert.equal(derivePlanBrief({ enabled: true, plan, now, status }).state.key, "stale");
  });

  it("still reports the failure on any other visit", () => {
    const brief = derivePlanBrief({ enabled: true, plan: null, now, planning: { error },
      status: { mode: "planner_passive_arbitrage" } });
    assert.equal(brief.state.label, "Cannot plan");
  });
});

describe("plan brief while FTW learns the home", () => {
  const plan = { actions: [slot(-5), slot(10)], solver: {} };
  const line = "FTW learns your home over the first days.";

  it("says so where the plan explains its forecast", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_passive_arbitrage" }, learning: true });
    assert.equal(brief.forecast.learning, line);
    const preparing = derivePlanBrief({ enabled: true, plan: null, now, status: { mode: "planner_passive_arbitrage" }, learning: true });
    assert.equal(preparing.forecast.learning, line);
  });

  it("says nothing once the models are ready, or while the planner is off", () => {
    assert.equal(derivePlanBrief({ enabled: true, plan, now, status: {} }).forecast.learning, undefined);
    assert.equal(derivePlanBrief({ enabled: false, now, status: { mode: "self_consumption" }, learning: true }).forecast.learning, undefined);
  });

  it("reads learning from the box's model status", () => {
    const model = (status, enabled = true) => ({ enabled, learning: { status } });
    assert.equal(forecastStillLearning(model("cold_start"), model("ready")), true);
    assert.equal(forecastStillLearning(model("ready"), model("learning")), true);
    assert.equal(forecastStillLearning(model("ready"), model("ready")), false);
    assert.equal(forecastStillLearning(model("unavailable"), null), false);
    assert.equal(forecastStillLearning(model("learning", false), { enabled: false }), false);
  });
});

describe("plan brief beside what happens now", () => {
  const plan = { actions: [slot(-5, { battery_w: 2595, reason: "absorb PV surplus" })], solver: {} };
  const offPlan = { status: "off_plan", why: "less_solar", battery_w: -1231, planned_battery_w: 2595, pv_w: -1392, planned_pv_w: -3814 };

  it("says what the battery does and why when it is not the plan", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_arbitrage", plan_now: offPlan } });
    assert.equal(brief.state.label, "Not as planned");
    assert.equal(brief.next.label, "Now");
    assert.equal(brief.next.action, "Discharging 1.2 kW");
    assert.equal(brief.next.time, "The plan said: charge 2.6 kW");
    assert.equal(brief.reason, "The sun gives 1.4 kW; the forecast said 3.8 kW. The battery covers the home, so you buy less.");
  });

  it("does not call an off-grid plan active or as planned", () => {
    const brief = derivePlanBrief({
      enabled: true, plan, now,
      status: {
        mode: "planner_arbitrage",
        control_authority: "inverter",
        control_suspended_reason: "off_grid",
        plan_now: { status: "as_planned", why: "" },
        grid_state: { state: "off_grid", reports: [{ driver: "foxess", state: "off_grid" }] },
      },
    });
    assert.equal(brief.state.key, "suspended");
    assert.equal(brief.state.label, "Plan paused");
    assert.match(brief.reason, /FoxESS is controlling the site/);
    assert.doesNotMatch(`${brief.state.label} ${brief.next.action} ${brief.reason}`, /Plan active|as planned/);
  });

  it("keeps the plan's own words while it holds", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_arbitrage", plan_now: { ...offPlan, status: "as_planned", why: "" } } });
    assert.equal(brief.state.label, "Plan active");
    assert.match(brief.next.time, /^Now, until /);
  });

  it("does not hide a stale plan behind the comparison", () => {
    const brief = derivePlanBrief({ enabled: true, plan, now, status: { mode: "planner_arbitrage", plan_stale: true, plan_now: offPlan } });
    assert.equal(brief.state.label, "Fallback active");
  });
});

describe("plan brief limit wording", () => {
  it("says a device held at 0 W is held still, not that safety adjusted it", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(-7)] },
      status: { mode: "planner_passive_arbitrage", dispatch: [{ driver: "solis", clamped: true, target_w: 0 }] },
      now,
    });
    assert.equal(brief.constraint, "For now FTW holds solis still to keep within the battery's or the home's limits.");
    assert.doesNotMatch(brief.constraint, /Safety/);
  });

  it("calls a held device with no driver name a device, since it may be the charger", () => {
    const brief = derivePlanBrief({
      enabled: true,
      plan: { actions: [slot(-7)] },
      status: { mode: "planner_passive_arbitrage", dispatch: [{ clamped: true, target_w: 0 }] },
      now,
    });
    assert.equal(brief.constraint, "For now FTW holds a device still to keep within the battery's or the home's limits.");
  });
});

describe("a box set up to only measure", () => {
  it("says FTW only measures and where control is turned on, not manual control", () => {
    for (const enabled of [false, true]) {
      const brief = derivePlanBrief({
        enabled,
        plan: null,
        status: { mode: "self_consumption", control_authority: "none", control_suspended_reason: "measurement_only", bat_soc: 0.05, drivers: {} },
      });
      assert.equal(brief.state.key, "measuring");
      assert.equal(brief.next.action, "FTW only measures");
      assert.match(brief.next.time, /Settings → Control/);
      assert.doesNotMatch(JSON.stringify(brief), /Manual control|Use the plan/);
    }
  });
});
