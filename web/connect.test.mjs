import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./connect.js', import.meta.url), 'utf8');
const html = readFileSync(new URL('./connect.html', import.meta.url), 'utf8');
const sandbox = { window: {}, URL, URLSearchParams };
vm.runInNewContext(source, sandbox);
const C = sandbox.window.FTWConnect;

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

  it('asks one question with one button', () => {
    assert.equal((html.match(/class="primary"/g) || []).length, 2, 'Continue for the password, Allow for the request');
    assert.match(html, /<button type="button" class="primary" id="connect-allow">Allow<\/button>/);
    assert.match(html, /Allowing it also turns on FTW Cloud/);
  });
});
