---
"ftw": minor
---

The box answers two new History reads for the phone apps. `/api/energy/peaks?month=YYYY-MM` gives each day's highest hour of grid import in that month. With a demand tariff set, the tariff's hours count, and the answer adds the month's top hours on different days and their mean, the basis the grid company charges on. `/api/savings/daily` takes `month=YYYY-MM` too, so a client can read a whole year one month at a time, past the 90 days that `days=` reaches.
