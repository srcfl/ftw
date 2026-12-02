import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./connect.js', import.meta.url), 'utf8');
const html = readFileSync(new URL('./connect.html', import.meta.url), 'utf8');
const sandbox = { window: {}, URL, URLSearchParams, btoa, atob };
vm.runInNewContext(source, sandbox);
const C = sandbox.window.FTWConnect;
const vector = JSON.parse(readFileSync(new URL('../go/protocol/testdata/invitation-vectors.json', import.meta.url), 'utf8'));

const lookup = 'https://cloud.ftw.energy/oauth/requests';
const registry = {
  writeScopes: ['ftw.setup.write', 'ftw.dispatch.hold', 'ftw.goals.request'],
  callScopes: ['ftw.setup.write'],
};

describe('the connect page', () => {
  it('reads the code and the way back from the fragment the connection page wrote', () => {
    assert.deepEqual({ ...C.parseFragment('#code=abcd-efgh&back=https%3A%2F%2Fcloud.ftw.energy%2Foauth%2Frequests%2Fabc%2Fconnect') },
      { code: 'ABCDEFGH', back: 'https://cloud.ftw.energy/oauth/requests/abc/connect' });
    assert.equal(C.parseFragment('#code=SHORT').code, '');
    assert.equal(C.parseFragment('').code, '');
  });

  it('goes back only to a connection page of the box\'s own FTW Cloud', () => {
    const ok = 'https://cloud.ftw.energy/oauth/requests/AbC_dEf-123456789012/connect';
    assert.equal(C.safeBack(ok, lookup), ok);
    for (const bad of [
      'https://evil.example/oauth/requests/AbC_dEf-123456789012/connect',
      'http://cloud.ftw.energy/oauth/requests/AbC_dEf-123456789012/connect',
      'https://cloud.ftw.energy/oauth/requests/AbC_dEf-123456789012/connect?next=https://evil.example',
      'https://cloud.ftw.energy/elsewhere',
      'javascript:alert(1)',
      '',
    ]) assert.equal(C.safeBack(bad, lookup), '', bad);
  });

  it('allows reading and setup, never control, for 90 days or what the box and offer take', () => {
    const view = { role: 'agent', ttlS: 365 * 86400, caps: { perMin: 6 },
      scopes: ['ftw.live.read', 'ftw.plan.read', 'ftw.diag.run', 'ftw.setup.write', 'ftw.dispatch.hold'] };
    const grant = C.grantFor(view, registry, { longestMs: { agent: 365 * 86400 * 1000 } });
    assert.deepEqual([...grant.scopes], ['ftw.diag.run', 'ftw.live.read', 'ftw.plan.read', 'ftw.setup.write']);
    assert.deepEqual([...grant.ops], []);
    assert.deepEqual({ ...grant.caps }, { holdS: 0, maxW: 0, perMin: 6 });
    assert.equal(grant.ttlS, 90 * 86400);
    assert.equal(C.grantFor({ ...view, ttlS: 7 * 86400 }, registry, {}).ttlS, 7 * 86400);
    assert.equal(C.grantFor(view, registry, {}).ttlS, 30 * 86400, 'a box that names no limit takes 30 days');
    assert.equal(C.setsUp(view.scopes, registry), true);
    assert.equal(C.setsUp(['ftw.live.read'], registry), false);
  });

  it('hands Claude the address in its own add-a-connector link', () => {
    const address = C.mcpAddress(lookup);
    assert.equal(address, 'https://cloud.ftw.energy/mcp?profile=public');
    assert.equal(C.claudeLink(address),
      'https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=FTW&connectorUrl=https%3A%2F%2Fcloud.ftw.energy%2Fmcp%3Fprofile%3Dpublic');
  });

  it('uses relative paths, so it works below Home Assistant\'s ingress prefix', () => {
    assert.doesNotMatch(source, /['"]\/api\//, 'an absolute API path');
    assert.doesNotMatch(html, /(src|href)="\/[^/]/, 'an absolute asset path');
  });

  it('offers ChatGPT first, Claude and another assistant, and says FTW Cloud turns on', () => {
    assert.match(html, /<button type="button" class="primary" id="connect-chatgpt">ChatGPT<\/button>/);
    assert.match(html, /id="connect-claude">Claude</);
    assert.match(html, /id="connect-other">Another assistant</);
    assert.match(html, /This turns on FTW Cloud/);
    assert.doesNotMatch(html, /Add custom MCP server|chatgpt\.com\/plugins/, 'no old way through ChatGPT\'s plugin list');
  });

  it('sends its origin with the invitation, which FTW Cloud takes only from the home network', () => {
    assert.match(html, /<meta name="referrer" content="strict-origin">/);
    assert.match(html, /<form id="connect-from-box" method="post" hidden>/);
    assert.match(source, /'\/oauth\/from-box'/);
  });

  it('invites an assistant to read and set up, never to control, and to claim it within 15 minutes', () => {
    const info = { scopes: ['ftw.live.read', 'ftw.diag.run', 'ftw.setup.write', 'ftw.dispatch.hold', 'ftw.goals.request'], caps: { perMin: 6 } };
    const box = { nowMs: 1_000_000, longestMs: { agent: 365 * 86400 * 1000 } };
    const id = new Uint8Array(16).fill(1), secret = new Uint8Array(32).fill(2);
    const r = C.inviteRequest(info, registry, box, 'ChatGPT', id, secret);
    assert.deepEqual([...r.scopes], ['ftw.diag.run', 'ftw.live.read', 'ftw.setup.write']);
    assert.deepEqual([...r.ops], []);
    assert.deepEqual({ ...r.caps }, { holdS: 0, maxW: 0, perMin: 6 });
    assert.equal(r.claimUntilMs, 1_000_000 + 15 * 60 * 1000, 'the box\'s clock, not this browser\'s');
    assert.equal(r.expiresAtMs, 1_000_000 + 90 * 86400 * 1000);
    assert.equal(r.label, 'ChatGPT');
    assert.equal(r.id, 'AQEBAQEBAQEBAQEBAQEBAQ');
    assert.equal(Buffer.from(r.secret, 'base64').length, 32);
    assert.equal(C.inviteRequest(info, registry, { nowMs: 5, longestMs: { agent: 7 * 86400 * 1000 } }, 'x', id, secret).expiresAtMs, 5 + 7 * 86400 * 1000);
  });

  it('makes the same invitation code as Go', () => {
    const code = C.inviteCode({ home: vector.home, box: Buffer.from(vector.boxHex, 'hex').toString('base64') }, Buffer.from(vector.secretHex, 'hex'));
    assert.equal(code, vector.code);
  });

  it('gives words to paste with the short code, and the address only where the assistant needs it', () => {
    const address = 'https://cloud.ftw.energy/mcp?profile=public';
    assert.equal(C.promptFor('claude', 'K7M-4PX', address),
      'I have a new FTW box on my home network. Connect to it with FTW and help me set it up. If FTW Cloud asks for an invitation code, it is K7M-4PX.');
    assert.match(C.promptFor('other', 'K7M-4PX', address), /with FTW, at https:\/\/cloud\.ftw\.energy\/mcp\?profile=public, and help/);
  });

  it('asks for a password only where the box would refuse without one', () => {
    assert.match(source, /if \(!box\.widen\) return \{ password:/);
    assert.match(html, /<button type="button" class="primary" id="connect-allow">Allow<\/button>/);
});
});
