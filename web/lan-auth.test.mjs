import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const lanAuth = readFileSync(new URL("./lan-auth.js", import.meta.url), "utf8");
const system = readFileSync(new URL("./settings/tabs/system.js", import.meta.url), "utf8");
const index = readFileSync(new URL("./index.html", import.meta.url), "utf8");

describe("lan-auth UI", () => {
  it("does not store the house password in localStorage", () => {
    assert.doesNotMatch(lanAuth, /localStorage/);
    assert.doesNotMatch(lanAuth, /sessionStorage/);
    const start = system.indexOf('var enableBtn = document.getElementById("sys-lan-auth-enable")');
    const end = system.indexOf('var disableBtn = document.getElementById("sys-lan-auth-disable")', start);
    assert.ok(start >= 0 && end > start, "LAN password handler must be present");
    assert.doesNotMatch(system.slice(start, end), /localStorage|sessionStorage/);
  });

  it("logs in through POST /api/auth/login", () => {
    assert.match(lanAuth, /\/api\/auth\/login/);
    assert.match(lanAuth, /JSON\.stringify\(\s*\{\s*password:/);
    assert.match(index, /lan-auth\.js/);
  });

  // A box with an owner and no house password refuses a change to who has
  // access in the house password's realm (ADR 0014). The one sign-in opens,
  // takes the claim code, and the request goes once more.
  it("opens the one sign-in on a refusal in its realm, then tries once more", async () => {
    const byId = {};
    const element = () => ({ classList: { add() {}, remove() {} }, style: {}, setAttribute() {}, focus() {} });
    for (const id of ["lan-auth-form", "lan-auth-password", "lan-auth-error", "lan-auth-cancel"]) byId[id] = element();
    const calls = [];
    const reply = (status, body, realm) => ({ status, ok: status < 300, json: async () => body,
      headers: { get: (name) => name === "WWW-Authenticate" ? realm : null } });
    let signedIn = false;
    const window = {
      location: { href: "http://192.168.1.40:8080/", origin: "http://192.168.1.40:8080" },
      dispatchEvent() {}, Event: class {},
      fetch: async (path, init) => {
        calls.push([path, init && init.body]);
        if (path === "/api/auth/login") {
          signedIn = JSON.parse(init.body).password === "7K2PQ-9XM4D";
          return reply(signedIn ? 200 : 401, signedIn ? { status: "ok" } : { error: "invalid password" });
        }
        if (path === "/api/cloud/stats-policy") return reply(401, { error: "valid Bearer token required" }, 'Bearer realm="ftw-api"');
        if (path === "/api/backups" && !signedIn) return reply(401, { error: "Sign in first." }, 'Bearer realm="ftw-lan"');
        return reply(200, {});
      },
    };
    const document = {
      readyState: "complete", body: { appendChild(el) { byId[el.id] = el; } },
      getElementById: (id) => byId[id] || null, createElement: element,
      addEventListener() {}, removeEventListener() {},
    };
    vm.runInNewContext(lanAuth, { window, document, URL });

    const answer = window.fetch("/api/backups");
    await new Promise((r) => setTimeout(r, 0));
    const modal = byId["lan-auth-modal"];
    assert.ok(modal, "the sign-in did not open");
    assert.match(modal.innerHTML, /house password, or the claim code on the box\\?'s label if you have not set a password/);
    // An owner at home reads no command for a terminal.
    assert.doesNotMatch(modal.innerHTML, /ftw claim|terminal|ssh/i);
    byId["lan-auth-password"].value = "7K2PQ-9XM4D";
    byId["lan-auth-form"].onsubmit({ preventDefault() {} });
    assert.equal((await answer).status, 200);
    assert.deepEqual(calls.map((c) => c[0]), ["/api/auth/status", "/api/backups", "/api/auth/login", "/api/backups"]);

    // A refusal in another realm is not the house's sign-in.
    assert.equal((await window.fetch("/api/cloud/stats-policy")).status, 401);
    assert.equal(calls.filter((c) => c[0] === "/api/auth/login").length, 1);
  });

  it("turns the lock from Settings with /api/auth/password, not the config checkbox", () => {
    assert.match(system, /\/api\/auth\/password/);
    assert.match(system, /House password/);
    assert.doesNotMatch(system, /data-path="api\.lan_auth"/);
  });

  // A box with an owner and no house password asks for the claim code
  // (ADR 0014); the tab shows the box's own words, not "current password".
  it("shows the box's sign-in words, as Access does", () => {
    const failure = system.slice(system.indexOf("function lanFailureText"), system.indexOf("var lanOn"));
    const lanFailureText = new Function(failure + "; return lanFailureText;")();
    const door = "Sign in first: with the house password, or with the claim code on the box's label if you have not set a password.";
    assert.equal(lanFailureText(401, { error: door }), door);
    assert.equal(lanFailureText(401, { error: "valid LAN password required" }), "Sign in with the current house password first.");
  });

  it("speaks to a household, not to a developer", () => {
    const section = (from, to) => {
      const start = system.indexOf(from);
      const end = system.indexOf(to, start);
      assert.ok(start >= 0 && end > start, from + " must be present");
      return system.slice(start, end);
    };
    const page = section("<legend>House password</legend>", "</fieldset>");
    const answers = section("function lanStatusText", "function settingsOpen");
    for (const text of [page, answers, lanAuth]) {
      assert.doesNotMatch(text, /loopback|curl|docker compose|Bearer/i);
    }
  });
});
