---
"ftw": patch
---

The bundled `foxess_h3_smart` driver, 0.11.0, reports whether the inverter is
on the grid or islanded, so `/api/status` shows the site's `grid_state` on a
FoxESS H3-Smart or 1K5 site (srcfl/device-drivers#285). Nothing else in the
bundled drivers changed.
