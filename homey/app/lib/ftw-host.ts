// Loads FTW's core (go/cmd/ftw-homey, built to js/wasm) into this Node
// process and lends it TCP sockets. No Homey dependency: the app and the
// plain-Node runner (scripts/run-node.ts) both use it.
//
// The Go side of the contract is go/cmd/ftw-homey/main_js.go and
// hostnet_js.go; homey/NOTES.md section 3 describes both halves.

import * as fs from 'node:fs';
import * as net from 'node:net';
import * as nodePath from 'node:path';
import * as tls from 'node:tls';
import * as v8 from 'node:v8';

/** A measured value and when it arrived (site convention: + into the site). */
export interface FtwReading {
  w: number;
  at_ms: number;
}

export interface FtwDriverState {
  name: string;
  status: 'ok' | 'degraded' | 'offline' | string;
  last_success_ms?: number;
  error?: string;
  command_error?: string;
}

/** Mirrors Status in go/cmd/ftw-homey/core.go. Absent means not live. */
export interface FtwStatus {
  version: string;
  mode: string;
  /** "ok", "starting", or why dispatch is closed (e.g. "site_meter_stale"). */
  dispatch: string;
  tick_at_ms?: number;
  ticks: number;
  grid?: FtwReading;
  pv?: FtwReading;
  battery?: FtwReading;
  /** 0..1, capacity-weighted over live batteries. */
  battery_soc?: number;
  targets: { driver: string; target_w: number; clamped: boolean }[];
  drivers: FtwDriverState[];
}

export const FTW_MODES = ['idle', 'self_consumption', 'peak_shaving', 'charge'] as const;
export type FtwMode = (typeof FTW_MODES)[number];

/** The API the Go side hands to ready(). Every call returns a Promise. */
interface CoreApi {
  version: string;
  start(optionsJSON: string): Promise<void>;
  status(): Promise<string>;
  setMode(mode: string): Promise<void>;
  stop(): Promise<void>;
}

/** What Node reports for a socket failure; Go maps the code to an errno. */
interface HostError {
  code?: string;
  message: string;
}

type SocketEvent = (kind: 'data' | 'end' | 'error' | 'close', payload?: Uint8Array | HostError) => void;

export interface FtwHostOptions {
  /** Folder with ftw-core.wasm, wasm_exec.js and drivers/ (scripts/build-core.sh). */
  assetsDir: string;
  /** One line of the core's log (Go's stdout and stderr). */
  log?: (line: string) => void;
  /** The core stopped for good: stop() or a Go exit/panic. */
  onExit?: (reason: string) => void;
  /**
   * V8 flags set before the module compiles. Default ['--liftoff-only']:
   * Liftoff's baseline code is enough for a control loop, and leaving
   * TurboFan out saves 30 to 150 MB of RSS (homey/NOTES.md, section 5).
   * Pass [] to keep V8's defaults.
   */
  v8Flags?: string[];
  /** Environment for the Go program, e.g. { GOGC: '50' }. */
  goEnv?: Record<string, string>;
}

function hostError(e: unknown): HostError {
  const err = e as NodeJS.ErrnoException;
  return { code: err?.code, message: err?.message ?? String(e) };
}

/** The socket half of globalThis.ftwHost. */
class SocketHost {
  private readonly sockets = new Map<number, net.Socket>();
  private nextId = 1;
  private alive = true;

  tcpConnect(host: string, port: number, timeoutMs: number, goOnEvent: SocketEvent) {
    // Node may report a socket event after the Go program has exited (a
    // close it asked for lands on a later tick). Calling into an exited Go
    // instance throws inside Node's event loop, which would take the whole
    // app down, so nothing is delivered once the core is gone.
    const onEvent: SocketEvent = (kind, payload) => {
      if (!this.alive) return;
      try {
        goOnEvent(kind, payload);
      } catch {
        this.shutdown();
      }
    };
    return new Promise<object>((resolve, reject) => {
      let connected = false;
      const sock = net.connect({ host, port });
      const timer = timeoutMs > 0
        ? setTimeout(() => {
          sock.destroy();
          reject({ code: 'ETIMEDOUT', message: `connect ${host}:${port} timed out` });
        }, timeoutMs)
        : undefined;
      sock.once('error', (e) => {
        if (!connected) {
          clearTimeout(timer);
          reject(hostError(e));
        }
      });
      sock.once('connect', () => {
        clearTimeout(timer);
        connected = true;
        sock.setNoDelay(true);
        const id = this.nextId++;
        this.sockets.set(id, sock);
        // Buffer is a Uint8Array; Go copies it with js.CopyBytesToGo.
        sock.on('data', (b: Buffer) => onEvent('data', b));
        sock.on('end', () => onEvent('end'));
        sock.on('error', (e) => onEvent('error', hostError(e)));
        sock.on('close', () => {
          this.sockets.delete(id);
          onEvent('close'); // last event: Go releases onEvent after it
        });
        resolve({
          id,
          localAddress: sock.localAddress,
          localPort: sock.localPort,
          remoteAddress: sock.remoteAddress,
          remotePort: sock.remotePort,
        });
      });
    });
  }

  tcpWrite(id: number, data: Uint8Array) {
    const sock = this.sockets.get(id);
    if (!sock || sock.destroyed) {
      return Promise.reject({ code: 'EPIPE', message: 'socket closed' });
    }
    return new Promise<void>((resolve, reject) => {
      sock.write(data, (err) => (err ? reject(hostError(err)) : resolve()));
    });
  }

  tcpClose(id: number) {
    this.sockets.get(id)?.destroy();
  }

  /** The core exited: deliver nothing more and close what is still open. */
  shutdown() {
    this.alive = false;
    for (const sock of this.sockets.values()) sock.destroy();
    this.sockets.clear();
  }

  get open() {
    return this.sockets.size;
  }
}

/**
 * Go's os package writes through globalThis.fs. This keeps Node's fs for
 * files (the Lua drivers) and sends stdout and stderr to a logger.
 */
function goFs(log: (line: string) => void) {
  const decoder = new TextDecoder();
  let pending = '';
  const emit = (buf: Uint8Array) => {
    pending += decoder.decode(buf, { stream: true });
    let nl = pending.indexOf('\n');
    while (nl >= 0) {
      log(pending.slice(0, nl));
      pending = pending.slice(nl + 1);
      nl = pending.indexOf('\n');
    }
  };
  // A plain copy: the import is a namespace object whose members are getters.
  return {
    ...fs,
    writeSync(fd: number, buf: Uint8Array, ...rest: unknown[]) {
      if (fd === 1 || fd === 2) {
        emit(buf);
        return buf.length;
      }
      return (fs.writeSync as (...a: unknown[]) => number)(fd, buf, ...rest);
    },
    write(fd: number, buf: Uint8Array, offset: number, length: number, position: number | null,
      callback: (err: Error | null, n?: number) => void) {
      if (fd === 1 || fd === 2) {
        emit(buf.subarray(offset, offset + length));
        callback(null, length);
        return;
      }
      fs.write(fd, buf, offset, length, position, callback);
    },
  };
}

/** The parts of wasm_exec.js's Go class this host uses. */
interface GoInstance {
  importObject: WebAssembly.Imports;
  env: Record<string, string>;
  exited: boolean;
  exit: (code: number) => void;
  run(instance: WebAssembly.Instance): Promise<void>;
  _resume(): void;
  _scheduledTimeouts: Map<number, ReturnType<typeof setTimeout>>;
}

/** One FTW core running in this process. Only one may run at a time. */
export class FtwCore {
  private exited = false;

  private constructor(
    private readonly api: CoreApi,
    private readonly sockets: SocketHost,
    private readonly memory: WebAssembly.Memory,
    readonly assetsDir: string,
    readonly exitPromise: Promise<string>,
  ) {
    exitPromise.then(() => {
      this.exited = true;
      sockets.shutdown();
    });
  }

  static async load(opts: FtwHostOptions): Promise<FtwCore> {
    const g = globalThis as Record<string, unknown>;
    if (g.ftwHost) {
      throw new Error('an FTW core is already loaded in this process');
    }
    const log = opts.log ?? ((line: string) => console.log(line));
    g.fs = goFs(log);
    g.path ??= nodePath;
    // wasm_exec.js is Go's glue from the toolchain that built the wasm; it
    // defines globalThis.Go.
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    require(nodePath.join(opts.assetsDir, 'wasm_exec.js'));
    const GoCtor = g.Go as new () => GoInstance;

    const sockets = new SocketHost();
    let resolveReady!: (api: CoreApi) => void;
    const ready = new Promise<CoreApi>((r) => { resolveReady = r; });
    let resolveExit!: (reason: string) => void;
    const exitPromise = new Promise<string>((r) => { resolveExit = r; });
    let exitReason = '';
    g.ftwHost = {
      rootCertificates: tls.rootCertificates,
      ready: (api: CoreApi) => resolveReady(api),
      exited: (reason: string) => { exitReason = reason; },
      tcpConnect: sockets.tcpConnect.bind(sockets),
      tcpWrite: sockets.tcpWrite.bind(sockets),
      tcpClose: sockets.tcpClose.bind(sockets),
    };

    for (const flag of opts.v8Flags ?? ['--liftoff-only']) v8.setFlagsFromString(flag);
    const go = new GoCtor();
    go.env = { TZ: process.env.TZ ?? '', ...opts.goEnv };
    // Go calls exit on return or panic. Never let it end the host process.
    go.exit = (code: number) => { exitReason ||= `exit code ${code}`; };
    // wasm_exec.js leaves Go's timers scheduled when the program exits, and
    // a late timer or callback then calls _resume, which throws inside
    // Node's event loop. Make every late resume a no-op instead.
    const resume = go._resume.bind(go);
    go._resume = () => {
      if (!go.exited) resume();
    };
    const bytes = await fs.promises.readFile(nodePath.join(opts.assetsDir, 'ftw-core.wasm'));
    const { instance } = await WebAssembly.instantiate(bytes, go.importObject);
    go.run(instance)
      .then(() => exitReason || 'returned', (e) => `crashed: ${e}`)
      .then((reason) => {
        for (const t of go._scheduledTimeouts.values()) clearTimeout(t);
        go._scheduledTimeouts.clear();
        sockets.shutdown();
        delete g.ftwHost;
        resolveExit(reason);
        opts.onExit?.(reason);
      });
    const api = await Promise.race([
      ready,
      exitPromise.then((reason) => { throw new Error(`core exited before it was ready: ${reason}`); }),
    ]);
    return new FtwCore(api, sockets, instance.exports.mem as WebAssembly.Memory, opts.assetsDir, exitPromise);
  }

  get version() {
    return this.api.version;
  }

  get running() {
    return !this.exited;
  }

  /** The wasm instance's linear memory; Go's heap lives in it. It never shrinks. */
  get wasmMemoryBytes() {
    return this.memory.buffer.byteLength;
  }

  /** Sockets the core has open through this host. */
  get openSockets() {
    return this.sockets.open;
  }

  /**
   * Starts the drivers and the control loop. config is an ordinary FTW
   * config (YAML text, or an object); driver Lua paths resolve against
   * baseDir, by default the assets folder.
   */
  start(config: string | object, opts: { mode?: FtwMode; baseDir?: string } = {}) {
    const text = typeof config === 'string' ? config : JSON.stringify(config);
    return this.api.start(JSON.stringify({
      config: text,
      base_dir: opts.baseDir ?? this.assetsDir,
      mode: opts.mode ?? '',
    }));
  }

  async status(): Promise<FtwStatus> {
    return JSON.parse(await this.api.status()) as FtwStatus;
  }

  setMode(mode: FtwMode) {
    return this.api.setMode(mode);
  }

  /** Hands every device back to its own control and ends the core. */
  async stop() {
    if (this.exited) return;
    await this.api.stop();
    await this.exitPromise;
  }
}
