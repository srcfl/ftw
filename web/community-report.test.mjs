import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const webRoot = dirname(fileURLToPath(import.meta.url));
const page = readFileSync(join(webRoot, "community-report.html"), "utf8");
const script = readFileSync(join(webRoot, "community-report.mjs"), "utf8");

describe("fixes sent to FTW", () => {
  it("shows the exact code and asks before it sends", () => {
    assert.match(script, /fix\.source \|\| draft\.report\.fix\.patch/);
    assert.match(script, /window\.confirm\(text\("send_confirm"\)\)\) return;\s*await request\("send"/);
  });

  it("lets the owner withdraw, retry and follow a case, and has no manual report form", () => {
    for (const action of ["list", "send", "retry", "refresh", "withdraw"]) {
      assert.match(script, new RegExp(`request\\("${action}"`));
    }
    assert.doesNotMatch(script + page, /lookup|automatic|category|cloud\.ftw\.energy\/community/);
    assert.doesNotMatch(page, /<form|<textarea|<input/);
  });

  it("links only to FTW's own GitHub issues", () => {
    assert.match(script, /issue\.startsWith\("https:\/\/github\.com\/srcfl\/"\)/);
  });
});
