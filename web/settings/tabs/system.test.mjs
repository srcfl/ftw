// node --test web/settings/tabs/system.test.mjs

import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import assert from "node:assert/strict";

globalThis.window = {};
await import("./system.js");
const { optimizerStatus, bundleDisplay, fixNotice, fixDetailsHtml, backupView } = globalThis.window.FTWSettings.tabs.system._pure;

describe("optimizerStatus", () => {
  it("shows the active Go fallback and its reason", () => {
    const got = optimizerStatus({
      configured: true,
      healthy: false,
      degraded: true,
      runtime: { version: "bundled", transport: "process" },
      active_solver: {
        engine: "go-dp",
        backend: "bellman",
        fallback: true,
        fallback_reason: "python3 not found",
      },
      last_plan_at_ms: 1234,
    });
    assert.equal(got.degraded, true);
    assert.match(got.warning, /Planner fallback active — go-dp \/ bellman/);
    assert.match(got.warning, /python3 not found/);
    assert.equal(got.lastPlanAtMs, 1234);
  });

  it("shows a worker health failure before a fallback plan exists", () => {
    const got = optimizerStatus({
      configured: true,
      healthy: false,
      health_error: "optimizer socket unavailable",
    });
    assert.equal(got.degraded, true);
    assert.match(got.warning, /Optimizer unavailable/);
    assert.match(got.warning, /optimizer socket unavailable/);
  });

  it("keeps a Core-only planner free of optimizer warnings", () => {
    assert.deepEqual(optimizerStatus({ configured: false }), {
      label: "Core planner",
      degraded: false,
      warning: "",
      lastPlanAtMs: 0,
    });
  });

  it("treats a healthy Python shadow behind a Core plan as normal", () => {
    const got = optimizerStatus({
      configured: true,
      role: "shadow",
      healthy: true,
      runtime: { version: "v2.3.0", transport: "unix" },
      active_solver: { engine: "core", backend: "dp", status: "optimal" },
      last_plan_at_ms: 99,
    });
    assert.equal(got.degraded, false);
    assert.equal(got.warning, "");
    assert.match(got.label, /shadow/);
  });
});

describe("Setup wizard", () => {
  it("offers the wizard and says that saving it replaces the settings", () => {
    const html = globalThis.window.FTWSettings.tabs.system.render({ field: () => "" });
    assert.match(html, /<legend>Setup wizard<\/legend>/);
    assert.match(html, /href="\/setup"/);
    assert.match(html, /replaces the current settings/);
  });

  it("offers a restart that says it comes back on its own", () => {
    const html = globalThis.window.FTWSettings.tabs.system.render({ field: () => "" });
    assert.match(html, /<legend>Restart<\/legend>/);
    assert.match(html, /id="sys-restart"/);
    assert.match(html, /Restart FTW/);
    assert.match(html, /comes back on its own/);
    assert.match(html, /id="sys-restart-status"/);
  });
});

describe("Ask why is gone", () => {
  it("renders no assistant settings, even for a config that still has them", () => {
    const html = globalThis.window.FTWSettings.tabs.system.render({
      field: () => "",
      config: { assistant: { enabled: true, has_api_key: true, model: "openrouter/free" } },
    });
    assert.doesNotMatch(html, /Ask why|OpenRouter|assistant\./);
  });
});

describe("bundleDisplay", () => {
  it("keeps the per-component breakdown for native installs", () => {
    assert.equal(bundleDisplay({ core: { version: "v1.10.0" } }), null);
    assert.equal(bundleDisplay({ bundle: { kind: "something_else" }, core: { version: "v1.10.0" } }), null);
  });

  it("collapses the Home Assistant add-on to one bundled FTW version", () => {
    const got = bundleDisplay({
      core: { version: "v1.10.0-beta.1" },
      optimizer: { configured: true, runtime: { version: "v1.3.2-beta.1" } },
      bundle: { kind: "home_assistant_addon", version: "0.1.0-beta.1" },
    });
    assert.equal(got.ftwVersion, "v1.10.0-beta.1");
    assert.equal(got.bundleVersion, "0.1.0-beta.1");
    assert.match(got.note, /FTW v1\.10\.0-beta\.1 is bundled with the Home Assistant add-on 0\.1\.0-beta\.1/);
    assert.match(got.note, /Home Assistant manages updates and rollback/);
  });

  it("still names a bundled FTW version when the add-on version is unknown", () => {
    const got = bundleDisplay({ bundle: { kind: "home_assistant_addon" } });
    assert.equal(got.ftwVersion, "dev");
    assert.equal(got.bundleVersion, "");
    assert.match(got.note, /bundled with the Home Assistant add-on\./);
  });
});

describe("fixNotice", () => {
  const now = Date.parse("2026-12-09T10:00:00Z");
  const fix = { tag: "v0.140.0-fix.a1b2c3d4", base: "v0.140.0", until: "2026-12-09T10:30:00Z" };

  it("offers keep and revert while a trial runs, keep only once ready", () => {
    const waiting = fixNotice({ running: fix.tag, fix: { ...fix, state: "running" } }, now);
    assert.match(waiting.text, /A fix trial runs: v0\.140\.0-fix\.a1b2c3d4\. v0\.140\.0 returns at/);
    assert.equal(waiting.keep, true);
    assert.equal(waiting.keepReady, false);
    assert.equal(waiting.revert, "Revert now");
    const ready = fixNotice({ running: fix.tag, fix: { ...fix, state: "running", ready_at: "2026-12-09T10:01:00Z" } }, now);
    assert.equal(ready.keepReady, true);
  });

  it("offers only revert for a kept fix", () => {
    const got = fixNotice({ running: fix.tag, fix: { ...fix, state: "kept", result: "kept" } }, now);
    assert.equal(got.keep, false);
    assert.equal(got.revert, "Revert to v0.140.0");
  });

  it("says how the last fix ended for a day, then nothing", () => {
    const ended = { ...fix, state: "ended", result: "window_ended", ended_at: "2026-12-09T09:00:00Z" };
    const got = fixNotice({ running: "v0.140.0", fix: ended }, now);
    assert.match(got.text, /ended: its trial window ended/);
    assert.equal(got.revert, "");
    assert.equal(fixNotice({ running: "v0.140.0", fix: ended }, now + 2 * 24 * 3600 * 1000), null);
    assert.equal(fixNotice({ running: "v0.140.0" }, now), null);
  });

  it("shows what a fix changes before it is kept", () => {
    const record = { ...fix, state: "running", id: "a1b2c3d4", files: ["go/internal/mpc/plan.go", "web/app.js"], patch_sha256: "c".repeat(64) };
    const got = fixNotice({ running: fix.tag, fix: record }, now);
    assert.deepEqual(got.details, {
      id: "a1b2c3d4",
      files: ["go/internal/mpc/plan.go", "web/app.js"],
      patch: "c".repeat(64),
      url: "https://github.com/srcfl/ftw-candidates/releases/tag/v0.140.0-fix.a1b2c3d4",
    });
    assert.match(got.text, /full rights/);
  });

  it("escapes every detail and links only a valid fix tag", () => {
    const esc = (s) => String(s).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
    const html = fixDetailsHtml({ id: "<b>", files: ['a"><script>x</script>'], patch: "&", url: "" }, esc);
    assert.doesNotMatch(html, /<script>|<b>|a"|href=/);
    assert.match(html, /Changes 1 file/);
    const odd = fixNotice({ running: fix.tag, fix: { ...fix, tag: fix.tag, state: "kept" } }, now);
    assert.match(fixDetailsHtml(odd.details, esc), /href="https:\/\/github\.com\/srcfl\/ftw-candidates\/releases\/tag\/v0\.140\.0-fix\.a1b2c3d4"/);
    assert.equal(fixDetailsHtml(null, esc), "");
  });

  it("shows a kept fix that runs while the record names another", () => {
    const other = { tag: "v0.140.0-fix.zzzzzzzz", base: "v0.140.0-fix.a1b2c3d4", state: "ended", result: "reverted", ended_at: "2026-12-09T09:59:00Z" };
    const got = fixNotice({ running: fix.tag, release: "v0.140.0", slots: { current: fix.tag, previous: "v0.140.0" }, fix: other }, now);
    assert.match(got.text, /Core runs a kept fix: v0\.140\.0-fix\.a1b2c3d4, built from v0\.140\.0/);
    assert.equal(got.revert, "Revert to v0.140.0");
    assert.equal(got.keep, false);
    const noRecord = fixNotice({ running: fix.tag, release: "v0.140.0", slots: { current: fix.tag } }, now);
    assert.equal(noRecord.revert, "");
    // Its own record, before Core marks the trial as running, shows nothing.
    assert.equal(fixNotice({ running: fix.tag, release: "v0.140.0", fix: { ...fix, state: "prepared" } }, now), null);
  });
});

describe("backupView", () => {
  const archive = { id: "a.ftwbak", created_at: "2026-12-07T01:00:00Z", size_bytes: 512 * 1024 * 1024, download_url: "/api/backups/a.ftwbak" };

  it("shows the latest backup, where it lies and when the next one comes", () => {
    const view = backupView({ backups: [archive], on_device: false,
      schedule: { state: "scheduled", every_days: 7, next_ms: Date.parse("2026-12-14T01:00:00Z") } });
    assert.match(view.text, /^Latest: .*512 MB, on another disk\. Next: /);
    assert.equal(view.alert, "");
    assert.equal(view.download, "/api/backups/a.ftwbak");
    assert.equal(view.running, false);
  });

  it("says that a backup on FTW's own disk is lost with it", () => {
    const detail = "Backups are on the same disk as FTW's data and are lost with it.";
    const view = backupView({ backups: [archive], on_device: true, schedule: { state: "no_disk", detail } });
    assert.match(view.text, /on FTW's own disk\.$/);
    assert.equal(view.alert, detail);
  });

  it("tells an owner whose backup disk is out, with the last date it knows", () => {
    const view = backupView({ backups: [], schedule: { state: "overdue", last_ms: Date.parse("2026-11-20T01:00:00Z"), detail: "/mnt/b does not exist." } });
    assert.match(view.text, /^Latest: .*20/);
    assert.equal(view.alert, "No new backup for too long. /mnt/b does not exist.");
    assert.equal(view.download, "");
  });

  it("follows a backup that runs, and a Core without a schedule", () => {
    const view = backupView({ backups: [], progress: { phase: "copying_database", completed_bytes: 30, total_bytes: 100 } });
    assert.equal(view.text, "Making a backup: copying the database 30 %. No backup yet.");
    assert.equal(view.running, true);
    assert.equal(backupView({ progress: { phase: "failed" } }).running, false);
  });
});
