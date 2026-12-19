// Settings → Price tab: spot price provider + zone + grid tariff + VAT.
//
// The zone list comes from /api/prices/zones, the same table the fetchers
// use, so the picker can't offer a zone the providers don't know. Country
// first, then zone — most countries have one, and nobody knows off-hand
// that Belgium's area code is "BE" while Italy has six.
(function () {
  var S = (window.FTWSettings = window.FTWSettings || { tabs: {} });
  S.tabs = S.tabs || {};

  // Filled by the first render that reaches the API; kept across renders so
  // switching tabs doesn't re-fetch. The Nordic fallback is what shipped
  // before the catalog existed — enough to keep the tab usable offline.
  var zones = null;

  // The grid tariff field holds everything paid per kWh on top of spot,
  // excluding VAT, and in Sweden that always includes energy tax. The
  // lowest rate is in the northern municipalities with the reduced tax
  // (26.4 öre in 2026, 36.0 elsewhere). Many northern grid operators charge
  // no transfer fee per kWh, so a correct total can sit just above it; a
  // value below it has left the tax out.
  var SE_LOWEST_ENERGY_TAX_ORE = "26.4";
  var SE_TARIFF_WARN_BELOW_ORE = 26;

  var FALLBACK = [
    { code: "SE1", country: "Sweden", currency: "SEK", name: "Sweden — Luleå" },
    { code: "SE2", country: "Sweden", currency: "SEK", name: "Sweden — Sundsvall" },
    { code: "SE3", country: "Sweden", currency: "SEK", name: "Sweden — Stockholm" },
    { code: "SE4", country: "Sweden", currency: "SEK", name: "Sweden — Malmö" },
  ];

  // elprisetjustnu is a Swedish service and 404s for anything else, so it
  // gets the Swedish zones and nothing more.
  function zonesFor(provider) {
    var all = zones || FALLBACK;
    if (provider === "elprisetjustnu") {
      return all.filter(function (z) { return z.code.indexOf("SE") === 0; });
    }
    return all;
  }

  function countriesFor(provider) {
    var seen = {}, out = [];
    zonesFor(provider).forEach(function (z) {
      if (!seen[z.country]) { seen[z.country] = true; out.push(z.country); }
    });
    return out;
  }

  function zoneByCode(code) {
    var all = zones || FALLBACK;
    for (var i = 0; i < all.length; i++) {
      if (all[i].code === code) return all[i];
    }
    return null;
  }

  function opt(value, label, selected) {
    return '<option value="' + value + '"' + (selected ? ' selected' : '') + '>' + label + '</option>';
  }

  S.tabs.price = {
    render: function (ctx) {
      var field = ctx.field, selectField = ctx.selectField, escHtml = ctx.escHtml;
      if (!ctx.config.price) ctx.config.price = {};
      var cfg = ctx.config.price;
      // An empty provider is not a choice. The form shows Sourceful; Save
      // on this tab stores that shown choice. Drawing the tab must not
      // write it, or opening Price and saving another tab would restart
      // FTW. "none" is a real choice and stays.
      var provider = cfg.provider || "sourceful";
      // A price section never saved: nothing in it is the owner's choice yet.
      var neverSaved = !cfg.provider;
      var zoneCode = cfg.zone || "SE3";
      // Switching to a Sweden-only provider while sitting on a foreign
      // zone would leave both selects empty, so the zone follows the
      // provider back into range.
      var available = zonesFor(provider);
      if (!available.some(function (z) { return z.code === zoneCode; }) && available.length) {
        zoneCode = available[0].code;
        ctx.setByPath(ctx.config, "price.zone", zoneCode);
      }
      var zone = zoneByCode(zoneCode);
      var country = zone ? zone.country : "Sweden";
      var currency = cfg.currency || (zone ? zone.currency : "SEK");
      // The tariff field shows 60 öre to a Swedish home, and Core adds
      // nothing when the setting is unset. Store what the form shows, or an
      // untouched Save leaves the plan pricing every kWh at spot alone.
      // Only on a section never saved: Core does not keep a 0, so a later
      // unset tariff may be the owner's 0. Outside SEK there is no number to
      // suggest, so the field starts empty.
      var tariffDefault = currency === "SEK" ? 60 : "";
      if (neverSaved && cfg.grid_tariff_ore_kwh == null && tariffDefault !== "") cfg.grid_tariff_ore_kwh = tariffDefault;
      var unit = window.FTWUnits ? window.FTWUnits.unitLabel(currency) : "öre";

      var countryOpts = countriesFor(provider).map(function (c) {
        return opt(escHtml(c), escHtml(c), c === country);
      }).join("");
      var inCountry = zonesFor(provider).filter(function (z) { return z.country === country; });
      var zoneOpts = inCountry.map(function (z) {
        // "Sweden — Stockholm" under the Sweden heading reads as
        // "SE3 · Stockholm"; a country with one zone is just its code.
        var sub = z.name && z.name.indexOf(" — ") > 0 ? z.name.split(" — ")[1] : "";
        return opt(escHtml(z.code), escHtml(sub ? z.code + " · " + sub : z.code), z.code === zoneCode);
      }).join("");

      return '<fieldset><legend>Spot price</legend>' +
        selectField("Provider", "price.provider", ["sourceful", "elprisetjustnu", "entsoe", "none"], "sourceful") +
        '<label>Country</label>' +
        '<select id="price-country">' + countryOpts + '</select>' +
        '<label>Bidding zone</label>' +
        '<select id="price-zone-select" data-path="price.zone">' + zoneOpts + '</select>' +
        selectField("Currency", "price.currency",
          ["EUR", "SEK", "NOK", "DKK", "PLN", "CZK", "HUF", "RON", "CHF"], currency,
          "Prices are converted to this currency with ECB daily rates. It follows the country you pick; " +
          "change it only if you are billed in something else. Switching it clears cached prices.") +
        '<div class="field-row"><div>' +
        field("Grid tariff excl. VAT (" + escHtml(unit) + "/kWh)", "price.grid_tariff_ore_kwh", "number", tariffDefault,
          "Everything you pay per kWh on top of the spot price, excluding VAT: the grid operator's " +
          "transfer fee, energy tax and your retailer's mark-up.") +
        '</div><div>' +
        field("VAT (%)", "price.vat_percent", "number", 25) +
        '</div></div>' +
        '<div class="field-row"><div>' +
        field("Demand charge weekday 06–20 excl. VAT (" + escHtml(unit) + "/kW)", "price.demand_price_per_kw", "number", 0,
          "Peak-power tariff on mean import during local weekday 06–20, excluding VAT. Same units as the grid tariff, per kW. 0 disables it. Core expands clock hours, including DST.") +
        '</div><div>' +
        field("Demand charge top hours", "price.demand_top_n", "number", 3,
          "How many highest weekday hours are averaged. Empty or 0 means 3.") +
        '</div></div>' +
        '<div class="field-row"><div>' +
        field("Export bonus (" + escHtml(unit) + "/kWh)", "price.export_bonus_ore_kwh", "number", 0) +
        '</div><div>' +
        field("Export fee (" + escHtml(unit) + "/kWh)", "price.export_fee_ore_kwh", "number", 0) +
        '</div></div>' +
        '<p id="tariff-warning" class="tariff-warning" style="display:none">' +
        '⚠ This is less than the lowest Swedish energy tax on electricity, ' +
        SE_LOWEST_ENERGY_TAX_ORE + ' öre/kWh excl. VAT. Include energy tax, the transfer fee and ' +
        'your retailer\'s mark-up. Too low a value makes the planner charge from the grid too often.</p>' +
        '<p id="country-note" class="tariff-warning" style="display:none">' +
        '⚠ Grid tariff and VAT still hold their Swedish defaults. Set both for your own country — ' +
        'the planner prices every decision with them.</p>' +
        field("API key (ENTSO-E only)", "price.api_key", "text", "") +
        '</fieldset>' +
        '<p style="color:var(--text-dim);font-size:0.8rem;margin-top:8px">' +
        'Sourceful is the keyless default and covers every European bidding zone ENTSO-E publishes. ' +
        'elprisetjustnu.se remains a Sweden-only alternative. Direct ENTSO-E access needs an API key. ' +
        'FX rates come from ECB daily.' +
        '</p>';
    },

    after: function (ctx) {
      var bodyEl = ctx.bodyEl;

      // Load the catalog once, then re-render so the picker shows every
      // zone rather than the Nordic fallback.
      if (!zones) {
        ctx.apiFetch("/api/prices/zones")
          .then(function (r) { return r.json(); })
          .then(function (j) {
            if (!j || !Array.isArray(j.zones) || !j.zones.length) return;
            zones = j.zones;
            ctx.captureCurrentTab();
            ctx.renderTab("price");
          })
          .catch(function () { /* fallback list stays */ });
      }

      var countryEl = bodyEl.querySelector("#price-country");
      var zoneEl = bodyEl.querySelector("#price-zone-select");
      var providerEl = bodyEl.querySelector('[data-path="price.provider"]');
      var currencyEl = bodyEl.querySelector('[data-path="price.currency"]');

      // Changing country or provider changes which zones exist, so both
      // re-render the tab rather than patching the options in place.
      // Capture first, then override: captureCurrentTab reads the visible
      // selects, so anything set before it would be written straight back
      // to the old value.
      function rerender(override) {
        ctx.captureCurrentTab();
        if (override) override();
        ctx.renderTab("price");
      }

      if (countryEl) {
        countryEl.addEventListener("change", function () {
          var first = (zones || FALLBACK).filter(function (z) {
            return z.country === countryEl.value;
          })[0];
          rerender(function () {
            if (!first) return;
            ctx.setByPath(ctx.config, "price.zone", first.code);
            // The currency follows the country — picking Belgium should
            // not leave the household paying in öre.
            ctx.setByPath(ctx.config, "price.currency", first.currency);
          });
        });
      }
      if (zoneEl) {
        zoneEl.addEventListener("change", function () {
          var z = zoneByCode(zoneEl.value);
          rerender(function () {
            if (z) ctx.setByPath(ctx.config, "price.currency", z.currency);
          });
        });
      }
      if (providerEl) providerEl.addEventListener("change", function () { rerender(); });
      if (currencyEl) currencyEl.addEventListener("change", function () { rerender(); });

      // The floor is a Swedish number. Outside SEK we can't name a
      // threshold without inventing one, so the note replaces the warning.
      var input = bodyEl.querySelector('[data-path="price.grid_tariff_ore_kwh"]');
      var warn = bodyEl.querySelector("#tariff-warning");
      var note = bodyEl.querySelector("#country-note");
      var currency = (ctx.config.price && ctx.config.price.currency) || "SEK";
      var vat = ctx.getByPath(ctx.config, "price.vat_percent", 25);
      if (note) {
        note.style.display = currency !== "SEK" && Number(vat) === 25 ? "block" : "none";
      }
      if (!input || !warn) return;
      function check() {
        var v = parseFloat(input.value);
        var low = currency === "SEK" && !isNaN(v) && v < SE_TARIFF_WARN_BELOW_ORE;
        warn.style.display = low ? "block" : "none";
        input.classList.toggle("field-warn", low);
      }
      input.addEventListener("input", check);
      check();
    },
  };
})();
