---
"ftw": patch
---

History reads answer faster. `/api/energy/daily` sums each day's recorded
time in SQL instead of reading every minute row into Go, and keeps it for a
day that is over, so a month asked for again reads no history rows. On the
home box a month took 1.4 s each time. `/api/energy/peaks` keeps each day of
the month under way once it is over and reads only the days still open. A
month under way took 1.4 s each time; the phone asks for it every quarter
hour while History is on screen.
