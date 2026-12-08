const translations = {
  back: ["Back to FTW", "Tillbaka till FTW"],
  heading: ["Send to FTW", "Skicka till FTW"],
  description: ["Describe what happened and review what FTW will send. You can follow the case here.", "Beskriv vad som hände och granska vad FTW skickar. Du kan följa ärendet här."],
  fallback: ["Open the report form without the box", "Öppna rapportformuläret utan boxen"],
  "draft-heading": ["From your assistant", "Från din assistent"],
  "draft-label": ["Choose a draft", "Välj ett utkast"],
  "load-draft": ["Open draft", "Öppna utkast"],
  "category-label": ["What is it about?", "Vad gäller det?"],
  "title-label": ["Short title", "Kort rubrik"],
  "observed-label": ["What happened?", "Vad hände?"],
  "expected-label": ["What did you expect?", "Vad förväntade du dig?"],
  "steps-label": ["Steps to repeat it, one per line", "Steg för att upprepa felet, ett per rad"],
  "private-note": ["Keep passwords, addresses and raw logs out of the report.", "Lämna lösenord, adresser och råa loggar utanför rapporten."],
  "public-label": ["Allow FTW to link verified facts to a public issue. Your description stays private.", "Låt FTW koppla verifierade fakta till en publik issue. Din beskrivning förblir privat."],
  "preview-button": ["Review report", "Granska rapport"],
  "review-heading": ["What FTW will send", "Det här skickar FTW"],
  "structured-label": ["Exact report data", "Exakta rapportuppgifter"],
  "review-kind": ["Category", "Kategori"],
  "review-sharing": ["Public issue", "Publikt ärende"],
  "review-sharing-yes": ["FTW may link verified facts", "FTW får koppla verifierade fakta"],
  "review-sharing-no": ["Private case only", "Enbart privat ärende"],
  "review-version": ["Core version", "Core-version"],
  "review-driver": ["Driver", "Drivrutin"],
  "isolated-pass": ["The local isolated test passed", "Det lokala testet i isolerad miljö gick igenom"],
  "isolated-fail": ["The local isolated test did not pass", "Det lokala testet i isolerad miljö gick inte igenom"],
  "review-suite": ["Test suite", "Testsvit"],
  "review-test": ["Test result", "Testresultat"],
  lookup: ["Check known solutions", "Sök kända lösningar"],
  send: ["Send reviewed report", "Skicka granskad rapport"],
  "case-heading": ["Your cases", "Dina ärenden"],
  "auto-heading": ["Automatic startup and exit reports", "Automatiska start- och avslutsrapporter"],
  "auto-description": ["Send future structured observations of Core startup failures and exits. Full logs and configuration stay on this box.", "Dela framtida strukturerade uppgifter om Core-startfel och avslut. Fullständiga loggar och konfiguration stannar på boxen."],
  "auto-label": ["Send future startup and exit observations", "Skicka framtida start- och avslutsobservationer"],
  "auto-public-label": ["Allow verified facts from these reports in public issues", "Låt FTW använda verifierade fakta från de här rapporterna i publika issues"],
  "set-auto": ["Save sharing choice", "Spara delningsval"],
  queued: ["Queued on this box", "Köad på den här boxen"],
  received: ["Received by FTW", "Mottagen av FTW"],
  rejected: ["Needs a new report", "Behöver en ny rapport"],
  paused: ["Paused", "Pausad"],
  withdrawing: ["Removal queued", "Borttagning köad"],
  refresh: ["Refresh status", "Uppdatera status"],
  withdraw: ["Remove private case", "Ta bort privat ärende"],
  withdraw_confirm: ["Remove this private case? A public issue that was already linked can remain.", "Ta bort det privata ärendet? En redan länkad publik issue kan finnas kvar."],
  link: ["Open private case link", "Öppna privat ärendelänk"],
  unavailable: ["The box is unavailable. Use the FTW form to send a report directly.", "Boxen svarar inte. Skicka rapporten direkt via FTW:s formulär."],
  no_known: ["No verified solution matched this observation.", "Ingen verifierad lösning matchade observationen."],
  queued_state: ["The reviewed report is saved. FTW will retry if the service is offline.", "Rapporten är sparad. FTW försöker igen om tjänsten är otillgänglig."],
  "update_core": ["A verified Core update is available for this case.", "En verifierad Core-uppdatering finns för ärendet."],
  "update_driver": ["A verified driver update is available for this case.", "En verifierad drivrutinsuppdatering finns för ärendet."],
  "check_connection": ["Check the connection and verify fresh readings.", "Kontrollera anslutningen och verifiera färska mätvärden."],
  "check_configuration": ["Review the affected setting and verify the result after saving.", "Granska den berörda inställningen och verifiera resultatet efter att du sparat."],
  "missing_binding": ["In Settings → Chargers, select the configured driver for the charger, then check that it reports fresh readings.", "Välj den konfigurerade drivrutinen under Inställningar → Laddare. Kontrollera sedan att laddaren rapporterar färska värden."],
  monitor: ["FTW is following this observation.", "FTW följer den här observationen."],
  known_limitation: ["This is a verified limitation for this version.", "Det är en verifierad begränsning i den här versionen."],
  issue: ["Read public issue", "Läs publik issue"],
  saved: ["Sharing choice saved.", "Delningsval sparat."],
};

const sv = navigator.language.startsWith("sv");
const text = key => translations[key]?.[sv ? 1 : 0] || key;
const element = id => document.getElementById(id);
const base = new URL("./", location.href);
const parameters = new URLSearchParams(location.hash.slice(1));
const driver = parameters.get("driver") || "";
const initialDraftID = parameters.get("draft");
let reviewed;
let sourceDraft;
let drafts = [];
let busy = false;
let formGeneration = 0;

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
if (sv) {
  [...element("category").options].forEach((option, index) => {
    option.textContent = ["Installation eller inställningar", "Enhet eller drivrutin", "Start eller krasch", "Prestanda", "Fråga eller annat problem"][index];
  });
}
if (driver || parameters.get("category") === "hardware") element("category").value = "hardware";

async function request(action, fields = {}) {
  const response = await fetch(new URL("api/community/cases", base), {
    method: "POST",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({action, ...fields}),
  });
  const reply = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(reply.error || text("unavailable"));
  return reply;
}

function invalidate() {
  formGeneration++;
  reviewed = undefined;
  element("review-section").hidden = true;
  element("known").replaceChildren();
}

function showReview(report) {
  const category = [...element("category").options].find(option => option.value === report.category);
  const fields = [
    ["review-kind", category?.textContent || report.category],
    ["title-label", report.title],
    ["observed-label", report.observed],
    ["expected-label", report.expected],
    ["steps-label", report.reproduction_steps?.join("\n")],
    ["review-version", report.evidence?.core_version],
    ["review-driver", report.evidence?.driver_id],
    ["review-suite", report.evidence?.suite],
    ["review-test", report.evidence?.test_kind === "isolated" ? text("isolated-" + report.evidence.outcome) : ""],
    ["review-sharing", text(report.public_summary ? "review-sharing-yes" : "review-sharing-no")],
  ];
  const list = element("review-fields");
  list.replaceChildren();
  for (const [label, value] of fields) {
    if (!value) continue;
    const term = document.createElement("dt");
    const description = document.createElement("dd");
    term.textContent = text(label);
    description.textContent = value;
    list.append(term, description);
  }
  element("preview").textContent = JSON.stringify(report, null, 2);
  element("review-section").hidden = false;
  list.focus();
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

function button(label, work) {
  const node = document.createElement("button");
  node.type = "button";
  node.className = "btn-add";
  node.textContent = text(label);
  node.onclick = () => run(node, work);
  return node;
}

async function list() {
  const reply = await request("list");
  drafts = reply.drafts || [];
  const draftPicker = element("drafts");
  draftPicker.replaceChildren(...drafts.map((one, index) => {
    const option = document.createElement("option");
    option.value = String(index);
    option.textContent = one.report.title;
    return option;
  }));
  element("drafts-panel").hidden = drafts.length === 0;
  element("automatic").checked = reply.automatic === true;
  element("auto-public").checked = reply.automatic_public_summary === true;
  element("auto-public").disabled = !element("automatic").checked;
  const cases = reply.cases || [];
  element("case-panel").hidden = cases.length === 0;
  element("cases").replaceChildren(...cases.map(one => {
    const li = document.createElement("li");
    li.append(document.createTextNode(one.title + " · " + text(one.state) + (one.receipt?.status ? " · " + one.receipt.status : "")));
    if (one.state === "withdrawing") return li;
    li.append(button("withdraw", async () => {
      if (!window.confirm(text("withdraw_confirm"))) return;
      await request("withdraw", {id: one.id});
      await list();
    }));
    if (one.state !== "received") return li;
    li.append(button("refresh", async () => {
      await request("refresh", {id: one.id});
      await list();
    }));
    li.append(button("link", async () => {
      const result = await request("link", {id: one.id});
      const link = document.createElement("a");
      link.href = result.link;
      link.rel = "noopener noreferrer";
      link.target = "_blank";
      link.textContent = text("link");
      li.replaceChildren(li.firstChild, link);
      link.click();
    }));
    return li;
  }));
  element("report").hidden = false;
  element("automatic-panel").hidden = false;
}

function loadDraft(selected) {
  if (!selected) return;
  sourceDraft = selected.id;
  for (const id of ["title", "category", "expected", "observed"]) element(id).value = selected.report[id] || "";
  element("steps").value = (selected.report.reproduction_steps || []).join("\n");
  element("public-summary").checked = false;
  invalidate();
}
element("load-draft").onclick = () => loadDraft(drafts[Number(element("drafts").value)]);
element("report").addEventListener("input", invalidate);
element("report").onsubmit = event => {
  event.preventDefault();
  run(element("preview-button"), async () => {
    const report = {
      category: element("category").value,
      title: element("title").value.trim(),
      observed: element("observed").value.trim(),
      expected: element("expected").value.trim(),
      reproduction_steps: element("steps").value.split("\n").map(line => line.trim()).filter(Boolean),
      public_summary: element("public-summary").checked,
    };
    const generation = formGeneration;
    const reply = await request("preview", {report, target: driver, draft_id: sourceDraft});
    if (generation !== formGeneration) return;
    reviewed = reply.draft;
    showReview(reviewed.report);
  });
};
element("lookup").onclick = () => run(element("lookup"), async () => {
  if (!reviewed) return;
  const reply = await request("lookup", {draft_id: reviewed.id});
  const entries = reply.known || [];
  const nodes = entries.map(known => {
    const li = document.createElement("li");
    const missingBinding = known.resolution_code === "check_configuration" &&
      reviewed.report.evidence?.fault_code === "missing_binding";
    li.textContent = text(missingBinding ? "missing_binding" : known.resolution_code) + " ";
    if (known.issue_url) {
      const anchor = document.createElement("a");
      anchor.href = known.issue_url;
      anchor.textContent = text("issue");
      anchor.rel = "noopener noreferrer";
      li.append(anchor);
    }
    return li;
  });
  element("known").replaceChildren(...nodes);
  if (!nodes.length) element("status").textContent = text("no_known");
});
element("send").onclick = () => run(element("send"), async () => {
  if (!reviewed) return;
  await request("send", {draft_id: reviewed.id, sha256: reviewed.sha256});
  invalidate();
  sourceDraft = undefined;
  element("report").reset();
  element("status").textContent = text("queued_state");
  await list();
});
element("automatic").onchange = () => { element("auto-public").disabled = !element("automatic").checked; };
element("set-auto").onclick = () => run(element("set-auto"), async () => {
  const auto = element("automatic").checked;
  await request("automatic", {auto, public_summary: auto && element("auto-public").checked});
  element("status").textContent = text("saved");
  await list();
});
run(null, async () => {
  await list();
  if (initialDraftID) loadDraft(drafts.find(draft => draft.id === initialDraftID));
});
