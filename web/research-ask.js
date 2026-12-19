// The one-time research question on the Overview. The box asks once: either
// answer ends the question (GET /api/research/share says asked), and
// Settings → FTW app → Research keeps the choice after that. Both answers
// carry the same weight on screen, because a yes only counts when no is as
// easy (Fredrik, 1 December 2026: make it clear we appreciate it, and easy).

export const PRIVACY_URL = "https://ftw.energy/privacy#research";

// Sharing sends the home's data out, so a box with an owner asks this page
// to prove it is the owner's first. An owner who never chose a house
// password, and has no code on the box, answers in the FTW app, whose
// pairing is that proof (Viktor, 18 December 2026).
export const SIGN_IN_FIRST = "Not saved: this page is not signed in. Answer in the FTW app on your phone, or sign in here with the house password or the box's claim code.";

// SignInNeeded is the box's refusal of a page that has not signed in.
export class SignInNeeded extends Error {
  constructor() {
    super(SIGN_IN_FIRST);
    this.name = "SignInNeeded";
  }
}

// shouldAsk is the whole rule: the box has the feature, no partner controls
// the site, the owner shares nothing yet and has not answered.
export function shouldAsk(status) {
  return !!status && status.allowed === true && status.sharing === false && status.asked === false;
}

function button(doc, text, onClick) {
  const b = doc.createElement("button");
  b.type = "button";
  b.className = "btn-ghost research-ask-answer";
  b.textContent = text;
  b.addEventListener("click", onClick);
  return b;
}

export function paintResearchAsk(doc, card, status, answer) {
  if (!card) return;
  if (!shouldAsk(status)) {
    card.hidden = true;
    card.replaceChildren();
    return;
  }
  const title = doc.createElement("h3");
  title.textContent = "Help FTW plan better";
  const body = doc.createElement("p");
  body.textContent = "Share your home's energy data with FTW research. It trains better forecasts and plans for every home. We'd really appreciate it.";
  const error = doc.createElement("p");
  error.className = "research-ask-error";
  error.hidden = true;
  const actions = doc.createElement("div");
  actions.className = "research-ask-actions";
  const reply = (sharing) => () => {
    actions.querySelectorAll("button").forEach((b) => { b.disabled = true; });
    answer(sharing)
      .then((next) => paintResearchAsk(doc, card, next, answer))
      .catch((e) => {
        if (e instanceof SignInNeeded) {
          // Not an error the owner made: say where the answer can go.
          body.textContent = SIGN_IN_FIRST;
          error.hidden = true;
        } else {
          error.textContent = (e && e.message) || "The box did not take the answer. Try again.";
          error.hidden = false;
        }
        actions.querySelectorAll("button").forEach((b) => { b.disabled = false; });
      });
  };
  const link = doc.createElement("a");
  link.href = PRIVACY_URL;
  link.target = "_blank";
  link.rel = "noopener";
  link.textContent = "What goes";
  actions.append(button(doc, "Share", reply(true)), button(doc, "Not now", reply(false)), link);
  card.replaceChildren(title, body, actions, error);
  card.hidden = false;
}

async function readStatus(fetchFn) {
  const r = await fetchFn("/api/research/share", { cache: "no-store" });
  return r.ok ? r.json() : null;
}

async function postAnswer(fetchFn, sharing) {
  const r = await fetchFn("/api/research/share", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ sharing }),
  });
  if (r.status === 401) throw new SignInNeeded();
  const body = await r.json().catch(() => null);
  if (!r.ok) throw new Error((body && body.error) || "The box did not take the answer.");
  return body;
}

export async function mountResearchAsk(doc, fetchFn) {
  const card = doc.getElementById("research-ask");
  if (!card) return;
  try {
    const status = await readStatus(fetchFn);
    paintResearchAsk(doc, card, status, (sharing) => postAnswer(fetchFn, sharing));
  } catch {
    card.hidden = true;
  }
}

if (typeof document !== "undefined" && typeof fetch === "function") {
  mountResearchAsk(document, fetch.bind(globalThis));
}
