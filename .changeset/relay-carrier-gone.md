---
"ftw": patch
---

The contract drops `relay` from the carrier states, since no box or client carries a session that way. `cloud.tun` now says what its absence means: the box takes no phone session, so no app reaches it. Comments in the wire code name FTW Cloud where they named the relay. The box behaves as before.
