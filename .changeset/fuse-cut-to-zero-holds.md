---
"ftw": patch
---

A battery whose charge Core cut to nothing for the main fuse now stays off for the 30 seconds it was meant to. Core read a hold at 0 W as no hold, so it ordered full power again on the next round. With an oven and a one-phase battery on the same phase, the battery could go between full charge and full discharge every ten seconds for as long as the oven was on, with the fuse overloaded half the time.
