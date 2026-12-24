import assert from "node:assert/strict";
import { test } from "node:test";
import { partsView } from "./plan-parts.js";

const now = new Date(2026, 11, 20, 17, 0, 0).getTime();
const hour = 3600000;

test("no known loads, no card", () => {
  assert.equal(partsView({ consumers: [] }, null, now), null);
  assert.equal(partsView(null, null, now), null);
});

test("a running sauna shows its draw, what is expected and what was learned", () => {
  const view = partsView({
    consumers: [{
      name: "bastu", kind: "sauna", phases: [1], configured: true,
      live: { power_w: 6000, at_ms: now, running: true, since_ms: now - 20 * 60000 },
      learned: { runs: 4, typical_minutes: 52.4, typical_w: 5800, habit_quarters: 300 },
      next: [{ start_ms: now - hour / 2, end_ms: now + hour / 2, w: 6000 }, { start_ms: now + hour / 2, end_ms: now + 3 * hour / 2, w: 1000 }],
    }],
    rest_phases: { share: [0.42, 0.29, 0.29], quarters: 900 },
    score: [{ lead: "0-1h", hours: 70, days: 5, parts_mae_w: 640, house_mae_w: 1100, source: "energyplan" }],
  }, { consumer_source: "energyplan" }, now);
  const [p] = view.parts;
  assert.equal(p.kind, "Sauna");
  assert.equal(p.phases, "L1");
  assert.equal(p.state, "6.0 kW · running since 16:40");
  assert.equal(p.next, "4.0 kWh in 24 h · most 6.0 kW at 17:00");
  assert.equal(p.known, "4 runs · usually 52 min · at 5.8 kW");
  assert.equal(view.rest, "Rest of the home: L1 42% · L2 29% · L3 29%");
  assert.deepEqual(view.score, [{ lead: "Next hour", withParts: "640 W", without: "1.1 kW", used: "With", hours: 70 }]);
  assert.equal(view.notice, "");
});

test("the card says when the plan does without the learned forecast", () => {
  const view = partsView({
    consumers: [{ name: "laddbox", kind: "ev_charger", own_forecast: { windows: [] } }],
    score: [{ lead: "1-3h", hours: 70, days: 5, parts_mae_w: 900, house_mae_w: 700, source: "core" }],
  }, { consumer_source: "core" }, now);
  assert.equal(view.parts[0].state, "Sends its own forecast");
  assert.equal(view.parts[0].next, "Nothing expected");
  assert.match(view.notice, /not available/);
  assert.match(view.notice, /\(1–3 h\)/);
});
