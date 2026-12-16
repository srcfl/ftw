---
"ftw": patch
---

History writes stay grouped after a backup. Before, the first backup made FTW write each reading to the SD card on its own, about once a second, until it restarted. Now it goes back to one write per 15 seconds or 32 readings, which wears the card less.
