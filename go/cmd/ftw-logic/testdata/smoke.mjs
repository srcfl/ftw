// Instantiates ftw-logic.wasm (TinyGo, wasm-unknown) with no imports, calls
// its exports and fails on a wrong answer. main_test.go holds the same cases
// for the Go build. Run by scripts/tinygo-check.sh:
//   node go/cmd/ftw-logic/testdata/smoke.mjs ftw-logic.wasm
import { readFileSync } from 'node:fs';
const mod = new WebAssembly.Module(readFileSync(process.argv[2]));
console.log('imports:', JSON.stringify(WebAssembly.Module.imports(mod)));
console.log('exports:', WebAssembly.Module.exports(mod).map((e) => `${e.name}:${e.kind}`).join(' '));
if (WebAssembly.Module.imports(mod).length) throw new Error('the module must need no imports');
const x = new WebAssembly.Instance(mod, {}).exports;
let failed = 0;
function check(name, got, want) {
  const ok = Number(got) === want;
  if (!ok) failed++;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name.trim()}: ${got}${ok ? '' : ` (want ${want})`}`);
}
x._initialize?.();
const g = (...a) => x.gate_evaluate(...a);
const ms = (n) => BigInt(n);
check('gate fresh            ', g(ms(1000), ms(60000), 16, 3, ms(1000), ms(1000), ms(1000), 0, 0), 0);
check('gate meter stale      ', g(ms(61000), ms(60000), 16, 3, ms(0), ms(0), ms(0), 0, 0), 1);
check('gate meter never seen ', g(ms(-1), ms(60000), 16, 3, ms(-1), ms(-1), ms(-1), 0, 0), 1);
check('gate one phase stale  ', g(ms(0), ms(60000), 16, 3, ms(0), ms(120000), ms(0), 0, 0), 2);
check('gate no phases sent   ', g(ms(0), ms(60000), 16, 3, ms(-1), ms(-1), ms(-1), 0, 0), 0);
check('gate frozen           ', g(ms(0), ms(60000), 16, 3, ms(-1), ms(-1), ms(-1), 1, 0), 1);
check('gate off grid         ', g(ms(0), ms(60000), 16, 3, ms(-1), ms(-1), ms(-1), 0, 1), 3);
check('charge cap default    ', x.battery_charge_cap(0, 0, -1, -1), 5000);
check('charge cap override 0 ', x.battery_charge_cap(4000, 4000, 0, 2000), 0);
check('both-zero ignored     ', x.battery_discharge_cap(4000, 3000, 0, 0), 3000);
check('modes                 ', x.mode_count(), 8);
// Frozen meter: the battery moves 3 kW while the meter repeats one total.
let frozen = 0;
x.meter_freeze_observe(ms(0), 2000, 0, 0, ms(0));
for (let t = 1; t <= 40; t++) frozen = x.meter_freeze_observe(ms(t * 1000), 2000, 3000, 3000, ms(t * 1000));
check('frozen after 40 s     ', frozen, 1);
console.log('linear memory         ', x.memory.buffer.byteLength, 'bytes');
if (failed) {
  console.error(`${failed} check(s) failed`);
  process.exit(1);
}
