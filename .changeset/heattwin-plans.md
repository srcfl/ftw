---
"ftw": minor
---

The common house model now reads houses without a heat pump or floor sensors: each reading can be named on its own in `heat-twin.json`, and a room can have an electric radiator. A room in `heat.zones` can be planned with it by setting `model: house`. `heat.pause` proposes, in shadow only, when a heat pump would stand still through dear hours, inside the owner's limits for outdoor temperature, length, rest, rooms and hot water. Both are off until the owner sets them.
