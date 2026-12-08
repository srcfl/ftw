import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const webRoot = dirname(fileURLToPath(import.meta.url));
const diagnostics = readFileSync(join(webRoot, "diagnostics-modal.js"), "utf8");
const system = readFileSync(join(webRoot, "settings", "tabs", "system.js"), "utf8");

describe("driver feedback", () => {
  it("opens the FTW form for both reports and driver requests", () => {
    assert.match(diagnostics, /new URL\("community-report\.html"/);
    assert.match(diagnostics, /category=hardware/);
    assert.doesNotMatch(diagnostics, /github\.com\/srcfl\/device-drivers\/issues\/new/);
  });

  it("offers a copy of the exact sanitized diagnostics and opens the FTW report form", () => {
    assert.match(diagnostics, /Review driver report/);
    assert.match(diagnostics, /Sanitized driver diagnostics/);
    assert.match(diagnostics, /Copy diagnostics/);
    assert.match(diagnostics, /Send to FTW/);
  });

  it("marks local code unsigned and omits sensitive detail", () => {
    assert.match(diagnostics, /local \/ unsigned/);
    assert.match(diagnostics, /Last error:.*omitted here for privacy/);
    assert.match(diagnostics, /raw errors, logs, IP addresses, serial numbers, credentials, site IDs and config out/);
    assert.match(diagnostics, /entry\.source === "managed"\) return "managed"/);
    assert.doesNotMatch(diagnostics, /package_id/);
  });
});

describe("FTW feedback", () => {
  it("keeps FTW bugs and features in FTW, and help with the assistant, then Discord", () => {
    assert.match(system, /community-report\.html/);
    assert.match(system, /srcfl\/ftw\/issues\/new\?template=bug_report\.yml/);
    assert.match(system, /srcfl\/ftw\/issues\/new\?template=feature_request\.yml/);
    assert.match(system, /ask your AI assistant first, then <a href="https:\/\/ftw\.energy\/discord"[^>]*>the community on Discord<\/a>/);
  });
});
