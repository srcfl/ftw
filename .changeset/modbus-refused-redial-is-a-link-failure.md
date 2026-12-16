---
"ftw": patch
---

When a Modbus device drops its connection in the middle of a poll and then refuses the new one, FTW now counts the poll as a link failure and does not keep its readings. Before, it took the refusal as an answer from the device, so a poll with one good read could pass as fresh and mark the driver healthy while the device was out of reach.
