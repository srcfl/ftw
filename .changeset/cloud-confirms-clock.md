---
"ftw": patch
---

A box whose host never tells the kernel that NTP has set the clock, such as FTW in Docker on a Synology NAS or a host that steps its clock, now has its clock confirmed by FTW Cloud at each connect. The box checks its own time against the time the service signs in `hello_ok` and never sets its clock from it. When the two agree to within 16 s, the box turns on what waited for a known clock: statistics, history in FTW Cloud's copy, alert times, live times through FTW Cloud, the daily energy report and agents. A box on 1970, or days behind, still counts as having no clock.
