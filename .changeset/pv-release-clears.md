---
"ftw": patch
---

After FTW has limited your solar, it now sends the release until the inverter has accepted it once, and then stops. Before, every control tick sent the release again, also after a restart, and FTW kept treating the solar as limited. That stopped the solar forecast from learning at every site that had limited its solar once. A Ferroamp system needs the maximum solar power to go back to (`pplim_release_w` on the driver). Without it the driver cannot lift the limit, and FTW still counts the solar as limited.
