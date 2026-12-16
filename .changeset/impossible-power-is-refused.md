---
"ftw": patch
---

FTW now refuses a power reading over 100 MW. Some devices fill a register they have no value for with the largest number it holds. Before, one such reading went into the smoothed value that control reads, and stayed there. Now the last real reading stays until a new one comes, or grows stale.
