// Runs app.ts and the FTW site device under a small stand-in for the Homey
// SDK, so the app's lifecycle can be tried in plain Node against the
// simulators. It fakes only what the app uses: settings, timers, logging,
// capabilities, availability and warnings. It is not the Homey runtime.
//
//   npm run build && node .homeybuild/scripts/fake-homey.js test/sungrow-sim.yaml
//
// It needs the simulator from homey/NOTES.md section 3 on 127.0.0.1:5502 and
// the core in assets/ftw (npm run core).

import { EventEmitter } from 'node:events';
import * as fs from 'node:fs';
import Module = require('node:module');
import * as path from 'node:path';

class SimpleClass extends EventEmitter {
  homey!: FakeHomey;
  log(...args: unknown[]) {
    console.log(`[${this.constructor.name}]`, ...args);
  }
  error(...args: unknown[]) {
    console.log(`[${this.constructor.name}] ERROR`, ...args);
  }
}

class FakeSettings extends EventEmitter {
  private readonly values = new Map<string, unknown>();
  get(key: string) {
    return this.values.get(key) ?? null;
  }
  set(key: string, value: unknown) {
    this.values.set(key, value);
    this.emit('set', key);
  }
  unset(key: string) {
    this.values.delete(key);
    this.emit('unset', key);
  }
}

class FakeHomey extends EventEmitter {
  readonly settings = new FakeSettings();
  app!: App;
  private readonly timers = new Set<NodeJS.Timeout>();
  setInterval(fn: () => void, ms: number) {
    const t = setInterval(fn, ms);
    this.timers.add(t);
    return t;
  }
  setTimeout(fn: () => void, ms: number) {
    const t = setTimeout(fn, ms);
    this.timers.add(t);
    return t;
  }
  clearTimeout(t?: NodeJS.Timeout) {
    clearTimeout(t);
    if (t) this.timers.delete(t);
  }
  clearInterval(t?: NodeJS.Timeout) {
    clearInterval(t);
    if (t) this.timers.delete(t);
  }
  /** What Homey does when it stops an app. */
  destroy() {
    for (const t of this.timers) clearTimeout(t);
    this.timers.clear();
  }
}

class App extends SimpleClass {}
class Driver extends SimpleClass {}

class Device extends SimpleClass {
  readonly values = new Map<string, unknown>();
  readonly capabilityListeners = new Map<string, (value: unknown) => Promise<void>>();
  available = true;
  unavailableMessage = '';
  warningMessage = '';
  registerCapabilityListener(id: string, fn: (value: unknown) => Promise<void>) {
    this.capabilityListeners.set(id, fn);
  }
  async setCapabilityValue(id: string, value: unknown) {
    this.values.set(id, value);
  }
  getCapabilityValue(id: string) {
    return this.values.get(id) ?? null;
  }
  getAvailable() {
    return this.available;
  }
  async setAvailable() {
    this.available = true;
    this.unavailableMessage = '';
  }
  async setUnavailable(message?: string) {
    this.available = false;
    this.unavailableMessage = message ?? '';
  }
  async setWarning(message?: string) {
    this.warningMessage = message ?? '';
  }
  async unsetWarning() {
    this.warningMessage = '';
  }
  /** What the Homey UI does when the user picks a value. */
  async userSets(id: string, value: unknown) {
    const fn = this.capabilityListeners.get(id);
    if (!fn) throw new Error(`${id} is not settable`);
    await fn(value);
  }
}

// The Homey runtime provides the 'homey' module to apps; this stands in.
const fakeSdk = { App, Driver, Device };
type Require = (this: NodeJS.Module, id: string) => unknown;
const proto = Module.prototype as unknown as { require: Require };
const realRequire = proto.require;
proto.require = function (this: NodeJS.Module, id: string) {
  return id === 'homey' ? fakeSdk : realRequire.call(this, id);
};

const sleep = (s: number) => new Promise((r) => setTimeout(r, s * 1000));

function show(step: string, device: Device) {
  const v = Object.fromEntries(device.values);
  console.log(JSON.stringify({
    step,
    available: device.available,
    unavailable: device.unavailableMessage || undefined,
    warning: device.warningMessage || undefined,
    grid: v['measure_power.grid'],
    pv: v['measure_power.pv'],
    battery: v['measure_power.battery'],
    soc: v.ftw_soc,
    mode: v.ftw_mode,
    dispatch: v.ftw_dispatch,
  }));
}

async function main() {
  const config = fs.readFileSync(process.argv[2] ?? 'test/sungrow-sim.yaml', 'utf8');
  const built = path.resolve(__dirname, '..'); // .homeybuild, where the CLI puts the app
  // The Homey CLI copies assets/ into .homeybuild; link them here instead.
  const assets = path.join(built, 'assets');
  fs.rmSync(assets, { force: true });

  const homey = new FakeHomey();
  const AppClass = require(path.join(built, 'app.js')) as new () => App & { onInit(): Promise<void>; onUninit(): Promise<void>; memory(): object };
  const DeviceClass = require(path.join(built, 'drivers/site/device.js')) as new () => Device & { onInit(): Promise<void>; onUninit(): Promise<void> };
  const app = new AppClass();
  app.homey = homey;
  homey.app = app;
  await app.onInit();
  const device = new DeviceClass();
  device.homey = homey;
  await device.onInit();
  await sleep(0.1);
  show('no config', device);

  // Assets missing: the core cannot load, so the app counts a crash and retries.
  homey.settings.set('config', config);
  await sleep(1);
  show('core cannot load', device);
  fs.symlinkSync(path.resolve(built, '../assets'), assets);
  await sleep(20);
  show('retried and running', device);

  await device.userSets('ftw_mode', 'idle');
  await sleep(6);
  show('mode idle', device);
  console.log('stored mode:', homey.settings.get('mode'));
  await device.userSets('ftw_mode', 'planner_self').then(
    () => console.log('planner_self: accepted (unexpected)'),
    (e) => console.log('planner_self refused:', String(e)),
  );
  await device.userSets('ftw_mode', 'self_consumption');
  await sleep(10);
  show('mode self_consumption', device);

  homey.settings.set('config', 'site: [this is not a config');
  await sleep(3);
  show('bad config', device);

  homey.settings.set('config', config);
  await sleep(15);
  show('config restored', device);
  console.log('memory:', JSON.stringify(app.memory()));
  const gc = (globalThis as { gc?: () => void }).gc;
  if (gc) {
    gc();
    await sleep(1);
    gc();
    console.log('memory after gc:', JSON.stringify(app.memory()));
  }

  await app.onUninit();
  await sleep(0.1);
  show('app stopped', device);
  await device.onUninit();
  homey.destroy();
  fs.rmSync(assets, { force: true });
}

main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
