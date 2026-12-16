---
"ftw": minor
---

A home set up from the FTW app can turn on the plan there. Until now it only measured: the app had no way to give the price area, the main fuse and the battery's size, so FTW controlled nothing until they were set elsewhere. `GET /api/setup/plan` says which batteries FTW can control, and `POST /api/setup/plan` saves the owner's three answers, waits until the meter answers, turns control on and restarts in the planner mode, without selling from the battery. A home with nothing to control is not asked.
