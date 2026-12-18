---
"ftw": minor
---

FTW no longer plans or controls heating. Your heat pump or home automation decides how warm the home is, and FTW plans the battery and other loads around it. The shadow heat planner, the room models behind it and the `heat` settings are gone: an old `heat` section is dropped when the settings load, and the box deletes the files and learned room models it kept for them. Heat pump and temperature readings still show, and the load forecast still learns how much the home uses when it is cold. The manual heat-curve lever is gone too: the Heating card no longer has the offset buttons, `POST` and `DELETE /api/drivers/{name}/control` and the assistant's `driver.control` are removed, and a driver that still declares `controls` loads and reports as before while FTW ignores them. An assistant grant that named `driver.control` keeps its other rights.
