const translations = {
  back: ["Back to FTW", "Tillbaka till FTW"],
  heading: ["Cases sent to FTW", "Ärenden skickade till FTW"],
  description: [
    "When you and your assistant find and test a fix, the assistant prepares a case with the code. When there is no fix yet, it can prepare a report with what it found. FTW sends a case only after you say yes, and opens a public GitHub issue for it. You can withdraw a case here.",
    "När du och din assistent hittar och testar en lösning förbereder assistenten ett ärende med koden. Finns ingen lösning än kan den förbereda en rapport med det den hittat. FTW skickar ett ärende först när du säger ja, och öppnar en publik GitHub-issue för det. Här kan du dra tillbaka ett ärende.",
  ],
  "drafts-heading": ["Waiting for your yes", "Väntar på ditt ja"],
  "cases-heading": ["Sent", "Skickade"],
  empty: ["No cases yet. Ask your assistant to prepare one when a fix works or a problem needs a report.", "Inga ärenden än. Be assistenten förbereda ett när en lösning fungerar eller ett problem behöver rapporteras."],
  fix_kind: ["Tested fix", "Testad lösning"],
  report_kind: ["Report", "Rapport"],
  summary: ["What was wrong", "Vad som var fel"],
  evidence: ["How it was tested", "Hur det testades"],
  found: ["What the assistant found", "Vad assistenten hittade"],
  driver: ["Driver", "Drivrutin"],
  core: ["Core change", "Ändring i Core"],
  version: ["Core version", "Core-version"],
  code: ["Code FTW will publish", "Kod som FTW publicerar"],
  send: ["Send to FTW", "Skicka till FTW"],
  send_confirm: [
    "FTW opens a public GitHub issue with everything shown here. Send it?",
    "FTW öppnar en publik GitHub-issue med allt som visas här. Skicka?",
  ],
  queued: ["Queued on this box", "Köad på boxen"],
  received: ["Received by FTW", "Mottagen av FTW"],
  published: ["Published", "Publicerad"],
  rejected: ["FTW could not take this case", "FTW kunde inte ta emot ärendet"],
  not_accepted: ["Not sent", "Inte skickad"],
  withdrawing: ["Withdrawal queued", "Tillbakadragande köat"],
  closed: ["FTW is not accepting cases now.", "FTW tar inte emot ärenden just nu."],
  not_enrolled: ["FTW Cloud does not know this box. Link the box again.", "FTW Cloud känner inte igen boxen. Koppla boxen igen."],
  not_linked: ["Turn on FTW Cloud to send a case.", "Slå på FTW Cloud för att skicka ett ärende."],
  retry: ["Send again", "Skicka igen"],
  refresh: ["Check status", "Kontrollera status"],
  issue: ["Open the issue", "Öppna issuen"],
  withdraw: ["Withdraw", "Dra tillbaka"],
  withdraw_confirm: [
    "Withdraw this case? FTW deletes its copy. An issue that is already public stays on GitHub.",
    "Dra tillbaka ärendet? FTW raderar sin kopia. En issue som redan är publik finns kvar på GitHub.",
  ],
  sent_state: ["Saved on the box. FTW sends it and retries if the service is offline.", "Sparat på boxen. FTW skickar det och försöker igen om tjänsten inte svarar."],
  unavailable: ["The box did not answer.", "Boxen svarade inte."],
};

const sv = navigator.language.startsWith("sv");
const text = key => translations[key]?.[sv ? 1 : 0] || key;
const element = id => document.getElementById(id);
const base = new URL("./", location.href);
let busy = false;

try {
  const savedTheme = localStorage.getItem("ftw-theme");
  document.documentElement.dataset.theme = savedTheme || (matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark");
} catch {}
document.documentElement.lang = sv ? "sv" : "en";
document.title = text("heading");
Object.keys(translations).forEach(id => {
  const node = element(id);
  if (node) node.textContent = text(id);
});

async function request(action, fields = {}) {
  const response = await fetch(new URL("api/community/cases", base), {
    method: "POST",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({action, ...fields}),
  });
  const reply = response.status === 204 ? {} : await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(reply.error || text("unavailable"));
  return reply;
}

async function run(button, work) {
  if (busy) return;
  busy = true;
  if (button) button.disabled = true;
  try {
    element("status").textContent = "";
    await work();
  } catch (error) {
    element("status").textContent = error.message || text("unavailable");
  } finally {
    busy = false;
    if (button) button.disabled = false;
  }
}

function button(label, work, primary = false) {
  const node = document.createElement("button");
  node.type = "button";
  node.className = primary ? "btn-add send" : "btn-add";
  node.textContent = text(label);
  node.onclick = () => run(node, work);
  return node;
}

function kindLabel(kind) {
  return text(kind === "report" ? "report_kind" : "fix_kind");
}

// A report names at most a driver; it carries no code.
function fixLine(fix) {
  if (fix.kind === "core") return (fix.base_commit || "").slice(0, 12) + (fix.candidate ? " · " + fix.candidate : "");
  if (!fix.driver_id) return "";
  const from = fix.base_version ? fix.base_version + " → " : "";
  return fix.driver_id + " " + from + fix.driver_version;
}

function fields(report) {
  const list = document.createElement("dl");
  for (const [label, value] of [
    ["summary", report.summary],
    [report.fix.kind === "report" ? "found" : "evidence", report.evidence],
    [report.fix.kind === "core" ? "core" : "driver", fixLine(report.fix)],
    ["version", report.box?.core_version],
  ]) {
    if (!value) continue;
    const term = document.createElement("dt");
    const description = document.createElement("dd");
    term.textContent = text(label);
    description.textContent = value;
    list.append(term, description);
  }
  return list;
}

function draftItem(draft) {
  const li = document.createElement("li");
  const title = document.createElement("h3");
  title.textContent = draft.report.title;
  const kind = document.createElement("p");
  kind.textContent = kindLabel(draft.report.fix.kind);
  li.append(title, kind, fields(draft.report));
  const source = draft.report.fix.source || draft.report.fix.patch || "";
  if (source) {
    const code = document.createElement("details");
    const summary = document.createElement("summary");
    const pre = document.createElement("pre");
    summary.textContent = text("code");
    pre.textContent = source;
    code.append(summary, pre);
    li.append(code);
  }
  li.append(button("send", async () => {
    if (!window.confirm(text("send_confirm"))) return;
    await request("send", {id: draft.id});
    await list();
    element("status").textContent = text("sent_state");
  }, true));
  return li;
}

function caseItem(one) {
  const li = document.createElement("li");
  const title = document.createElement("h3");
  title.textContent = one.title;
  const state = document.createElement("p");
  state.textContent = [kindLabel(one.kind), text(one.state), one.refused ? text(one.refused) : ""].filter(Boolean).join(" · ");
  li.append(title, state);
  if (one.state === "withdrawing") return li;
  const actions = document.createElement("div");
  actions.className = "actions";
  const issue = one.receipt?.issue_url || "";
  if (issue.startsWith("https://github.com/srcfl/")) {
    const link = document.createElement("a");
    link.href = issue;
    link.rel = "noopener noreferrer";
    link.target = "_blank";
    link.textContent = text("issue");
    actions.append(link);
  }
  if (one.state === "not_accepted") actions.append(button("retry", async () => {
    await request("retry", {id: one.id});
    await list();
  }));
  if (one.state === "received") actions.append(button("refresh", async () => {
    await request("refresh", {id: one.id});
    await list();
  }));
  actions.append(button("withdraw", async () => {
    if (!window.confirm(text("withdraw_confirm"))) return;
    await request("withdraw", {id: one.id});
    await list();
  }));
  li.append(actions);
  return li;
}

async function list() {
  const reply = await request("list");
  const drafts = reply.drafts || [];
  const cases = reply.cases || [];
  element("drafts").replaceChildren(...drafts.map(draftItem));
  element("cases").replaceChildren(...cases.map(caseItem));
  element("drafts-panel").hidden = drafts.length === 0;
  element("cases-panel").hidden = cases.length === 0;
  element("empty").hidden = drafts.length + cases.length > 0;
}

run(null, list);
