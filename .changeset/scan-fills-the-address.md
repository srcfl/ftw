---
"ftw": patch
---

The box's own page adds a found device by its address in numbers. It used to fill in a device's `.local` name when a scan found one, and a box cannot find a device by that name, so Add and test said that no telemetry came. The scan's list, the address it fills in and the hints under the field now use the address, and the page no longer offers a `.local` name. A name you type yourself is still saved as you typed it.
