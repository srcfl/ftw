---
"ftw": patch
---

Boxes on the balena image now start FTW through its launcher, as a Linux computer and Docker do, so they get Update FTW on the box's page and in the app, `ftw update` and `ftw rollback`, and the app's factory reset. A fleet deploy with a newer release still reaches them, once as a trial that falls back if the release does not start; a box that updated itself past the fleet's release keeps its own. The first start after the deploy installs the image's release in a volume of its own; settings and history stay where they are.
