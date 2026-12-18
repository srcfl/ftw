---
"ftw": patch
---

Core holds less memory for its forecast calibration. It kept room for 40,000 past forecast errors whatever it had read, 15 MB on a new box and about 9 MB unused on a box with a month of history; it now keeps only the errors it read.
