---
"ftw": minor
---

Settings → Batteries has an idle tolerance per battery: how much power the battery may show while FTW asks it to idle before FTW says it is not following. Some inverters run on the battery and draw a little over 100 W by themselves, which gave a false warning again and again at night. Blank keeps 100 W; set 100 to 500 W (`batteries.<name>.idle_tolerance_w`). It applies at once and changes only the warning, not what FTW asks the battery to do.
