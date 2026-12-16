---
"ftw": patch
---

FTW no longer ships the tool that converts history from the 3.2 to 3.4 betas, which kept it in DuckDB. A box that has run v0.142.1 or later since then is already converted and sees no change. A box whose history was never converted still refuses to start, changes no files, and now names `v0.142.1-beta.1`, the last release with the tool.
