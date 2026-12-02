// The Overview card of a box with no devices. Setup with ChatGPT or Claude
// leaves the box empty, and the assistant may never connect: one already
// connected to another box keeps that box. So until a device is added, the
// card keeps both ways on in sight. Before 2 December 2026 the only prompt
// sat in the hidden Values tab, and an owner coming back saw an empty home.

const RECHECK_MS = 30_000;

// The connected assistant's name, as the box's agent list gives it.
export function assistantName(agents) {
  const row = Array.isArray(agents) ? agents[0] : null;
  if (!row) return "";
  const client = row.principal && typeof row.principal.client === "string" ? row.principal.client.trim() : "";
  return client || "Your assistant";
}

function link(doc, href, text, className) {
  const a = doc.createElement("a");
  a.href = href;
  a.className = className;
  a.textContent = text;
  return a;
}

// state: {devices: number, assistant: string}. Links stay relative, so they
// also work below Home Assistant's ingress prefix.
export function paintOverviewSetup(doc, card, state) {
  if (!card) return;
  if (!state || state.devices > 0) {
    card.hidden = true;
    card.replaceChildren();
    return;
  }
  const title = doc.createElement("h3");
  title.textContent = "Set up your box";
  const body = doc.createElement("p");
  const actions = doc.createElement("div");
  actions.className = "overview-setup-actions";
  if (state.assistant) {
    body.textContent = `${state.assistant} is connected. Ask it to set up your devices.`;
    actions.append(link(doc, "setup?step=3", "Set up step by step", "overview-setup-step"));
  } else {
    body.textContent = "No devices yet.";
    actions.append(
      link(doc, "connect", "Set up with ChatGPT or Claude", "overview-setup-go"),
      link(doc, "setup?step=3", "Set up step by step", "overview-setup-step"),
    );
  }
  card.replaceChildren(title, body, actions);
  card.hidden = false;
}

// mountOverviewSetup returns what app.js calls with each status poll's
// drivers. It reads the agent list at most every 30 seconds, and paints
// only when the card would change.
export function mountOverviewSetup(doc, fetchFn, now = () => Date.now()) {
  const card = doc.getElementById("overview-setup");
  if (!card) return () => {};
  let assistant = "";
  let checkedAt = -Infinity;
  let painted = null;
  const paint = (state) => {
    const key = JSON.stringify(state);
    if (key === painted) return;
    painted = key;
    paintOverviewSetup(doc, card, state);
  };
  return async function update(drivers) {
    const devices = drivers && typeof drivers === "object" ? Object.keys(drivers).length : 0;
    if (devices > 0) return paint({ devices, assistant: "" });
    if (now() - checkedAt >= RECHECK_MS) {
      checkedAt = now();
      try {
        const r = await fetchFn("/api/agents", { cache: "no-store" });
        const body = r.ok ? await r.json() : null;
        assistant = assistantName(body && body.agents);
      } catch {
        // Unknown: offer both ways.
      }
    }
    paint({ devices: 0, assistant });
  };
}

if (typeof document !== "undefined" && typeof fetch === "function") {
  window.FTWOverviewSetup = mountOverviewSetup(document, fetch.bind(globalThis));
}
