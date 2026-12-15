// The FTW site device: grid, solar and battery power in FTW's site
// convention (+ flows into the site), battery charge, mode and whether FTW
// is steering the battery. A value that is not live shows as empty, never as
// the last number.

import { Device } from 'homey';
import type { SiteView } from '../../app';
import type { FtwStatus } from '../../lib/ftw-host';

// Why FTW is not steering the battery, in words. Unknown reasons show as-is.
const DISPATCH_TEXT: Record<string, string> = {
  ok: 'Steering',
  starting: 'Starting',
  site_meter_stale: 'Paused: no fresh grid meter reading',
  site_phase_currents_stale: 'Paused: no fresh phase currents for the fuse limit',
  no_site_meter: 'Paused: no grid meter in the config',
  stopped: 'Stopped',
};

function dispatchText(st: FtwStatus) {
  if (st.mode === 'idle' && st.dispatch === 'ok') return 'Idle: devices run on their own';
  return DISPATCH_TEXT[st.dispatch] ?? st.dispatch;
}

/** Problems worth a warning: closed dispatch or an unhealthy driver. */
function warning(st: FtwStatus) {
  const lines: string[] = [];
  if (st.dispatch !== 'ok' && st.dispatch !== 'starting') lines.push(dispatchText(st));
  for (const d of st.drivers) {
    if (d.status !== 'ok') lines.push(`${d.name}: ${d.status}${d.error ? ` (${d.error})` : ''}`);
    else if (d.command_error) lines.push(`${d.name}: last command failed (${d.command_error})`);
  }
  return lines.join('\n');
}

class SiteDevice extends Device {
  private unsubscribe?: () => void;
  private showing: Promise<void> = Promise.resolve();

  async onInit() {
    this.registerCapabilityListener('ftw_mode', async (mode: string) => {
      await this.homey.app.setMode(mode);
    });
    this.unsubscribe = this.homey.app.subscribe((view) => {
      // One update at a time, in order.
      this.showing = this.showing.then(() => this.show(view)).catch((e) => this.error(e));
    });
  }

  async onUninit() {
    this.unsubscribe?.();
  }

  async onDeleted() {
    this.unsubscribe?.();
  }

  private async show(view: SiteView) {
    const st = view.status;
    if (!st) {
      // No core, no readings: clear them rather than keep the last ones.
      await this.setValues({
        'measure_power.grid': null,
        'measure_power.pv': null,
        'measure_power.battery': null,
        ftw_soc: null,
        ftw_dispatch: 'Stopped',
      });
      await this.setUnavailable(view.problem ?? 'FTW is not running');
      return;
    }
    if (!this.getAvailable()) await this.setAvailable();
    await this.setValues({
      'measure_power.grid': st.grid?.w ?? null,
      'measure_power.pv': st.pv?.w ?? null,
      'measure_power.battery': st.battery?.w ?? null,
      ftw_soc: st.battery_soc === undefined ? null : Math.round(st.battery_soc * 1000) / 10,
      ftw_mode: st.mode,
      ftw_dispatch: dispatchText(st),
    });
    const w = warning(st);
    if (w) await this.setWarning(w);
    else await this.unsetWarning();
  }

  private async setValues(values: Record<string, unknown>) {
    for (const [cap, value] of Object.entries(values)) {
      if (this.getCapabilityValue(cap) !== value) await this.setCapabilityValue(cap, value);
    }
  }
}

module.exports = SiteDevice;
