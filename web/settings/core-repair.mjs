const REVIEW_PATH = "/api/core-repair/review";
const INSTRUCTIONS = "https://github.com/srcfl/ftw/blob/master/docs/core-repair-lab.md";
const HA_INSTRUCTIONS = "https://github.com/srcfl/home-assistant-addons/tree/main/pilot/ftw-core-repair";
const swedish = navigator.language.startsWith("sv");
const say = (english, svenska) => swedish ? svenska : english;
const LABELS = {
  uploading: say("Uploading changes", "Skickar ändringen"),
  staged: say("Ready for review", "Klar att granska"),
  awaiting_approval: say("Waiting for your approval", "Väntar på ditt godkännande"),
  testing: say("Testing", "Testar"),
  passed: say("Test passed", "Testet gick igenom"),
  failed: say("Test failed", "Testet misslyckades"),
  stopped: say("Test stopped", "Testet avbröts"),
};

function node(parent, tag, text) {
  const element = document.createElement(tag);
  if (text) element.textContent = text;
  parent.appendChild(element);
  return element;
}

function button(parent, text) {
  const element = node(parent, "button", text);
  element.className = "btn-add";
  element.type = "button";
  return element;
}

function liveText(parent, text) {
  const element = node(parent, "p", text);
  element.className = "sys-help-secondary";
  element.setAttribute("role", "status");
  return element;
}

function textPreview(parent, label) {
  const element = node(parent, "pre");
  element.className = "sys-fleet-preview";
  element.tabIndex = 0;
  element.setAttribute("aria-label", label);
  return element;
}

function sameDraft(a, b) {
  return !!a && !!b && a.id === b.id && a.sha256 === b.sha256 &&
    a.base_commit === b.base_commit && a.suite === b.suite && a.size_bytes === b.size_bytes;
}

function describe(draft) {
  return LABELS[draft.state] || "Unknown state";
}

function setText(element, text) {
  if (element.textContent !== text) element.textContent = text;
}

function download(name, text) {
  const url = URL.createObjectURL(new Blob([text], {type: "text/plain;charset=utf-8"}));
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function mount(panel, apiFetch) {
  panel.replaceChildren();
  node(panel, "legend", say("Test a fix in FTW", "Testa en ändring i FTW"));
  node(panel, "p", say(
    "Ask your assistant to investigate and propose a fix to the FTW program. Review the change here and start a test. Your FTW box keeps running as usual.",
    "Be din assistent felsöka och föreslå en ändring i FTW-programmet. Granska ändringen här och starta ett test. Din FTW-box fortsätter att köra som vanligt."));
  const status = liveText(panel, say("Checking the test connection…", "Kontrollerar testanslutningen …"));
  const setupHelp = node(panel, "a", say("Set up the test connection", "Så ansluter du testmiljön"));
  setupHelp.href = window.FTWHomeAssistant ? HA_INSTRUCTIONS : INSTRUCTIONS;
  setupHelp.target = "_blank";
  setupHelp.rel = "noopener noreferrer";
  setupHelp.hidden = true;
  const controls = node(panel, "div");
  controls.className = "sys-help-actions";
  const refresh = button(controls, say("Refresh drafts", "Uppdatera utkast"));
  const pickerLabel = node(panel, "label", say("Proposed change", "Föreslagen ändring"));
  pickerLabel.htmlFor = "core-repair-draft";
  const picker = node(panel, "select");
  picker.id = pickerLabel.htmlFor;
  const draftPanel = node(panel, "div");
  const stateText = liveText(draftPanel, "");
  const baseText = node(draftPanel, "p");
  const hashText = node(draftPanel, "p");
  baseText.className = hashText.className = "sys-help-secondary";
  baseText.style.overflowWrap = hashText.style.overflowWrap = "anywhere";
  const review = button(draftPanel, say("Review exact patch", "Granska den föreslagna ändringen"));
  const patch = textPreview(draftPanel, "Core patch");
  const prepareCase = button(draftPanel, say("Prepare a private FTW case", "Skapa ett privat ärende i FTW"));
  const actions = node(draftPanel, "div");
  actions.className = "sys-help-actions";
  const test = button(actions, say("Approve and start test", "Godkänn och starta testet"));
  const cancel = button(actions, say("Cancel test", "Avbryt testet"));
  const discard = button(actions, say("Discard draft", "Ta bort utkastet"));
  const results = node(draftPanel, "details");
  node(results, "summary", say("Test receipt", "Testresultat"));
  const receipt = textPreview(results, "Core test receipt");
  const output = node(results, "div");
  output.className = "sys-help-actions";
  const savePatch = button(output, say("Download patch", "Hämta kodändring"));
  const saveReceipt = button(output, say("Download receipt", "Hämta testkvitto"));
  const error = liveText(panel, "");

  let draftList = [];
  let selected;
  let reviewed;
  let baseCommit;
  let available = false;
  let communityAvailable = false;
  let loading = false;
  let timer;

  function visible() {
    return panel.isConnected && !document.hidden && !panel.closest("#settings-modal.hidden");
  }

  function draw() {
    const canReview = !!selected && selected.state !== "uploading";
    const exact = sameDraft(reviewed, selected);
    const testing = selected?.state === "testing";
    const canTest = available && exact && selected.state === "awaiting_approval" &&
      selected.base_commit === baseCommit;
    const report = selected?.receipt;
    const pickerOptions = draftList.map(d => describe(d) + " · " + d.suite + " · " + d.sha256.slice(0, 12));
    if (pickerOptions.join("\n") !== Array.from(picker.options, o => o.textContent).join("\n")) {
      picker.replaceChildren();
      pickerOptions.forEach((label, index) => { node(picker, "option", label).value = String(index); });
    }
    pickerLabel.hidden = picker.hidden = draftList.length < 2;
    draftPanel.hidden = !selected;
    refresh.disabled = picker.disabled = loading;
    setupHelp.hidden = available || loading;
    if (!selected) {
      reviewed = undefined;
      results.open = false;
      return;
    }
    picker.value = String(draftList.indexOf(selected));
    setText(stateText, describe(selected) +
      (selected.state === "uploading" ? " · " + selected.received_bytes + " / " + selected.size_bytes + " bytes" : "") +
      (selected.state === "staged" ? ". Ask your assistant to request a test." : "") +
      (selected.error ? ". " + selected.error : ""));
    setText(baseText, "Core " + selected.base_commit + " · " + selected.suite + " suite");
    setText(hashText, "Patch SHA-256 " + selected.sha256);
    setText(patch, exact ? reviewed.patch : "");
    patch.hidden = !exact;
    review.hidden = !canReview || exact;
    test.hidden = selected.state !== "awaiting_approval";
    cancel.hidden = !testing;
    discard.hidden = testing;
    review.disabled = cancel.disabled = discard.disabled = loading;
    test.disabled = loading || !canTest;
    results.hidden = !report;
    if (!report) results.open = false;
    setText(receipt, typeof report === "string" ? report : report ? JSON.stringify(report, null, 2) : "");
    savePatch.disabled = !exact;
    output.hidden = selected.state !== "passed";
    prepareCase.hidden = !communityAvailable || !["passed", "failed"].includes(selected.state);
    prepareCase.disabled = loading;
  }

  async function send(action, draft) {
    const data = draft ? {action, id: draft.id, sha256: draft.sha256} : {action};
    const response = await apiFetch(REVIEW_PATH, {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify(data),
    });
    if (response.status === 401 || response.status === 403) {
      throw new Error("Open FTW as a local owner to review Core repairs.");
    }
    const body = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(body.error || "FTW could not complete this request.");
    return body;
  }

  async function list() {
    let reply;
    try {
      reply = await send("list");
    } catch (failure) {
      available = false;
      draftList = [];
      selected = undefined;
      status.textContent = say("Cannot check the test connection.", "Kunde inte kontrollera testanslutningen.");
      throw failure;
    }
    available = reply.available === true;
    communityAvailable = reply.community_available === true;
    baseCommit = reply.base_commit;
    draftList = Array.isArray(reply.drafts) ? reply.drafts : [];
    selected = draftList.find(d => sameDraft(d, selected)) || draftList[0];
    if (!sameDraft(reviewed, selected)) reviewed = undefined;
    setText(status, available ?
      (draftList.length ? say("Test connection configured.", "Testanslutningen är konfigurerad.") :
        say("Test connection configured. Ask your assistant to propose a fix.", "Testanslutningen är konfigurerad. Be din assistent föreslå en ändring.")) :
      say("No test runner or matching Core build is available for this box.", "Anslut en testmiljö som matchar versionen av FTW på den här boxen."));
  }

  async function run(operation) {
    if (loading || !panel.isConnected) return;
    loading = true;
    window.clearTimeout(timer);
    draw();
    try {
      await operation();
      error.textContent = "";
    } catch (failure) {
      error.textContent = failure.message;
    } finally {
      loading = false;
      draw();
      const pending = !selected || ["uploading", "staged", "testing"].includes(selected.state);
      if (visible() && ((available && pending) || selected?.state === "testing")) {
        timer = window.setTimeout(() => { if (visible()) run(list); }, 5000);
      }
    }
  }

  function act(action, draft) {
    run(async () => {
      try {
        await send(action, draft);
      } catch (failure) {
        try { await list(); } catch {}
        throw failure;
      }
      await list();
    });
  }

  refresh.onclick = () => run(list);
  picker.onchange = () => {
    selected = draftList[Number(picker.value)];
    reviewed = undefined;
    results.open = false;
    error.textContent = "";
    draw();
  };
  review.onclick = () => run(async () => {
    const draft = (await send("read", selected)).draft;
    if (!sameDraft(draft, selected) || typeof draft.patch !== "string" ||
      new TextEncoder().encode(draft.patch).length !== draft.size_bytes) {
      throw new Error("The patch has changed. Refresh and review it again.");
    }
    reviewed = draft;
    setText(patch, draft.patch);
    patch.hidden = false;
    patch.focus();
  });
  test.onclick = () => {
    if (available && sameDraft(reviewed, selected) && selected.state === "awaiting_approval" &&
        selected.base_commit === baseCommit) act("test", selected);
  };
  cancel.onclick = () => { if (selected?.state === "testing") act("cancel", selected); };
  discard.onclick = () => {
    if (selected && selected.state !== "testing" && window.confirm("Discard this Core repair draft?")) {
      act("discard", selected);
    }
  };
  savePatch.onclick = () => {
    if (selected?.state === "passed" && sameDraft(reviewed, selected)) {
      download("ftw-core-repair.patch", reviewed.patch);
    }
  };
  saveReceipt.onclick = () => {
    if (selected?.state === "passed" && selected.receipt) {
      download("ftw-core-repair-receipt.json", receipt.textContent + "\n");
    }
  };
  prepareCase.onclick = () => run(async () => {
    const reply = await send("prepare_case", selected);
    if (!/^[0-9a-f]{32}$/.test(reply.community_draft_id)) {
      throw new Error("FTW did not return a local case draft.");
    }
    window.location.assign("community-report.html#draft=" + reply.community_draft_id);
  });
  return run(list);
}
