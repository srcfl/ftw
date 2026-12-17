import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const app = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
const start = app.indexOf('function updateStorageBanner(');
const source = app.slice(start, app.indexOf('// ---- Setup banner', start));

// page is the little of the DOM the banner touches.
function page() {
  const element = () => {
    const el = {
      children: [], attributes: {}, className: '', textContent: '', listeners: {},
      setAttribute(k, v) { el.attributes[k] = v; },
      getAttribute(k) { return el.attributes[k]; },
      addEventListener(k, fn) { el.listeners[k] = fn; },
      appendChild(child) { el.children.push(child); },
      querySelector(sel) { return el.children.find((c) => c.className === sel.slice(1)) || null; },
      remove() { banner = null; },
      classList: {
        toggle(name, on) {
          const names = el.className.split(' ').filter((n) => n && n !== name);
          el.className = (on ? names.concat(name) : names).join(' ');
        },
      },
    };
    return el;
  };
  let banner = null;
  const document = {
    createElement: element,
    getElementById: () => banner,
    querySelector: () => ({ parentNode: { insertBefore(el) { banner = el; } } }),
  };
  const stored = new Map();
  const sessionStorage = {
    getItem: (k) => (stored.has(k) ? stored.get(k) : null),
    setItem: (k, v) => stored.set(k, v),
  };
  const update = new Function('document', 'sessionStorage', source + '; return updateStorageBanner;')(document, sessionStorage);
  const text = () => banner && banner.querySelector('.storage-banner-text').textContent;
  return { update, text, banner: () => banner };
}

const healthy = { state: 'ok', cache: 'ok', history: 'ok' };
const damage = (summary) => ({ status: 'damaged', summary });

test('a sound disk, an unfinished check and an older Core show no banner', () => {
  for (const disk of [{ status: 'ok' }, { status: 'pending' }, undefined, null]) {
    const p = page();
    p.update(healthy, disk);
    assert.equal(p.banner(), null);
  }
});

test('damage on the disk shows what Core says, before a repair at boot', () => {
  const p = page();
  p.update({ state: 'restored', detail: 'state.db was corrupt — restored', last_event_ms: 1 }, damage('73 system files <b>'));
  assert.equal(p.text(), '73 system files <b>');
  assert.match(p.banner().className, /is-damaged/);
  p.update({ state: 'restored', detail: 'state.db was corrupt — restored', last_event_ms: 1 }, { status: 'ok' });
  assert.equal(p.text(), 'state.db was corrupt — restored');
  assert.doesNotMatch(p.banner().className, /is-damaged/);
});

test('a dismissed banner comes back for other damage', () => {
  const p = page();
  p.update(healthy, damage('one'));
  p.banner().children[2].listeners.click();
  p.update(healthy, damage('one'));
  assert.equal(p.banner(), null);
  p.update(healthy, damage('two'));
  assert.equal(p.text(), 'two');
});
