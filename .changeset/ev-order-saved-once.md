---
"ftw": patch
---

While a car was plugged in, FTW wrote the charger's last order to disk on every control tick, about 43,000 writes a day, also when the order had not changed. It now writes the order when it changes and once a minute to keep it fresh for a restart. That wears the box's flash less. Unplugging the car now also clears the saved order at once, as it was meant to.
