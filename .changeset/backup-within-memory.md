---
"ftw": patch
---

A full backup no longer gets FTW killed for lack of memory. Core put its raw copy of the database in /dev/shm whenever that had room, but a file there is memory, and the service caps FTW at 512 MB. A 716 MB history on a 3.7 GB computer got FTW killed at each try, and it controlled nothing for some minutes each time. The copy now goes to /dev/shm only when it takes at most half of the memory FTW may still use, and otherwise beside the backup. A scheduled backup that FTW stopped during now counts as a failed try, so the next one waits half a day. Before, FTW began the same backup again five minutes after each start.
