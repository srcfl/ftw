// Runs FTW's wasm core in plain Node, the way the Homey app does, and
// prints its status and this process's memory. For trying the core against
// the simulators without a Homey.
//
//   npm run build && node .homeybuild/scripts/run-node.js \
//     --config test/sungrow-sim.yaml --base-dir ../.. --mode self_consumption --for 60
//
// Flags: --assets (default assets/ftw), --config, --base-dir (default: the
// assets folder), --mode, --for seconds (default 30), --every seconds (5),
// --v8-flags "<flags>" ("" for V8's defaults; default --liftoff-only),
// --go-env "GOGC=50 ...".

import * as fs from 'node:fs';
import * as path from 'node:path';
import { FtwCore, FtwMode } from '../lib/ftw-host';

function flag(name: string, fallback?: string): string | undefined {
  const i = process.argv.indexOf(`--${name}`);
  return i >= 0 ? process.argv[i + 1] : fallback;
}

const mb = (n: number) => Math.round(n / 1024 / 102.4) / 10;

// Linux only: RSS alone drops when the kernel reclaims or swaps pages under
// memory pressure. RssAnon + VmSwap is the private memory the process holds
// wherever it is; RssFile is mostly the shared node binary.
function procStatus(): Record<string, number> {
  try {
    const out: Record<string, number> = {};
    for (const line of fs.readFileSync('/proc/self/status', 'utf8').split('\n')) {
      const m = /^(RssAnon|RssFile|VmSwap|VmHWM):\s+(\d+) kB/.exec(line);
      if (m) out[m[1]] = Number(m[2]) * 1024;
    }
    // PSS is what Homey's Developer Tools show: private pages plus a share
    // of pages mapped by other processes too.
    const pss = /^Pss:\s+(\d+) kB/m.exec(fs.readFileSync('/proc/self/smaps_rollup', 'utf8'));
    return {
      pss_mb: pss ? mb(Number(pss[1]) * 1024) : -1,
      anon_plus_swap_mb: mb((out.RssAnon ?? 0) + (out.VmSwap ?? 0)),
      rss_file_mb: mb(out.RssFile ?? 0),
      swap_mb: mb(out.VmSwap ?? 0),
      hwm_mb: mb(out.VmHWM ?? 0),
    };
  } catch {
    return {};
  }
}

function memory(core?: FtwCore) {
  const m = process.memoryUsage();
  return {
    ...procStatus(),
    rss_mb: mb(m.rss),
    heap_used_mb: mb(m.heapUsed),
    external_mb: mb(m.external),
    array_buffers_mb: mb(m.arrayBuffers),
    wasm_mb: core ? mb(core.wasmMemoryBytes) : undefined,
  };
}

async function main() {
  const appDir = path.resolve(__dirname, '../..');
  const assets = path.resolve(flag('assets', path.join(appDir, 'assets/ftw'))!);
  const configPath = flag('config');
  if (!configPath) throw new Error('--config is required');
  const seconds = Number(flag('for', '30'));
  const every = Number(flag('every', '5'));
  const mode = flag('mode') as FtwMode | undefined;
  const baseDir = flag('base-dir') ? path.resolve(flag('base-dir')!) : undefined;

  console.log(JSON.stringify({ at: 'before_load', ...memory() }));
  const t0 = performance.now();
  const v8Flags = flag('v8-flags') !== undefined ? flag('v8-flags')!.split(' ').filter(Boolean) : undefined;
  const goEnv = Object.fromEntries((flag('go-env') ?? '').split(' ').filter(Boolean).map((kv) => kv.split('=', 2)));
  const core = await FtwCore.load({ assetsDir: assets, v8Flags, goEnv, log: (l) => console.error(`[core] ${l}`) });
  console.log(JSON.stringify({ at: 'loaded', load_ms: Math.round(performance.now() - t0), version: core.version, ...memory(core) }));

  const t1 = performance.now();
  await core.start(fs.readFileSync(configPath, 'utf8'), { mode, baseDir });
  console.log(JSON.stringify({ at: 'started', start_ms: Math.round(performance.now() - t1), ...memory(core) }));

  const deadline = Date.now() + seconds * 1000;
  let cpuAt = process.cpuUsage();
  let wallAt = performance.now();
  let peakRss = 0;
  let peakPrivate = 0;
  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, every * 1000));
    const st = await core.status();
    const mem = memory(core);
    // CPU time of the whole process (all threads, incl. V8's compiler and
    // GC threads) as a share of one core since the last line.
    const cpu = process.cpuUsage(cpuAt);
    const cpuPct = Math.round(((cpu.user + cpu.system) / 1000 / (performance.now() - wallAt)) * 1000) / 10;
    cpuAt = process.cpuUsage();
    wallAt = performance.now();
    peakRss = Math.max(peakRss, mem.rss_mb);
    peakPrivate = Math.max(peakPrivate, (mem as Record<string, number>).anon_plus_swap_mb ?? 0);
    console.log(JSON.stringify({
      at: 'status', dispatch: st.dispatch, mode: st.mode, ticks: st.ticks,
      grid_w: st.grid?.w, pv_w: st.pv?.w, battery_w: st.battery?.w, soc: st.battery_soc,
      targets: st.targets.map((t) => [t.driver, Math.round(t.target_w)]),
      drivers: st.drivers.map((d) => [d.name, d.status, d.error ?? '']),
      sockets: core.openSockets, cpu_pct: cpuPct, ...mem,
    }));
  }
  const t2 = performance.now();
  await core.stop();
  console.log(JSON.stringify({ at: 'stopped', stop_ms: Math.round(performance.now() - t2), peak_rss_mb: peakRss, peak_private_mb: peakPrivate, sockets: core.openSockets, running: core.running, ...memory(core) }));
}

main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
