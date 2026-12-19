---
"ftw": minor
---

The FTW box: a Raspberry Pi image with FTW already installed, for boxes
handed to people who have never set one up. Its label carries the claim
code the owner gives ChatGPT or Claude. On a cable it answers at
http://ftw.local. Without a network, or while FTW is new, it opens its own
Wi-Fi network named on the box's label, where a page picks the home Wi-Fi.
When no phone joins that network for three minutes, the box gives its
Wi-Fi chip new power by itself, as a power cut would.
No SSH server runs and no account can log in; the operating system patches
itself. `make box-image TAG=…` builds it and `make box-image-test` boots it
in a container. See docs/ftw-box.md and ADR 0013. FTW itself is unchanged.
