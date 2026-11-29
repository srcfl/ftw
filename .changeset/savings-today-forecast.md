---
"ftw": minor
---

`/api/savings/daily` can say how today will end. While the day runs, today's row adds a `forecast`: the saving so far, plus what the plan saves from now to midnight, plus the battery's stored energy at midnight against where it started the day, valued at today's mean import price. A battery charged in the morning for the evening no longer reads as a loss at noon, and a day that spends energy bought yesterday pays for it. `forecast.closing_saved_ore` is what the row will read at midnight if the plan holds, since a finished day is not corrected for stored energy. The forecast is absent when there is no current plan, the plan stops before midnight, the day so far is less than 95 % measured and priced, or the battery level at midnight is unknown.
