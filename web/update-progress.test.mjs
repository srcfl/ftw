import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const badge = readFileSync(new URL("./update-badge.js", import.meta.url), "utf8");
const setupPage = readFileSync(new URL("./setup.html", import.meta.url), "utf8");

test("update UI resumes work and shows each server phase", () => {
  assert.match(badge, /_resumeUpdateStatus\(\)/);
  assert.match(badge, /phase_started_at/);
  assert.match(badge, /progress_current/);
  assert.match(badge, /progress_total/);
  assert.match(badge, /Unpacking and checking release/);
  assert.match(badge, /This step:/);
  assert.match(badge, /written, total unknown/);
  assert.match(badge, /No new measured progress for/);
  assert.doesNotMatch(badge, /Large history databases can take several minutes/);
  assert.match(badge, /if \(!this\._info\) return this\._versionLoadingHTML\(\)/);
  assert.match(badge, /return this\._versionHTML\(info\)/);
  assert.match(badge, /Total:/);
  assert.doesNotMatch(badge, /rollback point|full history backup/);
});

// The welcome step's line, rendered by the real component.
async function setupLine(answer, status = 200) {
  const el = new UpdateCheck();
  fetchAnswer = () => Promise.resolve(new Response(JSON.stringify(answer), { status }));
  await el._check();
  return { hidden: el.classList.has("hidden"), html: el.shadowRoot.innerHTML };
}
let fetchAnswer;
let UpdateCheck;
test.before(async () => {
  globalThis.HTMLElement = class {
    constructor() {
      const names = new Set();
      this.classList = {
        add: (n) => names.add(n),
        has: (n) => names.has(n),
        toggle: (n, on) => (on ? names.add(n) : names.delete(n)),
      };
    }
    attachShadow() { return (this.shadowRoot = { innerHTML: "" }); }
  };
  globalThis.CSSStyleSheet = class { replaceSync() {} };
  globalThis.customElements = { define: (_name, cls) => { UpdateCheck = cls; }, get: () => undefined };
  globalThis.fetch = (...args) => fetchAnswer(...args);
  await import("./components/ftw-update-check.js");
});

const newer = { native: true, update_available: true, skipped: false, current: "v0.205.1-beta.1", latest: "v0.205.2-beta.1" };

test("setup names a newer release and where to install it on every box", async () => {
  const { hidden, html } = await setupLine(newer);
  assert.equal(hidden, false);
  assert.match(html, /v0\.205\.2-beta\.1 is out\. Update after setup, under More → Version\./);
  // A box has no terminal to run ftw update in, and the line asks nothing.
  assert.doesNotMatch(html, /ftw update|<button/);
});

test("setup says nothing about releases when there is none to install", async () => {
  for (const [answer, status] of [
    [{ ...newer, update_available: false }, 200],
    [{ ...newer, skipped: true }, 200],
    [{ ...newer, native: false }, 200],
    [{ error: "self-update disabled" }, 503],
  ]) {
    assert.deepEqual(await setupLine(answer, status), { hidden: true, html: "" });
  }
});

test("a newer release never hides the welcome step", () => {
  assert.doesNotMatch(setupPage, /:has\(ftw-update-check/);
  assert.ok(setupPage.indexOf("<ftw-update-check>") > setupPage.indexOf(">Get started</button>"));
});

test("a failed GitHub check retries a few times instead of waiting three hours", () => {
  assert.match(badge, /ERROR_RETRY_DELAYS_MS = \[30 \* 1000, 90 \* 1000, 180 \* 1000\]/);
  assert.match(badge, /_scheduleErrorRetry\(\)/);
  assert.match(badge, /this\._refresh\(true\)/);
});

test("optimizer fallback is visible in the global header", () => {
  assert.match(badge, /Planner fallback active/);
  // The header mark labels itself from the same warning title it shows on
  // hover; header-status-marks.test.mjs drives the rendered states.
  assert.match(badge, /class="mark warning"[^`]*aria-label="\$\{escapeHTML\(warningTitle\)\}"/);
  assert.match(badge, /optimizer\.fallback_reason \|\| optimizer\.health_error/);
});
