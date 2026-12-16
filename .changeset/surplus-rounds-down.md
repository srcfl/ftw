---
"ftw": patch
---

Solar-only charging no longer rounds the car's power up past the solar power left over. With steps at 4.1 and 6.9 kW and 5.6 kW of sun to spare, the car was told to take 6.9 kW and the grid or the home battery paid for the rest; it now takes 4.1 kW. It still takes the higher step when the home battery is charging from enough sun to cover it. When the sun drops a little under the step the car is on, the step goes down after four readings, and at once when it drops further. The power goes up a step only after four readings at least 200 W over it, so sun that hovers at a step no longer swings the car between two steps. The charger's lowest step and the rule for when charging pauses are as before, so a short dip below the lowest step still does not stop the car.
