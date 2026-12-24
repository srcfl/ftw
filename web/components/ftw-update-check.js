// <ftw-update-check>: one line on the setup page's welcome step when a newer
// release is published.
//
// Setup goes on as usual: the line hides nothing and needs no answer. It
// names More → Version, where Update FTW is on every install that updates
// itself: native, Docker and the FTW box. GET /api/version/check answers 503
// on the others, such as the Home Assistant app, and the line stays away, as
// it does when the check fails.

import { FtwElement } from "./ftw-element.js";
import { apiFetch } from "./api-fetch.js";

class FtwUpdateCheck extends FtwElement {
  static styles = `
    :host { display: block; }
    :host(.hidden) { display: none; }
    p { margin: 0; font-size: 0.8rem; color: var(--fg-dim); }
  `;

  constructor() {
    super();
    this._info = null; // the /api/version/check answer
    this.classList.add("hidden");
  }

  connectedCallback() {
    super.connectedCallback();
    this._check();
  }

  async _check() {
    try {
      const r = await apiFetch("/api/version/check");
      if (!r.ok) return;
      this._info = await r.json();
      this.update();
    } catch (_) { /* setup never waits for the check */ }
  }

  render() {
    const info = this._info;
    const show = !!(info?.native && info.update_available && !info.skipped && info.latest);
    this.classList.toggle("hidden", !show);
    return show
      ? `<p>${escapeHTML(info.latest)} is out. Update after setup, under More → Version.</p>`
      : "";
  }
}

function escapeHTML(s) {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

customElements.define("ftw-update-check", FtwUpdateCheck);
