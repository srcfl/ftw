// The dashboard banner for background work on saved history.
const count = value => Math.max(0, Number.isFinite(Number(value)) ? Number(value) : 0);
const number = value => count(value).toLocaleString("en-US");
function duration(seconds) {
  seconds = Math.max(0, Math.round(seconds));
  if (seconds < 60) return `${seconds} s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} min ${seconds % 60} s`;
  return `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
}
const escape = value => String(value ?? "").replace(/[&<>"']/g, c => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
})[c]);

export function maintenanceHTML(status, writer, { connected = true, now = Date.now() } = {}) {
  if (!status) return "";
  const failed = status.state === "failed" || !!status.last_error;
  const writeFailed = connected && !!writer?.last_error;
  if (!failed && !writeFailed && (status.state === "complete" || status.state === "not_started")) return "";
  const steps = { read_archive: "Reading saved history", copy_samples: "Preparing older readings", copy_buckets: "Preparing history summaries", verify_samples: "Verifying saved readings", verify_buckets: "Verifying history summaries", prune_samples: "Removing verified source readings", prune_buckets: "Removing verified source summaries", aggregate_legacy: "Summarizing older readings" };
  const work = status.work || {};
  const current = work[status.phase] || work.sample_archive || work.aggregate_archive || status;
  const detail = [current.file, steps[current.operation] || "", count(current.rows_done) > 0 || count(current.rows_total) > 0 ? `${number(current.rows_done)}${count(current.rows_total) > 0 ? ` of ${number(current.rows_total)}` : ""} records processed in this step` : ""].filter(Boolean).join(" · ");
  if (connected && !failed && !writeFailed) {
    if (status.state === "pending" && !detail) return "";
    if (status.state === "running" && now - count(status.started_ms) < 30000) return "";
  }
  const title = !connected ? "History status unavailable" : writeFailed ? "FTW cannot save new readings" : failed ? "Saved history needs attention" : status.state === "paused" ? "History work paused for backup" : status.state === "pending" ? "History work will continue automatically" : "Organizing saved history";
  const description = !connected ? "The box is not responding. This is its last history report."
    : writeFailed ? "FTW is retrying. If this continues, report it with the message below and your FTW version."
    : failed ? "FTW could not finish organizing saved readings. It will try again automatically. If this continues, report it with your FTW version."
    : status.state === "paused" ? "FTW will continue organizing saved readings after the backup. You do not need to do anything."
    : status.state === "pending" ? "FTW will continue organizing saved readings in the background. This keeps charts fast and storage within its limits. You do not need to do anything."
    : "FTW is organizing saved readings to keep charts fast and storage within its limits. You do not need to do anything.";
  const age = writer?.last_commit_ms ? duration(Math.max(0, now - writer.last_commit_ms) / 1000) : "";
  const writes = connected && !writeFailed && age ? `FTW saved the latest measurements ${age} ago.` : "";
  const errors = connected ? [writeFailed ? `New readings: ${writer.last_error}` : "", status.last_error ? `Saved history: ${status.last_error}` : ""].filter(Boolean) : [];
  return `<strong role="status">${escape(title)}</strong><p>${escape(description)}</p>${detail ? `<p>${escape(detail)}</p>` : ""}${writes ? `<p>${escape(writes)}</p>` : ""}${errors.map(error => `<p class="err">${escape(error)}</p>`).join("")}`;
}

let lastHealth = null;
export function updateMaintenanceBanner(health) {
  if (health) lastHealth = health;
  const saved = lastHealth?.history_storage;
  const html = maintenanceHTML(saved?.maintenance, saved?.writer, { connected: !!health });
  let banner = document.getElementById("history-maintenance-banner");
  if (!html) { banner?.remove(); return; }
  if (!banner) {
    const main = document.querySelector("main");
    if (!main) return;
    banner = document.createElement("section");
    banner.id = "history-maintenance-banner";
    banner.className = "storage-banner";
    banner.setAttribute("aria-label", "History maintenance");
    banner.style.cssText = "display:block;text-align:left;padding:12px 24px";
    main.parentNode.insertBefore(banner, main);
  }
  if (banner.innerHTML !== html) banner.innerHTML = html;
}
