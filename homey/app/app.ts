// The Homey app: runs one FTW core (lib/ftw-host.ts) for the whole app and
// shares its status with the FTW site device.
//
// The FTW config (YAML, as for the box) is the app setting "config"; the
// chosen mode is the app setting "mode". Saving the config restarts the core.

import * as path from 'node:path';
import * as v8 from 'node:v8';
import { App } from 'homey';
import { FTW_MODES, FtwCore, FtwMode, FtwStatus } from './lib/ftw-host';

const STATUS_EVERY_MS = 5_000;
const MEMORY_LOG_EVERY_MS = 10 * 60_000;
// After a crash: restart after 5 s, then 10, 20, 40 ... up to 5 minutes. Five
// crashes within 10 minutes leave the core stopped until the config changes
// or the app restarts, so a crash loop cannot keep re-initialising devices.
const RESTART_FIRST_MS = 5_000;
const RESTART_MAX_MS = 5 * 60_000;
const CRASH_WINDOW_MS = 10 * 60_000;
const CRASH_LIMIT = 5;

/** What the device shows: a live status, or why there is none. */
export interface SiteView {
  status?: FtwStatus;
  problem?: string;
}

type Listener = (view: SiteView) => void;

const mb = (n: number) => Math.round(n / 1024 / 102.4) / 10;

export default class FtwApp extends App {
  private core?: FtwCore;
  private stopping = false;
  private ops: Promise<unknown> = Promise.resolve();
  private crashes: number[] = [];
  private restartTimer?: NodeJS.Timeout;
  private readonly viewers = new Set<Listener>();
  private view: SiteView = { problem: 'FTW is starting' };

  async onInit() {
    this.homey.settings.on('set', (key: string) => {
      if (key === 'config') void this.restart('config saved');
    });
    this.homey.on('memwarn', (w) => this.error('memwarn', w, this.memory()));
    this.homey.on('cpuwarn', (w) => this.error('cpuwarn', w));
    this.homey.setInterval(() => void this.poll(), STATUS_EVERY_MS);
    this.homey.setInterval(() => this.log('memory', this.memory()), MEMORY_LOG_EVERY_MS);
    await this.serial(() => this.startCore());
  }

  async onUninit() {
    await this.serial(() => this.stopCore());
  }

  /** Calls listener now with the current view and on every change. */
  subscribe(listener: Listener): () => void {
    this.viewers.add(listener);
    listener(this.view);
    return () => this.viewers.delete(listener);
  }

  /** Changes the mode. Throws if the core refuses it; then nothing is stored. */
  async setMode(mode: string) {
    if (!(FTW_MODES as readonly string[]).includes(mode)) {
      throw new Error(`FTW does not offer the mode "${mode}" here`);
    }
    if (this.core) await this.core.setMode(mode as FtwMode);
    this.homey.settings.set('mode', mode);
    await this.poll();
  }

  /** Memory figures that work inside Homey's sandbox, which has no /proc. */
  memory() {
    const heap = v8.getHeapStatistics();
    return {
      wasm_mb: this.core ? mb(this.core.wasmMemoryBytes) : 0,
      js_heap_mb: mb(heap.used_heap_size),
      external_mb: mb(heap.external_memory ?? 0),
      max_rss_mb: mb(process.resourceUsage().maxRSS * 1024),
    };
  }

  // Start, stop and restart run one at a time.
  private serial<T>(fn: () => Promise<T>): Promise<T> {
    const next = this.ops.then(fn, fn);
    this.ops = next.catch(() => undefined);
    return next;
  }

  private async restart(reason: string) {
    this.log(`restarting FTW: ${reason}`);
    this.crashes = [];
    await this.serial(async () => {
      await this.stopCore();
      await this.startCore();
    });
  }

  private async startCore() {
    this.homey.clearTimeout(this.restartTimer);
    const config = this.homey.settings.get('config') as string | null;
    if (!config?.trim()) {
      this.publish({ problem: 'No FTW config yet. Paste one in the app settings.' });
      return;
    }
    let core: FtwCore | undefined;
    try {
      core = await FtwCore.load({
        assetsDir: path.join(__dirname, 'assets', 'ftw'),
        log: (line) => this.log(`[core] ${line}`),
        onExit: (reason) => this.coreExited(core, reason),
      });
    } catch (e) {
      this.crashed(`FTW could not load: ${e}`);
      return;
    }
    const mode = (this.homey.settings.get('mode') as FtwMode | null) ?? undefined;
    try {
      await core.start(config, { mode });
    } catch (e) {
      // A refused config is not a crash: wait for a new one.
      await core.stop().catch(() => undefined);
      this.publish({ problem: `FTW refused the config: ${e}` });
      return;
    }
    this.core = core;
    this.log(`FTW ${core.version} started`, this.memory());
    await this.poll();
  }

  private async stopCore() {
    this.homey.clearTimeout(this.restartTimer);
    const core = this.core;
    this.core = undefined;
    if (!core) return;
    this.stopping = true;
    try {
      await core.stop(); // drivers get their default mode first
    } catch (e) {
      this.error('FTW stop failed', e);
    } finally {
      this.stopping = false;
    }
    this.publish({ problem: 'FTW is stopped' });
  }

  private coreExited(core: FtwCore | undefined, reason: string) {
    if (this.stopping || !core || core !== this.core) return; // we asked it to stop
    this.core = undefined;
    // The Go side is gone, so no driver got its default mode: each device
    // falls back on its own communication-loss behaviour until a new core
    // starts and initialises the drivers again.
    this.crashed(`FTW stopped unexpectedly: ${reason}`);
  }

  private crashed(problem: string) {
    this.error(problem);
    const now = Date.now();
    this.crashes = this.crashes.filter((t) => now - t < CRASH_WINDOW_MS);
    this.crashes.push(now);
    if (this.crashes.length >= CRASH_LIMIT) {
      this.publish({ problem: `${problem}. It failed ${this.crashes.length} times in 10 minutes and stays stopped until the config is saved again or the app restarts.` });
      return;
    }
    const delay = Math.min(RESTART_FIRST_MS * 2 ** (this.crashes.length - 1), RESTART_MAX_MS);
    this.publish({ problem: `${problem}. Restarting in ${Math.round(delay / 1000)} s.` });
    this.homey.clearTimeout(this.restartTimer);
    this.restartTimer = this.homey.setTimeout(() => void this.serial(() => this.startCore()), delay);
  }

  private async poll() {
    const core = this.core;
    if (!core?.running) return;
    try {
      this.publish({ status: await core.status() });
    } catch (e) {
      this.error('FTW status failed', e);
    }
  }

  private publish(view: SiteView) {
    this.view = view;
    for (const l of this.viewers) l(view);
  }
}

declare module 'homey' {
  interface HomeyTypes {
    app: FtwApp;
  }
}

module.exports = FtwApp;
