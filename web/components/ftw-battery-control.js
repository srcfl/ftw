// <ftw-battery-control> — operator-pinned battery setpoint modal.
//
// Wraps a <ftw-modal> with a direction segmented control (charge /
// discharge / idle), optional battery scope, power input, duration
// chips (5 / 15 / 30 min), active-hold banner, and Stop / Install
// buttons. Talks to the /api/battery/manual_hold endpoints; core keeps
// every safety limit in force.
//
// Usage:
//
//   <ftw-battery-control id="battery-control"></ftw-battery-control>
//
//   const el = document.getElementById("battery-control");
//   el.open();          // whole battery pool
//   el.open("bat_a");   // selected battery
//
// Opening from another component (e.g. battery-planet click) is the
// only entry point — there's no auto-open behavior.

import { FtwElement } from "./ftw-element.js";
import { apiFetch } from "./api-fetch.js";

class FtwBatteryControl extends FtwElement {
  static styles = `
    :host { display: contents; font-family: var(--sans); color: var(--fg); }

    .row {
      display: flex;
      flex-direction: column;
      gap: 8px;
      margin-bottom: 16px;
    }
    .row.hidden { display: none; }

    .label {
      font-family: var(--mono);
      font-size: 0.7rem;
      font-weight: 500;
      text-transform: uppercase;
      letter-spacing: 0.18em;
      color: var(--fg-muted);
    }

    .segmented {
      display: flex;
      background: var(--ink-sunken);
      border: 1px solid var(--line);
      border-radius: 8px;
      padding: 2px;
      gap: 2px;
    }
    .seg-btn {
      flex: 1;
      border: 0;
      background: transparent;
      color: var(--fg-dim);
      padding: 9px 10px;
      border-radius: 6px;
      font-family: var(--sans);
      font-size: 14px;
      font-weight: 500;
      cursor: pointer;
      transition: background 120ms, color 120ms;
    }
    .seg-btn:hover { color: var(--fg); }
    .seg-btn.active {
      background: var(--accent-e);
      color: var(--on-accent);
    }

    .power-wrap {
      display: flex;
      align-items: center;
      gap: 10px;
    }
    .power-wrap input {
      flex: 1;
      background: var(--ink-raised);
      border: 1px solid var(--line);
      border-radius: 8px;
      padding: 10px 12px;
      color: var(--fg);
      font-family: var(--mono);
      font-size: 0.95rem;
      font-variant-numeric: tabular-nums;
    }
    .power-wrap input:focus {
      outline: none;
      border-color: var(--accent-e);
    }
    .unit {
      font-family: var(--mono);
      color: var(--fg-muted);
      font-size: 0.78rem;
      text-transform: uppercase;
      letter-spacing: 0.18em;
    }

    .chips {
      display: flex;
      gap: 6px;
      flex-wrap: wrap;
    }
    .chip {
      border: 1px solid var(--line);
      background: transparent;
      color: var(--fg-dim);
      padding: 6px 14px;
      border-radius: 999px;
      cursor: pointer;
      font-family: var(--sans);
      font-size: 13px;
      font-weight: 500;
      transition: border-color 120ms, color 120ms;
    }
    .chip:hover {
      color: var(--fg);
      border-color: var(--fg-dim);
    }
    .chip.active {
      background: var(--accent-e);
      color: var(--on-accent);
      border-color: var(--accent-e);
    }

    .active-banner {
      background: color-mix(in srgb, var(--accent-e) 10%, transparent);
      border: 1px solid var(--accent-e);
      border-radius: 8px;
      padding: 12px 14px;
      margin-bottom: 16px;
    }
    .active-banner.hidden { display: none; }
    .active-headline {
      font-family: var(--sans);
      font-weight: 600;
      color: var(--accent-e);
      margin-bottom: 2px;
    }
    .active-detail {
      font-family: var(--mono);
      font-size: 12px;
      color: var(--fg-dim);
      font-variant-numeric: tabular-nums;
    }

    .error {
      background: color-mix(in srgb, var(--alarm) 12%, transparent);
      border: 1px solid var(--alarm);
      color: var(--alarm);
      padding: 8px 12px;
      border-radius: 8px;
      font-size: 13px;
      margin-top: 8px;
    }
    .error.hidden { display: none; }


    /* The sheet answers "Are we in control?" first; manual override is a
       deliberate second step, so its form stays folded until opened. */
    .override {
      border-top: 1px solid var(--line);
      margin-top: 14px;
      padding-top: 12px;
    }
    .override > summary {
      cursor: pointer;
      font-family: var(--sans);
      font-size: 14px;
      font-weight: 500;
      color: var(--fg-dim);
      padding: 4px 0 8px;
    }
    .override > summary:hover { color: var(--fg); }
    .override[open] > summary { margin-bottom: 8px; }
    .install-btn {
      width: 100%;
      padding: 11px 18px;
      border-radius: 8px;
      cursor: pointer;
      font-family: var(--sans);
      font-weight: 500;
      font-size: 14px;
      background: var(--accent-e);
      color: var(--on-accent, #0a0a0a);
      border: 1px solid var(--accent-e);
      margin-top: 4px;
    }
    .install-btn:disabled { opacity: 0.45; cursor: not-allowed; }
    .active-banner {
      display: flex;
      align-items: center;
      gap: 12px;
    }
    .active-text { flex: 1; }
    .stop-btn {
      padding: 8px 14px;
      border-radius: 8px;
      cursor: pointer;
      font-family: var(--sans);
      font-weight: 500;
      font-size: 14px;
      background: transparent;
      color: var(--alarm);
      border: 1px solid var(--alarm);
    }
    .stop-btn:hover:not(:disabled) { background: color-mix(in srgb, var(--alarm) 12%, transparent); }
    .stop-btn:disabled { opacity: 0.45; cursor: not-allowed; }
  `;

  constructor() {
    super();
    this._refreshTimer = null;
    this._calibratingDrivers = [];
    this._installing = false;
    this._formState = { direction: "charge", holdS: 900, scopeDriver: "", scopeMode: "pool" };
  }

  connectedCallback() {
    super.connectedCallback();
  }

  disconnectedCallback() {
    if (this._refreshTimer) {
      clearInterval(this._refreshTimer);
      this._refreshTimer = null;
    }
  }

  open(driverName) {
    const modal = this.shadowRoot.querySelector("ftw-modal");
    if (!modal) return;
    this._showError("");
    const driver = (driverName && String(driverName).trim()) || "";
    this._formState.scopeDriver = driver;
    this._formState.scopeMode = driver ? "driver" : "pool";
    this._selectDirection(this._formState.direction);
    this._selectDuration(this._formState.holdS);
    this._renderScope();
    const title = this.shadowRoot.querySelector("[data-title]");
    if (title) title.textContent = driver ? "Battery · " + driver : "Batteries";
    modal.open();
    this._refresh();
    if (this._refreshTimer) clearInterval(this._refreshTimer);
    this._refreshTimer = setInterval(() => this._refresh(), 3000);
  }

  render() {
    return `
      <ftw-modal style="--ftw-modal-max-width:420px">
        <span slot="title" data-title>Battery</span>

        <slot name="status"></slot>

        <div class="active-banner hidden" data-active>
          <div class="active-text">
            <div class="active-headline"></div>
            <div class="active-detail"></div>
          </div>
          <button type="button" class="stop-btn" data-stop disabled>Stop</button>
        </div>

        <details class="override" data-override>
          <summary>Manual override</summary>

        <div class="row hidden" data-scope-row>
          <label class="label">Scope</label>
          <div class="segmented" role="radiogroup" aria-label="Battery scope">
            <button type="button" class="seg-btn active" data-scope="pool" role="radio" aria-checked="true">All batteries</button>
            <button type="button" class="seg-btn" data-scope="driver" role="radio" aria-checked="false" data-scope-driver-label>This battery</button>
          </div>
        </div>

        <div class="row">
          <label class="label">Direction</label>
          <div class="segmented" role="radiogroup" aria-label="Direction">
            <button type="button" class="seg-btn active" data-direction="charge" role="radio" aria-checked="true">Charge</button>
            <button type="button" class="seg-btn" data-direction="discharge" role="radio" aria-checked="false">Discharge</button>
            <button type="button" class="seg-btn" data-direction="idle" role="radio" aria-checked="false">Idle</button>
          </div>
        </div>

        <div class="row" data-power-row>
          <label class="label" for="power-input">Power</label>
          <div class="power-wrap">
            <input data-power-input type="number" min="0" step="100" value="3000" inputmode="numeric"/>
            <span class="unit">W</span>
          </div>
        </div>

        <div class="row">
          <label class="label">Duration</label>
          <div class="chips">
            <button type="button" class="chip" data-hold="300">5 min</button>
            <button type="button" class="chip active" data-hold="900">15 min</button>
            <button type="button" class="chip" data-hold="1800">30 min</button>
          </div>
        </div>

        <div class="error hidden" data-error></div>
          <p class="hidden" data-calibration role="status"></p>
          <button type="button" class="install-btn" data-install>Install hold</button>
        </details>
      </ftw-modal>
    `;
  }

  afterRender() {
    const root = this.shadowRoot;
    const modal = root.querySelector("ftw-modal");
    const directionBtns = root.querySelectorAll("[data-direction]");
    const scopeBtns = root.querySelectorAll("[data-scope]");
    const chips = root.querySelectorAll(".chip");
    const installBtn = root.querySelector("[data-install]");
    const stopBtn = root.querySelector("[data-stop]");

    directionBtns.forEach((b) => {
      b.addEventListener("click", () => this._selectDirection(b.dataset.direction));
    });
    scopeBtns.forEach((b) => {
      b.addEventListener("click", () => this._selectScope(b.dataset.scope));
    });
    chips.forEach((c) => {
      c.addEventListener("click", () => this._selectDuration(Number(c.dataset.hold)));
    });

    installBtn.addEventListener("click", () => this._install());
    stopBtn.addEventListener("click", () => this._stop());

    modal.addEventListener("ftw-modal-close", () => {
      if (this._refreshTimer) {
        clearInterval(this._refreshTimer);
        this._refreshTimer = null;
      }
    });
  }

  _renderScope() {
    const root = this.shadowRoot;
    const row = root.querySelector("[data-scope-row]");
    if (!row) return;
    const hasDriver = !!this._formState.scopeDriver;
    row.classList.toggle("hidden", !hasDriver);
    const label = root.querySelector("[data-scope-driver-label]");
    if (label && hasDriver) label.textContent = this._formState.scopeDriver;
    this._selectScope(this._formState.scopeMode);
  }

  _selectScope(mode) {
    if (mode === "driver" && !this._formState.scopeDriver) mode = "pool";
    this._formState.scopeMode = mode;
    this.shadowRoot.querySelectorAll("[data-scope]").forEach((button) => {
      const on = button.dataset.scope === mode;
      button.classList.toggle("active", on);
      button.setAttribute("aria-checked", on ? "true" : "false");
    });
    this._renderInstallAvailability();
    this.dispatchEvent(new CustomEvent('ftw-battery-scope', {bubbles:true, composed:true,
      detail:{driver:mode === 'driver' ? this._formState.scopeDriver : ''}}));
  }

  _selectDirection(dir) {
    this._formState.direction = dir;
    const root = this.shadowRoot;
    root.querySelectorAll("[data-direction]").forEach((b) => {
      const on = b.dataset.direction === dir;
      b.classList.toggle("active", on);
      b.setAttribute("aria-checked", on ? "true" : "false");
    });
    // Idle has no power magnitude — hide the row to keep the form
    // honest. Reappears the moment the user picks charge or discharge.
    const powerRow = root.querySelector("[data-power-row]");
    if (powerRow) powerRow.classList.toggle("hidden", dir === "idle");
  }

  _selectDuration(holdS) {
    this._formState.holdS = holdS;
    this.shadowRoot.querySelectorAll(".chip").forEach((c) => {
      c.classList.toggle("active", Number(c.dataset.hold) === holdS);
    });
  }

  _showError(msg) {
    const errBox = this.shadowRoot.querySelector("[data-error]");
    if (!errBox) return;
    if (!msg) {
      errBox.classList.add("hidden");
      errBox.textContent = "";
      return;
    }
    errBox.textContent = msg;
    errBox.classList.remove("hidden");
  }

  _renderActive(d) {
    const root = this.shadowRoot;
    const banner = root.querySelector("[data-active]");
    const stopBtn = root.querySelector("[data-stop]");
    if (!banner || !stopBtn) return;
    if (!d || !d.active) {
      banner.classList.add("hidden");
      stopBtn.disabled = true;
      return;
    }
    const dir = d.direction || "idle";
    const scope = d.driver ? " · " + d.driver : " · all batteries";
    const headline =
      dir === "charge"    ? "Charging at " + (d.power_w || 0) + " W" + scope :
      dir === "discharge" ? "Discharging at " + (d.power_w || 0) + " W" + scope :
                            "Holding idle" + scope;
    let remaining = "";
    if (d.expires_at_ms) {
      const ms = d.expires_at_ms - Date.now();
      if (ms > 0) {
        const totalSec = Math.round(ms / 1000);
        const min = Math.floor(totalSec / 60);
        const sec = totalSec % 60;
        remaining = "Expires in " + (min > 0 ? min + " min " : "") + sec + " s";
      } else {
        remaining = "Expired";
      }
    }
    banner.querySelector(".active-headline").textContent = headline;
    banner.querySelector(".active-detail").textContent = remaining;
    banner.classList.remove("hidden");
    stopBtn.disabled = false;
  }

  _renderInstallAvailability() {
    const driver = this._formState.scopeMode === "driver" ? this._formState.scopeDriver : "";
    const blocked = !!driver && this._calibratingDrivers.includes(driver);
    const message = blocked
      ? "Manual override is unavailable while this battery is calibrating."
      : !driver && this._calibratingDrivers.length
        ? "This override skips batteries that are calibrating."
        : "";
    const notice = this.shadowRoot.querySelector("[data-calibration]");
    notice.textContent = message;
    notice.classList.toggle("hidden", !message);
    this.shadowRoot.querySelector("[data-install]").disabled = blocked || this._installing;
  }

  _refresh() {
    apiFetch("/api/battery/manual_hold")
      .then((r) => {
        if (!r.ok) throw new Error("HTTP " + r.status);
        return r.json();
      })
      .then((d) => {
        this._calibratingDrivers = d.calibrating_drivers || [];
        this._renderInstallAvailability();
        this._renderActive(d);
      })
      .catch(() => { /* keep the last state the box confirmed */ });
  }

  _install() {
    this._showError("");
    const dir = this._formState.direction;
    const holdS = this._formState.holdS;
    const installBtn = this.shadowRoot.querySelector("[data-install]");
    if (installBtn.disabled) return;
    let powerW = 0;
    if (dir !== "idle") {
      const input = this.shadowRoot.querySelector("[data-power-input]");
      powerW = Number(input.value);
      if (!isFinite(powerW) || powerW < 0) {
        this._showError("Power must be a non-negative number");
        return;
      }
    }
    const body = { direction: dir, power_w: powerW, hold_s: holdS };
    if (this._formState.scopeMode === "driver" && this._formState.scopeDriver) {
      body.driver = this._formState.scopeDriver;
    }
    this._installing = true;
    this._renderInstallAvailability();
    apiFetch("/api/battery/manual_hold", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    })
      .then((r) => {
        if (!r.ok) {
          return r.json().then((j) => {
            throw new Error((j && j.error) || ("HTTP " + r.status));
          });
        }
        return r.json();
      })
      .then((d) => this._renderActive(d))
      .catch((err) => this._showError(err.message || "Failed to install hold"))
      .finally(() => {
        this._installing = false;
        this._renderInstallAvailability();
      });
  }

  _stop() {
    this._showError("");
    const stopBtn = this.shadowRoot.querySelector("[data-stop]");
    stopBtn.disabled = true;
    apiFetch("/api/battery/manual_hold", { method: "DELETE" })
      .then((r) => {
        if (!r.ok) throw new Error("HTTP " + r.status);
        return r.json();
      })
      .then((d) => this._renderActive(d))
      .catch((err) => {
        this._showError(err.message || "Failed to clear hold");
        stopBtn.disabled = false;
      });
  }
}

customElements.define("ftw-battery-control", FtwBatteryControl);
