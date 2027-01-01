# Changelog

## 0.207.1

### Patch Changes

- 3c8535c: FTW ships newer drivers. None of these fixes has been tried on the devices yet.
  
  - Growatt, Sofar and Fronius Smart Meter report grid power from the right registers and with the right sign. Sofar picks the register map that fits the inverter.
  - Victron counts solar that is wired in on the grid side or the generator side.
  - Solis and Deye give the inverter back when FTW lets go: a forced charge ends, and the owner's own settings return. A single-phase Deye is no longer read, because its registers are different.
  - A paused CTEK charger no longer looks as if the car were unplugged. Easee and Ambibox say so when a stop did not reach the charger, and FTW tries again.
  - A Ferroamp V2X charger without a car no longer shows one as connected.
  - Tibber opens its stream again after 90 seconds without a reading.
  
  FTW starts learning the home's load and solar over once in homes with Growatt, Sofar, Fronius Smart Meter, Victron, Solis, Deye or Tibber.
- 1bd71ed: FTW ships two more driver fixes. Neither has been tried on the devices yet.
  
  - A NIBE heat pump read over the local network no longer drops offline between its readings, which come once a minute.
  - TeslaMate sends an empty value when the car does not report one. FTW now treats it as unknown and no longer keeps showing the old charge level, cable or position as current.
- 2cb1bca: The plan keeps its forecast margin when the battery only covers the house. In Passive arbitrage, a battery planned to cover the cautious house load made FTW drop the margin for the whole plan and show "Plan without extra forecast margin", though the battery follows the meter in those slots and sells nothing. A plan that would sell from the battery where the mode forbids it, or pass a grid limit when the house draws less than the margin assumes, still loses the margin. With several batteries, one that is over its highest charge level no longer stops the plan from filling another.

## 0.207.0

### Minor Changes

- 9c9a030: Away now reaches the plan. Household profile, under More, Consumption, Details, only changed an older forecast that FTW keeps as a backup, so the plan went on expecting people at home. It now expects an empty house, from the moment you choose Away, and learns what yours uses. You can also say when you are home again: the plan prepares for it and FTW goes back to Home by itself. A box that is already set to Away starts to plan for it with this update.

## 0.206.0

### Minor Changes

- 46d9839: A battery can be charged to 100 % now and then, for batteries that need it to balance their cells and show the right level. Choose how often under Settings, Batteries, "Full charge at least every": 14, 30 or 90 days, off unless you choose. When it is due, FTW charges to 100 % in the cheapest hours, past Max charge, and keeps it there for two hours. A battery that reaches full on its own starts the days over. The battery card shows the planned hours.

### Patch Changes

- fed1d75: Max charge under Settings, Batteries now reaches the plan. FTW planned every battery to the planner's own maximum, 95 % unless you changed it, whatever you set for the battery. A battery set to 100 % is now planned to 100 % when that pays, and one set lower is no longer planned past its maximum.
- 0ff3a54: FTW ships newer drivers.
  
  - A CTEK charger that is paused and started again no longer jumps to its full current. It goes back to what FTW last ordered.
  - Ferroamp over Modbus reports the whole phase current, so FTW's fuse protection no longer reads less than the fuse carries.
  - Sungrow, Ferroamp over Modbus and SDM630 leave out a reading the device did not give, instead of sending a wrong number. A Sungrow gets no feed-in limit until FTW has read the grid, solar and battery.
  - SolarEdge, SMA solar inverters and sonnen report it when the device refuses to let go of FTW's limit, so FTW tries again. A Tesla that refuses to start charging is reported as refused.
  - Tibber's daily totals are no longer stored as the meter's lifetime counters.
- 25ed747: Charge now asks for no more than the car can take. With "Charges at most" set for the car, a 16 A car on a 32 A charger is ordered 16 A, as in planned charging, and no longer reads as not following FTW. A car nobody has set is ordered the charger's full power, as before.
- a115a04: A newer release no longer covers the first step of setup. The step shows Get started as usual, with one line below it that names the release and where to install it after setup: More → Version. The old notice said to run `ftw update`, which the FTW box has no terminal for.

## 0.205.2

### Patch Changes

- a27cca6: The battery goes to its new power and stays there when the house changes. In self-consumption, peak shaving and the planner's cover-the-house slots Core added each correction to the battery's measured power. The meter and the battery are read at different times, so while the battery moved the house seemed to move too, and the battery passed its target and swung back; with some devices it kept swinging by 2 kW. Core now works out what the house draws without the battery, and moves that figure only when the battery's own readings and orders cannot explain what the meter shows.
- 8519c79: FTW finds out from the site meter which phase a battery sits on, and guards the main fuse by it. Until it knows, it raises charging in small steps near the fuse. No setting is needed.
- 5a101ff: When the main fuse needs the car to draw less, the first cut now counts from what the car draws, not from what it is offered. A car that took 9 A of a 16 A offer gave nothing back until the offer was below 9 A, and Core could wait up to three minutes for a cut that had nothing to show.
- bf2f2a1: A battery whose charge Core cut to nothing for the main fuse now stays off for the 30 seconds it was meant to. Core read a hold at 0 W as no hold, so it ordered full power again on the next round. With an oven and a one-phase battery on the same phase, the battery could go between full charge and full discharge every ten seconds for as long as the oven was on, with the fuse overloaded half the time.
- fc8d3ed: When a battery that was easing the main fuse goes offline, Core now stops counting on it after 20 seconds in every mode. In Idle and Charge it kept the old figure for good if the mode changed at the wrong moment, and the car then charged slower than the fuse allowed until Core restarted.
- 45d9b28: Restart, and Off then On, now find a device's driver again when its file has moved. If you moved your own copy away to use the signed driver, the device stayed down until Core itself restarted.
- 6ab500f: A battery that charges on its own in a slot where the plan wants it to rest is now told to stop once it holds the level the plan set for surplus sun. Its own charging kept the meter near 0 W, so Core saw nothing to correct.
- 7545e4f: With more than one battery, what one of them cannot take goes to the others. In self-consumption and peak shaving Core split the power by size and dropped the part of a battery at its lowest charge or its power limit, so a house drawing 3.1 kW could get 1.9 kW from a full 5 kW battery beside an empty 3 kW one, and bought the rest from the grid.

## 0.205.1

### Patch Changes

- 580a2eb: The bundled drivers move to device-drivers 0c5c7f47. `huawei` 2.3.1, `solaredge` 2.2.1 and `solaredge_pv` 1.3.1 name the ports their devices answer on, so a look for devices asks a Huawei on 6607 about the Huawei driver alone and a SolarEdge on 1502 about the two SolarEdge drivers alone. The two SolarEdge drivers now follow the SunSpec model chain to the grid meter when they decide which of them reads a device, and read the common block in one read. `sma` 2.3.1 and `sma_pv` 1.2.1 name Unit IDs 1 and 3, so an SMA that an installer set to Unit ID 1 is found and set up there; `victron` 2.3.1 names its Unit ID, 100.
- 8ddfbe3: A look for devices asks a driver about its own ports only. A driver can now name the TCP ports its device answers on, as `ports = { 502, 6607 },` in its `DRIVER` table; one that names none is asked about the port it is set up with, or 502 for Modbus. Before, every Modbus driver was asked about every open Modbus port. A port that no driver names is still asked of them all. The look knocks on 502, 1502 and 6607 for Modbus, and no longer on 503.
- 55903e1: A look for devices asks a device once for what it has already answered. Several drivers begin with the same registers, as the SunSpec ones do with the common block, and a device was read again for each of them: slow work against a Wi-Fi logger that answers one read at a time. What a device answers is now kept for the look and given to the next driver that asks for the same registers on the same Unit ID, also when it asks for a part of them. A read the device did not answer is asked again.
- 9e06383: A look for devices can ask a driver on more than one Modbus Unit ID. A driver names them as `unit_ids = { 1, 3 },` in its `DRIVER` table; one that names none is asked on the Unit ID it is set up with, as before. The device is offered and set up on the Unit ID it answered on, in the apps and on the box's own page. An SMA that an installer moved from Unit ID 3 to 1 is found once the SMA drivers name both.
- eb4f088: The box's own page shows the way to the guide again for a home with no device. "No devices connected. Run setup wizard" was placed after the value cards, which are in the Values panel of Power now, and the page opens on Flow, so the prompt was never seen. It now stands over Power now.
- 17bdc52: The box's own page adds a found device by its address in numbers. It used to fill in a device's `.local` name when a scan found one, and a box cannot find a device by that name, so Add and test said that no telemetry came. The scan's list, the address it fills in and the hints under the field now use the address, and the page no longer offers a `.local` name. A name you type yourself is still saved as you typed it.

## 0.205.0

### Minor Changes

- b757148: FTW tells the owner when a battery starts a calibration of its own, as a Pixii does now and then. Until it is done the battery follows none of FTW's limits, its maximum charge power included, and may charge harder than the owner set. The notice is on by default and comes once per calibration; turn off battery_calibrating under Settings → Notifications. It goes out on the notification channels the box already sends on; the phone app's own push has no sentence for it yet.
- c3e1d22: A driver can now state the version of what it measures, `measurement_version` in its `DRIVER` table. For a meter, PV or battery driver that states it, FTW keeps the learned load and PV forecasts when a release changes the driver's script but not its readings. Before, any change to such a script started the forecasts over from nothing, often several times a winter. A driver that does not state the version behaves as before.
- 199dbf9: Saving all settings at once through `POST /api/config` now needs the `If-Match` header with the `ETag` from `GET /api/config`. A save without it used to replace the settings silently, undoing any change made since the copy was read. The box now refuses it with 428 and says how to send it. The box's own pages already send the header; an old script that posts the whole settings document must read them first and send the ETag back.
- cda1dcd: A second box can stand by for the first. Set `site.standby_for` to the
  primary box's address and restart: the standby reads its own devices and
  writes to none of them. If the primary has been down for 3 minutes, the owner
  can move control of the home to the standby with `POST /api/standby`; it
  holds again as soon as the primary answers. Every restart starts it held.
  `/api/health` shows its state. Not tested on hardware.

### Patch Changes

- fadd448: Mitsubishi MSZ-LN35 (`mitsubishi_ln35` 0.1.0) now ships with FTW. It reads the air-to-air heat pump through the M5Stack Atom CN105 Modbus TCP bridge: room temperature, operating state, compressor, mode, setpoint, fan and vanes. It only reads; heating and comfort stay with Home Assistant. It reports power only when you set the pump's rated watts.
- a7fd667: Settings → Chargers asks a car's target charge in percent, such as 80, instead
  of a 0–1 fraction. It is stored as before.
- 15f9dad: Settings → Control shows the plain choices first and puts the control-loop
  tuning (PI gain, slew rate, smoothing and the like) and the PV surplus
  absorber under Advanced, closed. A box with a tuned value opens Advanced and
  marks each such field "Changed from default"; saving other fields keeps them.
  Battery charge levels and efficiencies are entered in percent (stored as
  before). Notification rules and the bell's history name events in words.
- b65834e: Settings → Devices has one way to add a device. The Add a device section now
  scans the network as the setup guide does, lets you find the driver in the
  catalog, and keeps adding by hand inside it as the fallback ("Not listed? Add
  it by hand"). The separate guide link and the by-hand section under the device
  list are gone. A device chosen from the scan is added with the address it
  answered on.
- 3481ed5: The heat pump card on the box's page shows only what the pump reports. A tile with no value is left out, and a group with none is too, so a HeishaMon no longer shows a card full of dashes. All signals still lists everything the pump sends.
- 264572f: The FTW project no longer makes its own Raspberry Pi OS image for the FTW
  box, nor the Wi-Fi network that image opened for setup. A box joins Wi-Fi
  over Bluetooth with the FTW app. Ready boxes run balenaOS; everyone else
  installs with `install.sh` or the Home Assistant add-on. FTW itself is
  unchanged: a card already flashed from the old image keeps working, keeps
  its claim code and its setup network, and updates FTW when its owner
  chooses.
- 4486c74: An owner's assistant sees a standby box's state (standby, ready or active,
  and since when the primary answered) in the box's health summary.
- c2ed95a: An owner's assistant can move control of the home to a standby box, after
  the owner's yes in the chat, and hold it again; a paired phone can do the
  same with `standby.set`. The box says why it refuses: the primary still
  answers, it has been down under 3 minutes, or the standby reads no devices.
- 40c96a3: A driver that talks raw TCP to a device set up with an IPv6 address, such as `fd00::5`, can now reach it. Before, FTW refused the driver's own device. The install guide now says what FTW supports: IPv4, or IPv4 and IPv6 side by side. A network with only IPv6 is not supported.

## 0.204.0

### Minor Changes

- 94ed1cf: Whoever runs a fleet of balena boxes can take it back from a bad release: name the release in `FTW_WITHDRAWN` and pin the fleet to the one before. Each box on that release starts the older one through the same trial and fallback as an update, with its settings, devices and history kept, and is not offered the bad one again. A box on another release is left alone.

### Patch Changes

- e159dbb: The FTW box image can be set up with the FTW app. The app finds the box over Bluetooth, gives it the home's Wi-Fi and pairs, as it does with the balenaOS image, also on a card without a label. While a phone sets the box up, the box no longer opens its own Wi-Fi network or restarts its Wi-Fi chip.
- 2c757c9: When FTW looks for devices it now recognises SMA inverters (`sma` 2.3.0, `sma_pv` 1.2.0), Fronius (`fronius` 2.4.0) and a Victron GX device (`victron` 2.3.0), and picks the right one of the two SolarEdge drivers (`solaredge` 2.2.0, `solaredge_pv` 1.3.0). You no longer have to add them by hand or know their Unit ID.
- 2eaa15f: FTW finds more of the devices in your home. It asks each inverter or meter what it is over one connection, waits for slow ones, and asks on the Unit ID the device uses. Before, a data logger that takes one connection at a time could turn FTW away, and the device was listed as unknown. A slow logger can also be added now: FTW said it did not answer when its first values took longer than 8 seconds.

## 0.203.0

### Minor Changes

- e089aa2: The FTW box: a Raspberry Pi image with FTW already installed, for boxes
  handed to people who have never set one up. Its label carries the claim
  code the owner gives ChatGPT or Claude. On a cable it answers at
  http://ftw.local. Without a network, or while FTW is new, it opens its own
  Wi-Fi network named on the box's label, where a page picks the home Wi-Fi.
  When no phone joins that network for three minutes, the box gives its
  Wi-Fi chip new power by itself, as a power cut would.
  No SSH server runs and no account can log in; the operating system patches
  itself. `make box-image TAG=…` builds it and `make box-image-test` boots it
  in a container. See docs/ftw-box.md and ADR 0013. FTW itself is unchanged.

### Patch Changes

- 98ab0d3: A full backup no longer gets FTW killed for lack of memory. Core put its raw copy of the database in /dev/shm whenever that had room, but a file there is memory, and the service caps FTW at 512 MB. A 716 MB history on a 3.7 GB computer got FTW killed at each try, and it controlled nothing for some minutes each time. The copy now goes to /dev/shm only when it takes at most half of the memory FTW may still use, and otherwise beside the backup. A scheduled backup that FTW stopped during now counts as a failed try, so the next one waits half a day. Before, FTW began the same backup again five minutes after each start.
- 503c12b: Boxes on the balena image now start FTW through its launcher, as a Linux computer and Docker do, so they get Update FTW on the box's page and in the app, `ftw update` and `ftw rollback`, and the app's factory reset. A fleet deploy with a newer release still reaches them, once as a trial that falls back if the release does not start; a box that updated itself past the fleet's release keeps its own. The first start after the deploy installs the image's release in a volume of its own; settings and history stay where they are.
- 1ac00d6: The plan shows the evening's battery use from the morning. Until tomorrow's prices arrive around 13:00 the plan ends at midnight, and Core priced the energy left then at the dear half of the known hours, so the battery looked idle all evening on most days. It now prices that energy at what the next charge costs: the cheapest hours of the last known day, plus the charge loss. A year of prices in five areas gives the same savings for a common battery, and more for one that takes many hours to fill or when prices arrive late.
- d9af3a9: The FTW box's Wi-Fi setup page is easier on a phone. Before the box tries your Wi-Fi, the page now says what happens if it fails: the box opens its own network again, you connect to it by hand, and the page says why. A network in the list and a typed name are now one choice ("Other network…" shows the name field), so a stray letter in the name field can no longer replace the network you ticked. The password field has a Show password box, and a refused password stays filled in so you can correct it; it is kept in memory only until the box joins.
- 8c706f0: SMA (`sma` 2.2.3, `sma_pv` 1.1.4): FTW shows the grid power of newer SMA inverters. They keep it in two other registers, so before this it showed -1 W whatever the house used, or no grid meter at all.
  
  Solis and Huawei (`solis` 2.3.0, `huawei` 2.3.0): when FTW looks for devices it now recognises a Solis hybrid with a battery and a Huawei SUN2000, so you no longer have to add them by hand.
  
  Heishamon (`heishamon` 0.9.0) only reads now: FTW no longer changes your heat pump's Zone 1 heat curve offset, which stays with Home Assistant or the pump's own controller. All its readings stay.
- 698e469: On a slow or failing SD card, saving the cars' record no longer holds up the control loop. Before, a plug-in, a car's new level or a settings save could make one control step wait seconds for the card. On a bad card that could pause the fuse guard, and after 10 s it handed the battery back to its own mode. The record now waits at most a quarter of a second, and the write finishes in the background. A write that fails is tried again at the next step.
- 0781082: A box claimed through FTW Cloud no longer says in Settings → Access that FTW Cloud "runs under earlier terms". Its assistant already works through FTW Cloud, which keeps no copy of the home's data; the panel now says that, and that accepting FTW Cloud's terms is what the FTW app needs away from home.
- 353adb4: Settings → Control → Equipment control shows what FTW does now and offers one plain choice, FTW controls or Only measure, with the connection check as one button when control is turned on. An untouched Swedish price form saves the 60 öre grid tariff it shows.
- 220bc89: A mode, a grid target or the legacy "battery covers the car" switch that the box cannot save is no longer applied and reported as set. Before, the change ran until the next restart and was then lost without a word. Now nothing changes: the page gets an error, the app sees the command rejected, and Home Assistant's command is logged as failed. A grid target from the page or from Home Assistant also keeps to the main fuse, as the peak limit and an assistant's grid target already did.
- 925c5c6: Driver cards in the setup guide and Settings → Devices name what a device is in words. A two-way charger now says Charger and a heat pump says Heat pump, where they used to show codes such as V2X_CHARGER, PV_CURTAIL or APICREDS.
- 26fe214: A box that takes its prices from elprisetjustnu.se and is set to a currency other than SEK now converts the Swedish prices to that currency. Before, it stored the SEK numbers under the other currency's name.
- 5beeca5: An assistant's health check now says when FTW cannot save its readings because the memory card or disk fails, or when the disk check found damage, and what the owner should do: back up to another disk and replace the card. Before, the box page showed the fault while the assistant was told all was well.
- e8f5cfa: When the memory card refused writes for a few minutes and then worked again, FTW went on saying it could not save history for up to five more minutes, and the nightly disk check could call history.db damaged when the card had only refused a write. FTW now saves history again as soon as the card takes a write, and the disk check calls a database damaged only when reading it fails.
- 60656d7: The day's grid import and export and battery energy are now right across a restart of FTW. When FTW stops it hands the battery back to the inverter, which covers the house on its own within seconds; history used to book the seconds FTW was away with what the battery did before the stop. It now books them with the battery FTW reads when it is back, and the grid moved by as much. Home use was already right and stays so.
- a61d6d4: Other programs on the home network can rely on a short list of values from FTW: power now, prices, the plan, daily energy and the car chargers. `docs/local-api.md` names each field, and a test keeps them.
- 8fbbad1: A box set up to only measure, as an assistant's setup leaves it, no longer says "Manual control is active". The overview and plan say "FTW only measures" and point to Settings → Control to turn control on, and the plan offers no mode that could not act. `/api/status` reports it as `control_authority: none` with `control_suspended_reason: measurement_only`.
- 2d2976b: A box with no devices no longer shows LIVE on its overview. It says "No devices" until there is something to read. A car that is away is not enough on its own to light LIVE either.
- f0fe79f: An OCPP charger that cannot switch between one and three phases now always gets orders for the phases it is wired on. A charger limit is set in amps per phase. Only a charger that can switch phases drops to one phase when FTW asks it to, and FTW now reads whether yours can. Before, FTW could ask such a charger for 6 A on one phase. The car then took 6 A on all three phases, 4.1 kW where FTW had counted 1.4 kW against the main fuse. A charger that can switch phases, or one wired on a single phase, works as before. FTW reads the answer when the charger connects, and a charger that gives no answer is taken as one that cannot switch.
- 0b0a3d8: When a charger reports that the car has stopped drawing (paused by FTW or the car, preparing or finishing), FTW now counts the car at 0 W from that moment instead of keeping its last draw until the charger's next meter value, up to 10 s later. The minute a car stops no longer shows Home use as unknown. When the car starts again, its draw counts as unknown until the charger reports it.
- 76c482e: FTW no longer crashes while shutting down when the charger (OCPP) server is stopped right after it was started, for example when the box is asked to stop during boot or the charger port was taken by another program just as FTW opened it.
- a3617ee: Starting FTW saves a new site meter before it turns control on, so a meter the setup guide has already read is not refused. If control does not start, the page says so and names Settings → Control.
- 74019e7: While the memory card refuses writes, the box page now says so plainly: FTW cannot save new readings, the card may be failing, control keeps running, and how to back up and replace the card, with the card's own error folded away for support. The advice to go back to v0.198 for older device charts no longer shows during the fault, today's energy keeps its last totals marked with the time they count up to instead of turning Unknown, and the bell shows the fault for as long as it lasts. After two minutes of refused writes the owner is also told through the disk notice, now titled "problem with the box's disk".
- 64c6e0c: Peak shaving rests the battery between the peaks. The battery gives what the site draws over the limit, takes what it would export and stays at 0 W in between. It used to keep its last power there, so it emptied itself after a peak and charged from the grid once the sun was gone.
- d062a2d: The plan no longer says "Safety adjusted solis to 0 W…" when FTW holds a device back. It says what FTW holds the device at and why, in plain words.
- b0b505c: The plan's summary line no longer ends with a code such as "(inputs_ready)". It says how long ago FTW replanned, and the reason stays in the hover text.
- 57de955: While a battery calibrates itself, as a Pixii does, FTW now plans the site without it instead of keeping the plan from before the calibration, and the plan says which battery it leaves out. When the calibration ends FTW plans again at once, from the battery's real charge level. The log says once when a calibration starts and once when it ends, where it used to warn several times a minute that no battery was online. A box that runs Core's own planner, which needs a battery, keeps its last plan and says it waits for the calibration.
- 825bee9: Saving the planning style or the export choice no longer ends a battery hold when the planner mode stays the same. Before, any such save in a planner mode cleared the hold at once, with no word to the owner. A save that moves the site to another planner mode still ends the hold, as any mode change does.
- aad1b0c: When the box cannot download today's electricity prices, the price card now says so and says by when FTW tries again ("Today's prices could not be downloaded. FTW tries again by 14:05."). Before, it said "No prices published for today." `/api/prices` carries `fetch_failed_at_ms` and `retry_by_ms` while the last download of today's prices has failed.
- 2bb166a: Charge now, a pause and other charger choices no longer answer "FTW could not confirm it was saved" at once when an earlier write had failed once and was being tried again. FTW now waits, up to its usual six seconds, for the retry and the new choice to reach the disk, and reports a failure only if they do not.
- e3d85dc: When an app or page stops waiting for the savings figures, the box's log no longer records it as a failed savings read. A read that really fails is still logged as an error.
- 29a9b13: In Settings → Devices, every field's name is now tied to the field: clicking "Port" or "Network address" puts the cursor in it, and screen readers read the name with the field. The same holds in the other Settings tabs.
- 9f267fb: Settings on a phone keeps its sections on one row, and a device is described in plain language. A device card follows whether the last reading is live, late, old or missing. An inverter that can read the house grid is selected as the meter when nothing else is, and setup no longer lists an empty Home Assistant broker. Saving the price source that Settings shows stores it and restarts FTW, so the plan does not keep saying that no price source is configured. Opening Price and saving another tab leaves the stored price as it was. Settings → System also has Restart FTW, and the page comes back on its own.
- b98a927: Settings → Price and Settings → Weather name their providers in words, such as Elpriset just nu, ENTSO-E, MET Norway and Open-Meteo, as the setup guide does. They used to show codes such as `elprisetjustnu` and `open_meteo`.
- 98ee57e: The setup guide takes a device address with its port, such as `192.168.1.20:1502`, the way the box itself shows addresses. Before, the test failed with "invalid modbus host".
- 319cbad: Checking the connection under Settings → Control no longer says "save and measure the selected site meter" when that meter is already saved and measuring. The check now compares the meter the way the box runs it.
- 1716c53: Running the setup guide again, from More → Setup or Settings → Devices, no longer wipes the box. It opens on the home's name, connection, price area and devices, and Start FTW keeps everything it does not ask about: chargers, cars, battery limits, the planner and whether the battery may sell.
- 6887df4: The setup guide's device step now says that an OCPP charger connects to FTW by itself and is turned on in Settings → Chargers after setup, so the charger list no longer reads as every charger FTW supports.
- 6a39a8a: After the setup guide on a new box, the overview opens signed in. The guide signs in with the house password you just chose, so the box no longer asks for it at once.
- 825bee9: A battery band or goal that fails to save no longer comes back after a restart. The band list and the goal are now stored in one write, so a failed save leaves the stored bands as they were.
- 825bee9: Battery bands and goals added at the same moment, for example from the page and an assistant, are now all kept. Before, the later write could drop the earlier band while both callers were told it was saved.
- 834ce20: On the nights the clocks change, a car that can feed the house (V2X) now keeps the departure time you set. Before, FTW added a full 24 hours to reach the next morning, so it put the departure an hour early or late and misjudged how much charge the car had to keep.
- 0b0869d: The Version dialog on the box's page can now go back to the release kept before the last update, with **Go back to** that release, the same step as `ftw rollback` and the assistant's go_back. After going back it says which release you left and when, and **Skip** stops offering that release until a newer one is published. The update status now names the release a rollback left (`from`), so the assistant reads the same thing.

## 0.202.0

### Minor Changes

- 21beec9: FTW no longer plans or controls heating. Your heat pump or home automation decides how warm the home is, and FTW plans the battery and other loads around it. The shadow heat planner, the room models behind it and the `heat` settings are gone: an old `heat` section is dropped when the settings load, and the box deletes the files and learned room models it kept for them. Heat pump and temperature readings still show, and the load forecast still learns how much the home uses when it is cold. The manual heat-curve lever is gone too: the Heating card no longer has the offset buttons, `POST` and `DELETE /api/drivers/{name}/control` and the assistant's `driver.control` are removed, and a driver that still declares `controls` loads and reports as before while FTW ignores them. An assistant grant that named `driver.control` keeps its other rights.

### Patch Changes

- 939529a: When the box looks for devices on your network, it now asks each driver as the box would run it, including a newer version from the driver update channel. Before, it asked the driver that came with the release, so a device a channel update had learned to recognise still showed as "something FTW does not know yet". The look also tries port 6607, where a Huawei inverter's Wi-Fi stick answers.
- e2256cb: The box answers its status page with much less work. Each status request read and parsed every driver file to find the configured V2X chargers, which took tens of milliseconds and 10 MB of memory traffic per request, once a second while a page or app was open. Core now keeps each driver's parsed description until the file changes.
- 8826f79: Core holds less memory for its forecast calibration. It kept room for 40,000 past forecast errors whatever it had read, 15 MB on a new box and about 9 MB unused on a box with a month of history; it now keeps only the errors it read.
- 290352d: `http://ftw.local` now opens the box's page without `:8080`. FTW answers the usual web port and sends the browser on to its page. Boxes on the balena image get this with the next deploy. A Linux computer installed earlier gets it after the refresh in "Launcher and command updates" (docs/native-beta.md) and a restart, because the service definition changed.
- 511b87a: When a solar inverter stops answering, the day's solar total no longer counts its last power for two more minutes. A single missed reading still keeps the inverter's solar, as the minutes do; after that, the day counts only the solar that is still read.
- 999e59f: History no longer loses a minute of Home use when the plan steps the battery while the house uses almost nothing. The battery and the site meter report the step a second or two apart, which can tip that minute just below zero; it now shows near 0 W, as an estimate, instead of a gap.
- a65682b: Home use no longer counts a silent V2X car's last discharge for hours. When the V2X charger stops answering while the site meter reads, its last value holds for two minutes, then that time's Home use is unknown instead of too high.
- 7aa7c18: A box set up through your assistant has no house password, and its page at home no longer asks you to sign in with the code on the box's label. Without a house password, everything on the box's page works for you at home, letting an assistant in included, and nothing asks you to choose a password first. If you want other devices on your Wi-Fi kept out, set a house password under Settings → System; the page then asks for it, as before.
- 752fe5d: The planner needs less processor time for the same plans. Core's own planner decides once per quarter hour which battery and car actions the mode and the site's limits allow, instead of checking each of them again at every battery level. The savings figure beside each plan, which Core works out by planning the same hours in self-consumption, now takes about a third of the time it did, and a plan with a car about half. Plans and savings figures are unchanged.
- 2fbfa2f: The research question on the Overview no longer answers Share with a red sign-in error. When the page is not signed in, the card keeps the question and says where the answer can go: in the FTW app on your phone, or here after signing in with the house password.
- dc5f41c: Charge now, a pause and a battery boost no longer report a save error while the save is still on its way. The box gave the write two seconds to reach storage, and an SD card often takes longer, so a choice that worked was answered with "could not confirm it was saved". The box now waits as long as one write may take before it gives up, six seconds.

## 0.201.0

### Minor Changes

- 8d426cc: Bundle Energyplan 0.10.0 (`v0.10.0-beta.1`). Household load and PV
  forecasts are more accurate, also in the first days of learning, and a
  forecast takes less time. The bundled worker is now Energyplan's build for
  FTW, as its Home Use license says: it answers only FTW Core and plans at most
  4 batteries and 4 cars per site. For a larger site Core keeps its last
  validated plan. Energyplan 0.10.0 saves its forecast learning in a new form:
  after `ftw rollback` to a release with an older Energyplan, that forecast
  pauses and Core plans on its own forecast until FTW is updated again. The
  learning is kept. Optimizer and forecast protocols v1 remain unchanged.

### Patch Changes

- 24208bc: FTW now tells its bundled Energyplan planner that FTW started it. Coming Energyplan releases for FTW answer only FTW, as their Home Use license says; nothing changes for the planner FTW ships today.
- 441c51e: History no longer counts a device's last reading as measured after a failed read. When a driver's poll fails, the app still shows the earlier value for up to a minute, but the day's totals now treat it as unknown and hold it only as long as the history rules allow, so solar or battery energy the device never made is not added to the day.

## 0.200.3

### Patch Changes

- 94b537c: Keep Home use across a short restart. A restart of under two minutes no longer leaves the minutes around it as "?": the time Core was down is filled from the last readings and shown as estimated, as the history rules say.
- e961f82: Home use keeps the solar power of the inverters that still read when another one goes silent. Before, two minutes after one of two inverters fell silent, all solar counted as 0 W, and Home use lost what the other inverter produced.
- 3f48062: Home use no longer counts a silent battery's last discharge for hours. When the battery stops answering while the site meter reads, its last value holds for two minutes, then that time's Home use is unknown instead of too high.
- c7f10de: When FTW knows the panels are under snow, measured or from the weather forecast, the plan now counts on no solar power at all. Before, the weather service's own solar forecast still went into the plan, so the battery could be planned for sun that would not come.
- e43446f: The solar forecast takes snow from the weather forecast. When at least 1 cm of snow has fallen in the last day after the panels last produced, FTW plans no solar power for them, before it has measured that they are covered. As soon as the panels produce again, the forecast is back. FTW now reads snowfall from Open-Meteo, and from met.no it reads precipitation at or below freezing as snow.
- 3b938b3: Days that lost Home use while the solar inverter was silent, for example under snow after an update, get it back. On the first start of this release FTW goes through the stored history once: where the electricity meter read and only the solar power was missing, Home use is counted from the meter with solar as 0 W, marked as an estimate, just as new days are. Minutes when the home exported keep their gap, since the panels were producing then.

## 0.200.2

### Patch Changes

- 93cd8fc: Home use history keeps going when the solar inverter goes silent in daylight, for example under snow, as long as the electricity meter reads. After two minutes without a reading the solar power counts as 0 W, and those minutes are marked as an estimate and left out of forecast learning. Before, a restart while the inverter was silent left gaps until it reported again. If the site exports meanwhile, the panels are producing after all, and those minutes stay unknown. Days recorded before this update keep their gaps.
- 852ab45: When snow covers the solar panels, the plan stops counting on their sun. If the panels give almost nothing for two hours in light that should give a good share, or the inverter goes silent while the electricity meter reads and the home does not export, FTW takes the panels as covered and forecasts 0 W from them until they produce again. Before, the forecast for the next day kept most of the sun for about a week, so the plan could charge the battery from the grid at night for sun that never came, and the snow made FTW forget what it had learned about the panels. That learning now stays, and the forecast is back to normal as soon as the panels produce. Heavy cloud is not taken for snow.

## 0.200.1

### Patch Changes

- a241c9e: FTW writes less to the SD card: it stores what it learned about the batteries two minutes after a start, then once an hour and when it stops, not every minute. A power cut can take the last hour of that learning. A calibration you started is still stored at once.
- 4ad0b43: The control journal no longer rewrites its indexes when it saves the running numbers of a state that still holds, so the box writes a few MB a day less to its SD card. The journal itself is unchanged.
- 46765f1: A car charging from solar no longer writes the charger's order to the SD card on every control tick. A cut, a start, or a change of phases is still saved at once; a rise is saved within a minute, and at once when FTW stops or restarts cleanly.
- 4825564: The box stores the forecast behind its plan about once a quarter-hour instead of on every replan, which on a cloudy day cuts its writes to the SD card by about 30 MB a day. Forecast scores, calibration and research records come out the same, because they only use the last forecast before each quarter.
- 891da83: An OCPP charger commanded on every control tick no longer writes two log lines each time. A first refusal, a change of status, a pause or a resume is still logged at once, and a repeating line at least every 10 minutes with the number held back.
- 06dc566: An OCPP charger that charges a car on one phase now stays on one phase when FTW starts the car again after a pause. Before, the restart asked for the same current without naming the phases, which a charger reads as three phases, until the next order two seconds later: a phase switch and up to 11 kW instead of 3.7 kW at each start.
- 66a4f01: FTW writes less to the SD card: it now packs the record it keeps of each plan, so a day of plans takes about a sixth of the room. The history of plans looks the same. If you go back to an older release, it still lists the plans made in between and clears them out after a week, but shows only their summary.
- 0729fad: A car that charges on solar surplus stops and starts far less often when clouds pass. After a charging run shorter than five minutes, FTW now waits twice as long before it starts the car again, up to five minutes; a run that lasts sets the wait back to 35 seconds. The car still stops at once when the surplus goes, so the home imports no more than before. Under fast-changing clouds the car may get less solar energy than before.

## 0.200.0

### Minor Changes

- d90acc6: FTW can read an inverter behind a Solarman Wi-Fi logger, such as a Deye microinverter. Give the device's Modbus connection port 8899 and `solarman_serial`, the logger's serial number. FTW only reads over such a connection and sends no command.

### Patch Changes

- 8e28579: balena devices run FTW 0.199.1.
- 8297fa7: FTW writes far less to the SD card, so the card lasts longer: a large home's history now takes about 70 MB a day, and in v0.199 it took 35 GB. It saves new history to the card once a minute instead of every 15 seconds. A power cut takes at most the last minute of history, and a normal stop or update takes nothing. Charts of a device show every ten seconds for 90 days; before, they did so for seven. If you go back to an older release, energy, savings and the site charts stay whole, but the charts of each device show one value per hour for the days this release ran, and nothing for the day you change. They come back when you update again.
- 4eda7b5: A home with many devices no longer fills its SD card with old charts. A box that has fallen behind with clearing out old history catches up every minute, in small steps and without much memory. A slow card or an open chart makes it wait, not give up for an hour. Old plan snapshots go too; they used to wait until the charts were finished.
- dda9189: A box whose clock runs ahead no longer deletes its charts or stops storing history. The age of old charts now counts the hours the box has recorded, not the clock alone. After a long stop, old charts stay until seven more days are recorded. `/api/health` shows how large that gap is. Site charts add readings from a clock that was set back to the minutes they already have, where they used to replace them.

## 0.199.1

### Patch Changes

- a51fc79: `deploy/balena` names the FTW release that balena devices run, and `scripts/deploy-balena.sh` deploys exactly that one. Before, the version in the repository was an old one, and the real one was put in by hand.
- 3ffbf21: Testing a device no longer changes it. When a Sungrow inverter was tried out, as the app and the setup page do before adding it, its driver put the inverter back in self-consumption, which took it from any other system that was controlling it. A device set to `observe_only` was changed the same way at every start. Neither can be written to now.
- 2e82d69: A home with solar panels and no electricity meter that FTW can read can now be set up. Before, FTW refused the inverter until some device was named as the home's meter. Such a home only measures: turning on control still needs a meter.

## 0.199.0

### Minor Changes

- fdb27ba: FTW no longer imports history from its older releases: raw readings in `state.db` from before v0.131 and the Parquet files in `cold/`. A box that has run v0.155.1 or later has finished that work, unless the import was still running when it updated. Its charts, costs and energy totals do not change. If something is left, FTW starts as usual and keeps the old files. The dashboard and `ftw status` then say that some older device charts are missing; site charts, energy and cost are complete. v0.198 can still import the rest: see "Finish an old history import" in `docs/backup-and-restore.md`, which also shows how to check before you update. The planner page shows the last seven days and no longer reads older plans from files.
- d44fabf: The modes `planner_self` and `planner_cheap` are gone, and passive arbitrage takes over from both. The dashboard and the apps already hid them; Home Assistant's mode select now loses both. If an automation or a script sets one, change it to `planner_passive_arbitrage`: the box refuses the old names and says which mode to use. A refused mode changes nothing, so the box stays in the mode it had. An automation that sets `charge` at night and `planner_self` in the morning would leave the box in `charge` all day, so change it before you update. Like the old modes, passive arbitrage never sells from the battery. It may charge the battery from the grid when power is cheap, which `planner_self` never did. A box that has an old mode saved, or gets one back from a backup, starts in passive arbitrage. The old setting `planner.mode: cheap_charge` becomes `passive_arbitrage`.

### Patch Changes

- a0ad1d6: A power cut just after you pair a phone or link the box to FTW Cloud can no longer leave the file behind it empty. Before, on some disks, that could stop phones from reaching the box until someone repaired the file by hand.
- 61614a7: When you approve a change your assistant asked for and the box then refuses it, you and the assistant now see that it was refused, and why. Before, a battery goal approved after its time had passed, or a battery test approved while the meter was silent, showed only as approved although nothing changed. A change you approve on the phone now also goes through when the phone's link loses one message at that moment.
- 988dd5d: The raw database copy a backup makes in `/dev/shm` can now be read only by FTW's own user. Before, any other account on the box could read it, settings passwords included, while the backup ran.
- 8a446e2: The manual battery hold panel no longer hides a running hold when one status
  check fails. It keeps the last answer from the box until the next one comes.
- e75343b: Settings > Batteries now shows and saves the limits of a battery whose name holds a dot, such as "Sungrow 1.5kW". Before, the form showed blank fields, and a save stored the limit under a wrong name while it said Saved. A quote in the name can no longer end the field's attribute.
- 2c175ba: A car that the main fuse stopped starts again about 40 seconds after the house leaves room for it, also while the home battery charges. The battery used to fill that room down to exactly what the car needs to start. Each step made the car wait again, and small changes in the house's use could keep it waiting. Now the battery leaves the car's start alone, and takes the rest once the car charges. The same goes for a car plugged in while the battery charges close to the fuse's limit, and under a limit on grid import.
- 1032a4c: Saving settings no longer races with the planner, the EV charger's solar surplus or the savings page. They read the settings while a save replaced them, so in rare cases one plan, one control step or one savings answer used half old and half new values.
- e75343b: A device name with a quote in it can no longer add script to the dashboard or the Self-tune dialog. Before, the quote ended the HTML attribute that held the name, so the rest of the name could add an attribute such as an event handler.
- b289af1: Removed the 3D picture of the solar arrays in Settings → Weather. The fields for each array's name, power, tilt and direction stay and save as before. Each update is about 270 kB smaller to download.
- aeb8055: FTW no longer ships the tool that converts history from the 3.2 to 3.4 betas, which kept it in DuckDB. A box that has run v0.142.1 or later since then is already converted and sees no change. A box whose history was never converted still refuses to start, changes no files, and now names `v0.142.1-beta.1`, the last release with the tool.
- ffa133e: A battery band with a maximum, such as "at most 60 % until 18:00", now reaches Energyplan when its worker can take it. Before, Energyplan never saw the maximum, charged past it, and FTW dropped its plan on every replan while the band held. On a site with more than one battery or car that left the last plan in place. This needs an Energyplan worker that announces `storage_max_energy_schedule`; until FTW bundles one, nothing changes.
- ee145a1: With ENTSO-E as the price source, a day it has not published yet now counts as no prices yet, so the box retries quietly instead of logging a failed price fetch every hour.
- 6a4f395: While a car was plugged in, FTW wrote the charger's last order to disk on every control tick, about 43,000 writes a day, also when the order had not changed. It now writes the order when it changes and once a minute to keep it fresh for a restart. That wears the box's flash less. Unplugging the car now also clears the saved order at once, as it was meant to.
- 69cc1d3: A full backup that fails at its last step, or that a restart cuts short there, no longer leaves its archive on the backup disk. FTW counted such an archive as the owner's own and never deleted it.
- 8e0caae: Removed one-time fixes that only a box older than v0.155.1 needed, and four settings that did nothing: `planner.soc_safety_floor_pct`, `planner.safety_floor_penalty_ore_kwh_hour`, `state.cold_retention_days` and `nova.reconcile_interval_h`. An old `config.yaml` or a restored backup that still holds them starts as before, and Core ignores them. A setup you began before the update opens as you left it.
- 7003a2e: Home Assistant now shows grid, solar and battery power, battery charge and the meter's phase values as unknown while the device behind them is offline. Before, it kept showing the last reading as if it were current. When one of several solar inverters or batteries is offline, the site total is unknown too, since a total without it is not the site's.
- 8a446e2: The Home Assistant status line in Settings stops asking the box every five
  seconds once you leave the tab or close Settings, and skips while the page is
  in the background.
- 718cb87: The help report no longer shows stored days as empty, or calls the box new, when the charger or the battery was added later than the rest. It reads where the week starts from the stored history.
- 4367432: History writes stay grouped after a backup. Before, the first backup made FTW write each reading to the SD card on its own, about once a second, until it restarted. Now it goes back to one write per 15 seconds or 32 readings, which wears the card less.
- a755469: The Home Assistant beta app no longer logs a warning about `FTW_IMAGE_TAG` at every start. Core took its version from the release package all along and now ignores that variable.
- b31ed58: Where prices come by the hour, the plan now keeps the hour in progress. Before, a plan made 15 minutes or more into the hour started at the next hour, so the battery and car fell back to their default mode for the rest of the hour. Sites with 15-minute prices were not affected.
- 7c1a522: FTW now refuses a power reading over 100 MW. Some devices fill a register they have no value for with the largest number it holds. Before, one such reading went into the smoothed value that control reads, and stayed there. Now the last real reading stays until a new one comes, or grows stale.
- 7d103f0: Saving a setting while a car is plugged in no longer makes the box forget parts of that charge. Before, it could send a second "goal at risk" message for the same plug-in, say the charge was done from its own estimate for a car that reports its own level, record the car's level as typed by hand, treat a one-phase car as three-phase until the next rise in current, and lose the level you set if the charger's connection dropped and came back.
- f9531f4: With a car target set and a battery maximum held, the box's fallback plan now keeps the battery at your maximum and lets PV past the export limit go. Before, that plan charged the battery over the maximum, failed its own check, and the box kept its old plan.
- f9531f4: While you hold a battery maximum on a sunny day with an export limit, the box now keeps planning the whole horizon. Before, it rejected its own plan because PV past the export limit counted as spill while the battery sat at your maximum, and it fell back to a plan one interval long.
- 582e6da: When a Modbus device drops its connection in the middle of a poll and then refuses the new one, FTW now counts the poll as a link failure and does not keep its readings. Before, it took the refusal as an answer from the device, so a poll with one good read could pass as fresh and mark the driver healthy while the device was out of reach.
- 582e6da: A Lua driver that passes a Modbus address, count or value that does not fit in 16 bits now gets an error, and nothing goes to the device. Before, FTW wrapped the number, so a driver bug could write to the wrong register, and a list with a gap or a text entry lost that entry and moved the values after it one register down. Negative values from -32768 still go out in two's complement, as before. No bundled driver is affected.
- cf284c3: A box that does not yet know which meter and inverter it talks to no longer makes a new plan every 30 seconds while it waits. It plans on its normal schedule, when solar or home use differs from the plan, and once more as soon as it knows the devices.
- cd3c7ac: When Energyplan has made a plan, Core no longer solves the same plan again in the background just to compare the two. That took about 96 seconds of CPU time a day on one Raspberry Pi 4, and nothing used the result. Core's own planner still takes over when Energyplan fails or makes a plan Core rejects. The "DP shadow" line is gone from the plan's Advanced view.
- 98c221e: An OCPP 2.0.1 charger now reports session energy, not its lifetime meter total, in two cases. When a transaction starts without a meter reading, Core now counts from the first reading the charger sends. When Core restarts during a charge, Core now takes up the running transaction from the next event that names it and counts energy from that reading; energy from before the restart is still lost. Before, the planner could read the lifetime total as energy already charged, treat the car as full and stop charging. An end that names another transaction than the running one no longer ends the running one, and an end for a transaction Core never saw no longer records a session.
- 7af2bbc: An OCPP charger whose clock runs a few seconds off Core's no longer loses its power readings. Before, a charger stamped even a little ahead, or behind on a new connection, showed 0 W while the car charged. A charger more than 5 s ahead is still not trusted.
- 7af2bbc: When an OCPP charger redials while its old connection is still open, the log now says so. The charger is still refused until the old connection closes, but it no longer looks like a wrong password with no trace in the log.
- 98c221e: OCPP session energy now reads only the charger's total energy register. A charger that also sends one register per phase could have the last phase's share read as the total, so session energy came out far too low or below zero. An OCPP 2.0.1 charger that scales its energy register with a unit multiplier is now read at the right size; Core already did this for power.
- 7af2bbc: An OCPP charger now gets its current limit with at most one decimal, rounded down, as OCPP 1.6 asks. Before, a limit could carry many decimals, and a charger that checks this could reject it and keep charging at its own rate.
- 7af2bbc: A charger's own OCPP password now admits only that charger. Before, it also admitted a connection under the name of any charger that uses the shared password. Such a connection is now refused, and the log says why.
- 5d63115: The "device offline" notice now also comes for a device that has not answered once since FTW started, for example an inverter that stays off after a power cut. Before, FTW marked it offline but sent no notice.
- 8ff65bd: When FTW stops, it now sends every device its safe default mode at the same time. Before, it went one device at a time, and each unreachable device could hold the rest back by 10 seconds or more. With a few of those, the system could kill FTW before the last devices got their default, and they kept the last power FTW had set.
- 9f9cc61: A solar hold at 0 W, or at 0 %, from the box page or `POST /api/pv/manual_hold` now limits each inverter to 2 W. Before, it sent nothing, so the inverters kept producing, and it lost track of a limit the plan had set: when the hold ended, that limit stayed on the inverter. Each inverter under a hold now gets at least 2 W, as under the assistant's hold, since a driver reads 0 W as no limit.
- 905f009: After FTW has limited your solar, it now sends the release until the inverter has accepted it once, and then stops. Before, every control tick sent the release again, also after a restart, and FTW kept treating the solar as limited. That stopped the solar forecast from learning at every site that had limited its solar once. A Ferroamp system needs the maximum solar power to go back to (`pplim_release_w` on the driver). Without it the driver cannot lift the limit, and FTW still counts the solar as limited.
- e3c8647: When Core refuses a planned slot because it can no longer limit your solar, the batteries now cover the house and FTW plans again at once. Before, such a slot could charge every battery at full power.
- 03d1126: The setting `planner.legacy_dispatch` is gone, and so is the older `planner.use_energy_dispatch`. They put back an older way for the batteries to follow the plan. Every box now follows the plan's energy budget and the live meter, as a box without the setting already does. A box that has one of them saved starts as usual, says so in its log and drops it.
- 66b73c0: Removed the `sim-pcs` development simulator. Nothing in FTW used it.
- b03bec3: Removed code that nothing used. FTW behaves as before.
- 8ea44da: A new plan asked for from the app, the web page or an assistant now finishes even if the caller hangs up or times out. Before, a dropped connection stopped the planner and left a simpler fallback plan and a planning failure until the next scheduled plan.
- a0ad1d6: Removing a phone, watch or agent now ends its live sessions, holds and push subscriptions even when the box cannot save the change to disk. Before, a failed save left a removed phone still receiving live data until it reconnected. You still see the save error.
- 8a446e2: Battery calibration no longer shows "Cancelled" when the box did not take the
  cancel, for example after the login ran out. The page now says the cancel
  failed, keeps the Cancel button and keeps showing progress. A failed status
  check no longer ends the progress view either.
- 8a446e2: When the box cannot hand over its settings, Settings now says so instead of
  opening with empty tabs.
- 8a446e2: Settings no longer refuses a Save after you change a charger. The Chargers tab
  saves at once, and Settings kept asking the box to save over the version it
  first opened. The box then answered "Settings changed. Close and reopen
  Settings before saving.", and unsaved edits in other tabs were lost.
- 285d3fc: Remove web code the dashboard no longer uses, and leave the web tests out of releases. The pages look and work as before.
- 0ef13fa: The support file now hides each driver's secrets the way the settings page does. Before, a secret whose name did not say "password" or "token", such as the session cookie for a vehicle portal or a `local_key`, went into the file in plain text. A user name and password written into a device URL are hidden too, in the settings and in every log line and error text. The help report hides the same secrets.
- 751ed00: Solar-only charging no longer rounds the car's power up past the solar power left over. With steps at 4.1 and 6.9 kW and 5.6 kW of sun to spare, the car was told to take 6.9 kW and the grid or the home battery paid for the rest; it now takes 4.1 kW. It still takes the higher step when the home battery is charging from enough sun to cover it. When the sun drops a little under the step the car is on, the step goes down after four readings, and at once when it drops further. The power goes up a step only after four readings at least 200 W over it, so sun that hovers at a step no longer swings the car between two steps. The charger's lowest step and the rule for when charging pauses are as before, so a short dip below the lowest step still does not stop the car.
- 0fb80ae: A phone that connects through FTW Cloud several times at once can no longer leave a dead session in its place on the box. Before, a connection the box had just ended could still take that place if it finished at the same moment.
- f6b5494: Removed two API routes that no page, app or assistant used: `POST /api/drivers/fingerprint` and `GET /api/ev/providers`. The setup scan still names the devices it finds on the home's network. FTW no longer names a device at an address or port you type in; pick its driver and test it instead.
- d4d8656: Removed unused storage code. A box keeps its settings, history and prices through this update.
- ee145a1: VAT can now be set to 0 %, for a home or business that pays none. Before, 0 was not saved and the box taxed prices at 25 % anyway. A home that never set VAT still pays 25 %, and now the demand charge, the peaks answer and the plan chart's price breakdown use that 25 % too, where they used 0 % before.
- 017a451: Opening Settings → Weather and then saving another tab no longer sets the home's place to central Stockholm. A home that shares research data and never moved the pin is no longer shared as one in Stockholm; one that set its place keeps it.
- 8ea44da: If the Energyplan worker stops between plans, for example when the system kills it for memory, the next plan now starts a fresh worker. Before, that one plan failed and fell back to the simpler built-in plan.

## 0.198.0

### Minor Changes

- 57d28ab: Proposed: a box can be found over Bluetooth by the FTW app beside it. A box with no owner (no house password, agent or phone) hands the app the pairing link its Settings page shows under its QR, sealed to that one phone, so the owner pairs without opening the box's page; as with the first code made on the box's page, this accepts the FTW Cloud terms. A phone paired as an owner can send the box back to how it came, a factory reset: the box asks FTW Cloud to forget the home, then its owner, phones, settings, history and keys go and it starts as new. The setup service goes on the air when FTW starts, whatever network the box has and whether or not it has an owner, and stays on for a minute and a half with no phone there: it goes off the air 90 seconds after the box started or after the last phone left, and comes back when the box starts again. A phone that is connected keeps it on. `FTW_NEARBY_ALWAYS_ON=1` keeps it on for as long as FTW runs, for a test box (`scripts/testbox.sh install` sets it). A box with no network gets one from the phone beside it, before pairing: the iPhone pairs with the box over Bluetooth through iOS's accessory card (LE Secure Connections, Just Works), shares the Wi-Fi it is on or one the owner types, and the box joins it through NetworkManager; only a box with no owner takes a network this way. Where NetworkManager runs, the installer lets the `ftw` account save and join a Wi-Fi network through a polkit rule, and nothing more. Once paired, the app can ask the box to look for devices on the home's network (`/api/discovery`, a job the app polls) and add the Modbus devices a driver recognises one at a time (`POST /api/devices/add`, the same save as the settings page), each tried first. Needs Bluetooth on the computer and Linux with BlueZ; the installer lets the `ftw` account use it, switches Bluetooth on where Raspberry Pi OS ships it off, and lets a phone whose app was installed again pair anew (BlueZ `JustWorksRepairing = always`). The protocol, and treating nearness as proof of owning a box with no owner, await review. On balenaOS (`deploy/balena`) Bluetooth setup works too: Core reaches the host's BlueZ and NetworkManager over the host's D-Bus, runs as root because balenaOS lets root alone ask NetworkManager for a network, with no capability, no way to gain a privilege and its own files read-only; a new device starts empty and waits for its owner (`FTW_CLAIM_LINK`), and, since balenaOS's BlueZ cannot be told to let a phone pair anew, a new box forgets the Bluetooth bonds it finds, once, when it first starts (a box that restarts in the middle of its first setup keeps the phone's bond), and the box switches the adapter off and on before it goes on the air, because an adapter balenaOS switched on at boot can leave a phone's pairing unanswered (`FTW_NEARBY_OWNS_BLUETOOTH=1`, never set where the computer's Bluetooth is also its owner's). A scan for devices leaves the computer's own container networks alone: Docker's, and balenaOS's bridge, supervisor network and VPN. While a phone sets a new box up, Core holds balena's update lock (`FTW_SETUP_LOCK`), so the supervisor waits with a restart or a reboot until the setup is over: three minutes after the phone was last at the box, thirty at the most.
- 8115447: A home set up from the FTW app can turn on the plan there. Until now it only measured: the app had no way to give the price area, the main fuse and the battery's size, so FTW controlled nothing until they were set elsewhere. `GET /api/setup/plan` says which batteries FTW can control, and `POST /api/setup/plan` saves the owner's three answers, waits until the meter answers, turns control on and restarts in the planner mode, without selling from the battery. A home with nothing to control is not asked.

### Patch Changes

- 1cdbd36: Settings → FTW app → Statistics no longer mentions a relay for the daily fleet report. No release ever used one: the report goes straight to FTW Cloud, which sees the box's address while the request is open and does not save it. What the box sends and where has not changed. `GET /api/fleet-ping` no longer carries `through_relay`, which was always false.
- fe23696: The app stops saying "Paused · meter stale" as soon as the meter is read again, instead of at the next reconnect.

## 0.197.0

### Minor Changes

- f3ea488: A house can now learn one common heat model for its heat pump, water-heated rooms and electric floors, in shadow. Each gets the same 41 factors, and a challenger that holds back factors that have misled it runs beside the first. `/api/thermal/twins` shows their guesses, errors and trust under `zones`. It runs only where the owner has put a `heat-twin.json` in the data directory, and it plans and commands nothing.

### Patch Changes

- ce00297: Two of the bundled drivers move to their newest versions.
  
  - Ferroamp (`ferroamp` 2.3.0): FTW sends the EnergyHub one command at a time and waits for its answer. Before, the hub refused most commands, and one that FTW sends only once, such as the release of a solar limit, could be lost. A battery under 1 % is also read as under 1 %. Before, 0.9 % was read as 90 %, so FTW could ask an empty battery for power.
  - Tesla over Bluetooth (`tesla_vehicle` 0.4.0) says the car is at the site, and reads it again when FTW asks at a plug-in, so FTW asks less often which car it is.
- 2ef2070: When the plan buys cheap power for the battery, the battery now keeps its charging power if the house draws more than expected. Before, every extra kW in the house came off the battery, as if the site paid a peak-power fee. The fuse and your import limit still cut the charge, and a site with a peak-power tariff still holds its import to the plan in the hours the tariff counts.
- c3bc1ce: Preserve owner-entered vehicle SoC across a charger socket reconnect when the same charger and charging session are verified.
- 8856698: The plan no longer holds a battery to the power it takes when it is almost full or almost empty. Most batteries ease off there by themselves, and since v0.189 the plan could take that low power as the limit for the whole day, so a 9 kW battery charged at under 4 kW. Limits learned before this update no longer steer the plan, so there is nothing to reset. A battery that gives a steady share of every order no longer has its plan lowered again and again.

## 0.196.0

### Minor Changes

- e7e3367: Charge now can run for a set time, up to four hours, and then hands the car back to the plan. The time survives a restart of the box, and the box tells the apps when it ends.

## 0.195.1

### Patch Changes

- e01f657: A box with a large history can make full backups again. FTW copied the history row by row, so a history of many gigabytes ran into the two-hour limit on a Raspberry Pi and no backup was made, and a USB stick took many times the backup's size in writes. It now copies the database as it lies on the disk. The check of the finished backup still takes a while: half an hour for 10 GB on a fast computer. Backups made before can still be restored.

## 0.195.0

### Minor Changes

- 54abd10: FTW now looks for silent damage on the disk it runs from. A worn SD card can lose data without any error until a command or a restart fails. Every night, and once soon after a start, FTW checks its databases, its own program files and, on Debian and Raspberry Pi OS, the system's files against their packages' checksums, and reads the kernel's disk errors. Damage shows on the dashboard, in `ftw status` and in `/api/health`. If you have notifications on, it also reaches you through ntfy or web push; the `disk_damaged` rule turns that off. FTW repairs nothing by itself: copy a full backup to another disk and replace the card.
- 75d18da: FTW now makes full backups by itself. Give it a directory on another disk, such as a USB disk or a network share, under Settings → System → Backup: it makes a checked backup there at once, then one every seventh night, and keeps the four newest of its own. If `state.backup_dir` already points at another disk, this starts with the update; `state.backup_every_days: 0` turns it off. With the disk out FTW writes nothing to its own card and tells you, in `ftw status`, on the Backup card and, with notifications on, through the new `backup_overdue` rule. The same card makes a backup on demand and downloads it to your computer.

## 0.194.0

### Minor Changes

- 3da6504: An external system can keep the batteries inside a state-of-charge band for a time, or ask them to be inside it at one moment.
  
  `POST /api/battery/soc-bands` adds or replaces a band. A minimum alone is a floor, a maximum alone is a ceiling, and both is a band the planner works inside. A target is that band pinched shut. `POST /api/battery/goal` is the same list: a minimum-only point. Overlapping bands that cross are refused. While the site is off the grid the band is released, minimum and maximum. FTW does not write the inverter's minimum-charge registers.

### Patch Changes

- 30b2f32: A driver that runs from your own file can go back to FTW's version. In Settings → Devices, open **Versions** and press **Use FTW's v… instead**. FTW saves your file, and **Use this** runs it again.

## 0.193.0

### Minor Changes

- c8f1ca3: The house reserve can now be under 5 %, down to 0, so FTW uses the whole
  battery. Set it in Settings → Planner. Until you do, nothing changes: FTW plans
  to 10 % and never discharges under 5 %. A minimum level the inverter reports
  still holds, and a Ferroamp battery stops at 15 % until you set its own Min SoC
  under Settings → Batteries. A config file that already says
  `planner.soc_min: 0` used to mean 10 % and now means 0.

### Patch Changes

- d3acc1b: An assistant can now change a driver that came from the signed driver channel,
  such as the Home Assistant charger. FTW gave it the signed build and then
  refused every draft made from it. It now gives the plain source inside the
  build, which the assistant can edit, test and try on the device.
- 2bc2e39: A car that Home Assistant or TeslaMate sends over MQTT can now be set up in
  the browser. Settings > Devices and the setup guide ask for the VIN, and for
  the topic Home Assistant publishes to or the car's number in TeslaMate.
  Without a VIN the driver reported nothing. The connection test now waits 40 s
  for a car from Home Assistant, whose example automation sends every 30 s.
- b5c2511: When FTW runs on a Mac, its connection to FTW Cloud over QUIC no longer hangs
  when another program already uses the port it was given. Nothing changes on
  Linux.
- 17bfdef: The driver editor opens in Home Assistant again. "Edit and try" answered
  "could not load …/ace.js", because the Home Assistant address was added twice
  to the editor's files.
- 6c5c370: Saving settings no longer stops a car that charges on three phases. The save
  lost which phases the charger's last order used, so FTW counted the whole
  order on one phase, saw no room under the main fuse and paused the car for
  about 40 seconds.
- 2a2891b: A car with a departure goal now charges from solar the inverter would otherwise cut, instead of from the grid earlier in the day. Where the solar peak is larger than the battery can take plus the export limit, Core's reserve plan lets the car charge through whole slots of that peak. When those slots do not add up to the goal exactly, the car takes one more slot of solar that would be cut and ends a little above its goal, never above its charge limit, instead of buying the rest from the grid.
- cc8ea66: A car with a departure goal no longer loses its cheaper charging slots when the battery discharges into export ahead of a solar peak in arbitrage mode. Core's reserve plan gave the car's last bit of energy to such a slot, where the plan's own checks forbid a car charging while the battery drives export, and then kept the first plan, charging the car at the price of the earliest hours. It now gives that energy to the next cheapest slot.
- 7e018cb: The setup guide's last step links the FTW app for Android on Google Play beside the iPhone app.
- a4b014b: A start/stop charger on the recommended power step is no longer shown as
  limited while it charges at its full current. The step has room for 240 V, and
  FTW read it at 230 V as 16.7 A from a 16 A charger. FTW still warns when the
  charger offers less than its full current.
  
  A device test of a driver an assistant wrote no longer fails now and then with
  "ended without a complete result". The test could run out of address space
  before it used the memory it is allowed.

## 0.192.0

### Minor Changes

- d332b83: An AI assistant you let control the box can now steer the batteries, the solar
  and the power limits, not only the charger. For at most 30 minutes, and within
  the power you allowed, it can charge, discharge or pause the battery, limit
  the solar, and let the battery help the car. What lasts longer waits for your
  yes: the hourly import limit, the peak limit and the grid target, a heat
  pump's own settings, and a battery test. Your own hold always goes first, and
  removing the assistant ends what it started at once. An assistant you already
  let in gets none of this until you add it.
  
  The peak limit now survives a restart, also when Home Assistant set it, and a
  manual battery hold no longer resets your grid target. With peak shaving the
  battery now goes back to rest when a hold ends, instead of staying at the
  hold's power.
- 06617f1: With two or more cars on one charger, FTW now names the car that is read at
  home with its cable in after the plug-in, instead of asking which car it is.
  This needs a car source that says where the car is, such as the Tesla
  Bluetooth driver from version 0.4.0. At such a plug-in FTW asks each car that
  could be on the charger for a reading at once; it does not wake a sleeping
  car. FTW still asks when two cars both say their cable is in, when another
  charger has a cable in, or when no car has been read since the plug-in. A
  car you pick yourself is kept.

## 0.191.0

### Minor Changes

- 4a2fcac: A charger that only starts and stops, such as a Zappi, can now start when 6 A
  per phase fits instead of its full current. Turn on "The charger balances its
  own load" under Settings > Devices. Do that only if the charger has its own
  current clamp on the main supply and a grid limit at least 1 A below FTW's
  main fuse. The charger then sets its own current, FTW no longer warns when the
  power varies, and FTW still stops it if the main fuse is over its limit. While
  a peak import limit is set, the full current must fit first, as before. The
  home battery does not raise its output for such a car before the charger has
  reported its new power. Self (manual) now says that the home battery also
  covers the car.

## 0.190.0

### Minor Changes

- 64671dc: An AI assistant you gave the setup right can now change every setting you
  can change on the box's page: your cars and how fast each one charges, which
  car is on a charger, alerts, driver versions, learned forecasts and FTW
  updates. Each change waits for your yes in the chat. Who has access to the
  box stays yours alone, and control of energy keeps its own right and limits.
- 38c0af2: Say how fast each car charges. Settings → Cars on the box's page has a "Charges at most" choice for every car: 3.7, 7.4, 11 or 22 kW, with the phases the car uses. The plan then holds to the car when the charger gives more, so a car that takes 11 kW on a 22 kW charger starts in time. A car on one or two phases is planned right from its first slot, before the site meter has seen it draw. A car nobody has set is planned at the charger's power, as before.

### Patch Changes

- be2e224: 27 of the bundled drivers move to their newest versions.
  
  - Most inverters, meters and chargers are read again by themselves when they were asleep or silent as FTW started. Before, some stayed without a serial number or a reading until a restart. This covers CTEK, Deye, Ferroamp, Fronius, GoodWe, Growatt, Huawei, Kostal, SMA, Sofar, SolarEdge, Solis, Sungrow and Victron.
  - A register that does not answer gives no reading instead of 0 W on Huawei, MyUplink, Pixii, SolarEdge PV, Solis string and Sungrow.
  - Easee: a switch between one and three phases waits until the charger has stopped, so the new phase count takes effect. An Easee that FTW steers pauses when FTW starts and charges again at FTW's first order. One that FTW only reads is left alone.
  - HeishaMon can be set to read-only with `control: false`.
  - Tesla over Bluetooth now says whether the cable is in, so FTW can tell which car is on a charger.
  - Deye SvK (`deye-svk`) starts again. Before, it stopped at the serial number.
- b1c1ea5: The plan splits a car's charging only when the split saves more than a start
  costs. A start now costs energy at the home's own electricity price: 0.05 kWh
  on a mild night and 0.5 kWh at -10 °C, when the car heats its battery. It was
  a fixed 5 öre, in every currency and weather. FTW's own planner follows the
  same rule as Energyplan.
- 11cd1f5: Core tells a charger's driver at start whether a loadpoint uses it, as
  `config._loadpoint`. The driver can then stop a charger FTW steers when FTW
  starts after a crash, before the first order, and leave a charger FTW only
  reads alone.

## 0.189.1

### Patch Changes

- 2bffb55: FTW now suggests 11,040 W when you add a 16 A start/stop charger on a 230 V three-phase site with a 16 A limit. It explains why other loads can keep the charger waiting. Assistants with permission to read the configuration can check the same suggestion before you add the charger.
  
  Use Check charging in Settings > Chargers to compare a manual request, FTW’s command and the latest measurement. You can review and copy a short summary. Assistants with live and health access can explain common stops without reading logs or private settings.

## 0.189.0

### Minor Changes

- f829992: An owner's AI assistant can now give the owner a link that connects the FTW
  iPhone app to the box as an owner's phone, also away from home.
  
  The assistant needs the setup right. The box makes the link only while it
  has no phone at all; after that, add the next phone in the FTW app on a phone
  already connected, or on the box's page under Settings → FTW app. The link
  works once and for five minutes, and a new QR code on the box's page
  replaces it. The box must be linked to FTW Cloud. Settings → FTW
  app now says "Added by your assistant" beside a phone that came this way.
- 5ae12ed: `GET /api/backup_reserve` shows what the backup reserve costs: `cost_ore`
  over the plan's horizon and `cost_per_day_ore`, the grid cost of holding it
  back net of the energy it keeps stored. Core prices it in the background
  after each plan with a reserve; with several batteries it stays unknown.
- d2f23f8: A backup reserve keeps energy in the battery for a power cut: a share of
  its capacity, or what the house draws over the next hours by the cautious
  forecast. Set it with `POST /api/backup_reserve` (`{"kind":"percent","value":30}`,
  `{"kind":"hours","value":4}` or `{"kind":"off"}`); it is stored and holds
  across restarts. The planner never plans discharge under it, and dispatch
  stops discharge at it in every mode, the hourly import limit included. Only
  fuse protection may use the energy under it, since a tripped main fuse is an
  outage too. A battery under its reserve refills at the cheapest price, at
  the latest 12 hours after it fell short, in a mode that may charge from the
  grid; in self-consumption the reserve is a floor that solar refills.
  `GET /api/backup_reserve` shows what the plan does for it. The settings
  screen follows.
- 7a12034: A battery goal asks for at least a charge level by a time, for example a full
  battery before a planned power cut. Set it with `POST /api/battery/goal`
  (`{"soc_pct":80,"by_ms":...}`), up to 7 days ahead; a new goal replaces the
  old, `DELETE` clears it, and it ends when it is due. It holds across
  restarts until then. The planner charges for it at the cheapest time it can
  and shows the shortfall when the battery cannot get there in time. A goal
  above the battery's top charge level is planned at the top, and
  `GET /api/battery/goal` says so. In self-consumption it is met from solar
  only.
- 8e9d7a9: FTW follows the minimum charge level the inverter itself holds. When a driver
  reports `min_soc_on_grid_fract` and `min_soc_off_grid_fract` on the battery,
  the on-grid value replaces the configured minimum for dispatch and for the
  planner and for the battery-boost reserve check; the configured `soc_min` is
  only a fallback for inverters that do not report it. The app shows each level
  and where it came from (inverter, config or unknown, also in Settings →
  Batteries), notes when the config differs, and, while the house is off the
  grid, shows how much backup energy is left above the off-grid minimum and how
  long it lasts at the current load. Off the grid FTW still only observes.
  `batteries.<name>.soc_min_off_grid` is the config fallback for the off-grid
  level. With no value from either source, the level reads unknown and the
  planner keeps its existing behaviour.
- 5e377e0: The planner now plans each battery within what it has shown it can do. When
  the battery model has learned that the inverter holds grid import while the
  battery charges, or that the battery stops at a DC current or power, each
  slot of the plan stays inside that limit, at the battery's temperature now.
  At night the plan then charges over more hours at what the battery can
  take, instead of expecting its full power and falling short every quarter.
  Bundles Energyplan 0.9.0, which takes these per-slot limits; Core's own
  planner holds them too. A battery with nothing learned plans as before.
- a7df3ef: An authorized app can set a battery charge goal or a backup reserve. An
  assistant with the corresponding grant may ask the owner to approve the
  change. An expired goal is refused even when approval arrives late.

### Patch Changes

- 64afffe: The box's approval page says in plain words what an assistant asks of the battery, and shows the deadline as a date and time.
- 501c9a2: Plan battery goals against the requested minute. A steady grid and battery together no longer teach a permanent pack limit.
- 4ab79ff: A charger set to three phases with a maximum below 6 A on each phase now charges. Three phases cannot run below 6 A each, 4.1 kW at 230 V. With a maximum of 3.8 kW, every planned slot went out as 0 W while the reason still said "plan", so the car did not charge and nothing said why. FTW now plans and orders the lowest three-phase level, 6 A on each phase, for planned charging, the deadline reserve, spare solar and Charge now. Where the phase mode allows one phase and the level fits, the order runs on one phase as before. Saving such a charger, and starting FTW with one, shows a warning with the fix. A Charge now request below 6 A on each phase of a charger set to three phases gets no order, and the status now says "Below 6 A a phase" instead of naming a charger limit or the main fuse. On a charger that can switch phases, such a request now runs on one phase.
- d971593: A battery goal due in the current price slot no longer moves the car's departure in the plan, so the car charges before it leaves.
- 72100b4: The dashboard no longer prints a minus sign on grid and battery power. Charts label their axes with sizes and name what sits on each side of zero: above it what adds to the grid meter's reading (import, charge, load, the car), below it what takes away (export, discharge, solar). Grid and battery values say their direction in a word, such as "500 W export" or "1.4 kW discharge", in tooltips, the live strip, targets, driver cards, the charger card's plan table, the per-phase watts under the fuse bars and the plan's safety note. A battery that misses its target reads "short" or "over" along the target's direction. The Overview flow shows each device's size with "charging" or "discharging" under it, and a battery FTW only observes says so under its title. Home use keeps its sign for now.
- 6042ae2: A battery at its backup reserve stops discharging at once, also when it was covering the house, and with two batteries the other one takes over its share instead of the house buying it.
- da9a7f4: The savings card on Overview now says why a figure covers only part of the
  time. Since 0.175.0 a saving counts only time with known Home use, so a day
  when a charger reported no power was partial with no mark at all. A figure
  now gets its `*` when less than 95 % of its time was compared, and the note
  says "Home use unknown at times", "Prices missing at times" or both. Hover
  shows the share, for example "The box knew Home use for 67% of the time."
  The bill beside the saving is the bill over that same time.
- 2e6544c: Settings now offers a single charging step for myenergi Zappi and Home Assistant MQTT chargers set to start and stop only. Review the step under Settings > Chargers. FTW keeps your current limits until you confirm. Charge now explains when the step cannot start and hides the current slider on these chargers.

## 0.188.1

### Patch Changes

- acfd591: Plain words for the claim code. The sign-in dialog no longer names the
  `ftw claim` shell command: it asks for the house password, or the claim
  code on the box's label if no password is set. Under Settings → Access,
  the field for FTW Cloud's code says so, and the box's own claim code moves
  to the end, after the ways to share access, so the two codes that go
  opposite ways no longer sit side by side.

## 0.188.0

### Minor Changes

- c165cce: A new box can join its owner's assistant through FTW Cloud with a claim
  code (ADR 0014). A box with no owner and its claim link on waits on FTW
  Cloud; the owner asks ChatGPT or Claude to set up FTW and types the code
  when it asks. The claim lets the assistant read and set up the box, never
  control it. The code comes from `ftw-box.json` on the FTW image, or the box
  makes one; `ftw claim` shows it, and the welcome page and Settings → Access
  show it with a switch for the claim link. `install.sh` asks "Set up with
  your assistant?" and prints the code; `--no-assistant` says no. Five wrong
  codes within an hour from one assistant key, each with a signed offer, lock
  that key out for an hour; twenty from all keys lock the claim.
  `ftw claim reset`, or the reset in Settings → Access, removes every
  assistant and makes a new code; the label's code then no longer works.
  
  A box with an owner asks you to sign in before anyone at home changes who
  has access: with the house password, or with the claim code if you have
  not set one. The box itself, an owner's phone and a script with
  `FTW_API_TOKEN` skip it. The page's one sign-in takes either. That covers
  the claim reset and link, the first house password, every pairing code (a
  guest's too), changing or removing a phone, turning FTW Cloud on or off,
  turning the app link off, changing an assistant's access, sending alerts to
  a browser, sharing the home's data for research, and listing, making,
  downloading or deleting a backup. Reads, other settings and control stay
  open. Wrong codes count per device, so one guest cannot lock the owner
  out, and each sign-in with the code leaves an audit line. `ftw backup` on
  the box needs no sign-in; under Docker without host networking, `ftw` says
  to run it inside the container. The box itself is a
  loopback request with a loopback `Host`; a `.local` name is not. No
  assistant downloads a backup, whatever scopes it holds: the archive holds
  the app link's Noise secret. Backups leave the code out. A reverse proxy on
  the box must send a forwarding header, or Core takes its requests for the
  box itself.

## 0.187.0

### Minor Changes

- 2472fc2: A connected assistant can now fix or write a Lua driver from chat: read the driver a device runs, stage a change, test it read-only, run it on the device for up to an hour and keep it once it shows fresh readings. You agree in chat before each step. Settings → Devices lists each draft and running trial, with Revert now, Keep and Discard. The MyUplink replay fixture and the owner approval steps for assistant tests are gone. A new draft no longer starts over a running one, so a trial can no longer become permanent by accident. Only you can keep an assistant's driver on a device whose driver could only read, because a kept driver can write. Trial logs and errors mask the device's passwords so they do not reach the chat by accident; an assistant with setup access can still read credentials in backups, so grant it only to one you trust. Replacing a trial no longer extends it, and assistant trials on one driver get 3 hours in any 24.
- 252333f: An owner's AI assistant can now try a Core fix on the owner's own native box.
  
  CI in `srcfl/ftw-candidates` builds the patch on the release and commit the
  box runs and publishes it outside the release channels. With the owner's yes
  in the chat, the box runs it for up to an hour and returns to its release
  when the window ends, when the fix stops, when the box restarts or when the
  owner reverts it. Core puts back `config.yaml` and the settings document when
  a trial ends without keep; everything else the fix changed stays. Settings →
  System shows a running fix, the files it changes and its patch's SHA-256,
  with **Keep this fix** and **Revert now**. A fix runs with Core's full
  rights, CI's test results come from the patched code, and its patch and logs
  are public. Docker,
  Home Assistant and boxes with an older launcher refuse fix trials;
  `install.sh --refresh` updates the launcher.
- 2105d75: A case sent to FTW now carries a tested fix, or is a report with the box's evidence when there is no fix yet. When you and your assistant fix a Lua driver or Core, the assistant prepares the case, you say yes, and FTW opens a GitHub issue with the code: driver fixes in device-drivers, Core fixes in FTW. A report goes the same way without code, labelled `community-report` instead of `community-fix`. Only boxes linked to FTW Cloud send cases. See and withdraw them in Settings → System → Cases sent to FTW. The manual report form, automatic startup reports, known-solution lookup and `ftw-launcher incident` are gone. Earlier unsent reports on the box are deleted.
- b7e698c: A Modbus driver can be given longer to answer. Set `timeout_s` under its
  `capabilities.modbus` (1 to 30 seconds; the default stays 5) for a device
  slower than most, such as a gateway on weak Wi-Fi whose answers arrive just
  after Core has given up and redialled.

### Patch Changes

- 560062c: Log which forecast learning revision components changed, including meter, measurement options, weather settings, driver entries and script digests, timezone, and confirmed device identities. Existing identity receipts pick up component fingerprints at startup without changing learning reset behavior.
- 9d5c56f: Open the live `GET /api/savings/night` window at 22:00 on the household clock
  instead of continuing to show the previous night until midnight.
- e2cb7e8: Settings → Access ticks setup when an assistant asks for it, because the owner already chose "Set up and configure" on FTW Cloud's page. The text now says what the right allows: setup, trials of driver and FTW fixes on the box, and sending fixes or reports, each after a yes in the chat.

## 0.186.1

### Patch Changes

- fe2fd7a: Settings → Chargers now shows the OCPP server's answer the first time you open it. Before, on a box with no charger yet, OCPP connection settings stayed on "Checking the OCPP server…" until you left the tab and came back, and a newly loaded EV driver or a connected OCPP charger was not offered under Add charger either.

## 0.186.0

### Minor Changes

- ef9197e: Charge two cars on one dual-outlet OCPP charger. FTW keeps each outlet's status, transaction and meter apart, so one car leaving no longer hides the other, and both sessions close with their own energy. Name an outlet as `<charger id>:1` or `:2` in a charger entry to give it its own current limit; a charger entry that names the plain id works as before.

## 0.185.0

### Minor Changes

- 59ed4f7: Develop Lua drivers with an assistant and test them from Home Assistant or the FTW web UI. The owner chooses a real device for read tests and can open a temporary live trial for a configured driver that needs its normal connection. Chat reports the exact draft's fresh readings.

## 0.184.0

### Minor Changes

- 7cb093a: An assistant can run a MyUplink Lua draft in FTW with built-in HTTP test data. The result shows the runtime, input type and metrics from the draft. The test needs no MyUplink login and leaves the installed driver running.

## 0.183.0

### Minor Changes

- 3cc92cd: Review and send a case to FTW from Settings or from a draft prepared by your assistant. Keep the case queued during an outage and follow its status through a private link. Native and Home Assistant startup observations can help report a problem after Core restarts.

## 0.182.0

### Minor Changes

- 9e945ec: Let an FTW assistant draft Lua, debug a live MQTT reading with the owner, and repeat tests on the same connection for up to 15 minutes. Keep trial readings out of production control and let the owner take the exact tested source to the local driver editor.

## 0.181.3

### Patch Changes

- 5a1ee00: Add connection settings for myenergi Zappi and Home Assistant MQTT chargers. Give both drivers enough time to report a reading during the connection test.

## 0.181.2

### Patch Changes

- ff3fb8e: Turning research sharing off now stops the uploads and forgets the key, and
  the days already sent stay with research. To have them deleted, the owner
  emails the research id, which Settings shows while sharing is on. A box that
  began sharing before this change keeps its promise: turning it off still
  deletes what it sent. `GET /api/research/share` says which with
  `stop_deletes`.

## 0.181.1

### Patch Changes

- e7976c0: The box answers `GET /api/savings/night`: last night from 22:00 to 07:00 on
  the household clock, or the night under way. It gives what the night cost and
  saved, the energy bought and sold, and when the car, the battery and the sun
  ran, with a start and a stop for each. A battery that rests between planned
  quarters counts as one charge. The Night card in the phone app reads it.

## 0.181.0

### Minor Changes

- 68e4b9e: While the house is off the grid, FTW leaves it to the inverter. A fresh
  off-grid report from an inverter stops control at once, before the outage
  debounce, and an unknown grid reading, a config reload or a restarting
  driver does not turn it back on; only a fresh on-grid report from every
  inverter does. Dispatch closes with the reason `off_grid`, and FTW sends the
  battery and inverter nothing: no setpoint, no PV curtailment, no phase
  change, no resume and no default mode, not even once on the way in. The
  house runs on the inverter's own backup logic. Chargers stay at a plain
  0 W hold, so a car does not drain the battery that keeps the house up.
  Manual commands are refused with `off_grid`.
  
  To charge a car anyway, send `force_off_grid: true` with Start or Resume on
  `POST /api/ev/command`, or with a charge on `POST /api/v2x/command`. That
  one charger then charges, within the main fuse and import limits and without
  a phase change, until its session ends or the grid is back; a restart or the
  next outage starts at 0 W again. FTW does not know how much power the
  inverter can give off grid, so the risk is yours. Before it forces a charge (the
  V2X panel, or Charge now on a charger) the dashboard asks for confirmation
  with that warning; cancel sends nothing. A forced command's
  response carries a `warning` field and FTW logs a warning line. `/api/status` shows
  `control_authority: inverter`, the plan as suspended, the forced chargers in
  `off_grid_forced`, and the battery level and backup load the inverter
  reports. The dashboard shows an off-grid banner in English and Swedish. A
  site whose inverters report no grid state behaves as before.

### Patch Changes

- 007efb2: The agent catalog says the web app and the phone apps are open source again
  under the AGPL, and links their repositories. The README and roadmap say the
  same.
- 578bbed: A car on a charger FTW can only read, such as a Tesla Wall Connector, no
  longer keeps solar from the home battery. With solar-only charging, FTW held
  the car's lowest charging power back for it, but it could never start the
  car, so that solar went to the grid. The plan now leaves such a car out, and
  FTW stops sending the charger a command it refuses every few seconds.

## 0.180.2

### Patch Changes

- f64505b: The app and FTW Cloud get the solar meter's scale: field 15, `pv_rated_w`. It is the inverters' rated AC power when every solar driver reports one, else the panels' rated DC power from the config, and it goes only while the box measures solar.

## 0.180.1

### Patch Changes

- a87843a: Devices lists every driver in the signed driver channel when you add a device, without pressing Look for more drivers. When a channel fails, the note says why.
- 14857bc: When the box cannot fetch the signed driver channel, it tries again after a minute instead of the next day. A box that starts before its network is up now sees new drivers within minutes.

## 0.180.0

### Minor Changes

- 0312018: Bundle Energyplan 0.9.0 (`v0.9.0-beta.3`, source `d1b8be93`). Faster and more reliable planning. On a Raspberry Pi 4, beta.2 proved a plan for all 500 recorded home-box replans (up from 478/500) at half the p95 time with no deadline overruns, and proved 47% more plans on the core gate corpus at lower total cost with no regressions. Beta.3 adds faster planning for cars that send power back (V2X); it has not been measured on a Pi 4. Optimizer and forecast protocols v1 remain unchanged.

## 0.179.0

### Minor Changes

- c403700: A car keeps a goal per weekday: a level and a ready time for each set of days, such as 80 % by 07:30 on weekdays and 60 % by 10:00 at the weekend, and one once goal beside them for a trip. The charger runs the once goal until its time, then the goal for the car's next departure. A car's single goal becomes a list of one and charges as before. Apps that know one goal keep working: what they save sets exactly the days it names, and no other goal is lost. The box lists `car.goals` so the apps know they may send the list.
- 5569b39: The plan an app reads or is pushed now gives each charger its planned
  quarters: the power in each, the part of it bought from the grid, the car's
  expected level at the end of each when the box knows the car's level and
  capacity, and what the charge should cost. All of it comes from the plan the
  box already acts on. See "A car's plan" in `docs/protocol.md`.
- b24c2d5: The plan an app reads (`plan.get` and the plan the box pushes) now carries each heat zone's plan as `heat`: the zone's id and name, the value the plan holds on its control in each quarter (a setpoint in °C or a heat-curve offset), the electricity it expects the zone to draw, and `write`, which says whether Core writes the plan to the device or only shows it in shadow. The box pushes the plan after each heat plan and when it hands a zone back to its device. A site without heat zones sends the plan as before, and older apps ignore the field. `GET /api/heat/plan` gains `written` and `strategy` per zone.

### Patch Changes

- 5269281: The box answers `price.summary.get`: its stored electricity prices as one row per day or per month, in its own time zone, with the mean and the lowest and highest slot for spot and total, and how much of each day or month it has prices for. The phone app's price history (week, month, year) can now show a year of prices without fetching 35 000 quarter-hours.

## 0.178.0

### Minor Changes

- 74131df: Heat zones can now be planned. A new `heat` section names each zone's
  sensor, control, boundary, heat output, target and hard band, and the owner's
  own rules: price comfort, peak relief and a least saving per day for all
  zones together. No number has a default. Core plans every quarter from the
  thermal twins, the stored prices and the weather forecast, and shows the plan
  and what it would save at `GET /api/heat/plan`. Nothing is written unless
  `heat.write` is on; then a zone's setpoint is held through the same control
  holds as an operator's request, only while its twin is trusted, the least
  saving is reached and the site meter is fresh, and the device is handed back
  to its own default otherwise. A device that drops a written value by itself is
  written again before it does. Only space heat is written, and a device that
  keeps a value until told otherwise is held at most one declared step from its
  own default.
  
  A zone can name its heat input (`heat_input: "<driver>/<metric>"`), so a room
  sensor on one device, such as an underfloor gateway, learns against the heat
  of another, such as a heat pump's estimated space heat. A sensor named in
  `heat.zones` is learned even when its driver does not declare it.
  
  A zone can be heated by a heat pump (`source: heat_pump`) with the owner's
  efficiency and heat curve, and planned through a declared curve offset with
  the owner's figures for what one unit does.
  
  Every plan is logged to `heat-shadow.jsonl` in the data directory, one line
  per zone and quarter: what the plan and the device left alone would do in the
  quarter starting, and how the quarter that ended came out against what was
  said for it, with the zone's temperature at both ends, the heat input's
  energy over the quarter and how much of it was covered by fresh readings. In
  shadow the device runs itself, so the left-alone prediction is what the
  readings can confirm before `heat.write` is trusted. Each quarter also gets
  the temperature the planner's own model gives for the heat that actually went
  in, which tests that model whoever controls the zone, and the electricity it
  took and what that cost at the quarter's price. For a heat pump that
  electricity is the whole pump's draw, hot water included. The file is moved
  aside at 32 MB.
  
  A zone whose `boundary` is a measured temperature is now learned against that
  temperature, the one the planner uses, and not against outdoors. Its twin
  starts over once. A floor holding less than 1 kWh/K can be trusted.
  
  A thermal twin reads the outdoor temperature every minute. Before, a forecast
  fetched in the second half of a window lost that window, and a fetch every
  three hours could keep a twin from ever being judged.

### Patch Changes

- bee4d8d: A battery boost now makes the home battery cover the car. In the planner
  modes a boost was only a permission: a plan that kept the battery for later,
  or charged it, left the boosted car on the grid. While the charger reports
  the car drawing and a battery is above the boost's reserve, the battery now
  discharges to cover the house and that car, down to zero import, and never
  exports for car power the meter no longer shows. In the modes that never
  sell, it keeps the same small import margin as without a boost. A planned
  battery charge from the grid waits until the boost ends.
- bee4d8d: A battery boost follows the car down at once. When the boosted car slowed
  or stopped, the battery eased down by about 1 kW every five seconds and
  sold the rest to the grid for up to a minute. It now cuts its discharge on
  the next tick, past the slew limit, and in the modes that never sell it
  reads the latest meter sample to do so.
- 44f8a63: Bundles sonnen 2.1.0 (srcfl/device-drivers#237), so FTW can control a
  sonnenBatterie through its local API v2. Control needs
  `capabilities.http.allow_write: true`; without it the driver only reads.
  Each session switches the unit to manual mode with a confirmed PUT before any
  setpoint. With no command for 60 s, the driver hands the unit back to its own
  automatic mode, and it does the same in default mode and on shutdown. A
  setpoint left by an earlier run is cleared at start. Discharge has so far
  been tested only against a simulated unit.
- 7cae6a0: The heat planner no longer stops and starts for a sliver of price: a change
  of value must earn a share of what one slot at full output costs, so a price
  that wobbles by a couple of percent gives 11 changes a day instead of 74 at
  about 0.4 % higher planned cost. Two rules the owner sets are added to the
  planner, both off at zero and with no default: a least saving a day's plans
  must reach together before they are acted on, and a short price peak a zone
  may sit through at the bottom of its band.
- 87264e2: Lua drivers can now send `host.http_put(url, body, headers)`. It has the same
  safety gates as `host.http_patch`: it needs `capabilities.http.allow_write`,
  stays inside `allowed_hosts`, refuses redirects and cannot write during a
  fingerprint probe. Some device APIs, such as the sonnenBatterie JSON API v2,
  accept settings only through PUT. No existing driver changes behaviour.

## 0.177.1

### Patch Changes

- f2945ef: The bundled `ferroamp` driver, 2.2.0, never sends the EnergyHub a setpoint
  above the limit the hub reports when it refuses one ("Max allowed power level
  is 18000.0 W."), or above `ehub_max_w` when set. It now scales a setpoint by
  what the ESOs measurably deliver, so a site where one ESO stands at its limit
  reaches its target instead of about 75% of it. Multi-ESO sites report power,
  SoC and fault code per ESO (srcfl/device-drivers#299). Planner PV curtailment
  accepts this version, whose pplim commands are unchanged.
  
  The bundled `solaredge_pv` 1.2.3 and `solaredge_legacy` 0.3.4 drivers read the
  serial number only once the inverter answers, and ask again every five
  minutes rather than never after three misses. An inverter asleep at a restart
  no longer leaves the forecast identity pending until the next restart
  (srcfl/device-drivers#298).
- 9754e12: The plan no longer assumes an empty house after a restart while FTW waits to confirm a device's identity, for example when the solar inverter does not answer yet. It now plans with a typical household load at the configured yearly level until the learned model can be used. A house load of 0 W now counts as missing data: Core falls back to the older forecast or `planner.base_load_w`, and if neither gives a load it reports the failure instead of publishing a plan that holds the battery idle while the house imports.

## 0.177.0

### Minor Changes

- b46741b: Settings → Planner has a Battery wear field: what each kWh the battery delivers costs you in wear, in öre (or your currency's minor unit) per kWh. Both planners count it in every mode, so the battery cycles only when a cycle earns more than it wears. It defaults to 0, which keeps today's plans. Savings figures stay on real prices. Energyplan receives it as each battery's `cycle_cost_per_kwh`; the YAML key is `planner.battery_wear_ore_kwh`.
- 51c8e8c: Settings → Chargers has a Car choice for each charger: Any car, one of your cars, or Visitors. A charger set to a car names that car at plug-in when neither the charger nor the car says otherwise, and never guesses another car; if that car is away, FTW asks. A charger set to Visitors charges a visitor without asking which car it is, unless a tag or the car itself says otherwise.
- 3cca3c6: FTW now says when a device's MQTT broker is not connected. After 30 seconds down, the device shows degraded with the reason, for example "MQTT broker 192.168.1.50:1883: not authorised", and the overview names it, even while its other protocol keeps reading (a CTEK charger on Modbus + MQTT). The reasons are "not authorised", "connection refused", "unreachable", "address not found" and "connection lost". It clears when the broker is back. Freshness is unchanged: readings that arrive still count as live. The help report and `/api/health` count it too.
- c1d9d6f: An OCPP charger with no password field can now carry the password in its address: `ws://<box>:8887/<password>/<charger-name>`. FTW checks it like a Basic-auth password and never logs or shows it. FTW also logs every refused charger connection with the reason, at most once a minute per charger, so a charger that never appears leaves a trace.

### Patch Changes

- 1510d55: The plan's saved diagnosis now keeps PV spill and each slot's grid limits. A plan restored after a restart shows where surplus PV went, and analysis can check it against the export limit.
- 920017a: Forecast caution no longer fills the battery too early before a solar peak above the export limit. The cautious plan now keeps the battery room the full forecast needs, so less solar is curtailed at the limit.
- 25dcfdc: The grid tariff warning in Settings → Price now appears below 26 öre/kWh, the lowest Swedish energy tax (26.4 öre excl. VAT in the northern municipalities with the reduced rate), instead of below 60 öre. A northern household with no transfer fee per kWh pays about 30 öre on top of spot and no longer sees a warning for a correct number. The field's help now says what it holds: the transfer fee, energy tax and the retailer's mark-up, excluding VAT.
- 5c27ec2: Adding a CTEK Chargestorm with the Modbus + MQTT driver in the setup guide now fills both hosts from the one address you give, since the charger runs its own broker. Before, the MQTT host stayed empty and the connection test said "mqtt host: missing host". Settings → Devices now describes the MQTT host as the device itself or the broker it publishes to.
- 42a787b: A solar peak larger than the battery can take plus the export limit no longer stops the plan before the peak. On a site where FTW cannot curtail solar, Core's planner now charges the battery as hard as it can, holds export at the limit and marks the rest as solar the inverter must cut ("PV above export limit"). It keeps the battery room for that peak whenever it can, even when a negative price would pay to fill it early or a wear price is set, and forecast caution keeps that room too. Energyplan still reports such a day as infeasible, so the plan comes from Core's planner until Energyplan learns the same.
- 7d43d6b: A car with a departure goal no longer cuts the plan short on a day when the solar peak is larger than the battery can take plus the export limit. Core's reserve plan, which it uses for a car with a goal and when price optimisation fails, now charges the battery as hard as it can, holds export at the limit and marks the rest as solar the inverter must cut ("PV above export limit"), as Core's main planner does. Before, it published a plan that ended before the peak.

## 0.176.0

### Minor Changes

- c2aea63: FTW's MQTT topics move from `forty-two-watts/` to `ftw/`: state, commands
  and status, for example `ftw/cmd/mode` and `ftw/state/plan_json`. FTW's
  entities in Home Assistant follow by themselves and keep their IDs and
  history. Automations that publish or subscribe to the old topics directly
  must change to `ftw/`. FTW clears the old retained status when it connects,
  so nothing shows the old prefix as online.

### Patch Changes

- de931f9: The bundled `vag_vehicle` driver, 0.3.1, selects the newest SoC reading by
  measurement timestamp and explains its selection in bounded, VIN-masked logs
  (srcfl/device-drivers#213). The bundled `deye-svk` driver, 0.2.3, skips energy
  headroom calculation when a poll cannot read SoC (srcfl/device-drivers#224).
- f93cd41: More on the box's page has Help, as the apps do: ask your AI assistant first (it opens Settings → Access), then the FTW community on Discord at ftw.energy/discord, with the help file to attach. System's help line says the same.
- 37b2631: The MQTT topic `ftw/state/plan_schedule_json` now carries the
  whole plan, not only the next 24 hours, with `generated_at_ms`, `baselines`
  and `forecast_pv_w` and `forecast_load_w` per slot. The Home Assistant app
  closes FTW's API to the home network, so automations that read
  `/api/mpc/plan` can read this topic instead. The Plan entity still holds 24
  hours.
- 00e905c: In planner_self, planner_cheap and passive arbitrage, a battery that
  discharges while the meter shows export now cuts that discharge on the next
  tick, past the slew limit. With the setup guide's 500 W a tick, each drop in
  house load, such as a heat pump's compressor stopping, sold battery energy
  for about half a minute. Raising the discharge again still follows the slew
  limit, and a discharge that feeds a car the battery does not cover keeps its
  ramp.
- 9a21a00: The setup guide now gives a new home Core's control timings: a 2 s control
  interval, a 3000 W ramp limit per cycle and 2 s between battery commands. It
  wrote 5 s, 500 W and 5 s, so a battery could take 30 s to follow a sudden drop
  in house load. Settings → Control shows the same values as its defaults. Homes
  already set up keep their stored timings.

## 0.175.0

### Minor Changes

- 7088eea: Share your home's data with FTW research. The Overview asks once, with
  "Share" and "Not now" side by side; Settings → FTW app → Research keeps the
  choice. It is off until the owner says yes. When on, the box sends
  research.ftw.energy every day it still holds, newest first, then each day
  once it closes: household load, solar, prices, the forecasts and plans the
  box made each hour, the meters, the battery and fuse, driver types and a
  weather square of about 55 km, under a random id with no name, address or
  serial. A day with any reading goes, with its coverage. "Show one day"
  shows exactly what goes. Turning it off deletes everything sent. The schema
  is `contract/research-episode-v1.schema.json`.

## 0.174.1

### Patch Changes

- 53f1b25: The bundled `easee_cloud` driver, 1.5.1, reports 0 W for a charger with no
  car (srcfl/device-drivers#290). With 1.5.0, a restart while no car was plugged
  in left the charger's power unknown until the next car arrived. Home use then
  went unknown, History lost those hours and the daily saving went negative.
  Nothing else in the bundled drivers changed.
- 33302f2: History reads answer faster. `/api/energy/daily` sums each day's recorded
  time in SQL instead of reading every minute row into Go, and keeps it for a
  day that is over, so a month asked for again reads no history rows. On the
  home box a month took 1.4 s each time. `/api/energy/peaks` keeps each day of
  the month under way once it is over and reads only the days still open. A
  month under way took 1.4 s each time; the phone asks for it every quarter
  hour while History is on screen.
- 7336e8c: `/api/savings/daily` no longer charges the saving for time it has nothing to compare with. While Home use is unknown, for example while a charger's power is unknown, that time has no baseline, so its import now stays out of `saved_ore` too. A day with no known Home use saves 0 at 0 % coverage instead of minus its whole bill. The bill is unchanged: `import_cost_ore`, `export_revenue_ore` and `actual_cost_ore` still count all measured import and export. A new `compared_actual_cost_ore` is the bill for the time that has a baseline, and `saved_ore` is `baseline_cost_ore` minus it. Totals and `self_consumption_saved_ore` follow the same rule. On days recorded before source intervals, the bill now also counts import while Home use was unknown.

## 0.174.0

### Minor Changes

- cbe4bbe: `/api/savings/daily` can say how today will end. While the day runs, today's row adds a `forecast`: the saving so far, plus what the plan saves from now to midnight, plus the battery's stored energy at midnight against where it started the day, valued at today's mean import price. A battery charged in the morning for the evening no longer reads as a loss at noon, and a day that spends energy bought yesterday pays for it. `forecast.closing_saved_ore` is what the row will read at midnight if the plan holds, since a finished day is not corrected for stored energy. The forecast is absent when there is no current plan, the plan stops before midnight, the day so far is less than 95 % measured and priced, or the battery level at midnight is unknown.

## 0.173.0

### Minor Changes

- d162291: FTW now knows when the house is islanded. A hybrid inverter's driver that
  reads an explicit vendor status reports `grid_state` on its inverter stream
  (`foxess_h3_smart` 0.11.0 and `konja-261-svk` 0.5.0, once the bundled
  drivers' pin includes them). The site is
  off grid once a fresh report has said so for 30 seconds, and back on grid
  after every report has said so for a minute; with no report it is unknown,
  and nothing behaves differently. `/api/status` shows `grid_state` with when
  it began and the reports it rests on, and the control journal keeps each
  outage as a warning. A device fault the inverter raises while islanded does
  not hide its grid state. The site does not yet act on it, and the push
  notifications follow with the app.

### Patch Changes

- 22d5788: The bundled `foxess_h3_smart` driver, 0.11.0, reports whether the inverter is
  on the grid or islanded, so `/api/status` shows the site's `grid_state` on a
  FoxESS H3-Smart or 1K5 site (srcfl/device-drivers#285). Nothing else in the
  bundled drivers changed.

## 0.172.1

### Patch Changes

- 1505ef5: The box page, the setup wizard, the favicon and the README show FTW's mark, Planbandet: the word FTW over a band of the next twelve hours, gold where the battery gives and blue where it stores. In the box the mark follows the light or dark look. It replaces the pixel "FTW" pictures, which are gone.

## 0.172.0

### Minor Changes

- 4ed0e9e: The box answers two new History reads for the phone apps. `/api/energy/peaks?month=YYYY-MM` gives each day's highest hour of grid import in that month. With a demand tariff set, the tariff's hours count, and the answer adds the month's top hours on different days and their mean, the basis the grid company charges on. `/api/savings/daily` takes `month=YYYY-MM` too, so a client can read a whole year one month at a time, past the 90 days that `days=` reaches.

### Patch Changes

- 923cac8: A box whose host never tells the kernel that NTP has set the clock, such as FTW in Docker on a Synology NAS or a host that steps its clock, now has its clock confirmed by FTW Cloud at each connect. The box checks its own time against the time the service signs in `hello_ok` and never sets its clock from it. When the two agree to within 16 s, the box turns on what waited for a known clock: statistics, history in FTW Cloud's copy, alert times, live times through FTW Cloud, the daily energy report and agents. A box on 1970, or days behind, still counts as having no clock.

## 0.171.2

### Patch Changes

- 73ecbb0: With FTW Cloud on, the box now sends the daily energy report: the date and that closed UTC day's six whole-kWh sums, with no box id. It goes straight to FTW Cloud at `/v1/energy`, which sees the box's address while the request is open and keeps neither the address nor the report. The report had waited for an independent relay that never came, so no box sent one and stats.ftw.energy showed no energy. Without FTW Cloud nothing is sent. Settings → FTW app → Statistics says where it goes.

## 0.171.1

### Patch Changes

- f6fe62a: The privacy and terms links in the box page now point to ftw.energy, the one public domain. Old links to ftw.sourceful.energy still work.
- b7b9a6a: Remove the retired relay client: the relay dial, hourly handle rotation, dead man's switch and their tests. Phone sessions and watch exchanges keep running through FTW Cloud. The network route lookup that binds software identity now asks for cloud.ftw.energy. The pairing QR keeps its shape.

## 0.171.0

### Minor Changes

- d228a5e: Home Assistant gets lifetime energy totals for its Energy dashboard: Total grid import, Total grid export, Total PV generation, Total battery charged, Total battery discharged and Total load, in kWh. They come from the box's stored energy history since it began, never go down, never return to zero at midnight and count nothing twice across a restart. FTW's entities now have short names in sentence case that Home Assistant shows after the device name, such as "FTW Grid power"; a new install gets entity IDs such as `sensor.ftw_grid_power`. The sensors that show the grid target, peak limit and EV charging power end in "setpoint", so they no longer share a name with the number entities that set them. Unique IDs do not change, so an updated install keeps its entity IDs, history and the names you set yourself.

### Patch Changes

- 915f6fa: Project statistics are part of FTW Cloud and nothing else. With FTW Cloud on, the box sends the hourly reports, which Sourceful links to your Cloud home for 48 hours so it can delete them, and the daily reports with no box id, as before. Without FTW Cloud it sends none, whatever an earlier release stored, and a statistics-only link from an earlier release ends. That includes a collector of your own set in `fleet_ping.endpoint`: without FTW Cloud it gets no daily report, and `fleet_ping.enabled` is no longer read. The "Share anonymous statistics" switch is gone; Settings → FTW app → Statistics says which case holds. Accepting the terms when you pair, on the box page, in the app or in the web app, is enough: the box no longer asks again, and the Overview no longer prompts for them. An assistant's access now lasts 90 days unless you pick another length, on the box page and for invitations.

## 0.170.1

### Patch Changes

- 05ddc29: Home Assistant keeps long-term statistics for FTW's driver values: power, current, voltage, temperature and state of charge are measurements, and a driver's lifetime energy totals count up. FTW's own workings (each driver's Online sensor and metrics, Plan Stale, the per-phase values, the peak ceiling and the setpoint sensors) move to the device page's Diagnostic group, and the device page shows FTW's version. The older switch that lets the home battery feed the car with no time limit shows only while it is on. In the Home Assistant app, FTW now finds the Mosquitto broker within a minute when you add it after FTW, with no restart. Entity names and ids do not change.
- c1d443b: The installer and the first `ftw` commands speak plainly. On a box it set up,
  the install line now says FTW is already installed, prints the addresses and
  points to `ftw status` and `ftw update`. After the documented
  removal it names the data left behind and the commands that back it up and
  clear it. It names a missing tool with the command that adds it, finds the
  address without `ip` or `hostname -I`, checks port 8080 without `ss`, checks
  free space before the download and unpacks it in `/var/tmp` when `/tmp` is a
  small tmpfs. On macOS, a 32-bit system or a computer without systemd it points
  to Raspberry Pi OS Lite (64-bit), the FTW app for Home Assistant and the
  install guide. `ftw backup` and `ftw support` say that Core waits for setup
  instead of printing HTTP 405 or 404.
- aa4a676: A new box's welcome step again offers setup with ChatGPT or Claude, as one quiet link under Get started. It opens the house password and the Start assistant setup button that FTW Cloud's texts name; under Home Assistant it asks for no password. The guide's last step says you can connect an assistant later from Settings → Access.

## 0.170.0

### Minor Changes

- 61691d5: In the Home Assistant app, FTW's entities now appear in Home Assistant without typing a broker. The app passes Home Assistant's own MQTT broker (the Mosquitto broker app) to Core. A site that never set up the Home Assistant bridge starts it with that broker, and an empty broker field means that broker. A broker you typed yourself still wins, and **Settings → Integrations → Enabled** still turns the bridge off. Outside the Home Assistant app nothing changes.
- 51b3dca: Install FTW on a Linux computer with one pasted line and no version to copy. Without `--tag`, `install.sh --fresh-host` takes the newest stable release, or the newest beta while no stable exists; `--beta` takes the newest beta when it is newer. The script also runs safely from `curl … | bash`. It ends with the addresses to open, one per IPv4 address, such as `http://192.168.1.23:8080/setup`, plus the `.local` name when Avahi or systemd-resolved announces one. A fresh run that finds an install cut short says to finish it with `--resume`, which now takes the release from that install. In a container or WSL without systemd, it says so before it changes anything.
- 655fcca: The setup guide adds devices the way Settings does and tests each one when it is added. A device that does not answer stays out until you fix it or choose Add anyway, and the driver's setup hint says what to turn on. Chargers are added as devices. A new box starts with the planner on and without selling from the battery. The guide asks the price area once and chooses none for you; with no area it saves no prices and says so, and a box whose area is not set now says "Price area not set, using SE3" in its status. The guide ends with a line to the FTW app for iPhone.

### Patch Changes

- 144d45d: The bundled drivers carry a setup hint: one sentence on what to switch on in the device before FTW can reach it, such as Modbus TCP on the inverter. Fifteen bundled drivers have one (ctek, ctek_hybrid, ctek_v2, esphome_dsmr, fronius, goodwe, huawei, kostal, nibe_local, sma, sma_pv, solis, sungrow, victron, zap). Only the version and the hint changed in each.
- 93f55e7: The overview names each configured device that does not answer, with what Core knows about it and a link to its settings. LIVE is green only while every device answers, graded as the apps grade it; `/api/status` now carries each driver's `src_state` and `last_ok_age_ms`. A device on a wrong port no longer leaves a green LIVE beside empty circles. A driver that only reads a car (`vehicle_only`) counts only when it reports an error, so a car away from home does not dim LIVE. When Core prices by an area nobody chose, the price card says so in one line that opens Settings → Price. "Unknown" energy shows in a neutral colour. The savings card names its baseline, "no solar or battery", since that number includes what the panels bring. More → Get help says to ask in the FTW Discord with the file.
- 48d9b62: Pairing a phone on the box takes one tap. **Show pairing code** no longer
  asks for the FTW Cloud terms in a separate panel first: a line beside the
  buttons says the app reaches the box through FTW Cloud and that pairing
  accepts its terms, and the tap accepts them through the same route as the
  Cloud panel before it shows the code. The page also shows the box address
  beside the QR. The app link switch and its restart show only while the link
  is off; while it runs, a quiet **Turn off the app link…** below the pairing
  stops it. The FTW Cloud panel shows only while Cloud is in use. Inside the
  Home Assistant app the page offers the QR and the link only, with no box
  address or short code, since the box's own port is closed there. The page
  no longer suggests the app works at home without pairing.
- 4b95589: "Use the plan" on the Plan tab now turns the planner on when it is off. It saves the same setting as Settings → Planner → Enabled, restarts FTW so the planner starts, hands the house to the plan and shows the plan when the box has one, about 8 s later on a test box. If prices or a battery are missing, the card says so where the button is.
  
  A new box with the planner on in its config starts in the planner mode its battery-export answer maps to, so the plan drives from its first start. "New" means the box's event log is empty when it starts: every start of FTW records one, and the setup wizard records none. An existing box keeps the mode it runs, also when it never stored one. The first plan no longer waits up to 15 minutes when the startup replan ran before the first battery reading or prices: FTW replans once as soon as they are in, about 5 s after start on a test box.
  
  The planning style, battery export and Manual… wait for the first plan. A home without a battery gets none of them and no longer reads about a battery. While FTW still learns the home, the plan's forecast says so, and a plan without the extra forecast margin is not shown as a warning then. A box that never sold from the battery no longer asks whether selling may continue: a new box stores "not allowed", and turning the planner on from off records that answer for a box that stored "not checked". A box that sold through active arbitrage before its upgrade is still asked.
- 4fd1d43: The daily recovery copy of the settings database no longer holds up live history writes. It used to copy each table in one large write, and on an SD card a history save could wait more than five seconds behind it, past its deadline; this happened two minutes after boot and once a day. The copy now writes short synced batches from one point in time and pauses between them, as a backup does. It also keeps the control journal's next id, so a restored copy never reuses one.

## 0.169.1

### Patch Changes

- 270963e: The bundled sonnen driver is 2.0.4. A sonnenBatterie reports its power positive while it discharges, and 2.0.3 passed that through, so FTW showed the battery charging when it discharged and the reverse. 2.0.4 reports charge as positive, as the rest of FTW does.
- 97b68ef: A full battery that refuses more charge is a normal limit, not a fault. A FoxESS H3 refuses forced charge from 99 %; Core used to count three such refusals as a device that cannot act, drop the battery from dispatch and the plan, return it to its own default and warn that it was not following FTW. Now a refused charge order to a battery within two points of its full level (its own ceiling, or 100 %) is not counted, and the control view says the battery is full. A refused discharge, or a refusal below full, counts as before.
- 97c2d34: Show that FTW is waiting for fresh charger pilot data when a car is charging below its order and the charger reports no limit.

## 0.169.0

### Minor Changes

- e703091: A car that stopped asking for charge is no longer left out for the rest of
  the plug-in. While it stays plugged in with a goal to meet, FTW plans it
  again an hour after it declined, or when the next ready time starts. A car
  that is full or at its own limit declines once more and is left out again
  after 90 seconds, so FTW offers it current at most once an hour. FTW does
  not retry when the goal is met, when the car reports it is done or at its
  limit, after a one-time ready time has passed, or on a charger it only
  observes. Unplugging, a higher goal and Charge now still act at once, and
  the plan now follows a refusal and its end right away instead of at the
  next scheduled replan.

### Patch Changes

- dbf0699: Plan and charge a battery no higher than the charge level its own device
  reports it will accept. A Pixii can stop at 90 % while the plan booked energy
  up to 95 %, so dispatch ordered charge the battery never took. Drivers report
  the limit as `max_soc_fract` (Pixii from driver 2.2.0). Core uses the lower of
  it and the configured ceiling. It ignores a device limit below 50 % or at or
  below the battery's SoC floor, and keeps the last one for up to ten minutes
  when a reading leaves it out.
- d94bc56: Bundle teslamate_vehicle 0.2.2. It reads TeslaMate's `location` topic as
  well as the older latitude and longitude topics. Without a geofence the
  driver uses that position to tell whether the car is at the site, so a car
  on a newer TeslaMate no longer loses it.
- 4c41555: Bundle three driver changes from srcfl/device-drivers:
  
  - Tibber 1.1.3 (srcfl/device-drivers#282) declares its WebSocket host. A box
    set up from the UI now opens Tibber's live stream instead of logging
    `ws: capability not granted`. Core grants it from the driver's `ws_hosts`
    (srcfl/ftw#1822).
  - Pixii 2.1.10 (srcfl/device-drivers#228) detects the battery's own
    calibration from Pixii's running-service register. Core suspends control
    and keeps measurements live while it lasts (srcfl/ftw#2017).
  - Pixii 2.2.0 (srcfl/device-drivers#281) reports the battery's own charge
    ceiling as `max_soc_fract`. Core plans and charges no higher than it
    (srcfl/ftw#2083).
- 4f22a77: Show when a car is not connected in the power flow. An attached car with no power reading shows that it is connected and power data is missing. Control feedback preserves these connection states.
- 0416210: A car that stopped asking for charge while FTW offered it now reads "Car not
  taking power" instead of "Waiting for the plan". The plan leaves such a car
  out for the rest of the session, so the old text blamed an empty plan for a
  stop the car made. Nothing else changes: unplugging, a higher goal, Charge
  now, measured charging, or a car on a finish-at-limit goal reporting that it
  is charging still lets FTW offer current again, and the battery level is never
  guessed from the stop.
- dbc311e: Show battery calibration as a normal operating state and suspend control and scoped manual overrides while calibration is active.

## 0.168.0

### Minor Changes

- d5afcb6: Each car on the box's page now has its own goal button. "Set goal" or "Change goal" opens the same goal editor and "Only spare solar" switch as the charger view, saved with the car, so you can set a car's goal while it is away or unplugged. It applies wherever the car plugs in. The page sends it through a new route, `PUT /api/cars/{id}/goal`, which takes `car.goal.set`'s arguments and is served only on the box's own page, as the other car routes are.
- 0bd640c: Read a hybrid's inverter stream, and say when its inverter has no grid
  headroom left.
  
  The driver contract lets a battery or hybrid driver report its AC stage with
  `host.emit("inverter", …)`: its power, phases, rating, and
  `available_import_W` / `available_export_W`, how much more the inverter will
  take from or give to the grid now. Core refused that emit, so the Solis C&I
  drivers lost it on every poll. Core now keeps the latest inverter reading per
  driver. `/api/status` shows it while the driver is live (`inverter_w`,
  `inverter_available_import_w`, `inverter_available_export_w`,
  `inverter_updated_at_ms`), and `/api/drivers/{name}` shows the last one with
  its age (`inverter`). It is not a device type: no site total, dispatch, fuse
  guard or energy ledger reads it, and none of it is written to history. A
  field that is not a usable number is left out and the rest kept.
  
  A battery that gives part of its order while its inverter reports, in the
  same driver poll, no more import headroom while charging, or no more export
  headroom while discharging, now reads "Limited by the inverter", with words
  such as "The inverter reports that it can take no more from the grid now.
  FTW asked for 5.0 kW charge." A battery that gives nothing keeps its warning,
  since a dead battery on a site that may not export sees no export headroom
  either; only the battery's own report of 0 available explains it. Headroom
  above 100 W, headroom from an earlier poll, and a stale, offline or faulted
  driver explain nothing. Wrong direction, power above the order or while
  idle, a changed setpoint and lost readings keep their own reasons. Limited
  verdicts never send the "not following" notice.
- e1de7f1: A read-only MQTT driver from the signed channel may now send the read
  requests its signed policy declares, such as Victron's
  `R/<portal ID>/keepalive`.
  
  Venus OS on a Victron GX publishes its values only while a client sends that
  keep-alive. FTW refused every publish from a signed read-only driver, so
  `victron_mqtt` from the channel went stale on a GX with no other MQTT client.
  
  Core now lets such a driver publish to a topic its signed manifest lists, and
  to nothing else. The grant needs `mqtt.subscribe` and no write permission, so
  an older Core runs the same signed driver read-only and refuses the request.
  A listed topic must start with `R/`, Venus's read-request namespace; a `+`
  stands for one whole level, and `#` is refused. Each request carries at most
  1 KiB, and a driver may send six a minute. Setup measurement mode holds read
  requests as it holds writes. Every other publish, Modbus write and POST from a
  read-only driver is still refused. Bundled, local and control drivers behave
  as before.

### Patch Changes

- 0bd640c: Fix two phrases from the battery limit verdicts. A reported battery limit
  without a known target now reads "The battery reports a limit below what FTW
  asked for." instead of doubling "the". The Numbers list now labels a
  battery's learned current limit "Battery current limit", not "Charger lets
  the car take". The words match the web app's.
- c1c58c7: Bundle the driver fixes from the battery review: Growatt and victron_mqtt now report battery power with the right sign (charging positive); victron, ferroamp_modbus and growatt leave a failed read out instead of sending 0, and ferroamp_modbus drops NaN and infinite values; GoodWe, Fronius GEN24, AlphaESS and Kstar read the registers their vendors document; victron_mqtt sends the Venus OS keep-alive and declares it as a read request. None of it is verified on hardware yet.
- 3cd3724: Bundle Energyplan 0.8.1. On a slow box such as a Raspberry Pi, the
  planner now stops on its time budget on large sites too, instead of
  sometimes answering a few tens of milliseconds late. Plans are the same
  as 0.8.0's.
- d9fa6f6: Bundle zaptec_cloud 0.3.0 and easee_cloud 1.5.0. Zaptec: a one-phase car on
  an idle three-phase charger now starts at the charger's minimum instead of
  getting 0 A, no positive current goes below the charger's own minimum,
  removing the charger gives back the owner's maximum and resumes it, and slow
  Zaptec Cloud calls get 20 s and one retry. Easee: re-sends the current limit
  as a command, rejects out-of-order power readings, reports when Easee's load
  balancing holds the car below FTW's order or holds a start, and exposes a
  confirmed pilot current. Neither is confirmed on hardware yet.
- 919ff0c: Add an opt-in Easee diagnostics collector that records charging starts and stops with the FTW order, pilot and power readings, and the available vehicle context.
- 2351ca4: The box's page reads shorter. A tester found explaining text everywhere.
  On the Plan page two of every three words explained instead of showed.
  
  The pages lose the sentence under each title and the cards in History lose
  theirs. The Plan page loses the paragraph over the chart (tomorrow's price
  time moved into the "?" help), the help report's blurb and "Safety limits
  are the same in every style". The style captions, the export permission and
  the sun lines are shorter, and the sun line speaks only while the plan holds
  spare sun back. "No active safety adjustment" no longer shows when nothing
  adjusts. The planner's workings (mode, horizon, slots, solver, DP shadow,
  start SoC and the Planner cell) show in the Advanced view. The words on the
  Plan page fall from 341 to 172 in the simple view.
- 7913c89: The help file moves from under the plan chart to More, as a "Get help" tile next to Settings, Setup and Version. Asking for help is about the whole box, not the plan. It downloads the same file as before.
- d11bf04: A car whose start the charger's own load balancing holds back now reads
  "Waiting for load balancing" instead of "Not following", and Charge now no
  longer says the car is not drawing. The driver must report that the load
  balancing leaves less than the 6 A a car starts on. Easee's Equalizer raises
  the current slowly, up to 15 minutes after the home uses less, so FTW waits
  that long. A start still missing after 15 minutes is reported as before, and
  the next step names the load balancing. The resume retries log their failed
  start after the same wait.
- d9fa6f6: Slow cloud chargers no longer get paused for being slow. A driver can ask for
  up to 30 s per call with `host.set_command_timeout_s`; the control tick still
  waits only its short deadline, and the call finishes in the driver's own
  queue. Before, a Zaptec command that took longer than 5 s failed, and the safe
  default then paused the charger at 0 A.
  
  Removing or disabling a driver now calls its optional `driver_release`, so a
  charger goes back to the owner's own current instead of staying at FTW's 0 A.
  A restart, a shutdown or a stale reading still uses `driver_default_mode`.

## 0.167.0

### Minor Changes

- 1584f59: Judge a battery against what it can do now, not only against FTW's order.
  
  A home box with a Sungrow hybrid sent 23 "not following" notices in two
  weeks, though its battery did all it could. At night the inverter held grid
  import at about 4.3 kW, so the battery took 4.3 kW less the house load; on
  discharge the battery gave a flat 22 A.
  
  Core now learns these limits per battery from its own control journal. When
  a battery falls short of its order in the right direction and the grid
  import, grid export, battery current or battery power stays flat, Core keeps
  that run. Once the same level shows at least three times on two days, a
  shortfall at that level reads "At its usual limit", with words such as "The
  inverter takes at most 4.3 kW from the grid. FTW has seen this 14 times since
  8 Nov." A battery that gives well below its limit still warns, and so does
  one that gives less than half of its order, however often: a broken battery
  never becomes normal. So a cold battery whose BMS lets it give, say, 46 % of
  the order also stays a warning, unless its driver reports that limit. A grid limit counts only while the battery moves and
  the meter shows live, changing readings, so a meter driver that resends a
  cached value teaches nothing. A new, lower limit becomes normal only after it
  repeats on two days, and the old one stays on record. Limits are kept per
  temperature band when the battery reports its temperature.
  
  A battery whose driver reports `available_charge_W` or
  `available_discharge_W` reads "Limited by the battery" at once when it gives
  that much. A battery whose driver reports `device_state` standby or starting
  still warns, now with that reason. These verdicts change the words and the
  status only; dispatch, the fuse guard and commands do not read them. GET
  /api/battery_models shows the learned limits, and POST
  /api/battery_models/reset forgets them along with the rest of the model.
  Limited verdicts never send the "not following" notice.
- 0014493: Bundle the drivers that report what a battery can do now. Sungrow (1.7.0), Huawei, Kostal, Sigenergy, GoodWe, Solis, SolaX, SAJ, Deye, FoxESS, victron_mqtt and the Solis C&I and Konja drivers report the battery's temperature and, where the device documents one, its live charge and discharge limit; Sungrow also says when the inverter is on standby. No driver sends a battery temperature of 0 when the read fails any more. The bundle also carries the charger control from srcfl/device-drivers (go-e, OpenEVSE, Hardy Barth, Etrel, KEBA, Schrack; refused stand-downs for Alfen, ABB and Mennekes) that has so far been only in the drivers-beta channel. None of it is verified on hardware yet.

### Patch Changes

- e015cbe: Keep a charge under the charger's load balancing at Limited when the driver
  briefly stops reporting its limit (srcfl/ftw#2056).
  
  An Easee charger read back FTW's 13 A order while its load balancing
  signalled 8 A to the car, which took 5.44 kW. The EV status said "Limited by
  the charger's load balancing", then "Not following" for 15 s, then Limited
  again, though the 8 A pilot reading was still fresh. The test driver, built
  on the open pilot change in srcfl/device-drivers#200, stops reporting its
  limit for up to 30 s after its order reading moves. Core now lets a fresh
  pilot below the order explain a draw that matches it. The status stays
  Limited and reads "Limited by the charger" with the pilot current, because
  only the driver can name the load balancing. A car that takes far less than
  the pilot is still Not following.
- 989dd07: Stop one late poll from reading as "Lost control".
  
  A home box with a Sungrow hybrid logged 341 "Lost control" alarms for its
  battery in two weeks, each one 5 s journal sample long. The journal samples
  at its timer's time, and the status page takes its clock before it waits
  for the controller. A battery poll stored in between looked newer than the
  clock, so Core called the reading stale, and a stale reading became lost
  readings at once. A charger that said it was offline for one poll did the
  same. Core now judges a device at the latest of its own clock and the
  store's stamps on what it read. Readings count as lost once neither
  measured power nor a new order has come for 30 s, or 2 min for a charger,
  the same grace a new order gets. A reading over a minute old, or a driver
  the watchdog gave up on, is still lost at once. Dispatch and the stale site
  meter stop are unchanged.

## 0.166.0

### Minor Changes

- eeae7c7: FTW now controls a Zaptec Go, Go 2 or Pro through Zaptec Cloud. The bundled
  `zaptec_cloud` driver used to be read-only, so a Zaptec charger on a
  loadpoint charged at whatever the Zaptec app set, and the car could overload
  a phase next to the battery. FTW now sets the charging current within the
  fuse budget, pauses and resumes. When FTW stands down, for example on a
  restart or a stale meter, it sets the charger to 0 A and pauses it until the
  next order, and tells Core when the charger refused; the setting is stored
  on the charger, so if you stop using FTW,
  set the current again in the Zaptec app. Experimental: not yet confirmed on a
  real charger. Tesla Wall Connector, TeslaMate, Home Assistant cars and Tesla
  Cloud now say why FTW can only read them.

### Patch Changes

- 5d1d93b: Say when FTW reads a charger, car, heat pump or battery but cannot control it.
  
  A driver that declares `read_only = true` used to show only a small
  "telemetry only" badge in Settings, so an owner who added a Zaptec Go through
  the read-only `zaptec_cloud` saw FTW accept the charger and never steer it,
  with nothing to say why. Now the EV card, Settings → Devices, Settings →
  Chargers, the device cards when adding one, the setup wizard and the advanced
  charger panel say "FTW reads this charger but cannot control it", with the
  driver's own reason when its description gives one. The EV card leaves out
  Charge now and Pause charging for such a charger; a hold set before still
  shows so it can be returned to the plan. A charger set to Observe only reads
  the same way.
  
  `/api/drivers/catalog` entries carry `read_only_reason`, and `/api/loadpoints`
  carries `driver_read_only` and `driver_read_only_reason`, taken from the
  driver that runs. Meters, solar inverters and gateways that also read a
  battery, such as Zap, get no note. No setting changes.

## 0.165.3

### Patch Changes

- 063d824: History reads now return at most 2000 rows. `/api/history` and
  `/api/series` cut a larger `points` value down to 2000 instead of failing
  or building a huge reply, and they refuse a `points` value that is not a
  whole number, or is below 0, with a 400. The dashboard's own reads are
  unchanged.
- fe1a68a: Setup and Settings no longer let a quote in a value break the page. The
  setup wizard builds each driver secret field as page elements instead of
  HTML text, and Settings now escapes quotes. Before, a value with a quote,
  such as an MQTT username or a charger's reported features, was cut short
  in its field and could add markup to the page.

## 0.165.2

### Patch Changes

- bf0e4fc: When the box refuses to let the home battery charge the car, it now says
  why. The app's refusal (`E_UNAVAILABLE` for `loadpoint.boost`) carries a
  `reason` in the same words as a stopped boost, such as
  `battery_reserve_reached`, so the app can say that the battery is too low
  instead of only that it cannot help.
- bf7779b: Bundle Energyplan 0.8.0. On our test homes its plans cost less than
  0.7.1's at the same goals, and no test home gets a plan that meets fewer
  of its goals. The planner keeps the same time budget, and Core still
  validates every plan.
- f6a6b63: The box's pairing page speaks to any phone. It said "FTW for iPhone" and
  "Open in FTW on this iPhone"; an Android app now pairs the same way, with
  the same QR, link and short code, so the page now says "your phone" and
  "the FTW app".
- fb83c07: Display the vehicle state of charge as a percentage, the measurement time in the browser's local time zone, and its age in hours, minutes, and seconds in the connection test.

## 0.165.1

### Patch Changes

- 570b060: Bundle Energyplan 0.7.1. A battery that starts below its lowest allowed
  charge, with a car in the plan, now gets its cheap night charge from
  Energyplan as well, instead of an idle plan.
- 8b3bd59: A battery that sits below its lowest allowed charge, or above its highest,
  gets a plan again. Core now gives Energyplan the nearest allowed charge, as it
  already did for its own planner. With a car in the plan, Energyplan had kept
  such a battery idle for a whole day, even when cheap night power made
  charging pay. If Energyplan fails in that state, Core now plans from that
  charge, where its own planner can model the site, instead of keeping an old
  plan.

## 0.165.0

### Minor Changes

- 39a1805: FTW in Docker now updates itself as a native install does. The container runs `ftw-launcher` with its releases in a volume of their own, so **Update FTW** on the box page and in the app, `ftw update` and `ftw rollback` work in Docker, and a release that does not become ready falls back to the one before it. A rebuild with a newer `FTW_VERSION` still updates, through the same trial; an older one changes nothing.
  
  An existing Docker project moves over once: take `Dockerfile` and `compose.yaml` from this release and rebuild. Its `data` stays. Run `ftw update` and `ftw rollback` with `docker compose run --rm --entrypoint ftw ftw …`, since Core's restart ends commands started with `exec`. Balena deployments keep running Core from the image.
- 2c337e1: Owners' phones now get a notice when a newer FTW is ready to install from the app: once per version, also after a restart, never for a skipped version, and only when the box can take it. Nothing installs by itself. The notice after an update no longer says the box updated itself.

### Patch Changes

- 68292a2: A home battery that may not cover the car no longer makes room for it under
  the fuse or the import limit. Before, a plan could discharge the battery to
  cover the house while the car charged against the fuse; the room that freed
  went to the car, so battery energy charged the car although the battery
  should cover only the house. The car now gets the room the grid gives beside
  the house with the battery idle, in Core's planner, its reserve plan, the
  check of every worker plan and the charger's fuse limit. A battery boost, or
  the old site-wide battery cover, still lets the battery help the car; a
  boosted car may also start on the battery's room before it draws.
- 4b8d65e: Bundle heishamon 0.8.1. FTW no longer resets a Panasonic Aquarea's heat
  curve offset at every start and watchdog trip unless FTW itself set it, so an
  offset set from Home Assistant now stays.
- 5e410d8: The bundled Energyplan worker now keeps a battery that may not cover the car
  out of the car's import room, as Core requires. Until now Core rejected such a
  plan: a site with one battery and one car got Core's own plan, and a site with
  several batteries or cars got the worker's plan with a warning. The worker's
  plan now passes without one.
- acdc584: A site Core cannot plan itself, such as one with two home batteries, again
  gets Energyplan's plan when the battery covers the house while a car the
  battery may not cover charges under the fuse. Since the car-room fix, Core
  rejected such a plan and kept the previous one. The plan now goes out with a
  warning. The charger still leaves the battery's discharge out of the car's
  room, so battery energy does not reach the car.
- 52cd9e6: Keep issued forecasts and quarter-hour load and PV measurements in a local archive for up to two years, separate from planning. The archive keeps every run for 30 days, then one run per hour, and drops its oldest days to stay under 1 GiB.
  
  The archive is informational. A problem in it does not mark the box degraded, and a full backup stores a consistent copy rather than the live file.
- 12dde0f: The help report reads the clock again after it loads the week. On a
  Raspberry Pi that load can take most of a minute. A device that was fine then
  showed `no_contact` with `readings_lost` and a negative "last reading" age.
- 092269f: The notice that a newer FTW is ready now comes once per version also when the
  owner switches between beta and stable, and stays away when the disk has no
  room for the download.
- d25ba28: An owner's phone can now ask the box whether a newer Core exists
  (`GET /api/version/check`) without Face ID, so the app can show the newer
  version and its notes. Installing it (`POST /api/version/update`) still asks
  for Face ID, and a viewer still cannot read the check.

## 0.164.0

### Minor Changes

- bb5e43b: History charts can show this month, last month or a selected calendar month, using local month boundaries.
- 59173a0: The support file now answers for the last seven days, not the last hour.
  Its help report gains "What happened over the last week": per day and
  night, the battery's lowest and highest charge, energy in and out of the
  battery, to the car and over the grid, how often the plan changed and why,
  how far the battery strayed from the plan, fuse limits, devices out of
  contact, plans that fell back to Core and restarts, with the notable ones
  stated first. The archive carries the week behind it in `week/`: every
  series in five-minute buckets, the control journal, plan snapshots,
  notifications, start and stop events, and a week of warnings and errors
  counted per hour, which the box now stores so they outlast the log buffer
  and a restart. The redacted config and logs no longer show the owner's
  e-mail address, account username or ntfy topic, and they round the site's
  coordinates to whole degrees.

### Patch Changes

- 13b085d: A battery boost keeps running while the main fuse or the hourly import limit
  holds the car back. FTW used to refuse or stop a boost exactly then, with
  "fuse protection stopped it", although that is when the home battery helps
  most. The car's limit still comes from the measured site meter, so the fuse
  is protected as before.
- 9c6eda8: Internal: operator driver-control holds moved from the API into their own
  package so a later planner can share the same lock and expiry, and the unused
  thermal policy draft (`DecideIntent`) is removed. No behaviour change.
- fa59212: A charger with no car, which FTW asks for nothing, no longer says FTW lost control when it stops reporting. An idle Easee can go quiet once the car leaves, and the app then showed "Charger · Lost control" while the car was out on the road. Such a charger now says it waits for a car; one that goes quiet with a car on it, or while FTW asks it to charge, still raises the alarm.
- f1b7c4b: Show requested current, charger pilot current and measured power in EV charging warnings when fresh pilot data is available.
- 7d2b8af: In the Home Assistant app, the version in the header and the Version button under More now open a dialog. It names the running version and says Home Assistant installs updates and rollbacks for the app. Before, a click did nothing. On a Docker install, the dialog says FTW does not update itself there and to update it the way it was installed. On both, the header also shows the connection light and the optimizer warning again; they were hidden along with the update check.
- bc75e17: Internal: a heat planner package (`heatplan`) that proposes control values
  for one zone from prices, weather and the site's energy plan. Nothing calls
  it yet. No behaviour change.
- e276a02: Speed up hourly forecast calibration reads with a partial SQLite index. Prepare the index during startup before Core begins writing live data. If the build fails, record the failure so later starts skip the build and reads continue using the existing index.
- 4824d16: The dashboard's charts now use the phone app's colours too. On the Plan, prices are shades of ink, the battery is cyan when it stores power and orange when it gives power, the car is violet and the home is ink. History draws grid export below the zero line in the grid's one pink. The live chart, the 24-hour battery chart, the heating charts, the car plan and the status marks in device cards and settings follow, and every chart redraws when the theme changes.
- 7350a3e: A box left on one of the old planner modes, "Planner (self)" or "Planner (cheap)", now starts in Passive arbitrage after a restart and saves it. Passive arbitrage, like both old modes, never sells from the battery. Unlike "Planner (self)", it can charge the battery from the grid in cheap hours. With the planner turned off, the box starts in self-consumption instead. Unknown saved modes still fall back to the default.
- df94ec8: The plan chart on the box page uses the phone app's colours for the battery
  in every place. What the battery gives that the home sells is now magenta,
  the grid's colour, as in the app: in the battery band when most of it is
  sold, and at the outer end of the power bar for the part that is sold. The
  SoC line takes the colour of what the battery does in each slot, and grey
  where it waits. The legend names "Sell" while the plan sells, and an item
  the chart hides, such as "Car charging" with no car planned, no longer shows.
- 37ef253: The line that says the battery is not following the plan no longer mixes two
  quarters. At a new quarter or a new plan, FTW used to hold the battery's last
  minute against the new target and keep the old verdict for a minute, so it
  could say "Charging 1.2 kW. The plan said: charge 4.2 kW." while the battery
  charged 4.3 kW. FTW now starts the comparison over when the target moves.
  A battery that comes back to the plan clears the line after 15 seconds
  instead of a minute.
- b3979bf: The box's price answer to the app, and FTW Cloud's price tile, now carry the VAT rate the box taxes the total at, as `vatPermille` (250 is 25 %). The rate is the one in force after the default, so a box that never set `vat_percent` says 250. With it the iPhone app can show the spot price with VAT at the box's own rate instead of a guess.
- 91a2f0c: The diagnostic catalog an assistant reads now says that FTW Cloud, the web client and the native apps live in private repositories, points to the public archives of earlier client versions, and no longer sends assistants to a Cloud source page that is gone. The client protocol is now in Core as `docs/protocol.md`.
- 65656e4: Keep the shared client contracts public in Core without a private-client build dependency.
- dbca127: Show the charger's reported reason in EV charging shortfall messages when current charger readings include an explanation.
- 1e525ac: A driver can now say what a control does to heat. A control may declare `asset` (space_heat, dhw, cooling or buffer), `strategy` (curve_offset, setpoint, on_off or discrete_mode), `zone`, `min_interval_s`, `device_hold_max_s` (how long the device keeps a value before it returns to its own regulation), and for on_off `min_on_s` and `min_off_s`. A number input may declare its `default`, the value the device runs at by itself. A driver may also list `sensors`: the metrics that are a heat store's temperature. `/api/drivers/{name}` shows both. Nothing plans for or sends a heat command because of them yet.
  
  A string control may declare a closed set of `options`. The control API then refuses any other value instead of passing it to the driver. A control that declares these fields wrongly is left out, as an unrenderable control is today. Drivers that declare none of them are unchanged.
- 4d704b9: FTW now learns a thermal twin, in shadow, for each room sensor a driver declares (`sensors` with `asset = "space_heat"`). Every 30 minutes it fits the room's inertia, heat capacity, heat loss and other gains from the room temperature, the outdoor temperature and the heat pump's `hp_power_w`, and checks itself by predicting three hours ahead against what the sensor then measured. `GET /api/thermal/twins` shows each twin as learning, unproven, trusted or drifting, or says it has no heat input to learn from. A twin is trusted only when its error is small, it beats assuming the temperature stays as it is, and the heat input varied enough to learn from; a room a thermostat holds still stays unproven. `hp_power_w` is the pump's whole electrical power, so hot-water charging and defrost count as room heat until a driver can report space heat alone. A twin is deleted when its sensor is no longer declared. The twin commands nothing, and nothing plans from it yet.
- afd4aca: Read the site meter's phase current from its phase power as well. Many P1 meters report phase current in whole amperes, so a phase could carry up to 1 A more than the meter showed, and the car's fuse limit let it stay there. Each phase now counts as at least its power over its measured voltage, when the meter reports both and the phase powers add up to its total. Meters that report no phase voltage read as before.

## 0.163.0

### Minor Changes

- 95f1c85: The driver lists now say how many homes run exactly that version, from one and up. The labels "untested", "in testing" and "verified on hardware" are gone. A box counts a driver only if it delivered readings that day, and reports its version. The daily report now says the battery to the nearest kWh, and every box that shares statistics sends it, whether or not its owner has said yes in Settings. FTW Cloud still keeps no report and no address.

## 0.162.0

### Minor Changes

- 5f52d9c: Show EV charging energy and cost for today, this week and this month using configured consumer prices.

### Patch Changes

- 4a8e509: An Easee charger's energy now comes from measured power. Easee's session figure moves in steps of about 1 kWh and FTW rejected many of them, so History showed too little: 10 of 24.3 kWh on one charge. Past days keep their old totals.
- 68d05a6: EV charging cost says "Partial cost" when the charger's counter readings were rejected, instead of showing a low total as if it were complete.

## 0.161.0

### Minor Changes

- 1206ee4: The box now says when the batteries are not doing what the plan meant, and why. `GET /api/status` gains `plan_now`: this quarter's planned and measured battery, solar, home and car power, `as_planned` or `off_plan` after a minute, and the measured cause. A battery's control row says "as planned" only when that is true, and the plan card shows what the battery does now beside what the plan said. The control journal keeps each stretch as `site:plan`.

### Patch Changes

- 837673e: The plan's first quarters follow the solar the panels are making now, fading to the forecast over two hours.

## 0.160.0

### Minor Changes

- fd4426a: The box keeps a control journal. Every few seconds it records the answer to
  "Are we in control?" for each controlled device, each source, whether the site
  may dispatch and the operating mode; a change starts a new stretch, with the
  power Core asked for and the power delivered while it held. Each scored plan
  slot is kept too, with its planned and delivered energy. Read it over any
  window with GET /api/control/journal, and as an agent with events.get, so the
  owner, an assistant or support can learn afterwards why the app warned. A
  notification the database was too busy to record is now written once it is
  free.

### Patch Changes

- 1192aef: When an Easee charger's own load balancing holds the car below FTW's order, the EV sheet now says "Easee limits the charger to 12 A (its load balancing). FTW asked for 15 A; the car takes 8.3 kW." instead of "Not following". It needs easee_cloud 1.4.1, which reports the current Easee lets the car take while it is below the order, and names its load balancing when Easee's allocation shows it. Without a named cause the sheet reads "The charger lets the car take 12 A, below the 15 A FTW asked for." A car taking far less or more than the limit allows is still judged as before, and an old charger reason is never shown as the cause.
- e3e5858: Pairing a phone no longer leaves a failed "A new owner" notification when FTW Cloud took it. FTW Cloud sends that notice to the owners' phones, but the notification history only counted the box's own channels. On a new box those have nobody to send to yet, so the row said "failed: no publisher installed" and the bell showed a red count. The history now shows the notice FTW Cloud holds as "queued", since the box cannot see it leave, and the bell stays clear. With FTW Cloud off, no notice is queued there. When no channel had anyone to send to, the row says "no phone or service to send to" instead of the wrong "no publisher installed".
- 1192aef: Expose fresh effective EV pilot current separately from the dynamic current setting. A confirmed lower pilot that explains measured delivery is an informational charger limitation even when its internal cause is unknown. Stale or future pilot evidence cannot explain an EV shortfall. A pilot that is only past its 90 s window reads as unknown, and the driver's reported limit, such as Easee's load balancing, still stands.
- 452ce62: Explain a charger-reported vehicle stop that lasts 90 seconds while FTW offers power, without reporting a no-power fault or assuming full SoC. A brief stop during the session handshake no longer hides a failed start or blocks the resume and wake after FTW's own pause. FTW's own 0 W stop for a car that stopped asking counts as following again.

## 0.159.1

### Patch Changes

- fd3349a: Update the bundled Energyplan planner to 0.7.0. With a peak-power tariff it now plans with the hour already in progress, so each day's peak counts once. A new plan is never worse for the car goals or the bill than the plan the planner already holds, a site whose limits cannot all be met gets a clear reason instead of a failed plan, and the planner needs less memory. The bundle now carries the Linux workers only; a Mac keeps Core's own planner. Core still validates every plan.
- ec8ce36: `make native-solver-check` no longer fails on a host the Energyplan bundle has
  no worker for, such as a Mac when the bundle ships only the Linux workers. The
  verifier still checks every bundled file and skips only the handshake there,
  as it already did on other unsupported hosts.

## 0.159.0

### Minor Changes

- f0a7202: A phone now hears when a device does not do what FTW asked. The new
  `control.not_following` notification fires when the box's answer to "Are we
  in control?" has said a device is not following for ten minutes, as when a
  battery charges while FTW asks it to discharge. It fires once until the
  device follows again, and at most once an hour. It is on by default for
  owners who have notifications on, and each owner can turn it off with the
  other notification choices.

## 0.158.5

### Patch Changes

- 2e9c780: Bundle growatt 2.1.3. A Growatt inverter with no battery no longer shows a
  second battery at 0 W and 0 % beside the site's real one: the driver now
  reports a battery only when its voltage, charge level or power is above 0.
- 3e0a9cb: The forecast caution plan is no longer lost to a late call. Core fixed each
  worker call's time limit when planning started, so after a point plan the
  caution call could ask the worker for more time than the call had left. A
  worker that used its full time limit then answered after Core had given up,
  and Core published the point plan instead. Each call's time limit now fits
  the time left before that call's deadline, and Core skips a call that has too
  little time left, as it already does near the end of a slot.
- 7c8430c: Price the clock hour in progress when a plan starts part way through it. With 15-minute prices Core replans at :15, :30 and :45, and the peak-power tariff it sends the planner left out the hour already running, so a car plugged in at 17:20 could set a new monthly peak in that hour. Core now sends that hour with the import it has measured so far (from the site meter's hourly counter, else the history; time neither covers counts at no less than the house's current import), and today's completed peak goes in today's group, so each day is one sample. Only a planner that announces `demand_elapsed_hours` gets this shape; a planner without it, such as the bundled one, gets exactly the request it got before.

## 0.158.4

### Patch Changes

- a71fb80: A battery that may not sell to the grid exports far less while it covers the
  house. In planner_self, planner_cheap and passive arbitrage, a discharging
  battery now holds the grid a dead band above 0 W instead of around it, so a
  drop in house load no longer sells battery energy about half the time. The
  site imports a little more instead; that energy stays in the battery.

## 0.158.3

### Patch Changes

- fc4895a: A battery whose Max SoC was saved as 0 charges again. Settings used to save a
  blank number field as 0, and since 0.157.1 that 0 was the battery's charge
  ceiling, so charging stopped at any level, manual Charge included. Core now
  treats a battery soc_max of 0 or less as unset and uses the planner's ceiling,
  and Settings saves a cleared number field as unset.

## 0.158.2

### Patch Changes

- e6e389c: Bundle zap 3.1.3. `read_pv` and `read_battery` work again on a Sourceful Zap with firmware 7.x, which renamed the PV and battery fields in its local API. A site that reads PV or battery through its Zap gets those readings back. Sites with a native inverter driver are not affected.

## 0.158.1

### Patch Changes

- be11e36: The energy tax refund figure for battery storage now counts in proportion. Whatever leaves a battery, to the house or the grid, carries the grid's share of what the battery held, after the battery's efficiency over the year. The old order counted the house's use as grid energy first and the export as other energy first, so a battery with solar almost never got a figure. The home box's 2026 hours now give 42 kWh instead of 0.
- 7210076: Bundle zap 3.1.2. A Sourceful Zap works as the site meter again after it updates to firmware 7.x. That firmware renamed the fields in its local API, so the driver found no power reading and FTW lost its site meter and stopped dispatching. The driver now reads both the old and the new names. `read_pv` and `read_battery` on a Zap with firmware 7.x are not covered yet.

## 0.158.0

### Minor Changes

- 875240e: History shows the figure a Swedish household gives Skatteverket to get back the energy tax on grid electricity it stored in a battery and later sent back to the grid. Pick a calendar year to see the kWh, month by month, and download the hourly basis as CSV to keep with the application. Where the readings cannot tell where energy went, FTW counts low: solar counts first in every hour, what the house takes from the battery counts as grid energy first and what goes to the grid as other energy first, losses count as other energy, and an hour counts only when every meter read all of it. The figure needs each battery's size set, and it assumes FTW reads every solar inverter, battery and car charger on the site. The same figure is at `GET /api/energy/battery-return?year=` and the hours at `/api/energy/battery-return.csv`.
- b322f55: Store the home's time zone on the site. Car goals, the import hour, daily history and savings now read the site's `site.time_zone` instead of the host's clock, so a Docker box on UTC meets a 17:00 goal at 17:00 at home. The app, the web client and the on-box setup offer their own zone to a box that keeps none, and the box restarts once to run on it. A box that already keeps a zone, stored or from its host, keeps it; change it under Settings → Site.

### Patch Changes

- 9724190: The figure for Skatteverket's energy tax refund after battery storage now works for sites with more than one battery. Each battery keeps its own account of grid and other energy, with its own size and efficiency, so one battery's exports never carry another's grid energy, and for each battery solar, a car and the other batteries count first in every hour. Each battery takes its size from the driver that reads it, and the hourly CSV has one row per battery and hour.
- fdc2741: Bundle tesla_wall_connector 0.1.2. An idle Tesla Wall Connector Gen 3 no longer shows charging power. With the contactor open, the unit still reads 0.5–1 A of sensor offset on its legs, and the driver multiplied that by the grid voltage, so an idle charger showed about 180–280 W in the flow and in history. The driver now reports 0 W while the contactor is open, and a leg that reads 0 V carries no power.
- cd1ce6e: The energy ledger keeps hourly totals for four years instead of two, then daily totals. Skatteverket's refund of energy tax after battery storage is worked out hour by hour for a calendar year and may be claimed until three years after the year ends; with two years of hours, the start of an older year had only daily totals and counted as incomplete.
- c6f757b: Name the box's time zone by the rules its clock runs on. A Docker box that mounts the host's `/etc/localtime` used to tell the app and web client it was on UTC while it planned on the host's clock, so the car's ready time and the plan's days showed an hour or two off. Core now matches a copied zone file to the zone with the same rules, and says UTC only when the clock is UTC.

## 0.157.3

### Patch Changes

- a217d77: Stop a frozen site meter from driving the home battery. When the meter has no reading newer than the one the last battery order used, for example while its reads fail inside the watchdog window, the battery keeps its last order and may only move toward 0 W. Before, a held +2 kW import reading wound the battery to 10 kW discharge in ten ticks while the site exported 8 kW.
- 3ef88a3: A slow planner solve now finishes after a restart. The missing-plan retry no longer starts a new solve every 5 s while one is still running. Each new request cancelled the one before it, so on a slow box no plan landed.
- edaf041: Command the battery on every control tick at the default settings. The dispatch holdoff no longer skips about every other tick: it is off when `min_dispatch_interval_s` is not longer than `control_interval_s`, and otherwise allows 0.25 s of tick jitter.
- 7840c33: Stop asking a home battery to discharge when its charge is below 5 % or it reports that it cannot discharge. The slew limit used to ramp such a battery back toward the discharge it was already doing. If stopping it at once would put the site or one phase over the fuse or import limit, other batteries take that load first, and the blocked battery keeps only the discharge still needed.
- 7747b9a: Keep the battery above its minimum level when no plan exists, during fuse protection and under the hourly import limit. The floor is the highest of 5 %, the battery's `soc_min` and the planner's `soc_min` (10 % by default). Below it, the car is the lever for the fuse. The hourly import limit also no longer discharges below a battery-boost reserve.
- 1cb59ba: The home battery now protects each fuse phase in the direction its current flows. It no longer discharges into a phase that already exports past the fuse, and no longer cuts a discharge that keeps an importing phase under it. It counts its own share of each phase, so it holds a steady relief instead of switching between full relief and none on every dispatch, also when its own power reading lags the meter. When one phase imports past the line and another exports past it, it takes the move that leaves the worse phase least over instead of holding its last command. When the meter does not show its moves, because the meter repeats one reading or the battery sits on a phase other than the one over the line, it stops adding relief once it has moved one ampere per phase, instead of running out to its discharge limit. A battery on another phase then goes back to its power from before that relief, so it does not hold its own phase past the line. A load that cancels its move on a live meter does not stop it, nor do phase currents that a whole-ampere meter rounds to the same value while its total moves. It relieves to the fuse less `safety_margin_a`, the same line the car uses.
- ed66473: Keep home battery charging out of the room a slow charger's raise still needs. When a charger's driver declares its response time, as Easee Cloud declares 180 s, the battery now counts a car's offer as not yet in the meter for that time, as the car's fuse limit already did, instead of 20 s. A charger that takes two minutes to start no longer pushes a 25 A phase to 32.6 A. A charger that declares no response time keeps the 20 s, so the battery and a car on a local charger still charge together within a minute of the car's start.
- c51f64b: Watch the control loop from outside. When no control tick has finished for 10 seconds (or three intervals, if longer), Core sends every driver its default mode, so a battery leaves a forced setpoint. After 60 seconds Core exits and the service restarts it. An update now becomes current only after its first control tick, and a crash in dispatch math no longer keeps the control lock held.
- 10de589: Keep the control loop free of database reads. The PV curtailment check now
  skips device lookups when nothing is curtailed, and device lookups read the
  in-memory device list, so a busy state database can no longer stall a tick.
- 60303cc: Keep the control loop on time while the forecast saves its device identity. The save no longer holds the lock the control loop reads, so a busy database can no longer delay control by up to 10 seconds. After a failed save, wait 30 seconds before trying again instead of retrying every second.
- 1cb59ba: The car now charges up to the fuse rating less `fuse.safety_margin_a`, not a fixed 1 A below it. A charging car rises one step once that step fits under the line, instead of needing two steps of room and keeping one free; an idle car starts with all the room it has. Home battery charge beside a car uses the same line, with no 1 A floor. On a three-phase site with a 0.5 A margin, a car near the fuse gets 0.5 A to 1.5 A more on each phase. Cuts above the line still wait for the fuse's heat budget, and the hour's import limit keeps its own margins. A car never rises or starts into battery discharge that the fuse guard added. When a battery goes offline, its share of that discharge counts for 20 s, the time Core gives the battery's default mode to reach the meter, and then stops holding the car back, whether or not another battery is online.
- 61a0804: A device command that succeeds after the control tick stops waiting now counts as a success. Before, a driver that took longer than half the control interval to answer (1 s by default) was put back in its own default mode after every accepted command, so a slow battery or cloud charger switched between forced and autonomous mode on every tick. A started command now gets at least 5 s to finish; it still falls back to the default mode if it fails, runs out of that time or is cancelled.
- 573d24f: Stop a driver whose start-up runs past 30 seconds, so it can no longer block boot or a settings save. A saved fuse, export limit or battery power limit now reaches control before any driver restarts.
- 47b54d4: Retry a driver that fails to start, for example a USB P1 meter that is not
  ready at boot. FTW tries again after 10 s and doubles the wait up to 5 min
  until the driver starts, leaves the config or is removed. Before, the site
  stayed without control until a restart or a settings save.
- c352465: Bundle sungrow 1.6.1. After the inverter drops off the network and comes back, the driver writes the release instead of reporting it held. A forced charge or discharge left over from before the outage now usually ends within about a minute of the return. Before, it ran for three to eight minutes, or did not end. The driver also keeps reading the battery's direction and PV, instead of dropping them for the session.
- 1cb59ba: When the home battery cuts its charge or discharge to protect the fuse, it now cuts only by the overage, so the grid settles on the limit instead of below it. It used to cut half of `safety_margin_a` more on top. Sites without a safety margin see no change.
- 7f10c78: Let a battery back into control as soon as it reads again after an outage.
  A device that refused commands because it was unreachable, even for less
  than a minute, no longer stays out of dispatch for 5 min. On its first good
  reading FTW sends its default mode again and takes it back into dispatch,
  so FTW's next command reaches it at once. If FTW has no new command for it,
  the device keeps whatever it last ran until the default takes hold. On a
  Sungrow the resent default does nothing yet, so an old forced command can
  still run until FTW sends a new one; that needs a driver fix. A device that
  reads fine and keeps refusing still waits 5 min between tries.
- 77b15c2: Send a driver's autonomous default on the device's first good poll after an
  outage, when a default failed while the device was away. Before, the retry
  waited for its backoff timer (up to 30 s), so the device could keep running
  FTW's last forced battery command after it came back. FTW retries once per
  return, not on every poll.
- e948e36: Treat a site meter that repeats one reading as stale. When FTW moves its own batteries and chargers by more than 500 W in sum, the devices' own readings follow, and the meter's total and phase values still stay the same for 30 s and 3 polls after that, FTW stops dispatch, returns devices to their own control and raises no EV, as for a silent meter. From the first such repeat, battery dispatch treats the reading as held, as it does for a reading with an old timestamp: it holds the battery instead of acting on the same error again. This also holds for a meter frozen since FTW started and for a car plugged in during the freeze. A quiet site is never marked stale, nor is a meter that sends a new reading only every 10 s and loses one, nor are moves that cancel out at the meter, and the first changed reading reopens dispatch. Before, such a meter counted as fresh because each poll brought a new timestamp, and in a rig run the battery swung from +5 kW to -5 kW on 40 s of repeated data. An EV order counts only once the charger reports the car drawing it, so at a site with no battery a frozen meter is found 30 s after that, not sooner.
- cf6a07d: Start Charge now on one phase once there is room for 6 A on that phase. An idle charger set to `1p` or `auto` on a three-phase site waited for room for the three-phase minimum (4,140 W) on a single phase, so it never started on a 16 A fuse and rarely on 25 A. It now waits for room for its own least order, 1,380 W.
- 8a7138d: A battery at or under its minimum level no longer discharges. Before, a battery at exactly 5.0 % (or exactly at `soc_min`) still counted as above the floor. Planner modes now keep `soc_min` with a fresh plan too, not only when the plan is missing. A discharge already running stops at the floor even when the grid sits inside the deadband; before, the battery kept its last setpoint and drained on. Plain `self_consumption` and manual holds still use Core's 5 % floor.
- 22d0bd3: After a restart, one high site reading no longer holds an idle car back for close to a minute. The fuse heat model used to start at the first reading's current, as if that overload had lasted. In seed 207539 one reading of 27.94 A on a 20 A fuse delayed the car's start by about 43 s. The model now starts at the first reading's current, at most the working limit. A sustained overload after a restart is still cut on the next reading, and readings above 1.2 × the fuse rating are still cut at once.
- 7a60827: An OCPP charger that a loadpoint names now starts at 0 A when it boots and reports no car. Until now it ran at its own default, usually its full rating, until FTW's first order landed, so a car plugged in during that gap could draw 16 A per phase on a fuse FTW had not yet shared out. FTW waits until the connector statuses after the boot have been quiet for one second, and any socket that reports a car, or meter values that name a transaction or show power, cancels the limit, so a charger that reconnects to a restarted Core with a car charging on any socket is not paused. FTW's first order replaces the 0 A limit. A charger that refuses it is logged and not asked again until its next boot. A charger listed only under `ocpp.chargers`, which FTW meters but never orders, is left alone.
- 1cb59ba: `fuse.safety_margin_a` now defaults to 0. On a site with no saved margin, FTW works to the fuse rating: the car, the home battery's charge and fuse relief, and the fuse's total import and export ceilings each move up 0.5 A per phase, to the rating. A margin is opt-in, for an inverter whose own phase limiter trips at the rating. FTW keeps any margin you have saved. If yours is exactly 0.5 A, FTW's old default, the log says so once at startup; set 0 to drop it.
- 09ebd42: Charge now works on a solar-only charger when a second solar-only charger is plugged in. Before, the idle charger kept the fuse share and Charge now sent 0 A with the reason fuse_limit.
- c0d1447: Charge now no longer ends on a single "not connected" reading. The cable must read out for 30 seconds, the same grace the car sessions use, before Charge now or Pause is cleared. A different session or charger within that time still ends it.
- c33e87d: Keep a one-off charging goal and its ready-by time when the car plugs in. A vehicle profile's `target_soc` now applies to a session only when the car has no goal of its own.
- 1fd653e: Stop a heavy load on one phase from marking a three-phase car as one-phase. FTW now marks a one-phase car only when its own order rises and one phase follows. A three-phase car no longer gets triple its planned order or swings between 6 A and 16 A. After a restart, a one-phase car is marked again at its next order rise.
- 930a102: A saved car goal no longer starts the car at full power when no plan is in force, such as just after a restart or after one failed replan. Without a plan the car now waits at 0 W until its latest start: the time the rest of its goal, and of every other car goal due by the same time, takes at full power, plus one hour. A loadpoint whose minimum charge power is 0 W now also gets this reserve.
- 0d54327: Keep OCPP charger commands flowing when a charger's boot or session message triggers slow work, such as a device registry write. That work now runs after the charger's lock is released, and a charging limit command always returns by its deadline, so one stalled write can no longer block fuse cuts to every charger and then the control loop. Each charger also holds at most one unanswered charging limit, so a stall no longer leaves a backlog of old limits to replay ahead of the current one.
- fd928c6: Start Core when history.db is damaged, empty or missing, including on sites that converted beta history. Core moves the old file aside as `history.db.corrupt-<ms>`, starts an empty history and shows the loss in the storage banner and on `/api/health`. Before, Core exited and restarted every 5 seconds, so no driver ran.
- 2be6210: Start again after state.db is damaged. When settings cannot be read because state.db is corrupt, FTW restores it from its last snapshot before it reads settings, instead of exiting on every start. When a restore brings back older settings, FTW runs them and reports the step back on /api/health instead of exiting.
- 3448637: Start FTW when one old history file cannot be read. FTW renames the file with an `.unreadable` suffix and keeps it, imports the other days, keeps that day's older copy for history views, and lists the file under `unreadable_cold_files` in the history health report.
- d35748e: Start the previous release once when the current release on disk is damaged and both read the same data. Before, Core failed every start until someone edited the install by hand. This lives in `ftw-launcher`, which `ftw update` does not replace: refresh it with the installer from this release, as described under "Launcher and command updates" in docs/native-beta.md.
- 8c66c4a: A control interval or watchdog timeout of 0 in Settings now means "use the default" (2 s and 60 s). Before, a save with an empty or zero control interval made the next start crash in a loop. Boxes that already stored a 0 start again with the default.
- 4e22b10: Save the update channel on the first boot that finds none. A box installed from a beta tag now stays on beta after it installs the stable that beta becomes, instead of moving to stable because its version string changed.
- 676085a: A box on the beta channel now updates to the highest release, even when a stable is promoted after newer betas have shipped. Before, it took whichever release GitHub listed first, so a late stable hid the newest beta until the next beta shipped.
- 168b78c: A Modbus device that comes back after an outage is reached within 10 s. Core used to wait up to 60 s between reconnect attempts, so an inverter could hold its last forced battery mode for a minute after it returned.
- f427f21: An OCPP 1.6 charger that keeps charging while Core restarts now has its session energy counted again. Before, Core forgot the running transaction, so session energy stayed at 0 until the car was unplugged, and a stop then reported the charger's lifetime meter total as the session. Core now takes up the transaction from the first meter value the charger sends for it and counts energy from that reading. Energy from before the restart is still lost. Transaction ids now start from the clock, so a restart no longer hands out an id that a charger may still hold. A stop that names another transaction than the running one no longer ends the running one, and a NaN or Inf meter reading is now ignored.
- 1cb59ba: The car comes before home battery charging, also when the battery does not cover the car. The battery now charges only from the solar surplus the car leaves. Before, with battery cover off, FTW took the car out of the meter reading, so the battery charged from solar the car was using while the site imported up to 10 kW. Battery cover off still means the battery never discharges into the car. A planned grid purchase keeps its charge. In manual peak shaving, a battery charge that was running when the car started now comes off while the site imports, instead of holding under the peak limit.
- 1cb59ba: The car's fuse cut now acts on what the site meter shows. A cut the meter already shows no longer counts as still on its way, so when the house adds load after it, FTW cuts again once the fuse's heat budget is spent instead of waiting up to three minutes. A house load that moves on one phase alone is not taken for the car's cut landing, so it no longer stacks a second cut on a slow charger. A raise that is on its way but no longer fits now comes off before it lands, when it would take a phase above 1.2 times the fuse rating, or over the line on a phase whose heat budget is spent. For a car the site meter has shown on three phases, this also holds when the house steps up on one phase alone. Until then, a rise on any phase counts as the raise landing, so a car on one phase is not cut while every phase is under the line.
- 1cb59ba: A battery charge rise now fits each phase before FTW sends it. The room is the fuse's working limit less the phase's reading and less FTW's own rises the meter does not show yet: the car's raises and the battery's earlier orders. The car's raise comes first. A battery order stays counted until the meter has had time to show the battery's own reading of it, so a battery that ramps slowly does not get a second rise on top. On a meter that reports phase currents without phase power, a phase counts as export only when the other phases cannot carry the exported total alone; any other phase counts as import. Near the line this keeps the battery from charging into a phase the meter shows full, and from stacking a rise on one the meter has not shown yet, which pushed a phase over the fuse and made the charge rise and fall around the limit. Holding a charge is never a rise, so this check never cuts a charge. A frozen meter is not covered here.
- 1cb59ba: After a restart, the home battery no longer stays in discharge for a car the meter already shows charging. Until the charger's first order of the new run can have landed, the battery counts the car's measured draw as part of the meter reading, never above FTW's latest order to the car and never above the consumption the site meter shows. FTW does not know the charger's offer in force then: one from before the restart, under an older max_charge_w, or the charger's own default. So the battery still keeps room for the car to rise from its draw to the larger of the charger's max_charge_w and the site fuse's rating. On a site whose fuse allows more than the car's draw plus FTW's latest order, that leaves no credit; a charger with no max_charge_w gets none either. The draw counts only when the sample reached FTW at least 1 s, and at most one control interval more, before the site reading did, and the charger's last poll succeeded. FTW judges a sample by when it arrived, not by the charger's own stamp, so a charger clock running behind FTW's, as OCPP chargers stamp their own samples, does not matter. A sample already there when FTW started does not count. The lowest sample since then counts, so a rise the meter does not show yet never does. A charger that samples every 30 s or more rarely gets the credit. Before, the 0 A orders FTW sent while the meter was still starting counted as the car's draw, so a lower order looked like a rise and the battery kept discharging toward its floor.
- 6ab2f94: Add `price.base_url`, for tests and development only. It points the elprisetjustnu price source at another server and turns off the Nord Pool fallback. The site rig uses it to pin prices. Real sites leave it unset and see no change.

## 0.157.2

### Patch Changes

- e293e2a: Give the car priority over home battery charging at the main fuse. Reduce battery charging before cutting an existing car offer, with a fixed response timeout and the rated fuse limit still enforced. Restart the car when its minimum fits the measured room, and let it reach its requested power while the battery uses the space left over.

## 0.157.1

### Patch Changes

- 34f425e: End manual battery Charge when FTW restarts. Return to automatic planning
  with the saved battery export permission, or Idle when the planner is disabled.
  Ignore old retained MQTT Charge commands so reconnecting cannot resume the
  override. A new Charge command still works.
- 34f425e: Stop battery charging at the configured maximum charge level in every EMS mode,
  including manual holds and self-tuning. Use each battery's soc_max, or the
  planner's limit when the battery has none. Charging resumes one percentage
  point below that limit; discharge remains available.

## 0.157.0

### Minor Changes

- c56fccf: Connecting an assistant no longer needs a terminal. When the box has no house password, Settings → Access asks you to choose one right above the assistant's code, and choosing it signs that browser in. Any browser that reaches the box may set the first one, also through a Docker port or on the box itself. A new box asks for it on the setup wizard's last step. Any password will do: a short one gets a warning, not a refusal. The Home Assistant app still needs none.

  The password, not the address, now proves the owner: a browser on the box itself can let an assistant in once it is signed in. Settings → System calls it the house password and explains it without developer words. If you forget it, or someone else set it first, run `ftw password reset` on the box (`docker compose exec ftw /app/ftw password reset` on Docker), then choose a new one on the box's page. On a native box whose `ftw` command predates this release, run `/opt/ftw/releases/<release>/ftw password reset` instead.

### Patch Changes

- e39e7b8: The app's history for solar, grid and battery now shows the measured power, the same as the box's own charts. Before, it came from the energy counters, which on a Sungrow move in 0.1 kWh steps, so each five minutes read 0 or 1.2 kW while the sun gave 0.4 kW. Home use is unchanged. Five minutes in which a flow went unmeasured for more than half the time is now a gap for that flow, not a lower value.
- e5edf34: Update the bundled Energyplan planner to 0.6.0. With an hourly import limit set, Energyplan keeps every clock hour under it, lets the battery cover the house so the car fits, and shows a car goal it cannot reach as short instead of promising it. Plans without a limit are unchanged. Core still validates every plan.
- 792ef29: A car whose own charger takes less than the charger's three-phase levels now charges toward its goal when no plan is available. On a step table with both one-phase and three-phase levels, the reserve FTW falls back to without a plan gave such a car a one-phase level, which no three-phase order has, and the charger was ordered 0 W. An example is a 3.7 kW plug-in hybrid on a charger whose table runs 1.4-3.7 kW on one phase and 4.1-11 kW on three. The reserve now holds to the same limits as the plan: such a car is ordered the lowest three-phase level, and once FTW sees it draw on one phase, three times the level it takes.
- 286ac14: The box's dashboard now uses the phone app's colours. The grid is one pink colour both ways, and the sign and the word say whether you buy or sell. The battery is cyan when it stores power and orange when it gives power, and the car is violet. Green now only means live or confirmed, and red only means refused, failed or blocked. Prices are shades of ink, not red and green.
- b0ce810: The plan now keeps each clock hour under the hourly import limit. The planner used to see only the fuse. With a 4.5 kW limit it could plan the car at 4.8 kW for four hours, import 5.5 kWh in an hour and show a charging goal as met that FTW could not deliver. Each plan now gets every clock hour in the box's local time and what the hour in progress has used, and FTW rejects a plan that imports more in an hour than it may. A planned hour keeps a little under the limit, because the car charges in whole amps and FTW raises it only with a step to spare; the plan then promises about what the car gets. When the limit puts a goal out of reach, the plan says how much is missing. The home battery covers the house so the car gets more of the hour. If the Energyplan worker's plan breaks an hour, FTW uses its own plan. Where FTW cannot plan the site itself, it keeps the worker's plan, says the plan may break the limit, and still holds each hour to it live. A new limit replans at once.

## 0.156.0

### Minor Changes

- 5cf4a80: Statistics are one answer on the box, for two anonymous daily reports. With FTW Cloud they are part of Cloud. Without Cloud they are on until you turn them off under Settings → FTW app → Anonymous statistics, which shows both messages; nobody is asked any more. A No, a fleet report switched off, or Cloud turned off on an earlier release stays off.

  Beside the fleet report, the box can now send one energy report a day: the date and that UTC day's solar generation, grid import and export, battery charge and discharge and vehicle charge, in whole kWh, never in the same message as the fleet report and at its own time. It skips any day with a gap in the energy record and any site a partner controls. Once a release names an Oblivious HTTP relay, both reports go through it, so FTW Cloud never sees the box's address. This release names none yet: the energy report is not sent, a box that said yes sends the fleet report straight to FTW Cloud as before, and a box that shares only by default sends nothing until a relay is named.

- 2d7c8eb: The anonymous daily fleet report also says, coarsely, how the box ran: how slow its slowest plan of the last day was, how many plans fell back, how often its drivers failed to read, and whether its newest update of the last week failed. Each is a bucket of a few words, under the same switch as the rest of the report. Settings shows them in the message preview.
- d68dedc: An Apple Watch can charge the car without its iPhone near. Its commands reach the box through FTW Cloud as short encrypted exchanges the box answers itself, and an owner's phone adds the watch by its key, with a passkey step-up. The box lists `cmd.exchange` while FTW Cloud carries them.

### Patch Changes

- e0c0e88: A backup stopped by its time limit or by a cancel while it copies a table now reports the deadline or the cancel. Before, the reason could end in "sql: statement is closed" instead.
- e5c7483: A battery that has been relieving the fuse no longer lets go all at once when that would put a phase back over the limit. When a kettle came on while the car charged, the battery discharged to keep the busy phase under the fuse. As soon as the meter showed room, it stopped discharging in one step, and the phase went just over the limit again. Now the battery keeps the part of its discharge that the phase cannot take, counting the car's and its own changes that the meter may not show yet, and lets the rest go as the room shows.
- 14668f1: The bundled Easee Cloud driver (1.4.0) reads Easee's live stream instead of asking the cloud every 5 seconds: charger state, plug-in and power arrive within about 2 seconds, and the cloud is asked once a minute only to confirm. If the stream drops, the driver falls back to asking every 5 seconds as before. The bundled myUplink driver (1.2.4) retries a slow read after 2 seconds instead of 30, so one slow answer from myUplink no longer marks the heat pump offline, and a renewed sign-in is kept even when the database is busy.
- dae4f41: An Easee Cloud charger now starts a 6 A charge at once. Easee's firmware waits about five minutes before it starts a car at 6 A. The bundled `easee_cloud` driver (1.3.8) offers 7 A per phase for that start, and only when the per-phase cap that FTW sends with each order (`cap_amps_per_phase`) allows 7 A. It steps down to 6 A as soon as the charger reports charging, or after 90 s. A charger on a phase without room for 7 A starts at 6 A as before. `start_boost: false` in the driver config turns the 7 A start off.
- c1befee: Charge now keeps charging when a charger's connection drops and the same charger comes back without an unplug, for example after a Wi-Fi drop. Before, FTW paused it until someone pressed Start again. Another charger or session on the same loadpoint still pauses it and asks for Start.
- bac597f: With FTW Cloud on and history in the owner's grant, the box sends FTW Cloud its last 48 hours of 5-minute history, so the iPhone app can draw a node's history while the box is offline. Each closed 12-hour tile is the same bytes the app gets from the box directly. The box adds each 5-minute bucket 30 seconds after it ends, and sends the tiles FTW Cloud lacks when it reconnects. It sends no history without NTP time, and none past the daily byte budget. The extra traffic is about 100 KB a day.
- 21e3d16: FTW Cloud's protocol gains `x`, which carries a watch's exchange with its box through a one-shot request, so a watch can charge the car without its iPhone near.
- 7b99353: Batteries now take the whole charge FTW asks for when another battery is down. On a site with inverter groups, the PV of an inverter whose battery is offline, faulted or cannot charge was still counted as charge for that battery, and that part of the target went to no battery. With 3.3 kW of PV on the down battery's inverter and a 9.6 kW charge target, the other two batteries got 6.3 kW in total; when the target was smaller than that PV, they got nothing and the surplus went to the grid. That PV now counts as power on the AC bus, so the other batteries share the whole target by capacity, within their limits.
- 41f3908: A cloud driver can name the WebSocket hosts it streams from in its `DRIVER` table as `ws_hosts`, the way it names `http_hosts`. When the driver's config already grants HTTP, FTW grants the WebSocket for those hosts, so a saved driver needs no `capabilities.websocket` entry; hosts the config lists are kept. A driver without HTTP gets no network access this way.

  Opening a WebSocket now gives up after 5 s instead of 15 s, ends at once when the driver call is cancelled (a stand-down or a stop), and names the HTTP status when the server refuses the upgrade. The driver's poll and its commands wait for that dial.

- 0c8eaef: A driver's rotated sign-in token, a settings save and a vehicle wake reservation no longer fail at once with "database is locked (SQLITE_BUSY)" while another part of FTW writes to the database. They now wait up to five seconds for it, as other writes already did. A MyUplink token lost this way could stop the driver signing in after the next restart.
- 3aad0d8: The Charge now slider in the EV charger dialog now stops at the most FTW can order. It took its top from the charger's maximum, so a 32 A one-phase charger whose levels stop at 3.7 kW read 6–32 A, "32 A · 7.4 kW" and "FTW received 32 A" while FTW charged at 16 A. When a charger has a list of levels, the top is now the highest level at or below its maximum: 16 A · 3.7 kW for that charger.
- 0cb9bf2: Each charging order now tells the charger's driver how much current per phase FTW allows that charger right now, in a new `cap_amps_per_phase` field. It is the charger's share of the room below the fuse and the import limit, after the split between chargers, within the order's `max_amps_per_phase` and the charger's maximum. Until now a driver saw only the fuse rating. The Easee Cloud driver needs this to start a 6 A charge at 7 A only when 7 A fits, so a car on a tight phase is not stopped and restarted. The field adds no new limit, and FTW sends the same orders as before.
- 8b05d54: A car whose own charger takes less than the charger's minimum now charges toward its goal when no plan is available. Without a plan, FTW falls back to a reserve that runs the goal on its own. On a charger without a step table, that reserve gave such a car 0 W, for example a 3.7 kW plug-in hybrid on an 11 or 22 kW charger whose minimum is 4.1 kW. The reserve now orders the charger's minimum, as a plan does, and the car takes what it can.
- 69700f4: A car the plan runs at a fixed step for a quarter no longer stops a few seconds early. On mains above 230 V the car draws a little more than its step, so it used up the quarter's energy early. The stop then reached the charger in the next quarter, and on a busy phase the start test kept the car off for over a minute. A car now runs for the plan's charging time in the quarter, or until the energy is used up if that comes later. Core no longer sends a pause shorter than 20 seconds at the end of a quarter.
- dc98087: A stopped car starts again once the meter has shown room on every phase for the usual restart wait. The start used to add its new current to the fuse heat left by the car's own earlier charging, and after a stop on a busy phase it waited over a minute and then started low. Now it reads each phase as it is, plus the car's new current. The heat holds a start back only while it is itself over the working limit, after a real overload.
- 0216fb6: A car can now start and rise while the house exports. Fuse protection read each phase's current as a magnitude, so 20 A of solar export counted as 20 A of import and the car never started. A phase now takes its direction from the same phase's power in the meter reading, and new load on an exporting phase has more room, not less. When a meter reports no phase power, its current still counts as import.
- 11f83b2: FTW no longer makes a new plan each time the main fuse holds the battery or an EV back. That replan could not end the overage, which the live control already holds, and on a charging night it ran several times an hour, each labelled "manual" on the Plan page, in the plan history and in the support report, on a box nobody touched. The plan made at startup now carries the reason `startup`, and "manual" means only the Replan button.
- 3606fd1: When the import of older history or of plain archive files is stopped or runs out of time, other history writes now wait until SQLite has rolled it back. Before, the next write could start too early and then wait or fail as busy. No data was lost either way.
- 8e33174: An idle car now starts under the hourly import limit when the hour has room for it. The limit is an hourly average, but FTW let an idle car start only if the house and the car's lowest charging power fit under the limit at that moment. With a 4.5 kW limit, about 1 kW of house load and a car that needs 4.1 kW, the car stayed at 0 W all hour although the hour had over 3 kWh to spare. When the house and the car together need more than the limit, the car now starts once the hour has saved enough room, charges to the end of the hour and stops when the next hour begins, so each hour still averages under the limit. On such a site the charger starts and stops about once an hour. In the last 15 minutes of an hour FTW starts a car only if it fits under the limit itself, so it does not start a car only to stop it minutes later.
- b3af718: When all batteries have the same power per kWh, they share the plan's total again. In a planner mode FTW followed each battery's own share of the plan. The planner pays the same for a kWh on either battery, so it often put a whole slot on one and the next on the other: one battery worked while the other stood at 0 W, their charge levels drifted apart, and on a large load only one battery's planned rate was used and the rest came from the grid. FTW now splits the live battery target across such batteries by the energy each can still give or take. The fuller battery discharges faster and the emptier one charges faster, so their charge levels draw closer while they work. Both cover a large load within their power limits: a battery at its limit stays there and the others take the rest. A battery that reports it cannot charge or discharge hands its share to the others. In an idle slot, or when FTW does not know a battery's charge level, the split is by capacity as before. Batteries whose charge or discharge limit per kWh differs by more than 5 %, such as one on a smaller hybrid inverter, still follow their own planned energy, and so does every battery in a fleet where any one differs. There is no new setting.
- 5e6dde0: If Core cannot open its OCPP port, because another program holds it or the TLS certificate and key do not load, the OCPP server now fails to start with that error instead of saying it started. If only the OCPP 2.0.1 port is taken, the 1.6 server still starts for the chargers that use it. The error appears in the log and in the help report, and each charger the site names shows it as its last error until it connects, so a charger that never connects has a reason beside it.
- 3d0b4a4: Stopping the OCPP server now also closes a charger connection that was still opening. Before, that connection could stay open on the stopped server. Core stops the server only when it shuts down, so chargers on a running box are not affected.
- f80bca7: A plan sent to the app no longer mixes a new plan with the one before it. A replan that finished while the box read the plan could send the new plan's charging windows under the old plan's number, or the old slots under the new number.
- 722827f: A replan now moves the plan number the app sees at most once, even with two phones or a phone and a watch connected. Before, two sessions reading the plan at the same moment could move it more than once for one replan.
- b5bd2b4: With phase mode auto, solar-only charging now runs on three phases when the spare solar is above the three-phase minimum, 6 A on each phase (4,140 W at 230 V). Before, a plan that showed little or no solar could keep the car on one phase all day, even with 9 kW spare. The spare solar measured now counts as part of the forecast, and a one-phase choice for the day gives way once the spare solar is above the minimum again. Each change between one and three phases still holds for at least 30 minutes, and a single high reading does not switch to three phases. A step of 16 A on one phase (3,680 W) no longer counts as a three-phase step, so 3.7 to 4.1 kW of spare solar stays on one phase.
- af9c029: Surplus charging now holds a steady level when the charger reports its draw late, as Easee Cloud does. A raise on its way already uses the room it was sent for, so Core waits for a reading to show it before raising again. A charger told to stop no longer counts its old draw as spare solar. Before, the car stepped up past the surplus, landed in import and paused about every minute and a half.
- 2ec5a1d: Solar charging works on a charger with no step table, as the settings page saves a new one. Surplus snapped every order to the table's only entry, 0 W, so the car never charged from solar. With no table the charger now gets the surplus between its minimum and maximum, and still pauses below the minimum.

## 0.155.1

### Patch Changes

- 8ac2750: Charge now works on a one-phase charger again when the app asks for three phases. On a charger whose levels stop below 6 A on three phases, such as a 32 A one-phase charger with the levels 1.4, 2.3 and 3.7 kW, the app sent Charge now as three-phase, because FTW reported three phases for an auto charger. A three-phase order there has no level, so the car got 0 W. FTW now runs it on one phase unless the charger is set to 3p, and reports one phase for such a charger, so the app sends what it can run.
- 5ae590a: A charger that keeps charging after FTW tells it to stop or slow down now shows as Not following, not Limited. In 0.155.0 an Easee Cloud charger that went on drawing 3.1 kW after FTW cut it to 0 W for the main fuse showed "Limited by the main fuse" for as long as it drew. A limit explains why FTW ordered less; it does not explain a charger that takes more. FTW now warns once the charger has drawn more than its order for four minutes, and raises an alarm ten minutes later. A car that takes less than a limited order is judged as it is under a plan order. Sending the same order on every tick no longer pushes the earlier order out of the two-minute response window, so a slow cloud charger is not judged on an order it could not yet have applied.
- 62ed7ea: Charging is no longer cut twice when a cloud charger is slow to apply a cut. Easee Cloud takes 30–120 s to apply a new current, but FTW cut again after 20 s, before the first cut could show on the site meter, so a kettle on top could take the car from 10,400 W to 0 W. FTW now lets a cut it has sent cover the overage until the charger can have applied it: the time the driver declares, or 3 minutes. Only what a new load adds is cut. A raise still on its way now counts in a cut, so the phase is not left over the limit when the raise lands. Once a phase's averaged current passes 1.25 times the fuse rating, which a gG fuse carries for an hour, FTW cuts at once whatever is on its way.
- bbeac31: Charging starts again promptly after a pause. In 0.155.0, an Easee Cloud charger that was paused and then asked to start waited up to three minutes, shown as limited by the main fuse, while the phases had plenty of room: FTW still counted the higher current it had ordered before the pause as on its way. A pause now ends that reservation, because the charger follows its latest order and the site meter shows its draw until the pause lands. In the reported case the restart now comes after 12 s instead of 2 min 47 s.
- 5b697a5: A one-phase charger now starts while FTW raises the battery. Since 0.147.2 a car on a one-phase charger, or on a charger set to 1p, could sit at 0 W shown as limited by the main fuse with every phase far below its limit: FTW took the battery's whole new order, which the site meter could not show yet, off the room on the car's one phase, so a three-phase battery counted three times there. In the reported case Charge now waited 42 s; on a busy 16 A site with the battery stepping up every half minute the car did not start for 9 minutes. The battery's order now counts as a three-phase battery puts it, the same current on each phase. A three-phase charger's limit does not change.
- b0cb7d4: A car that charges on one phase of a three-phase charger is planned again once FTW sees it. FTW plans such a car at a third of each three-phase order, but it gave the planner the charger's three-phase minimum, 4.1 kW, with those one-phase levels. The planner dropped every level below that minimum and planned no charging, so the car stopped about five minutes into the session and missed its goal. The planner now gets the charger's three-phase levels divided by three, for example 1.4–3.7 kW. Each level is a third of an order the charger accepts, so the car draws what the plan counts.
- 2e84710: A one-phase car, as many plug-in hybrids are, now gets what it can take from a three-phase charger. Such a car draws the order's current per phase on one phase only, so a 4.8 kW three-phase order gave it 1.6 kW while the plan counted 4.8 kW, and the charger panel said it was not following. FTW now sees it on the site meter: when its order rises, one phase rises by about the order's current and the other two stay put, while the charger's own reading shows the car drawing that much. For the rest of that charging session the plan counts the car's one-phase levels, up to the charger's current per phase (3.7 kW at 16 A), the charger stays on three phases, and the order names the current the car should take. The charger panel says "Charging on one phase, at most 3.7 kW" instead of "Not following". A house load, a three-phase car or a two-phase car is never taken for a one-phase car, and the next car starts unknown. The fuse limit is unchanged: it counts a three-phase order's current on every phase.
- 04dbdd2: Planned charging and Charge now run on three phases. In 0.155.0 a loadpoint set to auto could charge a three-phase car on one phase all night: with an Easee step table that also lists one-phase levels, the planner spread the charge at 3.1–3.5 kW, which only one phase can deliver, and FTW switched the charger to one phase to follow it. On a 3×20 A site the car got about 3.3 kW instead of about 10 kW. One phase never helps the fuse: it puts all the current on one phase, caps the car near 3.7 kW, and an Easee has to pause to switch back. Auto, and an unset phase mode, now mean three phases on a charger that can run 6 A on each, and a planned order is raised to that minimum (4.14 kW at 230 V). Only charging from spare solar below it uses one phase, with the same hold against flapping as before, also when that solar-only loadpoint has a goal. The planner gets only steps the charger can run on three phases. A charger whose step table, or maximum, stays below 6 A on three phases is a one-phase charger and keeps its one-phase steps and orders; so does a loadpoint set to 1p. A one-phase charger above 16 A with a longer table still needs phase mode 1p.
- 04dbdd2: FTW no longer cuts a charging car when every phase has room. In 0.155.0 a car charging on one phase under auto was cut from 3.5 kW to 1.6 kW and then to 0 W, again and again, while the busiest phase read about 16 A on a 20 A fuse: dividing the fuse room between cars read the order as three-phase, gave the car's own current no credit, and cut it to what was left on that phase. Keeping a car's current order on the same phases is now never a cut there; only a measured overage on the site meter cuts. An order that moves the same watts onto other phases is still held to the room on those phases.

## 0.155.0

### Minor Changes

- 767b144: Add a Home Assistant ingress mode. The HA app can use the owner's HA login for setup and settings, including installs with a saved FTW password. The ingress listener accepts Supervisor requests and local health checks; other clients cannot open the UI. Ordinary native installs keep their existing access rules.

### Patch Changes

- 8d5c6bf: Charge now keeps charging after an update or restart. Before, a restart turned it into a pause until someone pressed Start again. It still ends on Stop, when the car is unplugged or full, and a different car on the charger does not inherit it.
- c14d31d: A charger is never asked for more current per phase than it supports. When FTW moves a charger that can run three phases onto one phase, the order now stops at that charger's own current per phase instead of the site fuse. Before, a 16 A charger on a 25 A fuse could be offered 18–25 A on one phase while charging from surplus or on Charge now.
- 6aa082f: EV charging no longer pushes a phase past the fuse when a charger is slow to apply a new current, when a charge moves between three phases and one, or when one car is raised while another is cut. Each raise now counts as current on the phases its command names until the charger can have applied it: the time its driver declares, or 3 minutes when it declares none. A car takes only room that no other charger's raise holds. After a rise, a charger that declares no response time may wait up to 3 minutes before it climbs further.
- fc621be: Charging no longer stalls or switches off when the phase mode is empty or auto, when a battery-level PV unlock is saved but not active, or on a one-phase site. The site-meter limit is now the only fuse guard for chargers: it measures room on the phases each charger is told to use, and a three-phase offer is never below 6 A per phase.
- a2330c0: Home use is marked "≈" as soon as a device stops answering. Before, Core kept the device's last power for up to 90 s and still called Home use measured, so the page could show a wrong value and "% self-powered now" while every watt came from the grid. The last value is still shown until the age limit, but as an estimate that names the device. A device the watchdog has taken offline now stays offline until it delivers data again. Each failed read used to bring it back for a moment, so Home use flipped every few seconds and the watchdog reported the device lost again each time.
- b5702e7: When the hourly import limit holds a car back, FTW now says so instead of blaming the main fuse. The charger's reason is `import_limit` ("Limited by the hourly import limit") whenever this hour's import budget leaves less room than the fuse, and a battery boost stopped by that budget says "Hourly import limit stopped boost". `fuse_limit` now means the main fuse alone, and the web page says "Limited by the main fuse".
- 98e5c79: Home use is no longer marked estimated because an OCPP charger has no car. When the charger reports Available, no car is connected and no current flows, so its power counts as a measured 0 W in live Home use and in history. Each heartbeat or other message from the charger keeps that reading current, and it ends as soon as a car arrives. Unavailable and Faulted still leave the charger's power unknown. The Available a charger sends for itself (connector 0) at boot or reconnect no longer reads as an unplugged car. Core now asks OCPP chargers for a heartbeat every 30 s instead of every 60 s, so one late heartbeat no longer marks an idle charger offline: one more small request and reply a minute per charger. A heartbeat_interval_s set in the config is kept.
- db5aec8: An idle OCPP charger no longer loses its connection about once a minute. The OCPP library closed a charger socket that had sent nothing for 60 s, the same as a 60 s heartbeat, so a charger that only sends heartbeats could be dropped as each one arrived, reconnect, and briefly show Home use as "≈". A charger socket may now stay silent for five heartbeat intervals (150 s with the default 30 s heartbeat). FTW's own watchdog still decides when a quiet charger is offline.

## 0.154.4

### Patch Changes

- 5e8e417: Stop full backup creation and verification when the HTTP client disconnects. Ctrl-C releases the backup and update locks instead of leaving work running on the box.
- df21447: A failed full backup now says why. Core writes when a backup starts, ends and fails to the journal, with the phase, table and row count it reached. A backup stopped by the two-hour limit for a live copy names that limit instead of only "context deadline exceeded". GET /api/backups keeps the reason, table and row count until the next backup starts, and `ftw backup` shows the last failure before it begins. When the raw copy does not fit in /dev/shm, Core warns that it is copying on the data disk and reports how much space earlier backups' scratch files still take there.
- 7ad6948: Core now removes what a stopped full backup left behind before it accepts a new one. A backup cut short when Core stops, for example by an update, left its raw copy in /dev/shm until the next reboot. On a Raspberry Pi that held more than a gigabyte of RAM and sent the next backup's copy to the SD card, where it ran past its two-hour limit. At start Core removes such raw copies, the stage and verification folders and any unfinished archive in the backups folder, and logs each path and its size. It leaves them when another backup is running, and it removes nothing else.
- aa8bc17: Report the longest step and step count beside each total phase time when a history write or forecast read fails. Archive failures also report connection, preparation, locks, write and commit times before cleanup. This separates one slow operation from many short operations without logging sample values or changing storage behavior.
- 18f75ac: Home use on the energy flow no longer shows "≈" when every device is read, and "% self-powered now" is back. The page marked Home use as an estimate whenever /api/status carried a second, energy-averaged value, which it always did. It now follows Core's `load_quality` alone, and /api/status no longer sends `load_estimate`.

  Home use has one value. 0.154.3 was never published as a beta; its change also ships here: Home use is the site meter minus every device that is read, shown when one device is offline (marked "≈"), and blank only when the site meter is missing or stale. The Home Assistant sensor "Load Power (energy average)" announced for 0.154.3 is removed before release; "Load Power" stays.

## 0.154.3

### Patch Changes

- 01ab443: Show Home use again when one device is offline. Live Home use is the energy balance as is: the site meter minus every device that is read, as before 0.141. A device that is offline, or a setup problem, no longer blanks it; the dashboard marks it "estimated" with "≈". A negative value is shown, since it points at production FTW cannot see. After sunset at the site's map pin an offline inverter counts as 0 W. Home use is blank only when the site meter is missing or stale. `/api/status` adds `load_quality` and `load_reason` as hints.

  Home use now has two series. The live display value is logged as the `load_display_w` metric. The energy-based Home use from closed history intervals, with its quality flags, stays what load models train on. Home Assistant gets a second sensor, "Load Power (energy average)", next to "Load Power".

## 0.154.2

### Patch Changes

- 7ca246d: Replace "Caution off" with "Plan without extra forecast margin". Explain that FTW uses its usual solar and home-use forecast and still applies battery and grid limits. Put the technical forecast warning under "Show details" in the plan view, while keeping charger limits and active safety adjustments visible.

## 0.154.1

### Patch Changes

- 4d4ce53: Keep the day's Home use when a device drops out or Core restarts. An unknown PV, battery or EV source holds its last known value, and the meter or a restart holds for up to two minutes, marked as estimated. A day's total is unknown only when more than a tenth of it is missing. Days cached under the old rule are recomputed once.
- 9bd114e: Keep a rejected held value unknown until its source reports again. A charger that finished while silent no longer comes back as a phantom charge when the house later uses more power.
- 85fa9e1: Train both load models on the closed quarter-hour household energy that daily Home use is built from. The built-in model no longer learns from one instant reading per minute, and the Energyplan forecast no longer keeps its own load collector, so forecasts learn the Home use shown in History.

  Keep cold-day counters in their stored minute units when training moves to quarter-hours, preserving learned profiles and partial-day evidence.

- f805c6d: Remove the timing note under the Overview energy flow. Home use still shows current power, and the diagram still marks missing or paused data.
- bbaf0b3: Keep load-model training strict on hybrid inverters whose PV reading is optional. While such a PV source has not reported, Home use still shows the house, but the interval does not train the forecast; after dark the PV counts as 0 W and the night trains as before.
- 266b292: Keep the day's Home use when a PV inverter goes silent at night. While the sun is below the horizon at the site's map pin, an unknown PV source counts as 0 W: past civil dusk as a measurement, so the night also trains the load models, and in twilight as a marked estimate. Without a pin, or by day, the gap stays unknown as before.

## 0.154.0

### Minor Changes

- c22aeb0: Set up a new box with an MCP assistant. Start with no equipment in measurement
  mode, resume answers from a durable draft, discover and test equipment, and
  finish MyUplink sign-in without putting tokens in chat. Review the physical
  connection and live meter before enabling control. Save optional solar and
  annual-load estimates as cold-start priors without changing measured history.

## 0.153.1

### Patch Changes

- 3739a49: Warn about missing saved charger connections in Settings and setup drafts. Include exact charger-binding evidence in technical diagnostics so assistants can verify connections without guessing from redacted names.
- f989cce: Warn when a saved charger uses a disabled driver, without changing its binding or treating missing power as zero.

## 0.153.0

### Minor Changes

- 8e604db: Add a complete configuration schema and durable setup drafts. Draft edits preserve unedited settings and credentials; validation and a confirmed commit use the current Settings revision and save path. This prepares setup through MCP; first-run pairing, MCP writes and code sharing remain separate work.

  Validation returns normalized settings as a new draft revision for review. The final save checks those exact portable settings before writing to SQLite, including credential bindings. Drafts, Settings saves and reloads preserve exact integer driver identifiers; numbers that would change are rejected with a field path.

- 30ce5ad: Owners can grant an assistant setup access as a separate choice. MCP reads the box's complete setup schema, resumes a draft, edits one field or list entry, validates and saves the exact draft the user confirms. The box retains its Settings checks, reports pending restarts and preserves a save receipt. A separate confirmed call can restart to apply the exact saved setup, with a live grant and revision check before the restart. Saving does not prove physical measurement or control.

  Every draft write and final Settings transaction rechecks the live grant and request deadline after preparation. Revoked access and ended requests leave both settings and commit receipts unchanged.

- 499d5de: Share MCP access with a single-use code. Choose rights and expiry, let the recipient connect with its own key, and cancel invitations or remove access from the box page or app.

### Patch Changes

- 7858d8d: Keep the household consumer available in energy-asset discovery and detail history after switching to source-integrated Load. Detail and site queries use the same interval balance without adding instantaneous consumer energy. Count history result limits by stored intervals, including queries with gaps and older data.
- 0806ffc: Calculate recorded household Load from source energy over the same interval in Core. Different meter and charger reporting rates no longer depend on a valid instantaneous Load sample. The app, web history and daily totals use the same source balance. Keep signed source energy through aggregation, preserve real gaps, and leave live display and control unchanged.

## 0.152.1

### Patch Changes

- e7a214d: Let LAN login and logout wait for a busy settings writer before reading session state. Log only a fixed error category if a session still cannot be saved.

## 0.152.0

### Minor Changes

- ccdc740: The box's own page shows the owner's cars. The overview has a card for each car, plugged in or not, with its level, where the level came from and how old it is ("72% · From the car · 1 h ago", or "≈" once it is an estimate), its charge limit, its goal and the charger it is on. When a charger is in use and the box cannot tell which car it is, the charger's notice asks "Which car is on garage?" with one button per car and "None of these"; a car the box named itself can be corrected the same way. Settings has a Cars tab that lists each car with its VIN, its level sources and the tags a charger knows it by, and lets the owner rename a car, set its battery size, add one and remove one.

  New routes carry the car ops for the page only: `POST /api/cars`, `PATCH` and `DELETE /api/cars/{id}`, and `POST /api/loadpoints/{id}/car`, the tap. A phone keeps sending the ops. `GET /api/cars` now leaves out each car's VIN, charge tags and sources for a request that has not proved itself as a protected one must, such as one through a public name without the API token, and says so with `redacted: true`.

- cec3408: Open Battery history on a car to see its saved sensor levels for 24 hours, 7 days or 30 days. Keep reported levels separate from charging estimates and show gaps and failed reads.
- 14f6c89: Give authorized MCP sessions the full diagnostic read API, including the energy ledger, raw series, logs, configuration, driver source and support exports. Keep technical names and addresses, list the connected box's routes, and page large answers without a total size limit. Stop reads when access ends.
- bb6d649: Keep house-password browser sessions for 30 days across Core updates and restarts. Save only token digests in the database, and keep logout, expiry and password changes effective after a restart.

### Patch Changes

- 2a0662c: The Access tab names the car and the charger in an assistant's request by what the box calls them, instead of the car's id.
- 513fc60: Clear car-choice feedback when the plug-in changes, and ignore replies for an earlier plug-in.
- ecf51ef: The Access page states that technical diagnostics include source, logs and full backups, which can contain saved credentials, before the owner grants access.
- 8a45e06: Show Core's current power balance as Home use in Power now. Show the energy mean separately with its own period and age, so a missing or old mean cannot hide current load or replace it with a past zero. Keep missing or invalid current load unknown.

  Use measured AC power for the live site balance when a driver such as Pixii reports both battery DC and site-side AC power. Do not substitute DC when the AC reading is unavailable.

  Let a confirmed disconnected charger contribute a separate zero-load estimate between polls, even when it retains old power and session timestamps. Break that interval on reconnect, missing evidence, changed state or a gap.

- 0922fcc: Keep live household Load visible when current meters report at different times. Use the same Core power balance and each source's freshness; keep source-alignment requirements for history and forecasts.
- a8b6d64: Keep URL-encoded driver names intact in MCP diagnostic reads and allow large exports five minutes to finish.
- 4ade7f4: Connect full MCP diagnostics to the running box API. The startup wrapper now
  forwards typed diagnostic reads and reports that the box is starting until
  the API is ready.
- ad16957: Keep household history when a P1 meter has battery reading turned off. Use observed PV power when a zero energy counter cannot account for reported generation, and retain the final power interval when a usable counter arrives.
- d7f1d7b: Use one qualified Core household power balance for the box page, phone sessions and FTW Cloud. Keep missing or invalid load unavailable instead of recalculating it from smoothed readings or showing zero.

## 0.151.0

### Minor Changes

- 16fbd58: Let the direct private LAN page accept Cloud terms or statistics without requiring a house password to be set first. When password protection is on, saving the choice still requires login. Show a shorter consent card, full sharing details, a clear saved message and errors that allow a retry.

### Patch Changes

- 8f937e7: The box now takes the app's next API request as soon as the previous answer has ended. Before, it freed its one request slot only after it had sent the answer's last frame. An app that asked again at once could be told the box was busy and then wait out a backoff before the view filled in.
- 6308d04: With two or more managed chargers, unplugging one car during an overage of the import ceiling no longer holds back battery relief. Its offer left the pool, but Core did not cut it, so the battery no longer waits for it. A cut Core has sent to a car that stays plugged still counts, so its landing does not swing the site into export.
- Resume a known charging session after sustained non-delivery and keep checking until measured power returns. Set the safe current before resuming. Do not interrupt charging from a delayed vehicle status, cycle a charger after an accepted vehicle start, or wake a read-only vehicle. Show sustained zero draw even while FTW adjusts the current, and record command evidence when charging stops. Keep missing power unknown and recheck Stop and the plug session after slow commands.
- a111fdb: Calculate Home use from timestamped charger session energy where available and integrate other sources over the same period. Adapt the period to source reporting and show the estimated mean, period and age. Cloud polls do not refresh source time. Retain signed daily energy only for bounded balance failures that recover, while preserving raw quality, offline gaps and control inputs.
- 7622380: Pair an iPhone from the same phone's browser or with a local pairing code. Show a restart action beside the app connection setting and keep restart progress in view.
- a94e256: Keep signed source-balance estimates for short measurement imbalances, preserving original history quality and separating estimated household energy from missing data.

## 0.150.0

### Minor Changes

- 75a8b2c: Limit project statistics to 48 hours under new Cloud and local policies. Earlier choices do not accept the new policy. Collection still waits for the signed privacy review.

## 0.149.2

### Patch Changes

- 61e2563: When an overage of the import ceiling makes Core cut or stop the car, the battery no longer discharges for the same watts. Before, both answered the overage, and when the car's cut reached the meter 5–15 seconds later the battery was still discharging, so the site exported for several seconds. The hour's budget now waits for a cut Core sends during that overage, for at most 20 seconds. The battery covers any part the cut does not remove, a new overage after the cut has shown, and all of it if the car has not followed in time. The fuse still gets battery relief on every reading.
- f8f5e43: The EV's hard limit now treats the main fuse as heat, as a fuse or breaker does. A short house spike, such as a heat pump or an oven starting, no longer cuts the charge. A phase above the fuse less 1 A cuts it only once that phase's current, weighted over about the last minute, passes the same limit, and at once above 1.2 times the fuse. The charge rises again only once that weighted current has room too, so repeated peaks cut it once instead of every minute. Where the meter reports phase currents, they replace total import as the fuse check, so a short spike on all three phases no longer cuts either. A tariff import ceiling still applies.
- e40ff96: Switching the peak import limit on now applies the last limit the box had on, not a value one browser kept from earlier. The Grid dialog shows that value while the limit is off, and `/api/status` serves it as `peak_import_ceiling_last_w`. If the box has never had a limit on, switching on applies nothing until you pick a value and press Save, and Save now looks off while there is nothing to apply.
- 78a67b4: Keep the statistics and Cloud terms prompt readable by making it span the full Overview width.

## 0.149.1

### Patch Changes

- 6989fa8: Stop the active Cloud session as soon as its off flag is saved, even if a
  later storage write fails. Live data, hourly statistics and remote access
  stop; the saved flag also keeps them off after a restart.
- 404a754: The import ceiling now caps the mean grid import over each local clock hour, as a power tariff bills it, instead of every second. Only the site meter counts toward the hour's budget, and a restart keeps what the hour has already imported. The EV and battery are cut only when the hour's budget needs it, so a short house peak no longer throttles the car, and a quiet start to the hour lets it charge above the ceiling later in that hour. Increases wait for a step of room, at most once a minute, five minutes after a cut and not in the hour's last quarter, so the charger does not hunt. One reading over the ceiling no longer stops a car: an overage smaller than one charging step must last 20 seconds before the hour's budget cuts. A stopped car restarts when the house's mean load over the restart wait leaves room for its minimum under the ceiling itself, so it never starts on one hour's slack only to stop when the next hour begins. A ceiling set during an hour counts from then. A meter gap never makes room. The physical fuse stays an instant limit. `/api/status` shows the hour's budget left (`peak_import_hour_left_wh`) and the import limit in force (`peak_import_limit_w`).

## 0.149.0

### Minor Changes

- 2b1cc25: Include project statistics in the updated FTW Cloud terms. Local-only users
  get a separate question with Yes suggested; nothing starts before an answer.
  Statistics-only sharing grants no app or assistant remote access. Turning
  Cloud off ends remote access and remembers that choice across restarts.
  Hourly collection still waits for the signed C8 review and service approval.

## 0.148.0

### Minor Changes

- 6335dbc: Add a separate, versioned Cloud statistics path for reporting installations,
  configured capacity and recorded hourly energy. Older consents stay inactive
  for these fields; the owner must accept the new policy.

## 0.147.2

### Patch Changes

- 47799bd: The EV's hard limit now reads only the site meter and FTW's own commands, never the charger's power readings. A charge is cut by the overage the meter measures on the worst phase or in total import, holds while the site is inside its limits, and rises one step at a time once the meter shows the last one. After a stop it restarts only when the meter has shown room for 35 seconds, and a Core restart keeps FTW's last offer while the same charging session is still plugged in. A late, missing or lone 0 W reading from the charger can no longer stop a charge, and an import ceiling no longer makes the charger start and stop every half minute.

## 0.147.1

### Patch Changes

- 8a7bd9c: An owner can let an assistant in for up to a year, up from 30 days. The box tells the app how long it lets each kind of access last, so a newer app offers an older box no more than 30 days.

## 0.147.0

### Minor Changes

- cbdd8a5: Use FTW Cloud for remote app sessions, anonymous daily totals and encrypted browser offline notices. The box no longer connects to the Frankfurt relay. Older web and phone pairings may need a new QR code.

## 0.146.0

### Minor Changes

- e3c0bac: Settings has an Access tab, where an owner with no phone app lets an AI assistant such as Claude or ChatGPT into the home. The owner types the code from FTW Cloud's page, sees what the box read in the signed offer, and grants it or less, never more. Reads are the default; control is something the owner turns on, with caps no higher than the assistant asked for. Granting, renewing, narrowing and approving a request need the house password, and the page says so before it asks for a code. The tab lists who has access, with expiry and last use, and lets the owner renew, narrow or remove each one and answer waiting requests.

  The box now says why it will not take an offer: unsigned, expired, for another home, unreadable, or a build that pins no offer key. A box with only an assistant, and no phone, now links to FTW Cloud, which learns of the assistant from the box's roster.

- f17cb05: Include the Cloud home id in a linked box's pairing QR so the web app can pair through FTW Cloud.

### Patch Changes

- 7ffdab7: The box pins FTW Cloud's offer key, so an owner can approve an assistant on the box page with the code from the consent page.

## 0.145.2

### Patch Changes

- fac5bd1: Let home battery charging yield to the car and resume EV charging once measured fuse headroom is stable, without a fixed five-minute pause. Avoid repeated cuts from the same phase reading and reserve room for commands that have not yet appeared in meter data.

## 0.145.1

### Patch Changes

- d0e0144: FTW Cloud's copy carries each car's level and goal as the `car` class, by an opaque id and with no name, VIN or identifier, when it changes and in full every 15 minutes. A charger's level and goal fields in the copy now read from its session's car, so phones that know cars and phones that know only chargers see the same numbers.
- 7fb84d6: FTW Cloud tells every owner's phone when someone gains access to the box, asks for a change, is about to lose access, can now approve access, or pairs as an owner, with the readable copy on or off. The box's `notice` names the client on `agent.added` only while the copy is on and carries events, and these kinds no longer also go to FTW Cloud as events, so an owner gets one alert and a viewer none. The `agent.added` push now says access was given, not who gave it.

## 0.145.0

### Minor Changes

- f206613: Bundle the vehicle drivers that say where a car is plugged in: `home_assistant_vehicle` (new: a car's level, cable and place from a Home Assistant automation over MQTT), `tesla_cloud`, `teslamate_vehicle` and `vag_vehicle`, and the updated `tesla_vehicle`. They report the charge cable, and where they can, whether the car is at this site, so the box can name the plugged-in car by its own word. A car at 1 % no longer reads as full. They do nothing until configured, and none wakes a car.
- 4675e4d: A car can say it was plugged in here. Vehicle drivers may report when their source read the car's cable go in (`plugged_since_ms`) and how far the car is from the site (`site_distance_m`; up to 300 m is here, over 5 km is elsewhere). `host.site_location()` gives the site's position to a signed vehicle driver, so the car's coordinates stay in the driver; Home Assistant's `vehicle_json` leaves out where the car is. The box names a car by its own word even when the report arrives late, but not when two chargers saw a plug-in in the same minute, and never a car that was read elsewhere after the plug-in. A reading from before the plug-in no longer makes the only car a visitor, and a tap over the box's visitor verdict stays. The driver card shows a car's level in percent when the driver sends a fraction.
- b568635: The box keeps cars apart from its chargers. A car's level is its own: a reading from the car stays exact until 1 kWh has reached it, however old the reading, so a nine-minute-old 14 % with nothing delivered since shows as "from the car". The box knows which car is on a charger from the charger's identifier, the car's own report, the only car, or one tap after it asks (`car.which`), and the plan takes that car's capacity, goal, surplus choice and power limit. On first start the box makes Car 1 from each charger's settings and a car from each vehicle profile, and binds each vehicle driver by VIN or to the only car. The charger routes and ops act on the session's car for this release, so apps already installed keep working.
- 4a1d81d: A phone whose session runs through FTW Cloud now gets a frame as each driver poll lands, instead of on the box's next one-second pulse, with a beat each second when no poll comes. A frame goes on every poll whether or not a value changed, so its timing shows the poll rhythm and never which reading moved. While a phone watches, the readable copy's `live` also goes when a reading lands, still at most once a second. Sessions over the relay keep their fixed cadence. Lane 0's invariant changes from "fixed length and cadence" to "fixed length; fixed cadence over the relay".

### Patch Changes

- d232ddb: The contract names cars apart from chargers: the car's fields, where its level comes from, how the box knows which car is on a charger, the car ops, the `car.which` push and FTW Cloud's `car` class with an opaque car id. docs/cars.md describes them. The box does not keep cars yet.
- d9d7b0a: When the planning style asks for forecast caution and the plan has to use the point forecast instead, the plan now says so: the box page shows "Caution off" and the app's plan message carries `cautionOff`. It clears once caution works again. A cautious plan is no longer refused just because the car charges while the battery discharges: dispatch already keeps the battery off a protected car. With a car plugged in, an accepted cautious plan now takes one Energyplan solve instead of two; a refused one still takes two. The forecast archive no longer credits the live meter's current load to Core's recovery, and a lasting caution fault no longer rewrites its failure record on every replan.
- 8fdc990: The FTW Cloud uplink tries QUIC on UDP 443 first and falls back to the WebSocket when UDP does not get through within 250 ms, remembering per network which one opened. A QUIC session that ends before `hello_ok`, or that the path drops within a minute of it, puts the WebSocket first on that network for a day. Over QUIC, `hb` and a `live` without its source table go as datagrams, and the tunnel's bulk on a stream of its own, so history never holds up a command. Noise sessions accept frames up to 1024 out of order, since bulk can overtake lane 0. `GET /api/cloud` says which transport carries the link. The registry names them in `cloud_transports`.

## 0.144.1

### Patch Changes

- 4bd7bd4: Recover saved household load learning when the raw interval archive proves the old clock-jump collection bug. Keep solar learning, charging goals and the raw record. A permanently rejected archived observation no longer blocks later valid training; disk, worker and model failures still retry.
- 51f0e35: Keep saved EV charging goals active when plans or prices are unavailable. Share one live fuse budget across chargers, keep legal charging steps, and reserve final charger offers before optional battery charging.

## 0.144.0

### Minor Changes

- f024251: The box enforces agent access (`docs/agents.md`): an owner can let an assistant, Sourceful support for one ticket or the release check reach the box through FTW Cloud's tunnel, never the relay. Each grant has scopes, an op allowlist, caps on hold length, power and rate, and a wall-clock expiry that fails closed without NTP; revoke and expiry bite at the next call. Holds end by themselves; durable changes wait as requests until an owner confirms them with a phone's approval key or on the box page with the house password. The box keeps an audit log of who did what, serves log excerpts and configuration redacted on the box, and pushes `agent.added` and `agent.request` to owners.
- f5cdb92: A phone can reach its box through FTW Cloud, with the relay unreachable. The box links to `cloud.ftw.energy` when it first shows a QR pairing code or has a paired phone, and carries each phone's own Noise session (`ftw.session.v1`) as `tun {dev, sid, d}` on that link. FTW Cloud cannot read or forge `d`; the box admits a session by the key its handshake proves, exactly as over the relay, and drops one the service put under another device. A new phone can pair through FTW Cloud: while a QR code is shown, the roster lists the code's hash, never the code. The readable copy stays a separate grant: with it off the box sends only its roster and the tunnel, and turning it off now deletes the copy at the service while the link and the home id stay. The link ends, and `cloud.key` with it, when no phone may use it and no code is shown. The tunnel has its own queues and a 250 MB a day budget apart from the readable copy's 20 MB: a command and its answer go first, and bulk is paced under FTW Cloud's limits. Each device now holds one session across the relay and FTW Cloud, in place of four places shared by all, and may open at most 12 through FTW Cloud a minute. `GET /api/cloud` shows `link`, `tunBytesLast24h`, `tunBudgetBytes` and `tunDropped`. For every linked home, FTW Cloud sees a stable home id, the box's address and when traffic goes. The relay keeps working as before.

### Patch Changes

- bf5bf50: The registry names agents: an assistant, Sourceful support for one ticket and the release check, with their roles, scopes, the scope that opens each command to an agent, their refusals and two push kinds. `docs/agents.md` specifies how the box will enforce them; this release only names them, and no pairing code or role change can hand an agent's role to a phone.
- 11a7021: The box follows FTW Cloud to the instance that holds its home. When the service closes the uplink with 4421, the box dials the host named in the close reason once, only if it is `cloud.ftw.energy` or one label under it, and keeps that host with its link so a restart goes there first. It goes back to `cloud.ftw.energy` after a second redirect in a row, or after three failed dials over at least 30 s, so a shard's restart does not send it away. When the service closes with 4503 before a deploy, the box redials at a random moment within the spread the service names, at least 1 s, instead of all boxes coming back within half a second; a 4503 before `hello_ok` counts as a failure and grows the backoff. The box lists `shard` in `hello.caps`. The service still proves itself with the TLS certificate and the service key the box was built with, so a redirect grants nothing.
- f5cdb92: A box whose FTW Cloud link carries the phones' sessions says so in `hello_ok.caps` as `cloud.tun`, a new registry capability, so a phone uses that path only when the box takes it. The registry also names the carrier state `tunnel` for a session that FTW Cloud carries.
- c3a4c0a: Update the compiled energy planner so a legal future charging step remains available when choosing cheaper hours. Keep physical power limits, charger pulses and departure goals.
- 69c4f31: Keep price planning when a load forecast cannot fit the site. Retry with the point forecast and then the configured load prior, keeping hardware limits, current measurements and departure goals. Retain the rejected inputs for support and report when the plan uses a simpler forecast.
- 69c4f31: Keep a validated point plan when optional forecast caution fails, shortens the plan or worsens a car's departure goal. Try the point forecast before a load prior in Core fallback, and keep raw rejected risk inputs for support.
- 6b7c245: Update the bundled Pixii drivers. Fresh negative PV totals now report zero
  generation instead of leaving solar stale or missing after sunset. The battery
  driver also recovers when Pixii starts after FTW or returns after an outage.
- 6a40212: Push the plan to every streaming phone the moment the box replans, with each charger's windows, plug state and shortfall on it. A car plugged in now shows its new plan in the app without the app asking again. Viewers, which may not read the plan, get nothing.
- 69c4f31: Use available prices in reserve charging plans. Move EV charging to cheaper legal slots while retaining the same energy, departure time, battery trajectory and site limits.
- 9c8436b: Compare delayed car charge readings by measurement time. A newer car reading can now replace an older one even when both arrive late. Keep newer manual corrections and count energy delivered since the measurement once. Keep the measurement time when restart or trimmed history requires using the raw reading.

## 0.143.1

### Patch Changes

- fd7aea2: Update the bundled Energyplan planner to 0.5.2. Within the box's time budget, the plan for a long sunny horizon no longer empties the battery and sells the solar. On a sunny two-day home case at about a Raspberry Pi 4's 1.5 s budget the plan now costs 77 kr instead of 100 kr; the best plan costs 77 kr. Core still validates every plan.
- da2aa98: Discard missing forecast measurement intervals when the system clock changes after startup. Use wall time consistently so a clock correction cannot create false high household-load observations.
- 2b0cf6f: Accept idle solver rounding within 0.00001 W when checking EV charging during battery export. Keep rejecting real discharge and include exact powers in rejection diagnostics.
- 022eb41: Keep a safe plan when a later forecast cannot meet the site limits. The reserve planner prepares the battery for future peaks and reports why it shortened a plan, while Core still checks every planned action.

  Retain valid intervals before corrupt future forecast values, use the reserve when the DP grid exceeds its memory budget, and require fresh battery charge readings before planning from live telemetry.

- d7cb09d: Keep complete planner worker replies readable when the worker exits before Core reads them. Retain bounded cancellation and worker restart behavior.
- 5636993: Include the latest failed planner inputs, worker request and response, and current charging state in support packages. Retain the latest failure across restarts with a durable SQLite commit and report storage errors. Keep failure evidence distinct from accepted plans and redact credentials before export.

## 0.143.0

### Minor Changes

- 6e05ac5: The plan an app reads (`plan.get` and the plan pushed after a command) now carries the battery's planned level at the end of each slot, `socPermille`, in thousandths: the same name and unit as the FTW Cloud plan class. A phone can then say where the battery ends up, not only what it does. A level the planner did not give as a number is left out. Older apps ignore the field.
- 7c72a5b: An Apple Watch can charge the car and read the house without its phone (ADR 0009). The box keeps a second relay socket, `/r/<epoch>/<handle>/exchange`, beside its uplink, and answers a watch's one-shot HTTPS requests on it: a Noise IK handshake with prologue `ftw.exchange.v1:` that carries the watch's hello and the box's `hello_ok`, then `cmd` and `now`. Watch sessions live in a table of eight apart from the phones' four, so a watch never pushes a phone out, and each ends after four exchanges, a minute idle or three minutes. Every answer is two lane 0 frames, so a read, a command and a refusal have one length; a command's result that has not settled in 3 s leaves a tick in its place, and asking again with the same `cmdId` returns it. The box answers a command no sooner than 400 ms after it arrived, applied or refused, so the time to answer does not tell the relay which; a command that takes longer answers when it is done. The box takes at most 60 handshakes a minute and answers a stranger or a removed watch with silence. It now says `cmd.exchange`, so a phone can offer "Add watch". Losing the exchange socket changes nothing for the uplink or local control.

### Patch Changes

- 9fa327f: An app command retried in a new session no longer acts twice. Each app session kept its own list of command ids, so when a phone lost its connection mid-command and sent the command again, the box acted again. The box now keeps one list for all sessions, keyed by the device and its command id, and holds each id for 24 hours of uptime, as the protocol says. Another device's command with the same id still counts as new.
- 5c1feae: The box streams the grid's three phase currents to the app and to FTW Cloud, so the phone can show each phase against the main fuse. They go as extra fields 11–13 in tenths of an ampere, signed by the site convention, with the main fuse as field 14. A meter that gives only the size of each current, such as Sungrow, gets its sign from the power on the same phase. The box sends only the phases the site has, and only while the site meter is online. When a field stops coming, the box resends the whole snapshot once, so a phone never keeps a phase at its last value. Lane 0 keeps its 512-byte frame, and these fields are the first to give way when a delta does not fit.
- 5d2e7fe: Specify how an Apple Watch reads its home from FTW Cloud in one HTTPS request (ADR 0009). `go/protocol/cloudwire` gains the one-shot read: `POST /v1/app/once`, a Noise IK handshake with prologue `ftw.cloud.once.v1:`, `read {have, hz}` and `token.get` in message 1, and an answer of length-prefixed messages. `push.register` gains `app`, `iphone` or `watch`, so the service picks the APNs topic, and the roster may carry a device with role `watch`. Golden vectors for one read are in `cloudwire/testdata/cloud-once-vectors.json`. Nothing on the box changes; FTW Cloud serves the route in a later step.
- 00d791c: Know the shared registry's new names for an Apple Watch: role `watch` and capability `cmd.exchange` (ADR 0009). The box claims neither yet. Its page and the app refuse a watch code, and refuse to change a phone into a watch, until a phone can add one.
- a6ddfea: An owner's phone can add an Apple Watch as a device of its own (ADR 0009). The phone asks for a watch code over its session, with a passkey step-up on that request; the code binds to the phone and leaves a pending phone code alone. The box stores the watch with role `watch` and the phone as its parent. A watch holds the watch role's scopes that its phone holds at that moment, so demoting the phone narrows the watch at once. Removing a phone removes its watches; removing a watch touches nothing else. A watch never gets a stream session. The box's page and `GET /api/app-link/devices` list each watch under its phone, and FTW Cloud's roster carries it with the scopes the box derives. The box does not offer the watch path yet: `cmd.exchange` stays unsaid until the exchange socket lands.

## 0.142.2

### Patch Changes

- 4d9018a: Bundle sungrow 1.6.0, which reads grid, PV and battery power, SoC and per-phase values once a second, so live figures on the phone move every second instead of every five. Counters, temperature, frequency and fault bits keep the five-second rate.
- 5bc76c9: Honour the interval a driver returns from `driver_poll`, as the driver contract says. Core ignored it before and polled every five seconds. The returned wait now sets the next poll, between one second and thirty seconds. A driver that calls `host.set_poll_interval` keeps that interval, as before, whatever it returns.

  Bundled drivers that return one second now read once a second: ambibox_v2x, ferroamp, ferroamp_dc2_v2x, pixii_pv, sdm630, sonnen and zap. myuplink reads every thirty seconds instead of every five. easee_cloud, tesla_wall_connector and zaptec_cloud wait ten seconds after a failed read, and solaredge_legacy thirty seconds after a failed SunSpec probe.

## 0.142.1

### Patch Changes

- 49439b2: Show recorded energy after gaps in today's solar or consumption readings, with a clear mark for partial totals. Keep missing totals unknown in the flow view instead of showing zero.

## 0.142.0

### Minor Changes

- 3c60ca7: Add the owner-controlled FTW Cloud capability, with cloud uplink, phone sessions, signed notifications and owner-facing Cloud APIs. Local operation remains the default; Cloud requires the owner's consent.

## 0.141.7

### Patch Changes

- b1b3469: Let phones read their home from FTW Cloud. While FTW Cloud is on, the box tells every paired phone, over its own encrypted session, the key it signs with and the names behind its anonymous ids, so a phone can check what the service forwards. Boxes that can run the uplink say so to the app. `POST` and `DELETE /api/cloud/stats` record and withdraw an owner's consent to statistics; nothing is sent for it yet.
- b1b3469: With FTW Cloud on and events in the grant, the box sends its notifications as signed events for the owners' phones; names never leave the house. A restart the box chooses, an update among them, tells FTW Cloud so it holds back "box out of reach". A new notification, "The car may not be ready", tells once per plug-in when the box knows the car's level and the plan cannot reach the goal by the ready time. A car that reports nothing itself gets "Car charged" in kWh once the box's estimate from a level someone set reaches the target. "Car plugged in" now waits 90 seconds and is sent only when the box needs the level or a goal. Each notification transport now has its own 10-second limit, so one that hangs no longer delays the others.
- c6ab8ee: Release builds know FTW Cloud at `wss://cloud.ftw.energy` by the service's public key, so an owner can turn FTW Cloud on. Nothing changes until they do. The box checks every message from the service against that key and refuses a service that signs with any other.
- b1b3469: Add the FTW Cloud uplink, off unless an owner turns it on. `GET /api/cloud` shows the grant and the bytes sent in the last 24 hours, `GET /api/cloud/preview` shows the exact bytes that leave the house, and `POST` and `DELETE /api/cloud/grant` turn it on and off. Backups no longer include `cloud.key`.

## 0.141.6

### Patch Changes

- 22a8f32: A phone that opens the app just after the hour finds the box at once over the relay. The relay turns its rendezvous handles on the hour but closes each box's old room on its own turn in a five-minute spread, so a phone could wait up to five minutes in an empty room. The box now joins the new hour's handle when the hour turns and keeps the old one until the relay closes it.

## 0.141.5

### Patch Changes

- 85e1b7a: Limit charging steps to the charger's max power when loading, saving and planning, and show a warning. Show the latest planning failure in Plan instead of leaving it on Preparing.

## 0.141.4

### Patch Changes

- 18945ce: Report connection wait, SQL query, scan and decode times when a forecast read fails, without recording measurement values or extending its deadline.

## 0.141.3

### Patch Changes

- 3d07f27: Export stopped older split SQLite history without requiring the later partial-history tables. Refuse incomplete quality tables and preserve the source during backup.

## 0.141.2

### Patch Changes

- fd9540c: Pulse only the latest known sample in the Live chart. Earlier points before a missing measurement stay still, and an unknown latest sample has no live marker.

## 0.141.1

### Patch Changes

- 51bf2d6: Name the box's time zone, for example Europe/Stockholm, wherever Core reports it: the app hello, daily energy, savings and the load research export. A box without TZ set said "Local", which the app and web client cannot use to show plan times in the household's zone.
- 851eaee: Keep the EV ready time on the household clock. A goal set to 07:00 stays 07:00 when summer time starts or ends; before, it moved an hour until saved again. A goal saved by an older version keeps the time it shows on the day of the update.
- 97ff226: Show and save the EV ready time on the household clock, even from a browser in another time zone. `GET /api/loadpoints` now sends `time_of_day_min`, minutes after midnight in the box's zone, and the schedule routes accept it. It wins over `time_of_day_min_utc`, which Core still sends and accepts for older clients.
- afaa603: Keep history for working devices when another device is offline. Show missing power, state of charge and energy as unknown, preserve gaps through retention and backup, and flag incomplete measurements or an invalid household balance. Separate additive schema-7 tables keep partial rows out of older readers and preserve them across a native rollback.
- af22b48: Accept Core backup timestamps with nanoseconds in the native migration CLI on older Python versions. Keep the verified bytes and backup age checks.

## 0.141.0

### Minor Changes

- 8ac0b4c: Add an offline Home Assistant backup exporter that keeps internal driver links, checks protected archives and leaves existing data in place on failure.

### Patch Changes

- 2f47f63: Record complete restore points before activation. Refuse incomplete or older unverified points before reverting, and retain moved data if rollback fails. Full backups from older releases still import normally.
- f4f3af0: Bind each restore stage to its own phase so a later extraction-only retry can keep older complete safety points without accepting partial activation.
- 9618f8f: Keep interrupted revert state separate from complete active data. Retain abandoned extraction copies after a successful retry so normal restore and revert can continue.

## 0.140.11

### Patch Changes

- 4d00c26: Keep managed driver selections and their undo paths when restoring a full backup to a new data directory. Refuse unknown external driver paths before activating the restored data.

## 0.140.10

### Patch Changes

- 644f872: Merge retained Parquet readings before beta history conversion publishes its
  summaries. Preserve distinct and late rows, keep the selected beta value on
  overlap, and verify archive fingerprints before Core retires duplicate files.

## 0.140.9

### Patch Changes

- 0bba433: Build chart summaries before selecting converted DuckDB history so the first Core start retains every series when it retires raw rows.
- e615535: Fix the offline DuckDB history converter build by keeping its separate module in step with Core's dependencies. CI now checks conversion, resume and the Linux ARM64 and AMD64 builds.

## 0.140.8

### Patch Changes

- 1cc469c: Move internal file paths with restored data, including active SQLite settings and old backup formats. Stop a move with unresolved external paths before replacing the destination.
- 3c2d0f2: Keep absorbed Parquet summaries in stored-resolution history exports after restart, with their recorded count and hourly resolution.

## 0.140.7

### Patch Changes

- d002bbc: Report elapsed write phases and the SQL step when a history write fails, so field timeouts can be traced without logging measurements or changing the write deadline.

## 0.140.6

### Patch Changes

- 6ac681f: Keep imported chart history visible after restart when Core retires raw telemetry samples.
- b261625: Recover inherited charts from the original state database or a retained history file after an earlier beta lost access to them. Keep new history and accounting.

## 0.140.5

### Patch Changes

- 748a357: Prune forecast records without repeatedly scanning the retained records. Keep short delete transactions and refresh the budget after concurrent writes.
- a877542: Wait for a cancelled history transaction to finish rollback before retrying. Report the phase of a failed history write.
- 9c0aeff: Wait for cancelled history maintenance transactions to finish rollback before allowing another writer to enter.
- f146a1e: Plan EV charging from the car's latest SoC when that reading is newer than the manual level, including a cloud report up to an hour old. The charging view plans from the same number. A newer manual correction still wins, and the slider stays available when the car report is not a live reading.

## 0.140.4

### Patch Changes

- 2dca732: Use a metadata index to keep forecast scores within the archive limits. This avoids reading every score payload and sorting the full archive after each scoring page.

## 0.140.3

### Patch Changes

- 96a9c5b: Expected charge follows the car when the next step charges it, instead of the home battery's state of charge.
- 6f13aa5: Choose PV and household-load forecast sources for each lead bucket. Keep cold-start load evidence within its horizon and keep day and night errors separate when setting PV uncertainty and planning margins.

## 0.140.2

### Patch Changes

- 5226090: Update the bundled Energyplan planner to 0.5.1. Plans with a car get cheaper within the box's time budget: once the planner has met the car's charging goals, it plans the battery around that charging again instead of keeping the battery schedule its goal search left. On the home box that schedule cost up to about 10 kr in one plan. A car that needs less than two minimum charging runs gets one run at the cheapest time, and a need of at most half a run counts as met instead of starting the charger. Core still validates every plan.
- 4000391: A planned EV charge now gets its share of the fuse on the worst phase, not only in the site total. When house load sits mostly on one phase, the battery charges less so the car is not cut by its charger's load balancer, and the next hour of the plan leaves the same headroom.
- e0a57fc: Show an EV departure miss only when it is more than half of one minimum charging run, about 155 Wh for a 4.14 kW charger. Energyplan treats a smaller need as met instead of starting the charger for it. A car that is charging when the plan starts still counts a miss above 1 Wh.
- 6526638: Keep one Modbus writer per device. The proxy defaults to read only. When external writes are enabled, FTW keeps reading but stops all device writes until the owner changes the setting and restarts Core. Restrict proxy requests to configured unit IDs, give driver traffic priority, and close idle clients on shutdown.

  Rename the Home Assistant settings tab to Integrations. Home Assistant MQTT and the Modbus proxy each keep their own section.

## 0.140.1

### Patch Changes

- b768453: Keep Test connection from breaking an OAuth driver's login. Settings sends the driver's credential owner, and the probe then missed its own token writes: it tested the saved token instead of a newly pasted one, and rotated the live token without restarting the running driver.
- 7dd652b: Use Energyplan by default on stable releases too, as betas already do. A beta box that moves to stable keeps the planner it has run, and a new stable install starts with Energyplan. Core DP still runs as shadow and fallback, and `planner.engine: core` still selects it.

## 0.140.0

### Minor Changes

- 8d5c57e: Start native FTW updates from More → Version through the existing Core API and launcher. Show measured download progress, completed steps, lost contact and the running version after restart. Keep schema-change and failed-release guards; retry a failed release only when the user asks.

## 0.139.7

### Patch Changes

- 1af70ac: Keep routine history upkeep quiet after restart when it reports no backlog. Longer work explains why FTW organizes saved readings, when it will continue and whether the user needs to act. History errors, failed writes and lost contact stay visible.

## 0.139.6

### Patch Changes

- bb99ad1: Vehicle telemetry refresh no longer needs a fresh SoC to find its recipient. Core retains vehicle source time and saves a wake budget across restarts. The release includes Tesla BLE driver 0.2.5 for bounded recovery; charging commands keep their existing freshness checks. It also carries the merged Heishamon 0.8.0 and MyUplink 1.2.3 driver updates.

## 0.139.5

### Patch Changes

- de87cfa: Keep rotated OAuth tokens with a stable driver owner so a rename or reused name cannot attach the wrong account.
- c62073f: Let Test connection reuse the saved driver's OAuth tokens and its exact loopback URL.

## 0.139.4

### Patch Changes

- 695f899: Fix VAG EU Data Act setup and automatic sign-in by hydrating driver-declared HTTP hosts in Core, and show the VAG brand, VIN, email, and password fields without proxy or legacy cookie controls.
- 1853d67: Phones can save household planner preferences over the session. `planner.prefs.set` stores the forecast safety factor and whether the battery may sell, and the box maps that permission to a planner mode. Each write sends only the preference it changes, so another client's stored choice stays in place.

## 0.139.3

### Patch Changes

- 9246e4f: On a slow box such as a Raspberry Pi 4, the Core DP shadow no longer spends 10 s of CPU on almost every replan with a car plugged in, only to run out of time. After a shadow runs out of time, Core skips shadows of that size or larger for an hour and records each skip in the plan diagnostics, with the reason and the time of the next try. Battery-only shadows still run. The active plan and dispatch do not change.
- e64d587: Update the bundled Energyplan planner to 0.5.0. On a small box such as a Raspberry Pi 4, plans with a car get better within the 0.5 s budget: time that the solver's LP phases cannot use now goes to improving the plan Core gets. A car that cannot charge is planned with the exact battery method, and a car a fraction of a watt-hour short of its goal no longer restarts the charger. The planner keeps a valid plan when its solver fails, reports `gap_satisfied` when it meets Core's gap, fixes a wrong demand-charge sign for the running hour, and closes two ways it could report an unproven optimum. Core still validates every plan.
- 4dce1ff: Give the Energyplan planner 1.5 s instead of 0.5 s when a car is plugged in. On a Raspberry Pi 4, 0.5 s stopped just before the planner could improve on its first plan for the car, and the published plan could cost about 11% more than the best one. Battery-only plans keep their 0.5 s budget, and the first slot's remaining time still caps every budget.

## 0.139.2

### Patch Changes

- 10e5591: A car reading up to an hour old now corrects FTW's charge estimate. FTW anchors the reading at the time it arrived and adds the energy delivered since then. Cloud sources such as the VW Group portal, which reports every 15 minutes, now keep the estimate close to the car's level. Before, FTW used a car reading only in its first five minutes. It also pinned the estimate to the latest reading and dropped the energy delivered after it. A reading from before plug-in, or from before a restart, does not anchor. Display and goal completion still treat readings older than five minutes as old.
- 1bd74cc: Lua drivers can now sign in through a web login. The new `host.http_request` returns the status, headers and redirect target. The host keeps the session cookies for the driver's allowed hosts, in memory only. A read-only driver may declare several sign-in paths with `auth_post_paths`. This lets the VW Group driver renew its portal session itself, instead of the owner pasting a new cookie every hour.

## 0.139.1

### Patch Changes

- 317e93c: A plugged-in car whose next departure lies past the published prices no longer makes Energyplan reject the plan. The planner puts reachable solar surplus toward that car, as Core DP already did, but a car that leaves before the end of the plan goes first. Before, FTW fell back to Core DP until prices for the departure day arrived or the car was unplugged.
- 1e80378: Fix Pixii control feedback that reported charging during discharge. Pixii 2.1.8 preserves the measured AC power sign while keeping command and setpoint conversion unchanged.

## 0.139.0

### Minor Changes

- 8386721: Show whether each device FTW controls does what FTW asked. A tap on the battery, charger or solar bubble answers "Are we in control?" first: Following FTW, Waiting, Limited, Not following, No contact or Not controlled, with one sentence and, when you can act, the next step. Manual override moves below it.

  "How FTW knows" lists the evidence: sent, accepted, measured and confirmed by a separate grid meter, with numbers and response curves for experts. Support reports and the API carry the same status and evidence.

  The overview stays quiet while FTW is in control and marks only devices that need a look (amber) or attention now (red). Proof follows a device through targets retuned every tick and slow cloud sources, a confirmed step survives later household loads, and a battery that takes less power as it fills is explained instead of flagged.

- bf85123: The Plan card's forecast slider is now five planning styles, from Very careful to Very bold. A line under them says how much of the spare sun the plan counts on, and another says whether extra sun goes into the battery or to the grid. The default style, Balanced, holds back a smaller forecast margin than before (k 0.3 instead of 1), and a box that still runs the old default moves to it once. Settings → Planner fine-tunes the margin and saves at once. Changing the style or battery sales on one device no longer undoes a change made on another.

### Patch Changes

- 9a46d30: Bundle the ESPHome DSMR driver that declares its host, so setup keeps the address you entered.
- 68fda43: Forecast error bands and baselines now carry over across Core updates that leave forecasting alone. Before, each update started them over, so the planner's forecast margin always used its widest cold-start bands.
- 608aad5: The solar and load forecasts keep what they have learned when an update installs the same driver scripts in a new release folder. Before, every native update started them over, so they rarely got past their first two days.
- 1757ce0: The planner now takes each forecast signal from the source that measured better over the last week, once it has three days of scored hours. Before, it used Energyplan solar even while that model was new, and kept the older load model even when that model overshot by 2 kW at night.
- 8386721: Pause charging for each battery that reports 100% and allow it again at 99% or lower. Keep discharge available and apply the stop to planned and manual charging, including during ramp limits and dispatch waits. Show the full-battery stop separately from measurement confidence and retain warnings when the device ignores the stop.
- da0d138: The Home Assistant bridge now connects when the broker comes up after FTW or starts to accept FTW's login. FTW retries a failed start every 5 seconds at first, backing off to once a minute, until it connects, the settings change or FTW stops. Before, the bridge stayed off until a restart or a settings save.
- 274ace8: Keep the history chart and site energy running when a device can report PV but does not, such as a Zap P1 meter with PV reading off, or while a device identity is still unconfirmed. Before, adding such a device stopped history until it was removed, even across restarts. Forecast learning keeps its stricter checks.
- a9dc0e3: The load forecast now lowers a heating estimate once each of the last three cold days shows it above what the house used, without waiting weeks for each hour to train. One day with the heating off does not move it.
- 082e5bb: The plan now includes, for each slot, how far live solar beyond the plan may charge the battery.
- 63cf608: Save Zap PV and battery reads as off when the boxes are unchecked. Before, setup and Settings left `read_pv` out, so Core waited for PV readings the Zap never sends. Open Settings → Devices and save once to fix a Zap added before this release.

## 0.138.3

### Patch Changes

- 8bb3d81: Fix forecast evaluation stalling after restart. Give score writes and retention separate time budgets, skip retention sorting when the archive is within its limits, and resume after the last committed page when a step fails. Refresh calibration from saved scores even when later work needs a retry.
- 46ae403: Installer messages now direct users to the new 0.x setup paths and explain that 2.x and 3.x receive no more updates. The scripts still exit without changing the site. Docker's missing-version message asks for an exact published new 0.x tag instead of suggesting an old example.

  Block retired Docker release workflow dispatches before checkout or registry writes, while keeping native Changesets version PRs running.

- f46deb1: Display cached vehicle SoC after restart with its source age, without using it for control.
- 9c26d0e: Make electricity setup clearer: choose three-phase or single-phase, enter the confirmed main fuse rating, and keep voltage under Advanced. Standard connections use 230 V per phase. Show saved custom connections without changing their values. Make the country and price-zone list available during a fresh install.
- 3cdeb81: Keep private FTW data out of the release Docker build context. Install commands stop on download errors and refuse to overwrite an earlier Docker test. The English and Swedish guides put the physical SD-card swap before installation and treat Docker as a separate path.

## 0.138.2

### Patch Changes

- b6d8d57: Update Energyplan to 0.4.10 to reduce planning time on sites with demand tariffs
  and stop tariff ranking when its time budget expires. Core still validates
  every proposed plan before dispatch.

## 0.138.1

### Patch Changes

- a2cbfb5: Rename the charger settings labels to "Min power (W)" and "Max power (W)" to make clear that they set power limits.
- 251bea5: Bundle Pixii 2.1.6 so an unsupported or unknown charge status cannot clear a
  known calibration fault. Keep battery and meter readings available while
  reporting the missing status.
- 833edfa: Use the same battery power limits for planning and control. When a power limit
  is missing, both use the existing 5 kW control default instead of planning at
  half the battery's energy capacity. Keep configured limits and one-sided zero
  limits in both paths.
- da0002a: Update Energyplan to 0.4.9 for faster planning on supported multi-battery sites,
  more accurate joint EV charging costs and validated reuse of prior plans.
  Negotiate published prices with the worker while keeping older workers usable.
  Core still validates every candidate before dispatch.

## 0.138.0

### Minor Changes

- fb7201f: The planner uses the electricity prices that are published, and no longer estimates prices beyond them. The plan reaches as far as the day-ahead prices, which is 11–35 hours: tomorrow's prices usually arrive around 13:00. The Plan view has no "predicted" zone any more. It says how far the plan reaches, for example "Plan until Sat 24:00", and the chart ends there. The Home Assistant plan and price attributes no longer include `confidence`, which was always 1 outside the removed forecast. An EV target later than the last published price is planned within the known prices until the next day's prices arrive.
- a71f777: The `priority` and `weighted` control modes are removed. Priority never regulated, because nothing set its battery order: it held each battery at its measured power, so a battery that was discharging kept discharging into export when the house load dropped. A site that had either mode stored starts in manual self-consumption, saves that and logs it once; Home Assistant, the API and the app no longer accept either mode, and Settings no longer shows the per-battery weight field. Home Assistant mode changes now behave like the app's, so a mode that cannot be saved still reaches the planner and a replan no longer holds up other Home Assistant commands. The old `planner.use_energy_dispatch` key is converted to `planner.legacy_dispatch` on load and removed from stored settings, so a site that chose the legacy dispatch path keeps it.

### Patch Changes

- 3688337: Boost from home battery now works together with Charge now. Charge now sets how much the car draws; a boost lets the home battery cover that draw above the reserve you choose, for the time you choose. Before, the boost button was disabled while Charge now ran, and starting Charge now ended a running boost, so a quick top-up before leaving always came from the grid. Fuse, battery and charger limits apply as before.
- 3573784: The driver Restart button, applying or reverting a driver draft, and a MyUplink token refresh now start the driver with the battery's configured `soc_min` and `soc_max`, as startup does, instead of the driver's own defaults (95 % on a Ferroamp). A battery that keeps reporting power but no state of charge for five minutes now shows its SoC as unknown, and FTW stops discharging it until a fresh reading arrives. A manual V2X setpoint is refused while the site meter is stale; Stop still works. Replacing the site-meter driver no longer leaves its old phase-current readings behind, which could block all dispatch until FTW restarted. The control loop's safety default no longer waits for a slow operator control command on the same driver.
- 30017ac: An `observe_only` driver is no longer handed back to its default mode when FTW stops, restarts, updates or reloads it, so a battery that a retailer's VPP controls keeps the VPP's settings. When FTW stops a driver it controls, the driver's own cleanup runs again after its default mode, so a PV curtailment on a Sungrow inverter, which only that cleanup releases, no longer stays latched. A driver that fails to start now closes the MQTT, Modbus and other connections it opened, so its retries do not fight each other for the same MQTT client ID. A driver restart or settings save that the browser abandons partway still starts the driver again instead of leaving it stopped until the next reload. Changing a driver's HTTP or WebSocket grant (revoking `allow_write` or setting a new TLS pin, for example) or its `supports_pv_curtail` flag now restarts that driver so the change takes effect.
- 3d26eea: When ENTSO-E returns hourly prices and only some quarter-hour prices, keep the hourly price for the uncovered minutes. A partial quarter-hour series no longer creates gaps in the plan's price data.
- 6f32dd8: Changing the planner mode or forecast caution now returns at once and replans in the background, so leaving the page mid-save no longer publishes a fallback plan that shows the optimizer as unhealthy. A config save that lands while the planner is working no longer produces a plan that mixes the old and new fuse, export ceiling or tariff. Earlier peaks this month now count once per day for every demand tariff, and with the Ellevio night weight a night peak counts at its weighted value, so the planner no longer treats daytime import up to that night peak as free. Prices fetched again at another resolution now replace the cached rows instead of overlapping them, which had stopped every replan until those rows aged out.
- fdfa700: The log no longer fills with warnings about normal operation. The meter clamp, which holds the grid at its target and stops the battery from exporting while covering the house, is logged once when it engages instead of as a warning every control tick. On the home box that was about 3,000 warnings a night. A failed fetch of tomorrow's prices before they are published, around 13:00, is logged at debug level; a failure for today, or for tomorrow after publication, is still a warning. Real warnings, such as a cloud charger going offline, stand out again in `journalctl` and in the support report.
- 24ab4fa: A safety default now rejects older driver commands still waiting in the queue. Those commands can no longer take control again after the driver returns to its default mode. New commands after the default still work.
- f5f6c21: The unused signed control v2 driver runtime is gone. Nothing could reach it after Device Support packages were retired, so drivers are started, commanded and returned to their default mode exactly as before. A read-only driver installed from the signed channel may now `host.sleep` for longer than 100 ms, the same as its bundled copy. The `driver_command_results` table stays untouched in existing databases and is no longer created in new ones.
- 3ffe9ac: Pressing Keep on a driver draft as its countdown ends now waits for the expiry already running, and answers that no draft is running if the old driver was put back, instead of reporting "kept" for a draft that is gone. When the bundled Energyplan worker does not match Core, the error now says to run `ftw update` or reinstall the release, instead of pointing to an Update Center that no longer exists. Plans, history, charts and backups otherwise behave as before: this release removes storage, planner and backup code that no running site reached.
- 3a05fe7: Native installs update and roll back as before with `ftw update`, `ftw rollback` and the API, and Docker 0.x still updates by changing `FTW_VERSION`; the code for the old Docker update sidecar is gone from Core. A native update now refuses a release that changes stored data before it downloads anything, and a download that stops receiving data fails after a minute instead of being reported failed while it keeps running. The version check reports `install_ready` instead of `sidecar_ready`, `FTW_SELFUPDATE_ENABLED` no longer has any effect, and the unused `POST /api/version/snapshots` and `POST /api/version/rollback` endpoints are removed; `ftw status` still lists rollback points an older Core left. Release packages no longer carry the `forty-two-watts` alias or the direct-layout `deploy/ftw.service` unit.
- 0588a54: Fix Linux archive creation when resuming an old 2.x repair release with workflow code from master. Read binaries and runtime files from the 2.x tag and restore the archive aliases and checksums that stable publication requires.
- 399fdf7: The EV charger picker reuses your saved Easee or Zaptec password only for the provider's own server or the address you saved; any other address must be given the password again. The house password can no longer be turned on for the first time through the app; that is still done on the box. With the house password on, the OCPP charger list, which shows charger serials and RFID card tags, needs the password like the other Settings reads. Home Assistant number commands that are not a finite number are ignored and logged instead of being saved. A Home Assistant bridge that fails to connect at start now stops retrying instead of connecting later in a half-working state.
- 8a29ee2: Self-tune now sends its step commands only to the batteries FTW controls. Chargers, meters, PV inverters and telemetry-only batteries no longer receive battery commands during a run, so an EV no longer stops charging and those drivers are no longer marked faulty for five minutes after the tune. Each step still passes the fuse guard, the fuse-saver and the battery's power and SoC limits, so a self-tune can no longer push the site past its main fuse. Starting a self-tune now refuses any name that is not a controllable battery, and any battery named more than once.
- e343d44: A box moving from 2.x keeps its older chart history: Core no longer deletes Parquet sample days that have no hourly summary yet, and removes each one only after the background rollup has summarized it. A restart during the first history import resumes where it stopped instead of counting the imported samples twice, and a power cut while Core replaces its history file no longer leaves a box that refuses to start. Full backups now carry a copy of the price cache, so savings and cost history for past days come back after a restore. `ftw update` and the native installer flush the release and its receipt to disk before FTW starts, so a power cut right after an update cannot leave the launcher unable to start or roll back.
- 8d6da58: Settings › Weather saves the forecast provider and PV rated power you choose.
  The form showed `met_no` and 10000 W when neither was set, so accepting them
  changed nothing and Save kept no provider and no rated power: the site got no
  solar forecast. The form now shows what Core uses, no provider and an empty
  rated power, and a select whose stored value is not one of its options shows
  its default instead of the first option.

## 0.137.1

### Patch Changes

- 2184858: A device that runs the retired ESPHome DSMR driver entry `esphome-dsmr` moves to
  the release's `esphome_dsmr` at start, and its settings are saved; the two were
  the same driver under two names. An operator's own driver file of the old name is
  left alone. The bundled drivers come from srcfl/device-drivers 92adaf0.
- 2328385: FTW no longer reads Device Support driver packages. Drivers come from the
  release and from FTW's own signed driver channel, as before. A site that still
  lists a Device Support package source keeps starting: the source is removed
  from its settings with one warning, and a package that was active is switched
  off at startup so the release's own driver runs. A driver `control` opt-in has
  no effect any more; it is removed with a warning instead of stopping that
  driver from starting. The driver diagnostics report now names a driver
  installed from the channel as `managed`.
- dbdf5d6: `ftw status` no longer says a driver from the channel runs "until a release has
  it" when the release already has the same version; it says the version is the
  same as the release's.
- 9044826: When a release's newer driver runs instead of a kept older selection, a failed
  trial of another version now returns the device to the release's driver. Before,
  the recovery restarted a file that no longer ran and left the device stopped, or
  made the kept older version run. The kept version now offers "Use this" under
  Settings › Devices, so the owner can go back to it.

## 0.137.0

### Minor Changes

- 6c75162: Driver versions have one place: each device's Versions list under Settings →
  Devices. It shows the release's own copy, the signed stable versions and any beta
  newer than stable, each with a "What changed" link to the driver's history, and a
  button to check the signed channels for new versions. The device line says where
  the running driver comes from and whether a chosen version is kept across
  updates; `ftw status` says the same. Update Center and System no longer list or
  refresh drivers, and no new version lights up the header. Adding a device can
  fetch driver types the release does not carry, from the driver channel or, marked,
  from beta, in the same list.

### Patch Changes

- a04a4d7: An older driver version chosen on purpose now stays after a Core update. Only
  a newer version installed early is replaced once a release catches up. "Use
  bundled" works again for drivers whose bundled file spells the id differently
  from the channel (easee-cloud, easee_cloud), and installing such a driver
  reaches the running device without a restart. `ftw status` names the release's
  own version beside an override. The beta driver channel honours
  `device_repository.enabled: false`, and Update Center no longer offers an older
  beta driver as an update.
- 2487c90: A driver version picked under Settings → Devices is no longer lost when a Core
  update brings a newer copy of that driver. The release's newer driver runs, and
  if the update falls back or you run `ftw rollback`, the older release runs your
  picked version again. Going back from a newer driver version to an older one
  now counts as a choice and stays across updates. `ftw status` no longer credits
  a driver version to a device that runs your own file of the same name from
  another directory.
- 70f2563: A driver installed from the driver channel no longer keeps running after an
  update brings a copy of the same or a newer version. At the first start of a new
  release, Core retires such an install and runs the release's driver. An older
  version chosen on purpose stays until the next release. `ftw status` now lists
  the version each configured driver runs and names any driver that is not the
  release's own copy.
- fe0a02d: Every bundled driver now declares the same id and version as the signed driver
  channel, for example `sungrow` instead of `sungrow-shx` and `easee_cloud` instead
  of `easee-cloud`. Choosing a version under Settings → Devices now works for these
  drivers, "Use bundled" finds the release's copy, and installing a channel version
  reaches the running device without a restart. The driver inventory sent to
  Sourceful reports these ids. The bundled ESPHome DSMR driver is its real source
  again; its published file used to report a wrong id.
- f60d99d: A driver that has just started is no longer marked offline before its first
  reading. After every Core start, update or driver install, the watchdog sent the
  driver its autonomous default a second time, 2–4 s after the start; an Easee
  charger lost its charging current each time. A new driver now gets the watchdog
  timeout from its start, and one that never reports still goes offline after it.

## 0.136.4

### Patch Changes

- f447c9d: The bundled Easee driver (1.3.3) no longer reports an old change time for a
  steady charging power, so FTW sees the reading as current. The bundled drivers
  move to srcfl/device-drivers 489c937, which also brings nibe_local 1.2.0 with
  its optional, off-by-default solar surplus feed.
- a4a1bde: A car charging at a steady current is no longer stopped every three minutes.
  Easee reports power only when it changes, and Core took the unchanged reading as
  a stale charger and set it to 0 A, then started it again, all night. An old
  charger power reading now only affects energy accounting; a stale site meter
  still stops every charger. A stop that Core ordered itself no longer triggers
  a replan, which had fed the start-stop loop.

## 0.136.3

### Patch Changes

- ab9cc0a: A backup taken right after an update no longer fails on the state snapshot's
  journal. Every file of the snapshot family, cache.db and state.db's journal stay
  out of the archive.

## 0.136.2

### Patch Changes

- b6004ce: Backups leave out `state.db.snapshot`, its temp file and `cache.db`. The snapshot
  is a local copy of state.db whose rows the backup already holds, and a snapshot
  being rewritten during a backup made it fail with "no such file or directory".
  Archives also get smaller.
- ad0bdd0: When the optimizer worker is missing, FTW now says the release package's
  Energyplan worker is missing and that the built-in Go planner is used. It no
  longer tells operators to run an ftw-optimizer sidecar that is gone.
- 3679e3b: Planner diagnostics are kept for seven days again. Since history moved to plain
  buckets nothing pruned them, so state.db grew by about 30 MB a day and every
  backup copied the growth. Maintenance now deletes older snapshots in small
  batches.

## 0.136.1

### Patch Changes

- 3dcf95e: `ftw backup` no longer reports "EOF" when a backup takes more than two minutes.
  Backup creation, verification and download now outlast the server's write
  timeout; before, the archive was made but the reply was cut off.
- 78f51fe: The installer now says why it refuses: an older FTW points to "Coming from an
  older FTW" in the beta guide, and a login named `ftw` (common on cards from the
  old image) asks for another username. The Docker files use their own project and
  folder name, `ftw-local`, so they never mix with an older FTW stack.
- 7c4d286: On phones the notification bell sits beside the menu button with its count and
  opens its history on its own. "Run setup wizard" leaves the header and moves to
  Settings → System, which says that saving it replaces the current settings; More
  still links it.

## 0.136.0

### Minor Changes

- ba162ec: Ask why is removed: the Plan card question box, the header chip, the Settings
  fieldset and the `/api/assistant/*` routes. On first start, Core deletes the
  stored Ask why settings and OpenRouter key. Old conversations stay unused in
  state.db. The help report is unchanged and is again the one button under the plan.

## 0.135.2

### Patch Changes

- b80690b: Run FTW 0.x in Docker with `deploy/docker`, which builds a local image from the
  checksummed release package. `ftw status` no longer suggests `journalctl`,
  `systemctl` or the launcher where systemd does not run, such as in a container.
- 2ed228a: The Raspberry Pi image and its Imager listing are no longer built. A Pi runs
  Raspberry Pi OS Lite 64-bit with the installer, or FTW in Docker; cards flashed
  from the old image keep Docker 2.x until the guided migration.

## 0.135.1

### Patch Changes

- 6432947: `ftw update` and `ftw rollback` report health once it has held for five seconds. Right after a restart a device is briefly marked offline while Core replaces the reading from before the restart, so an immediate "Health: ok" could be followed by a degraded `ftw status`.

## 0.135.0

### Minor Changes

- 4e790d9: A native update now falls back on its own when the new release keeps crashing after it started: three stops without a clean shutdown within ten minutes, during its first hour, return to the previous release. `ftw update` then skips a release that failed on the box until a newer one is published; `ftw update --retry` tries it again. When Core does not start at all, `sudo -u ftw /opt/ftw/ftw-launcher -root /opt/ftw rollback` stages the previous release, and `ftw status` names that command. The launcher refuses unknown commands instead of starting Core, and refuses to write its files as root. `install.sh --refresh --tag <release>` replaces the launcher, the `ftw` command and the service definition, which updates never replace. `ftw status` and `ftw update` name a Core that is still waiting for setup, and interrupted downloads are cleaned up before the next one.

## 0.134.2

### Patch Changes

- 00f33fd: `ftw update` no longer prints the download step twice when Core restarts right after it.

## 0.134.1

### Patch Changes

- 1ea58de: A native update shows unpacking the new release as its own step. On a Raspberry Pi the download line said "24.0 MB in 12s (2.0 MB/s)" because the step also covered writing the release to the SD card. `ftw` progress lines now fit an 80-column terminal.

## 0.134.0

### Minor Changes

- 3981f1f: A native update no longer saves a local rollback point first, which took minutes on a Raspberry Pi with a large settings database; `ftw rollback` keeps the current data. `ftw update`, `ftw rollback` and `ftw backup` now show each step on a terminal with a bar, size, rate and time left, and close it with its duration; in a log they write one line per step. Core records every finished step, so a fast download still appears. Core refuses a download when the disk lacks room for the next release, and `ftw status` shows free space for releases and backups and any old rollback points that can be deleted. A new Core that migrates history while starting shows that migration's progress.

## 0.133.0

### Minor Changes

- ed40b94: A native install now has the `ftw` command on the machine: `ftw status`, `ftw update`, `ftw rollback`, `ftw backup` and `ftw support`. Updates on a native install are run there, by hand or from the owner's own automation; `ftw update` asks no questions, waits through the restart and exits 0 when the box is current. The web version panel on a native install shows the running version, a published release and the command, without update, rollback, channel or backup controls, and setup no longer offers an update. A native update that is slow to start is no longer reported as failed after five minutes. Starting a second Core on a port FTW already holds says that FTW is already running.

## 0.132.2

### Patch Changes

- 63b12b2: Settings no longer shows a second Easee password, and a newly added device is scrolled into view. Charging without a schedule no longer says the ready time has passed. A site with no devices does not show a legacy plan. The update dialog shows measured bytes, including when the total is unknown, and says when that measurement has stopped.

## 0.132.1

### Patch Changes

- 363a8c0: A live backup writes its temporary database in memory when that fits, so scratch commits on a Raspberry Pi no longer hold up a durable charging-goal save. The synced archive is unchanged.
- dfb54ff: Native migration keeps waiting when Core drops the API socket during restart, instead of treating that disconnect as a failed install and rolling back.

## 0.132.0

### Minor Changes

- a8f3fab: Install a verified native 0.x release on a fresh Linux host from an exact tag.
  The old one-line Docker installer is retired; existing installations remain
  untouched until the guided migration is ready.
- 7784ffd: Retire the old Docker installers and Docker-to-Docker migration commands.
  Existing sites stay on their installed version until the guided native 0.x
  migration is tested and published.
- 7b36d79: Add an operator CLI that shows full backup and native update progress, copies a verified backup to another computer, and pilots a guarded move from an older native systemd install to one exact 0.x release.

## 0.131.0

### Minor Changes

- 2ac7d33: Let a native Core stage and start a verified 0.x release, show its progress, and return to the previous same-schema binary. Keep data restore offline. Block 1.x and 2.x Core updates into another major release line while the guided migration path is built.
- 8ede8b9: Add verified Linux release slots and a native launcher for the planned 0.x install path. The running Core and Docker update flow stay unchanged until native update and migration checks are complete.

### Patch Changes

- e035250: Serialize direct binding installs so cleanup cannot remove a temp file another writer just created.

## 3.8.0

### Minor Changes

- 704c7cd: Calculate historical savings from the energy ledger. One comparison buys all use from the grid. The other is a blind self-use battery on the same solar: conversion losses, a small reserve, and stored energy counted at the import price. It does not trade on price and it does not curtail.
- bac41f0: Keep history as chart buckets and the energy ledger in one SQLite file. On boot, fold older cold bucket files into hourly rows, then remove those files and the retired raw database.

### Patch Changes

- bac41f0: Resume history archive work from saved progress, bound each maintenance turn, and let full backups pause maintenance. A stage that uses up its time budget stays pending and resumes, instead of being reported as a failure. A running archive query is cancelled with that same budget. Avoid repeated history scans and show archive and backup progress while preserving live writes and verified archive checks.
- 6c79443: Publish Linux arm64 and amd64 packages on beta as well as stable. Both use the same package builder and include Core, backup, web, drivers, Energyplan and the systemd service. Each package includes only its target Energyplan executable, with matching metadata and licenses. New releases no longer build Windows packages.
- 6855d85: Plan charging in periods at allowed current steps, using fresh charging state across replans. Favor runs of at least five minutes after departure energy and safety needs, allow a short final top-up, and avoid extra starts for tiny savings. Update the bundled Energyplan worker with joint EV cost decisions and faster tariff planning.
- a5f6f4d: Keep scalar history for seven days at ten seconds, 90 days at one minute and five years at one hour. Remove expired hourly summaries, yield maintenance to live writes and downsample charts in SQLite. Preserve recent imported archives, resume energy rollups and report the active SQLite policy. Include older hourly summaries in charts that also contain recent detail. Reconcile archive overlap and record each import atomically so retries and later rollups cannot count the same observations twice.

## 3.7.5

### Patch Changes

- f6afa4f: Require shared MAC or endpoint evidence before a driver update accepts a newly learned serial number. Keep missing identity evidence pending and reject conflicting hardware instead of accepting any stronger identifier.
- a86482c: Bundle Energyplan 0.4.6 so EV plans account for the import cost of charging pulses into solar surplus. Keep Core validation and fallback in place, with verified Linux ARM64, Linux AMD64 and macOS ARM64 workers.
- 89b51e3: Track completed EV session writes with a sequence number so equal timestamps or clock changes cannot trigger extra writes to disk.

## 3.7.4

### Patch Changes

- 3d347c2: Allow a driver update when the device first known by MAC (or endpoint) starts reporting its serial. That is the same hardware becoming better identified, not a swap; a different serial or MAC still rolls the update back.

## 3.7.3

### Patch Changes

- 8ef33c0: Keep dashboard rollups within their source range so a large recent history cannot make every retention attempt time out. Read summaries outside the live writer lock, preserve late rows on retry, and report a bucket that cannot fit its write budget instead of retrying it for hours.

## 3.7.2

### Patch Changes

- 14dd79f: On the Home Assistant app, **Restart now** re-execs Core in-process after a clean shutdown instead of exiting. Supervisor does not restart a stopped app unless Watchdog is on, so the old exit left FTW stopped until someone pressed Start.

## 3.7.1

### Patch Changes

- de7aaae: When the Sourceful price harvest is stale, FTW takes tomorrow's day-ahead from Nord Pool instead of filling the night with the ML twin.
- 30669ab: Keep the Home Assistant Plan sensor's attributes under the recorder's 16 KB limit: a compact, rounded 24-hour schedule in the entity and the full schedule on the `plan_schedule_json` topic. Home Assistant stops discarding the attributes and logging a warning on every plan update.
- 8acbfa9: A signed-in owner can save the car's charging schedule without a second Face ID. Login still uses a passkey. Minting access, replacing the whole config, and moving energy still need the extra proof.

## 3.7.0

### Minor Changes

- dc728c4: Save the Core update rollback point from the settings database and configuration only. History stays in its own file, which the update does not replace and a rollback leaves in place, so the step is bounded by settings size and no longer waits hours on a full history export that could not meet its deadline on a Raspberry Pi. Every update now takes a rollback point. Going back across a history-format change still needs a full backup made before that update.

### Patch Changes

- 646a52e: Every external data source now declares where in the world it works, and the
  Settings map says so before you commit to a location. `GET /api/data-sources`
  reports each source's kind, coverage area, countries and licence, plus an
  advisory `covers` verdict for the configured site (or an explicit `?lat=&lon=`
  preview). The Weather tab renders it under the location picker and refreshes
  as the pin drags, so a site outside Europe learns up front that price-driven
  planning has no source there instead of getting an empty price curve with no
  explanation.

  The registry's European price-country list is held in lockstep with
  `prices/zones.go` by a test, so a bidding zone added there cannot silently
  go missing from the coverage answer.

- 6af12e8: Let Cores before v3.6.0-beta.1 update without the full history copy that could not finish on a Raspberry Pi. Release notes now carry a fixed legacy state-schema marker for those Cores and a second marker with the real schema, which newer Cores read to refuse downgrades. The stable release guard checks both.
- 191dd88: Remove replaced Core, updater and optimizer images after a verified Core update, keeping every image a container uses and the rollback image. Beta boxes stop filling their disk with one image per update.
- 646a52e: The Settings location picker moves from Leaflet to MapLibre GL JS 6.9.0,
  vendored on the box: the map keeps the same OpenStreetMap raster tiles and
  attribution, but the UI now executes no third-party CDN JavaScript and the
  picker loads even when the gateway cannot reach the internet — the same
  policy as `/vendor/three` and `/vendor/ace`. Leaflet's now-unused copy is
  removed. If WebGL is unavailable the numeric latitude/longitude fields stay
  authoritative, exactly as before.

  Static assets are also served with pinned Content-Types instead of whatever
  the host OS's MIME table says: on a Windows host whose registry maps `.mjs`
  to text/plain, the browser (correctly, under `nosniff`) refuses the vendored
  ES module and the map dies with "failed to fetch dynamically imported
  module".

## 3.6.0

### Minor Changes

- b9d4ea0: Keep dashboard history at 10 seconds, then one minute and five minutes. Count energy and cost from the original observed intervals before averaging chart power, retain gaps and coverage, and preserve both through backup and restart.
- f9217d5: Store scalar measurements as 10-second summaries for 24 hours, one-minute Parquet for 30 days and five-minute Parquet for two years. Preserve counts, extrema, last readings and original energy observations. Verify and resume old archive conversion before removing source data. Keep dashboard energy and cost integration on its existing path. The state schema upgrade requires a matching full backup for rollback.
- 2da8102: Support charging to the car's own limit as a distinct saved goal. Keep unfinished charging active after an estimated target or a missed deadline, retain the same session's deadline across restart, and preserve explicit percentage goals and safety limits. Clients must check Core support before offering this goal.

### Patch Changes

- c48f3fb: Keep backup verification and restore working from read-only sources. Reserve space for cold history and every database copy that coexists during verification before starting an export.
- 0b2baef: Keep EV session and battery-model disk writes outside the control loop. Confirm saved choices only after a durable write, keep pending writes bounded, and preserve manual Stop across queued updates and restart.
- c48f3fb: Let the offline backup helper copy large histories without the live 100 ms pause that made a two-hour export deadline unreachable. Keep live backup yielding between copy batches, and refuse to start when the destination cannot hold the raw export, compressed archive and verification extract. The Raspberry Pi durable-goal latency requirement remains open in #1246.
- 792cd21: Show simple forecast status and recorded learning days in More. Put model diagnostics and relearning behind Details, remove misleading training-quality bars, and require an explicit health check before showing Healthy.
- 19ab0ea: Keep live storage responsive during archive and history maintenance. Bound write transactions, retain completed forecast observations for retry, and expose current storage and forecast health with failure history for diagnostics.
- 2390e61: Let users choose the car's charge limit in their charging goal while keeping existing percent targets unchanged. Show pending saves separately from saved state and write failures.

  Show the current battery level and car limit with their sources, add readable charging windows, and include all cars in the household plan and overview.

## 3.5.3

### Patch Changes

- e01ac3d: Keep history queries and live commits responsive during archive building. Protect only file publication and bounded pruning against readers, and release archive write locks before retrying database contention.

## 3.5.2

### Patch Changes

- a3e3921: Build the offline converter's sample time index after copying and verifying the rows to reduce SD-card writes. Keep the primary key throughout the copy and require the time index before publishing the converted history.
- 4675122: Stop history admission and background work before draining the accepted queue. Give the whole queue a separate shutdown budget, finish deferred cleanup on restart, and report an incomplete drain through a failed process exit. Allow 60 seconds for container shutdown during updates and restarts.
- 6e9cb45: Copy numeric DuckDB history in larger bounded batches to reduce migration time on Raspberry Pi storage. Keep full readback checks and resume interrupted conversions from the saved row cursor.

  Keep state read-only until the verified history is selected, so an interrupted converter cannot change its own source through a SQLite checkpoint. Treat absent and empty SQLite WAL files alike while still checking every nonempty WAL.

- 84778bc: Keep forecast and model IDs valid when a software update changes gzip encoding. Compare bounded, verified record contents and retain the original archive bytes. Changed or corrupt records still fail validation.
- ed17cf6: Read hourly history summaries before taking SQLite's write lock. Bound each read and write so a slow backfill cannot monopolize live telemetry commits; incomplete backfills keep using raw history.
- 51fbcf7: Build hourly history in small batches that follow the primary index. Save progress with each committed batch, resume after timeouts and restarts, and expose unfinished work separately from raw-history migration. Keep live writes and late samples ahead of background work.

## 3.5.1

### Patch Changes

- 18c8022: Keep charger measurement times when estimating EV energy. Use fresh power between delayed session-counter updates, reconcile overlapping energy once, and retain the estimate through a verified session restart. Missing or older counters no longer reset a confirmed battery level. Expose the estimate source and measurement ages.

  Match Easee pauses to the current vendor session even when sessionEnd is populated. Bound power estimates to its reporting cadence. Replan when a restored EV level differs from the active plan.

  Show when a stopped charge has reached its target, and distinguish an estimated battery level from one reported by the car.

  Pause dispatch when charger power is unavailable and retain spent pulse energy across recovery. Compare EV progress with the allowed duty curve. Bound progress checkpoints to 30 seconds or 30 Wh, with immediate saves for stops and user corrections.

- 76bf6c4: Return history storage to SQLite and Parquet. Store goals and charging state in a separate database, preserve older summaries, verify archives before pruning, and bound history reads and backup writes. DuckDB beta installations use a separate offline converter that keeps their original history files. Block image-only rollback to an older history format. Send known EV safety stops before session persistence.

  Resume the first SQLite history binding after an interrupted save, while rejecting unrelated history files. Read retained Parquet pages before marking a full backup verified, including files whose hashes match an already damaged source.

## 3.5.0

### Minor Changes

- fb6b118: Adopt AGPLv3 with a narrow Energyplan combination permission and expose source access. Commercial use of the AGPL-covered code remains allowed under its source-sharing terms. New Energyplan workers allow unmodified use with FTW only for a person's own private household. Free, noncommercial redistribution with FTW is allowed only for that household use, with the binary license and third-party notices. Other use or distribution requires a separate written Sourceful license, including commercial use, resale, paid installation/support and hosted or managed operation for others. Earlier grants remain unchanged.

  Commercial installations must arrange Energyplan rights or omit the restricted worker before upgrading, including through automatic updates.

- e5f281f: Optional Modbus TCP proxy. Other LAN integrations can talk to the device's one shared Modbus TCP session through FTW. Off by default; writes stay blocked unless you opt in.

### Patch Changes

- fc1c7af: Reserve an EV duty-cycle pulse at its legal on-power when sharing the fuse with optional battery charge. Keep house and PV forecast learning when only a charger package changes. Plan the current slot from the live house meter instead of a cold-start prior. Treat both-zero battery watts as the same 0.5C limit in planner and dispatch. Say when charging waits because the ready time has passed.
- 9e38fad: Ignore offline battery and PV watts when computing household load, refuse to
  discharge a battery that has never reported SoC, and require a fresh site
  meter before live PV curtail uses live load.
- 6716619: Include LICENSING.md in the Docker build context so beta images can copy it.
- e5f281f: Pin Energyplan 0.4.3. The worker can hit an EV energy target with a last-interval duty cycle, reports on-power and remaining shortfall, and prices partial charges as on/off pulses so Core accepts the plan.
- fc1c7af: Pin Energyplan 0.4.4. Binary chargers duty-cycle a remainder smaller than the on-step. Two EVs that share a tight import limit return a feasible plan with shortfall.
- e5f281f: Reserve scheduled EV charging before optional battery charge under the site limit. Preserve battery energy during idle arbitrage slots while retaining fuse protection.
- e5f281f: Use exact remaining EV energy in Core's reserve plan when Energyplan is unavailable. Reserve legal current and fuse headroom for a partial final interval, and report any energy that cannot be delivered before departure.
- e5f281f: Retry a failed charger resume while the same plug session still needs power. Count measured EV energy across power changes so a completed slot budget stays stopped, and keep snapped current below the fuse allocation.
- e5f281f: Pass configured EV phase and current limits into planning, including lower whole-amp steps that leave room for house load. Clarify that the fuse voltage is measured phase to neutral.
- e5f281f: Use the same charging-loss estimate for inferred vehicle charge and planning. Keep confirmed levels when restoring older saved sessions.
- e5f281f: Show the point forecast separately from the solar and household load values used by the plan. Remove the false zero-margin claim from the legacy PV residual and show any EV energy shortfall in a reserve plan.
- e5f281f: Score forecast history in small saved pages without blocking new measurements or model updates. Replay retained observations after restart to recover missing calibration evidence.
- e5f281f: Pause plan, heating, settings, and dashboard card polls while the tab is
  hidden, and stop Settings EV/System timers when the modal closes. Returning
  to the tab refreshes once, then resumes a single timer.
- 79d180b: Lua driver host: a missing `driver_command` is an error, a battery/PV/EV/V2X/heat-pump driver that can be commanded must implement `driver_default_mode`, and fingerprint probes cannot write hardware. A read-only declaration blocks dispatch before the command hook runs. The catalog now reads `auth_post_path`.

  Update the recovery bundle to the companion driver audit, including corrected telemetry freshness, read-only declarations, and the Easee safe default. Include the read-only Zaptec Cloud and Tesla Wall Connector drivers so their setup paths also resolve offline.

- e5f281f: Fresh site-meter data now makes Core trim curtail-capable solar when solar alone pushes export above the configured site limit. Core reports any overage it cannot remove without an unsafe zero-watt cap or control of unsupported solar.
- f2874ff: Preserve valid forecast learning across the beta.3 hash-policy upgrade and keep known driver battery limits when both battery overrides are zero. Use fresh, complete telemetry for the current household-load estimate.

  Bundle Energyplan 0.4.5. EV goals share site capacity across deadlines, retain safe partial plans when goals cannot be met, and reserve the charger's real pulse power. Report missing charge and executable pulse cost without a false optimality claim.

- bd7d76b: Add `sim-ocpp`, an OCPP 1.6J / 2.0.1 charge-point simulator covering the recorded Evify charger range. Tesla Wall Connector is listed but skipped: it has no OCPP.
- 42da9f2: Add an updater-then-Core upgrade script so a 2.x Compose site can move to a published 3.x pair without the orange Update hop.

## 3.4.2

### Patch Changes

- 8a069c3: Status and 1h charts read SQLite only. Live maintenance no longer writes or checkpoints the imported DuckDB archive.

## 3.4.1

### Patch Changes

- fb10547: Live 5m/1h charts read a small SQLite file. DuckDB keeps the archive and is no longer on the live write path.

## 3.4.0

### Minor Changes

- 5fdc678: Ellevio-style demand charges: set `price.demand_night_weight` (0.5) so 22:00–06:00 count at half in the same peak pool, all days. Weekday 06–20 remains the default.

### Patch Changes

- 34ba31d: Tag Energyplan demand hours with the local calendar day so top-N peaks cannot all come from the same morning.
- 6298aec: Pin Energyplan 0.4.1 Linux ARM64 and AMD64 workers. The pin includes demand-hour algebra, honest budget status, charging lattice, compact EV steps, and departure commitment. macOS is not bundled.
- baed0b8: Require only Linux ARM64 and AMD64 Energyplan workers in the native bundle. macOS is no longer a default or required worker host.
- 85ab0f7: Give a 193-slot villa (one battery and one EV) Energyplan's 5 s fleet budget so demand-charge sites are not left on 500 ms.
- 0a47785: Keep the site's load and heating priors until Energyplan has learned support for an interval. Include load uncertainty in planning margins before joint forecast errors are calibrated, including at night and on sites without PV.
- 6d8c9bc: Multi-day history charts use the hourly DuckDB rollup even when buckets are finer than one hour, so a 30-day series no longer scans raw samples. Shutdown flushes queued ticks. Forecast archive accepts a 256 KiB compressed issue so a 48-hour villa forecast can be stored.
- f69e16a: Live history keeps recording when a DuckDB commit misses its deadline, and today's kWh no longer counts a multi-hour hole as energy.
- 6069e50: Long-range history charts use an hourly DuckDB rollup so a year of samples returns within the request budget. Live ticks add to that rollup instead of rebuilding the hour, commit in 15 s batches to cut SD fsyncs, and reopen DuckDB only when RSS is high or it ran out of memory. Hourly work otherwise just checkpoints. `state.cold_retention_days` is read live so a cap can take effect without a restart.
- 8a6be0f: Settings no longer asks for a restart when you change retention, gain, tick rate, watchdog, weather geometry, price tariff, or planner SoC. Restart is only for process wiring: listen port, database path, price provider, planner engine, OCPP, EV charger, nova, and app uplink.

## 3.3.1

### Patch Changes

- 0f092c9: After a verified DuckDB history import, hide the import UI on later boots and drop the leftover SQLite history tables and imported Parquet files. DuckDB keeps history; SQLite keeps configuration. A failed or interrupted import still keeps the original sources. Full backups still export portable SQLite history so restore and older Core can read it.

## 3.3.0

### Minor Changes

- 9f4b6b9: Pin Energyplan 0.4.0 and send its planner contract without öre field names. Slot prices go as price_per_kwh / spot_per_kwh in the same minor currency units as before. When a weekday 06–20 demand charge is configured, Core expands local clock hours (including DST), applies VAT, and attaches already-measured month hours. Empty demand_price_per_kw leaves planning unchanged.

### Patch Changes

- 5d56af6: Overview no longer squeezes a plugged-in car notice into a one-word-wide column, and a charger paused at 0 W is resumed when FTW offers current again.

## 3.2.4

### Patch Changes

- ac005c5: Use the running device's identity for energy counters. Wait for its known
  serial at startup so a temporary MAC or endpoint alias cannot count the same
  energy twice. Continue saving raw measurements while identity is pending.
- 9f6ed6c: Show database write errors in the history import banner. Explain that new
  history readings are not being saved and hide the import time estimate until
  writes recover.
- 9f6ed6c: Prevent history writes from exhausting database memory when several energy counters return after a long gap. Write each interval's five-minute buckets in one SQL statement while keeping history, samples, energy, cursor updates and retry receipts in the same transaction.

## 3.2.3

### Patch Changes

- 419c857: Show compressed Parquet source bytes, estimated progress, throughput, elapsed time and remaining time during history import. Report checking, importing, waiting for live writes and checkpointing separately; hide estimates when there is too little evidence. Skip the full SQLite row scan when its import already has a completion receipt.

## 3.2.2

### Patch Changes

- 2cfad06: A missing leftover config.yaml no longer starts the setup wizard over live
  Settings. Core reloads settings/config_v1 from the sibling state.db and rewrites
  the locator YAML. An edited leftover seed or a wizard document cannot replace
  Settings already stored in SQLite; only an old-Core rollback save is imported.
- 83412d1: Release retained DuckDB buffers after a failed telemetry commit runs out of memory, then retry the same queued tick. This lets live collection recover before the normal maintenance threshold and lets background history import resume.

  Increase the primary DuckDB memory budget to 256 MB so a full telemetry tick can reconcile the observed startup gap while history queries run.

- 3e2198c: Accept `FTW_API_TOKEN` on the LAN as the API token. With the house password on, a matching Bearer is no longer hashed as a password guess, and a mismatch no longer locks Settings for the household.
- 234cb3a: Bound Lua driver safety so a stuck poll, a huge watchdog override, or a
  redirected POST cannot leave hardware on its last setpoint. Every driver VM
  now drops `os.execute`/`io`/`load`, poll can be cancelled so default mode
  still runs, watchdog overrides cap at 15 minutes, and `http_post` refuses
  301/302/303 redirects the same way PATCH already does.
- de74740: Route periodic EV dispatch through OCPP, keep Lua loadpoint names off the OCPP allowlist, and bound HTTP read/write/idle time.
- 27ddfe7: OCPP charger power uses one accept rule for dispatch and forecast, so a
  stale, per-phase, negative, or energy-only sample cannot publish a phantom EV load.
  1.6 Available/unplug now zeros last power like 2.0.1.
- 7f734e6: Bind OCPP mTLS client certificates to the charge-point identity in the URL. A certificate signed by `client_ca_file` is no longer enough to claim another charger's id: the CN or DNS SAN must match, and a per-charger password remains an additional gate when one is configured.
- 9d7bb6a: Price-forecast hour-of-week buckets use Europe/Stockholm civil hours, so
  Nordic evening peaks land in the evening prior instead of 1–2 hours late
  under UTC indexing.
- 8e175ab: Score remaining slot time in the load rain-check and cap the Energyplan
  worker budget so a late-in-slot replan cannot burn a full solve that
  cannot be published.
- 36c3f12: Redact secrets in support-dump logs the same way Ask why does, including OAuth JSON and Bearer tokens, and treat authorization, passwd, credential and a bare auth key as sensitive in the redacted config.
- 7a43337: Restore soft rollback onto the configured database path, drop that file's WAL, and refuse a gzip snapshot whose CRC does not match.
- f9d90c5: Do not follow Web Push redirects, so a stored https subscription cannot bounce a notification onto the LAN.

## 3.2.1

### Patch Changes

- 715ec0f: Show startup and background history import progress, keep incomplete history visible, and resume the update view when another client starts the work.
- 715ec0f: Start live collection after importing the catalog and energy accounting, then move large sample archives into DuckDB in the background. Resume verified progress after an interruption, preserve live writes, and report incomplete history until every source is checked. Release native database buffers only between active SQL connections.

  Give Core startup more time and leave its image and data in place if readiness fails. Preserve the previous image ID before replacement. Check the updater before opening data, and stop with a clear message when an older installation needs to update its updater first.

  Keep catalog ID allocation safe after an abrupt process exit, and defer raw-history retention until import finishes.

## 3.2.0

### Minor Changes

- a62b082: Use embedded DuckDB for all time-series reads and writes, including the energy ledger. Keep SQLite for configuration and learned state, and retire the FTWDB shadow process.

  Core verifies the import of existing SQLite and Parquet history before starting control. Health separates queued ticks from durable commits. State schema 3 requires a full backup; returning to an older Core requires a verified full restore with the matching version.

### Patch Changes

- 6eadec3: Plan only the time left in the current price interval. Core, Energyplan 0.3.1,
  EV budgets and plan projections now share the same execution interval. Reject
  plans that cross a slot boundary before publication and retry from live state.
  Compare measured slot energy with the decisions that applied during each part
  of the interval so a late replan cannot rewrite the whole quarter's target.
  Support reports use the same observed intervals and distinguish execution-budget
  credits from measured battery energy.

## 3.1.3

### Patch Changes

- e3076a4: Use the telemetry snapshot time for live forecast observations so delayed archive writes do not mistake fresh readings for future data.

## 3.1.2

### Patch Changes

- 481cca7: Retry frozen forecast archive writes after a timeout or temporary database lock, and prepare compressed model snapshots before taking the SQLite write lock.

## 3.1.1

### Patch Changes

- 0b4b39d: Preserve the configured battery SoC window when installing, switching or restoring a driver. Apply the same runtime limits as startup without saving derived values over the operator's config.
- 8e6d090: Update the compiled planner to reject a PV maximum without a minimum control capability instead of silently ignoring the maximum. Valid requests keep their existing validation and planning behavior.

## 3.1.0

### Minor Changes

- a7f8f70: Plan sites with no home battery, several batteries or several EVs with the bundled Energyplan worker. Keep each asset's limits and energy target, validate worker identities and deadlines, and carry each battery's energy budget through Core control. Only count verified PV generation control, and stop using its plan when the driver or its health changes. Keep the previous plan for diagnosis when the fallback cannot represent the site.

### Patch Changes

- 522f29f: Drain queued FTWDB shadow history for up to two seconds on normal shutdown and update, after hardware stops. Retry lost acknowledgements with the same commit and report any unconfirmed ticks when the sidecar cannot complete the copy.
- d30576c: Show Updates from the mobile More page while the header menu is closed.
  Keep the backup section open and preserve its scroll position during creation,
  verification and completion.
  Let backup controls and timestamps fit the mobile dialog.
- a45fda4: Keep sites without a home battery unavailable when Core DP is selected, and report the same reason in planner diagnostics. Keep Energyplan available for those sites. Match the documented worker budget to the request: Core's PV downside adjustment does not add scenarios or extend the budget on its own.
- f9cb680: Keep official driver signature checks and read-only limits after repository names change. Use the trust recorded at installation and verify the saved manifest again; refuse an official driver if its saved manifest cannot be verified.
- a001d50: Keep each managed driver's metadata format through restarts and rollback. A
  Device Support package now requires its verified runtime policy even when
  control is not selected, its repository is removed, or its envelope is missing.
  Verified legacy installs retain their normal autonomous default. Older installs
  with no recorded format need matching verified metadata; restore their repository
  or reinstall them if that metadata is unavailable.
- fed3695: Check retained package metadata before reinstalling a driver from an older
  database. Reject a change to direct-manifest format while a package envelope
  remains, and require signed legacy metadata when its format is unknown.
  A rejected reinstall preserves the active artifact and rollback record.
- 2e77a0f: Restore startup and autonomous default mode for retained legacy v1 drivers after their configured repository is removed. Keep official signature checks and control-v2 trust requirements unchanged.
- 0a98614: Move focus into Settings when it opens, keep Tab within its visible controls,
  and let Escape close it. Closing Settings returns focus to its opening button,
  including the shortcut in More. The restart prompt keeps focus while open,
  blocks the background, and returns focus when Restart later or Escape closes
  the prompt. During a pending restart, focus stays in the prompt and Escape
  does not close it.
  Show restart progress only after Restart now starts the request.
- f2ae6c6: Match signed driver updates to the configured driver ID when bundled and repository filenames differ. Save the selected path, restore the bundled file by ID, and report fresh telemetry only for instances that actually restarted. Tell an open Settings dialog when it must reload the saved config before saving again.

## 3.0.3

### Patch Changes

- 48013fd: Restore and save rotated OAuth tokens before drivers start so myUplink can stay connected across Core restarts and updates.

  Apply signed OAuth rules to managed drivers, including official beta installs. Allow token exchange only at the declared path, block redirects, and let each driver save only its declared secret keys with bounded keys and values.

- d6da557: Close the FTWDB shadow connection after each durable batch so the next batch does not reuse a socket closed by the sidecar's idle timeout. This avoids repeated transport errors and delayed shadow copies during normal beta collection.
- 76f811b: Keep unchanged form defaults out of saved settings. Opening Planner and saving
  now preserves an unset SoC limit, including when saving from another tab.
  Show the planner's 95% default maximum instead of 90%.
  Keep an untouched driver profile absent when its choices arrive after the form.

## 3.0.2

### Patch Changes

- fbd29b5: Show the price for the current interval in the Energy chart. Respect quarter-hour prices and leave NOW unavailable when viewing tomorrow or a gap in prices.

## 3.0.1

### Patch Changes

- bd44d13: Keep Energyplan forecasts active and save their full archive when a rolling 48-hour plan contains 193 quarter-hour intervals. Include the current partial quarter and the final interval instead of rejecting the forecast and falling back to the legacy models. Keep the forecast size bounded.

## 3.0.0

### Major Changes

- faad896: BREAKING CHANGE: Remove the built-in CalDAV server, its API endpoints, calendar settings and calendar-driven charging and away events.

  Use loadpoint targets and ready-by schedules for future charging. Existing goals, calendar data, learned models and forecast archives remain in place. Older config files still load and warn when calendar support was enabled.

### Minor Changes

- 92ff96c: Add an optional FTWDB beta sidecar that copies committed live site history through a bounded memory queue. Keep SQLite and Parquet authoritative and report candidate gaps, errors and durable acknowledgements in health.
- ab1431f: Store settings and credentials together in SQLite, with durable commits before applying changes. Import YAML once and retain it as a database locator and recovery export. Remove background YAML reloads. Reject stale Settings forms and preserve the previous live settings on a failed write. Capture current settings in backups and keep forecast learning state unchanged.

  Mark the migration as state schema 2 so upgrades take a full backup. Returning to a YAML-only Core requires a matching backup restore.

### Patch Changes

- d8a9a2e: Restart solar-production or household-consumption learning after a lasting site change. Each action resets the selected primary model, its legacy fallback and error calibration, preserves measured history and the other model, and shows the new learning period. Saved reset intent survives a restart and prevents old observations from restoring the previous model.

## 2.17.1

### Patch Changes

- 336969a: Keep fresh measurements that arrive during a control tick in history and the household energy ledger. Check their age when taking the snapshot while preserving the tick timestamp.

## 2.17.0

### Minor Changes

- 74b5cb0: Correct weather interval timing, panel direction and forecast energy. Train household and PV models only on fresh, complete measurements. Keep grid limits separate from household demand and let PV learn its scale without a battery-based guess.

  Use the local Energyplan PV and load models as the planner's first forecast source, with no required panel geometry. Keep the previous forecast as a shadow and use it when the new model lacks a valid prediction or its worker fails. Save issued forecasts, per-signal sources and model state for causal comparison, report uncertainty by horizon, and add a read-only forecast evaluation command.

### Patch Changes

- 821a5f6: Build the updater on Windows while preserving Compose file ownership on Unix.

## 2.16.1

### Patch Changes

- 63185d0: Keep complete errors and backup paths visible when retiring Python, and find the installed updater even when its Compose service has a custom name.

## 2.16.0

### Minor Changes

- 8515c96: Remove the Python optimizer service, its release channel, update controls and runtime settings. Energyplan ships with Core and keeps Core DP as its validated fallback and comparison shadow. Older Python engine settings migrate to Energyplan. Core updates and fresh installations no longer need a Python sidecar; the updater can retire its old Compose wiring after Energyplan is healthy.

## 2.15.2

### Patch Changes

- 9271c3c: Update the compiled Energyplan worker to 0.1.2. It now plans from the real
  battery SoC below the reserve or above the charge limit, while keeping each
  step within Core's recovery rules. Low SoC no longer forces Core DP fallback;
  Core DP stays as the comparison shadow and reserve planner.

## 2.15.1

### Patch Changes

- e669eb5: Keep the latest Core DP comparison queued when a replan cancels the previous
  shadow. Cancellation no longer overwrites a comparison with a rejected verdict.
  Reject active zero PV caps until dispatch can execute them. Keep the Python
  PV-charge bonus aligned with Core in every mode. On hosts without a compiled
  worker, verify bundle integrity and skip execution tests; keep Core as default.
  Keep the release default when saving planner settings, and offer Energyplan
  and Core DP as explicit choices.

## 2.15.0

### Minor Changes

- e005853: Use the compiled Energyplan worker first in beta releases when no planner engine
  is set. Core validates its plan, then runs Core DP as a background shadow on the
  same downside PV input. Core DP remains the validated fallback, with a visible
  reason when it takes over. The worker and its license ship and update with Core;
  source stays private. Explicit core and python settings keep their roles.

  Reject EV plans above the battery limit and clip DP power at the operating band
  so fallback energy matches the power it schedules.

### Patch Changes

- f4cc89f: Accept sub-watt solver residue at a slot's grid limit so an optimizer plan at the configured fuse ceiling does not trigger Go planner fallback. Larger import and export violations still fail validation.
- 533179a: Go fallback plans are replayed against the same site-power and battery-energy identities as the mathematical optimizer before they can become the live plan. A true zero PV cap is now a distinct `pv_curtail_active` flag, so full curtailment is no longer serialized as “no cap”. A trajectory that cannot be reconstructed from the request is kept off dispatch.

## 2.14.1

### Patch Changes

- dc89136: The Devices card no longer has its own pencil editor for the car's charge level; the slider in the EV card owns that value (#1062). The card still shows the charge, now as one number with its source in plain words — "estimated", "from the car", or "pinned after the car stopped asking" — and, while a car is plugged in, a line saying where to change it. Two leftovers from an older EV power slider were removed from the dashboard script; they had no control on the page and nothing called them. The HTTP routes behind them are unchanged.
- 5801b4d: Keep unchanged drivers running when settings pass through the web API. Compare numeric values from JSON and YAML equally, including nested driver settings. Bound charger settings requests so a missing reply leads to a visible retry state.
- 8241ca1: Use Easee session evidence to retain a confirmed battery level across a restart only when the same active session is verified.
- 9bbc69d: Keep a confirmed EV battery level across restart only when fresh charger telemetry identifies the same hardware and charging session. Show when the level cannot be retained or the disk write failed. Changing battery capacity preserves the current level and its confidence.

  Treat a car declining current as a separate charging status. It no longer changes the estimated battery level to the target or sends a completed notification. Completion needs a fresh matched vehicle battery reading.

  A higher goal, an explicit retry or measured charging lets the planner resume after a prior refusal.

- 2e01f7f: Let the charging view save the usual car’s usable battery size without replacing other settings. Apply a saved size through the shared config path and keep the current charge level steady. A failed save leaves the previous size in use.
- 008ba8c: Explain when the charger’s own current limit reduces a request, without blaming the main fuse.
- 5e01da8: Add Pause charging and Resume plan beside Charge now, with status that waits for the charger to stop. Let users change battery size beside the current level. Explain whether that level survives a restart, and never call a car that declined charge full. Keep the request deadline active until the response body arrives.
- 0fe4c9b: Keep a changed charging request pending until the controller processes that choice and receives a fresh charger reading. An earlier command cannot confirm a new current or pause.
- c459d15: Notify subscribed phones when a car is plugged in. Ignore first readings and recovery after an outage. Charging notifications carry the charger identity so the app can open its status and controls.
- e7edd06: Explain when charging needs a new choice because the charger or connection could not be confirmed, including after reconnecting. Keep the message separate from confirmation that current has stopped.
- 87a7e80: Show when the current car uses a different battery size from the usual size just saved.
- a4979e5: Stop dispatching an old plan when its replacement fails, so a removed charging goal cannot keep charging the car. Keep the current plan during normal recalculation, require a successful new plan after failure, and preserve manual Start and Pause with the usual safety limits.
- aea554e: Add a charger without inventing an ID or pressing Save again. Charger settings apply on change, with errors and a retry beside the form. OCPP setup stays separate from cloud chargers.

  Charging feedback separates the FTW request, the charger's reported limit and measured power. Old charger readings cannot claim current charging. Manual current changes apply on release; Return to plan names the action that ends a manual hold. Charge level and schedule writes run in order, and failed requests stay visible.

  Keep the charging goal and solar rule together, with no mode tabs. Show when Charge now overrides them. Show the current slider only while manual charging is active. Opening goal settings does not send a command.

- 7e6dc2e: Guide the first charger connection from Chargers into the charger catalog and back after saving the connection. Hide the unrelated global Save button for charger autosave; keep explicit saves beside OCPP and shared-car settings.
- 7a31411: Keep the battery level entered while waiting when the same charger first verifies its session at charging start. Count newly delivered energy from that level and save it once the session is verified.
- 8f3b6b5: Keep EV power below the fuse budget when the budget falls between charging steps or below the minimum.
- cca809c: Save charging goals before applying them. If storage fails, keep the previous goal and return a clear error for both goal edits and removals. A successful retry applies and saves the new goal together.
- 27bf915: Bind a saved manual charging request to its charger hardware and verified charging session. Keep a saved pause on the same charger. When a prior positive request cannot be verified, pause and ask the owner to confirm instead of resuming automatic charging. Preserve explicit Start or Clear actions that arrive before the first charger reading.

  A running request also stops if the charger, session or loadpoint binding changes. A clear issued before telemetry survives another immediate restart, and concurrent Set/Clear writes preserve the order shown by the controller.

- 7085724: Show when a charging choice applies now but could not be saved for restart. Retry its save when fresh charger data arrives and clear the message only after storage confirms it.
- c0c5bfb: Preserve manual charging while the charger driver starts or has no reading. An absent reading no longer counts as an unplug. A confirmed unplug still ends the manual session.
- cf41766: Ask OCPP chargers for fresh hardware identity after reconnecting, with bounded retries for missing replies and a safe fallback when the request is unsupported. Pause an older manual Start when hardware identity is lost, keep an explicit Pause, and allow a new Start to bind to the next verified identity. Keep cable status unknown during a network interruption, and preserve the reconnect boundary even when it falls between control ticks.
- 6843ddd: Keep OCPP messages and command replies bound to the connection they came from. A delayed status or BootNotification from an older connection can no longer clear Pause or replace the current charger's identity. Check capabilities again after reconnecting.
- 51ce2f2: Show the connected car and its next action on the home screen, with a direct route to charging controls. Keep stale status visible until a fresh reading confirms unplugging. Let the user choose the displayed first goal without changing its time or battery target.
- 51024e6: Keep a manual pause until the user resumes or unplugs. Show when a pause is waiting for the charger and when it is confirmed. Keep manual charging available without a planner and enforce charger and installation limits on every manual request.
- 2e730b7: Apply an automatic charging stop only if the manual request has not changed since the controller checked it. Keep a newer Pause, Start or slider change, and give each explicit retry a fresh wait for the car to draw current.
- 212b045: Remove the active derived target when a charging goal is removed. The old deadline no longer drives the planner after the UI says the goal is gone. A separate Charge now request continues unchanged.
- a8eb067: Ask how to continue when an earlier charge request cannot be matched after restart. Offer Charge now, Resume plan and Pause charging without calling it a user pause. Keep actual power visible until a changed current limit reaches the charger.
- f73cd99: Confirm saved charging settings before calculating the plan. Show that planning is in progress and keep old charging windows out of that state.
- 8c33446: Mark the default EV battery level as unconfirmed. Ask for the car's level after a box restart instead of presenting a calculation from the default as a confirmed estimate. An entered level still applies on slider release and survives a settings reload.
- b67f07b: Save the solar charging choice before applying it. If storage fails, keep the previous choice and reject the change in both the box UI and Webapp. A retry can save and apply the choice once storage recovers.
- 08e117d: Keep an explicit charging pause across restart even before the charger reports hardware identity. A prior Start without matching session proof restores only a pause that needs confirmation. Use the current OCPP connection's boot identity, and retry failed saves when charger data returns.
- 7a7024b: Pause a prior manual request when a session counter resets, including when the previous session had no verified ID. Keep an explicit Start when the same uninterrupted session gains its first verified ID.
- cd07ddc: EV modal, Manual tab: after Charge now the line under the button follows the charger instead of repeating the request. It says that the amps were sent and the box is waiting for the charger to confirm, that the charger has taken the limit and the car has not started drawing, that the car is charging, that the charger offers the current but the car is not drawing it (with the charger's own reason, such as "EV not accepting current"), that the command stalled, or that the main fuse limits the charge right now — each with the time elapsed. The plan strip above the tabs says the same while a manual charge runs, so the charger's reason is no longer hidden behind the manual sentence. A refused Start (403, 404, 409) now reads as a failure with the server's reason instead of "Charging at 16 A".

  `GET /api/loadpoints` carries this as `manual` per loadpoint: `state` (`sent`, `accepted`, `charging`, `not_drawing`, `stalled`, `limited`), `started_at_ms`, `since_ms`, requested and commanded watts and amps, the charger's reported limit and reason. `POST …/manual_hold` answers with `started_at_ms`, and an Update of the amps keeps the first press as the start. `commanded_since_ms` says when the box's current order was first given.

- 2391dd1: Full backups now include managed drivers whose active links use absolute paths inside the data directory. The archive stores relative links so restore works at a new path. Links that escape the data directory or form cycles remain blocked.
- 3b66faf: Keep the selected optimizer image after updates and rollbacks by saving and checking its Compose pin. Report a failed pin write instead of a successful update, preserve other host settings and file permissions, and keep shell payloads containing credentials out of updater logs.
- 2391dd1: Restart restarts the existing container and keeps its exact image, including local test builds. It never pulls or recreates from a stale Compose tag. Core refuses the unsafe restart path on older updaters and explains how to update the updater.
- 7806f79: Stop savings database reads when an app request times out or is canceled, so the request releases its place for later app reads. Keep canceled calculations out of the daily savings cache.
- 99371b8: Keep driver paths consistent when settings are saved. Adding a charger no longer restarts other drivers with paths that fail to load.
- ab8f5ac: A surplus-only EV can take leftover PV while the home battery buys from the grid. Surplus-only is an EV policy, not a site-wide import ban: the car still cannot import, and the home battery still cannot feed the car.

  Core DP includes this change. Sites using the optional Python/HiGHS planner need an updated optimizer to produce the same allocation. Core DP does not require a new optimizer image.

## 2.14.0

### Minor Changes

- 50a0992: EV modal: one way to let the home battery help the car. "Boost from home battery" now lives in the EV modal, below the charging tabs: pick how much the home battery keeps in reserve and for how long, start it, and see why it stopped when the box ends it. The "Legacy site-wide battery cover" toggle is gone from the modal; a site that still has that older setting on sees one line about it there with a button to turn it off. The Devices card no longer carries a second copy of the boost form, only a line about an active boost.
- 173e32e: EV modal: the plan is visible at plug-in. Above the tabs the modal now draws the planned charge windows for the car on a 24 h track, with the energy in them, under the usual one-line status. Right below sits the car's current charge, which the plan is built from: drag it to the real value and let go, and the box replans and redraws the plan. The "Set current charge" button and the SoC editor in the Scheduled tab are gone. `GET /api/loadpoints` carries the windows as `plan_windows`, and `POST /api/loadpoints/{id}/soc` replans before it answers.

  Two fixes underneath, both seen on a real site: setting the car's charge level now clears the "session complete" latch instead of snapping back to the target on the next tick, and ten minutes of steady charging after that latch releases it, so the estimate follows the energy going in instead of sitting at the target while kilowatt-hours flow. `soc_source` reports `completed` when the latch is what pinned the value.

- 43e6723: EV modal, Scheduled tab: the schedule saves as you change it. Move the target, pick a time, tick Repeat daily or choose weekdays, and the box saves, replans and redraws the plan above; the status line says so. The "Set schedule" button is gone; "Remove schedule" is the one button left. Weekday chips are new on the box (the wire and the phone client already had them).

### Patch Changes

- 903c701: The app can now correct the car's charge level and turn PV-only charging on or off over the session. Two new command operations, `loadpoint.soc.set` and `loadpoint.surplus_only.set`, do what the box's own page does through the same code path, and the matching HTTP routes name them when the passthrough refuses them.
- f4430e5: "Also charge from PV surplus" on a scheduled charge now works. Once the home battery is at or above the threshold you set, spare solar is added on top of the planned charge. The planned charge itself is never cut back, and loadpoints set to PV-only behave as before.

## 2.13.1

### Patch Changes

- 62640a5: EV manual charge: "Charge now" runs until the car is full, Stop or unplug. It no longer stops at the schedule's target SoC. The SoC estimate is a guess on chargers that cannot read the car, and a Start that released itself the moment the guess sat at the target left the operator with no way to charge. The API also refuses a `release_at_soc_pct` the estimate already meets (409) instead of installing a hold that clears on the next tick.
- 384e2de: `GET /api/config` masks driver config keys whose names say credential (password, secret, token, api key, private key) even when the installed driver's catalog entry does not list them under `config_secrets`, and `POST /api/config` restores the stored value when the client sends the mask or a blank back. The installed copy of a driver can lag its source: a box served myuplink's `client_secret` and `refresh_token` in clear text over the LAN.
- 37df5fe: Raspberry Pi image: apply host OS security updates automatically (Debian security + Raspberry Pi archives via unattended-upgrades, automatic reboot off) and restore Docker's apt source on first boot so the engine can be patched at all; document that self-update never covers the host.

## 2.13.0

### Minor Changes

- e374e77: Ask why keeps earlier conversations. The box stores each thread, so a question asked from a laptop is readable from a phone and closing the dialog no longer throws the answer away. Open one from Earlier to read it or carry it on; the box keeps the 50 most recent.

### Patch Changes

- 711346b: Ask why streams the answer as it is written, shows each tool call while it waits, and keeps long replies inside the dialog. The reply renders as markdown — headings, lists and code, not raw dashes and asterisks — and a Stop button ends a slow model without losing the thread.

## 2.12.1

### Patch Changes

- b129a83: Ask why follow-ups keep the conversation, a closed dialog cannot steal a late answer, and pasting a key no longer forces Enable on.
- d464e47: Ask why can explain the current plan from a question under the Plan card, shows live progress in a conversation, and opens a GitHub issue with one filled text field.

## 2.12.0

### Minor Changes

- bd3ecdc: Ask why: paste an OpenRouter key and the Plan card can explain the live site and draft a GitHub issue. It uses read-only tools (help report, driver health, logs, current plan slot). A header chip appears when a driver is offline; clicking it opens Ask why. Off until enabled. Default model is openrouter/free. The helper never issues driver commands.

## 2.11.0

### Minor Changes

- ba64f5b: The planner now runs inside Core by default. The Go solver — measured
  within öre of the external MILP on real site snapshots and structurally
  immune to the relaxation failure modes the external stack needed guard
  rails for — plans against the per-slot PV downside at 201×401
  resolution. The Python/HiGHS optimizer is no longer the champion: with
  planner.shadow_python (default on) it runs after each replan as a
  comparison shadow on identical inputs, and every replan logs and
  records the terminal-corrected cost difference — the field evidence
  for its scheduled removal. Set planner.engine: python to keep the old
  arrangement during the transition.

  A battery that has drifted outside soc_min…soc_max no longer stops
  Core from planning. The planner starts from the nearest band edge,
  warns with the real reading and the difference in Wh, and records the
  unclamped value on the diagnostic as initial_soc_unclamped; the
  dispatch clamp and the driver's own floor still bound what any plan
  can ask the hardware for. A reading that is not physically possible —
  outside 0–1 — is still refused, and the previous plan stands.

### Patch Changes

- aa8bf39: Keep Manual… strategy buttons on the Plan card in simple view, open them when the live mode changes to a manual fallback, and mark a tap before the server confirms. Hide manual now stays hidden — the status poll no longer reopens the drawer — and a tap no longer flickers back to the previous strategy.

  A house left in a manual mode can start planning again: the Plan card shows "Use the plan" whenever the planner is not driving. It hands the battery to the planner mode this household's own prefs imply — the passive one unless battery export is allowed — and never grants export rights on its own.

## 2.10.0

### Minor Changes

- 82b069b: The forecast-trust slider becomes a real dial: 41 positions (0–2 in
  0.05 steps) instead of three, stored as the numeric safety factor the
  planner actually uses. With the per-slot PV hedge this is now a
  tangible control — each notch changes the share of every slot's own
  forecast uncertainty the plan holds in reserve, the hedge line updates
  live while dragging, and releasing the slider replans immediately.
  Existing three-step choices and the enum API field keep working; old
  clients read the nearest step.

## 2.9.0

### Minor Changes

- 5658cf3: The planner's PV-forecast hedge is now proportional per slot instead of
  one flat watt figure across the whole horizon: the PV model learns the
  relative forecast error online, and each slot's downside is that share
  of its own expected generation — large on variable cloudy days, zero at
  night, no longer erasing morning and evening shoulders or hedging a
  clear tomorrow with today's uncertainty. Measured against real
  snapshots the flat haircut cost 25–65 SEK per 48 h plan. Sites where
  the model has not yet learned the relative error keep the previous
  flat behavior.

### Patch Changes

- 1887965: A plan that rides the site's grid limit exactly is no longer rejected
  for solver float noise: the external-plan validator's grid-limits
  check gains the same ±2 W tolerance every other power check already
  had. Rejection discarded the whole plan and silently degraded the
  site to the fallback planner — observed in the field as
  "slot 34 grid_w 11040.000 violates grid limits" on an 11 040 W fuse.

## 2.8.0

### Minor Changes

- 44c62d1: The Plan card's forecast-trust slider always works now. An explicit
  `pv_forecast_safety_k` in config.yaml used to win over it and render it
  permanently disabled with a "config.yaml wins" note; the field is now a
  first-boot seed only — it maps to the nearest trust step once when no
  preference is stored, and the slider owns the live value from then on,
  the same stored-wins contract `forecast_trust` already had.

### Patch Changes

- 8f0c2f9: Planner parity fixes ported from the MILP formulation (#1020): the
  strict self-consumption bias clamps at zero price instead of
  inverting into an import bonus on negative-price slots; the PV-charge
  bonus applies in every mode (still bounded by live PV surplus);
  horizon mean prices are length-weighted for mixed slot lengths; the
  simulated plan starts at the battery's real state of charge instead
  of the nearest grid point; and replan diagnostics persist the
  arbitrage spread and PV-uncertainty inputs so a snapshot re-solves
  under the exact economics the replan used.
- 2a21b7f: The planner's DP grid resolution rises from 41 SoC × 81 action levels
  to 201 × 401 (about 0.4 % SoC and 24 W steps), closing most of the
  measured discretization gap to the external MILP; replans with an
  active EV loadpoint automatically derate to 101 × 201 to keep the
  extended state space near one second. Solve budgets were measured on
  the snapshot replay bench before raising the defaults.

## 2.7.0

### Minor Changes

- b824000: FTW now listens to what the car itself asks for. On an ISO 15118 session an
  OCPP 2.0.1 charger forwards the vehicle's own `NotifyEVChargingNeeds` —
  the energy it wants, when it expects to leave, and on DC its battery capacity
  and present state of charge. Core takes that as the session's truth: the
  reported capacity replaces the configured `vehicle_capacity_wh` (measured beats
  an operator's estimate of the car that usually parks here), the reported SoC
  re-anchors the session estimate, and the two together with the requested energy
  derive the target the planner sizes on. A departure time the car states becomes
  the loadpoint's target time, and one it does not state never erases the
  operator's own. Everything is session-scoped and reverts on plug-out, like an
  identified vehicle profile. The report is visible on `GET /api/ocpp/chargers`
  as `charging_needs`, and quarantine still applies — a pending charge point's
  needs are shown but never reach a loadpoint.

  An AC session states energy without a battery size, so no target fraction is
  derived from it; guessing one would feed the planner a number the car never
  claimed.

- b824000: An adopted OCPP charger is now a device like any other. It gets a row in
  `/api/devices` and under Settings → Devices, keyed on the vendor and serial
  from its `BootNotification` rather than on the name it dialled with — that
  name is one an installer typed and the charger's own web page can change, so
  persistent state keyed on it would not survive a re-commissioning. Rename a
  charger and the row follows it. A charger that reports no serial falls back to
  the dialled name, recorded as an endpoint so it reads as stable-until-changed.
  Pending chargers get no row: a device row says this hardware is part of the
  site, and quarantine says an unadopted charge point is not.

  `GET /api/ocpp/chargers` now also reports each charger's `serial` and
  `firmware`, and OCPP 1.6's deprecated `chargeBoxSerialNumber` is read when the
  current field is empty — shipped firmware disagrees about which to fill, and
  losing it loses the only stable identity some chargers ever report.

  The OCPP server's own settings — on/off, bind address, both ports, path,
  username and password — are editable under Settings → Chargers instead of
  only in `config.yaml`. TLS paths and per-charger credentials stay in the file:
  they are host filesystem paths and one secret per charger, set once at
  commissioning.

- b824000: The OCPP listener can now be pinned to one interface, served over TLS, and
  given a credential per charger.

  `ocpp.bind` finally does something. The library builds its listen address from
  the port alone, so the socket is unavoidably open on every interface; FTW now
  refuses the WebSocket handshake for a connection that arrived on any other
  address. That is an access control rather than a smaller attack surface — the
  port still answers a scan — and the docs say so.

  `ocpp.tls` serves `wss://` instead of `ws://`, ending the plaintext basic auth
  anyone on the LAN could sniff. `client_ca_file` additionally requires every
  charge point to present a certificate signed by that CA (OCPP 2.0.1 security
  profile 3). Half a TLS section is refused at startup rather than quietly
  serving plaintext.

  `ocpp.chargers` gives a named charge point a password of its own. On OCPP the
  basic-auth username is the charge point identity, so a listed charger must
  present both, and the shared password stops being enough to connect under its
  name — the impersonation hole the pending-charger quarantine could not close.
  It is opt-in per charger; anything unlisted keeps using the shared credential.
  Per-charger passwords are masked out of `GET /api/config` and survive a
  settings save, matched by charger id rather than position.

### Patch Changes

- b824000: Three fixes from running the OCPP central system against Sourceful's device
  simulator. Each one let FTW report a limit it had not actually imposed, or
  refuse a control that should have worked.

  **Charging profiles are sent as Relative, not Absolute.** FTW's schedule is a
  single period at second 0 with no end — "hold this limit until I say
  otherwise". Absolute expresses that only with a `startSchedule` timestamp, and
  while the specification says an absolute schedule without one is relative to
  the start of charging anyway, a charger that parses the missing timestamp
  strictly finds no valid start, treats the profile as not yet active, and
  answers **Accepted** while charging on at full rate. Relative carries no
  timestamp, so there is nothing to misparse — and nothing that depends on the
  charger's clock agreeing with ours.

  **A charger that refuses a charge-point-wide profile is retried on connector 1.** OCPP 1.6 permits a `TxDefaultProfile` on connector 0 — it is how a profile
  applies to every connector — but some chargers read the connector-0 rule as
  `ChargePointMaxProfile`-only and reject it. Rejecting means no limit at all, so
  one retry on the first connector is the difference between a charger FTW steers
  and one it can only meter.

  **Manual EV controls reach an OCPP charger.** Pause, Resume, Force start and
  set-current posted to `/api/ev/command` went straight to the Lua driver
  registry, which an OCPP charge point is not in — it dialled us rather than
  being dialled. They failed with `driver "<id>" not found` while automatic
  dispatch steered the same charger correctly.

- 4f6060d: Enabling the OCPP server from the Chargers panel now works on the first
  try: the username field carries the real default ("ftw") instead of a
  placeholder that validation then rejected, and saving an OCPP change
  honestly reports that a restart is required — the central system
  listener only starts at boot, so the previous "no restart needed"
  answer left the port silently closed after an apparently successful
  save.

## 2.6.0

### Minor Changes

- 87136d2: The EV modal names the exact clamp behind a paused charger instead of
  the generic "paused by the box": main-fuse protection (with automatic
  resume), waiting for PV surplus, stale site-meter safety hold — and an
  ongoing charge says when the main fuse is limiting its rate. Every
  dispatch branch now records why it chose the commanded watts, exposed
  as `commanded_reason` on GET /api/loadpoints ("plan", "no_plan_budget",
  "pv_surplus", "pv_surplus_pause", "fuse_limit", "fuse_cooldown",
  "site_meter_stale", "manual_hold", "wake_kick"). Prompted by a field
  report where the plan showed charging while the box sent 0 A and the
  operator spent the evening debugging cable and charger.

## 2.5.0

### Minor Changes

- 4082a64: The EV modal's Start button becomes "Charge now → target": the manual
  hold charges at the slider's amps and releases itself once the car's
  estimated state of charge reaches the schedule's target (80 % when no
  schedule is set), falling straight back to planned dispatch — pressing
  Start no longer overrides the planner for the rest of the session. The
  release target survives restarts with the hold, holds without a target
  keep the old pin-until-Stop-or-unplug contract, and
  POST /api/loadpoints/{id}/manual_hold accepts the new
  `release_at_soc_pct` field.
- 3d99dd8: The EV modal now says why the charger is or is not charging, and when it
  will: the next planned charge window from the active plan ("Charging
  planned 02:15–06:30, ~18 kWh"), an explicit "waiting for tomorrow's
  prices — PV surplus only until then" state when grid-funded planning is
  deferred past the published price horizon, "charger offers X kW but the
  car isn't drawing" with the charger's own reason when the vehicle
  declines, and a plain warning when nothing (schedule, PV-only, Start)
  will ever start a charge. GET /api/loadpoints carries the new fields:
  `plan_next_start_ms` / `plan_next_end_ms` / `plan_next_wh` /
  `plan_total_wh`, `grid_deferred`, and `commanded_w` / `commanded_known`.

### Patch Changes

- 940783e: Bundle easee_cloud 1.2.0 (srcfl/device-drivers#103): the driver now
  emits `request_active`, so Core can tell "the car has stopped
  requesting current" (Easee reason 50 / charging completed) from "the
  box paused it". This turns on three existing protections for Easee
  sites: the session-completion latch stops the planner allocating
  energy to a full car, a manual Start hold auto-releases instead of
  offering power all night, and the charging-interrupted notification
  stops firing on the car's own renegotiation bursts. The driver's HTTP
  transport is also pcall-hardened.

## 2.4.0

### Minor Changes

- bf2c142: Rename the Loadpoints tab and dashboard section to Chargers, and give it an
  OCPP panel: the exact backend URL to enter on a charger, live state for every
  connected charge point (vendor, dialect, vehicle, power, session energy), and
  the connected charge points offered in the charger-driver dropdown so an OCPP
  charger can be bound to the planner without editing YAML. Backed by a new
  GET /api/ocpp/chargers endpoint. Docs now recommend a DHCP reservation for the
  FTW host before commissioning chargers.
- c1bf48c: The planner now has a household preference object on the Plan card: follow-the-forecast (cautious / balanced / bold) and a battery-export permission (unknown / not allowed / allowed). Balanced is today's default. Unknown export does not sell from the battery. Sites that were on Active arbitrage must confirm before selling again. Settings keep house reserve on top and bury engine knobs; weather no longer asks for array orientation on the normal path.
- bf2c142: FTW now asks each OCPP charger whether it can be steered, and says so. Shortly
  after a charger connects, core reads its `SupportedFeatureProfiles` (1.6) or
  `SmartChargingCtrlr.Available` (2.0.1), records the raw answer, and shows a
  Control column on Settings → Chargers: "smart charging", "telemetry only" (with
  a warning explaining the charger will meter but never plan), or "not reported"
  for a charger that stayed silent. Also exposed as `steerable` and
  `feature_profiles` on `GET /api/ocpp/chargers`. The verdict is advisory —
  commands are still attempted, so a charger that under-reports its own
  capabilities is never locked out of control.
- bf2c142: Add OCPP 1.6J support so EV chargers connect to FTW directly instead of through
  a vendor cloud. An OCPP charger needs no driver: the protocol is vendor-neutral,
  so one server in core handles every charger that speaks it.

  Chargers dial FTW rather than the other way round, so there is nothing to add
  under `drivers:`. A charge point becomes a device on its first BootNotification,
  keyed by the last segment of the URL it connected to, and dispatch treats it
  like any other EV reading.

  This reinstates `go/internal/ocpp`, retired as unused in #578, and wires it into
  the process behind a new `ocpp` config section. It matters because Charge Amps
  has no FTW driver at all and every current model speaks OCPP, while Easee and
  Zaptec can be commissioned once through their vendor portal and then run with no
  cloud in the runtime path.

  FTW throttles, pauses and resumes an OCPP charger like any other EV charger.
  Every command is a current limit rather than a remote start or stop, because
  `RemoteStopTransaction` is unreliable on Charge Amps hardware — units
  acknowledge the stop and resume charging on their own, while a 0 A charging
  profile is honoured consistently and keeps the session meter intact across a
  pause. Below the IEC 61851 minimum of 6 A the charger is told 0 A rather than
  being rounded up to current the site fuse was not asked to carry.

  The server is off by default. Enabling it requires a username and password, and
  FTW refuses to start without them: the OCPP library builds its listen address
  from the port alone, so the socket is reachable on every interface and basic
  auth is the only gate. Keep the port closed at your router.

- bf2c142: OCPP charge points now start quarantined. A charge point that no charger entry
  (loadpoint) names connects as "pending": it shows on Settings → Chargers with
  its vendor, dialect and live state so it can be adopted, but its telemetry is
  withheld from the site — no DerEV reading, no driver health, no metrics — and
  it is never commanded. This stops any device that merely knows the shared OCPP
  password from fabricating EV load and steering dispatch (the DerEV sum
  suppresses home-battery discharge). Adopting a charger = adding a charger
  entry with its id as the charger driver and saving — charger entries
  hot-reload, so adoption and un-adoption take effect on the save.
- bf2c142: Serve OCPP 2.0.1 alongside 1.6J, so newer chargers connect without a driver too.

  Each version listens on its own port. A charger picks its dialect during the
  WebSocket handshake, before any message is sent, and the underlying library
  keeps one message handler per listener — so a single port cannot serve both.
  Set `ocpp.port_v201` to enable 2.0.1; leaving it unset keeps 1.6J only.

  Only the message encoding differs. Both dialects share one charger map, one
  telemetry path and one control path, so a 2.0.1 charger is metered, throttled
  and paused exactly like a 1.6 one, and dispatch cannot tell them apart.

  2.0.1 restructures the messages more than the names suggest: StartTransaction
  and StopTransaction collapse into a single TransactionEvent, transaction ids
  become strings, connector status loses its charging meaning, and meter samples
  arrive inside transaction events as well as on their own. The new handler
  normalises all of that back to the same charger state.

  OCPP 2.1 is not supported. No production-grade Go implementation of it exists:
  the library FTW uses covers 1.6 and 2.0.1 and has no 2.1 support, and the Go
  projects that do claim 2.1 are early-stage validators and emulators rather than
  servers. Adding it later is one more handler and one more listener; the
  version-neutral core does not change.

- a95a971: Tesla Wall Connector Gen 3 can be added as a local EV charger. The setup wizard and Settings → EV take the box's LAN address; FTW reads plug state, power and session energy over HTTP with no Tesla account. The wall connector cannot take a current setpoint — steer a Tesla through tesla_vehicle. Experimental until a live Gen 3 has been exercised.
- bf2c142: Vehicle profiles for chargers shared by several cars. A new `vehicles:` config
  list (also editable under Settings → Chargers → Vehicles) holds each car's
  battery capacity, identifiers and charging policy — PV-surplus-only and/or a
  target SoC the planner fills toward in the cheapest tariff hours. When an OCPP
  charging session identifies the car (the RFID idTag on 1.6, a MacAddress or
  eMAID idToken on 2.0.1), the charger switches to that car's capacity and
  policy for the session; capacity reverts on plug-out. A session matching no
  profile changes nothing — the visitor default — and the identity it presented
  is shown in the Chargers tab so it can be pasted into a profile.

## 2.3.2

### Patch Changes

- 0bcb0ed: "Show pairing code" works from a LAN browser again when no house password is set. The gate that sent owners to the box made sense only alongside the password: with the password off, the whole dashboard already accepts every LAN client, so the refusal blocked the household without slowing anyone else. Turning the house password on restores the strict rule — owner codes then require the password or the box itself. Promoting a phone to owner and the first pairing on an empty box follow the same rule.

## 2.3.1

### Patch Changes

- 203e8ca: A config with two `is_site_meter: true` drivers no longer stops the box from starting. The box boots with the first declared driver as the site meter — the same one older versions silently used — ignores the flag on the rest, and logs a clear error naming both drivers so the mistake is visible in the log and the help report. Saving such a config from Settings is still rejected. A driver install that accidentally added a second site meter used to crash-loop the box before the web UI came up, leaving SSH as the only way back in.
- 931ed6a: The pairing code — and the reason you cannot have one — now appears directly under the button that asked for it. Both used to render below the help paragraphs, usually under the settings window's fold, so pressing "Show pairing code" on a LAN browser looked like nothing happened while the answer ("making another owner is done on the box, or after the house password is on") sat unseen further down, styled like help text. Refusals are now red and the window scrolls the result into view.
- 0b85747: FTW now holds at most one Modbus TCP connection per device. Many inverters accept a single session and drop the old one on every new connect, so a second driver on the same gateway, a driver test, or a fingerprint probe used to knock the live driver's session out mid-control; they now share the one session, each with its own unit id, and the socket closes only when the last user is gone. When something outside FTW keeps taking the device's only session, the box now says so — a rate-limited warning names the likely cause instead of flooding the log with a reconnect line per poll.

## 2.3.0

### Minor Changes

- 7ac7be9: The phone app can now notify you when a device goes quiet or the house draws more than the fuse allows. Same thresholds as before (ten minutes of silence, thirty seconds over the rating) so a blip is not a lock-screen.
- 54f0163: Sourceful Zap can again read PV and battery from devices it already talks to, as an opt-in under Settings → Devices. The default stays P1/HAN only. The driver never writes.
- 53ca4ae: Zaptec Go, Go 2 and Pro can be added as a cloud EV charger. The setup wizard and Settings → EV offer Zaptec next to Easee; the same email and password list chargers on the account and drive current, pause and resume through Zaptec Cloud. The integration is experimental until a live charger has been exercised.

### Patch Changes

- 31742d7: Harden SI units and charging identities: SoC doors fold NaN/overflow instead of leaking percent or Inf, HA discovery slugs illegal driver names with a collision tag while leaving already-legal mixed-case ids unchanged, and synthetic history stores 0–1 SoC.
- bab685a: Modbus give-up recovery no longer reload-loops a missing driver file or a device that never answered, and a failed `driver_init` during that reload keeps the previous VM so default-mode still works.
- 33bd6ca: The weather location map loads again. OpenStreetMap's volunteer tiles now require a Referer, and the box was sending none.
- 983c7ab: A short Modbus network blip no longer leaves a battery or meter offline until the box is restarted. Drivers that skip a register after a few failed reads used to skip every register after a "no route to host" moment; the host now reloads that driver and resumes polling once the link is back.
- 5caddc1: The Plan chart reconstructs battery SoC from stored energy or battery power when a slot omits soc, instead of drawing a flat 0% line.
- db39491: The live stats strip and today's self-powered share stay honest when a meter or inverter is offline: no fake 0 W, and a day that already happened still shows its percentage.
- b1384b3: A meter that has stopped reporting no longer shows as 0 W balanced. Grid and house load go blank, and solar or battery that went quiet with it stay on the diagram as no data instead of vanishing.

## 2.2.1

### Patch Changes

- 77c9514: The phone app now shows EV charging as its own number, the same way the local page does. A charger that is drawing but cannot take a command no longer hides that draw inside "house", and the battery no longer discharges into the car when cover-EV is off.
- 9fdc46d: The house password can only be turned on from loopback inside the process. Saving Settings can no longer flip that lock through the whole config document. On Docker Desktop that means `compose exec`, not a host curl to localhost.
- e2187f4: An owner pairing code can only be minted on the box itself, or after the house password is on. The same gate covers promoting a phone to owner and the first pairing on an empty box, which would otherwise become an owner. A viewer invite still works from the LAN once an owner exists.
- 60fbf35: FTW now rejects corrupt, non-finite, and non-positive exchange rates before they can enter price data.
- 5adda2f: A hostname with no dot is no longer treated as local. If the driver catalog cannot be read, or a configured driver is missing from it, config secrets stay hidden. Driver test and fingerprint refuse loopback, localhost, and link-local targets on MQTT, Modbus, HTTP, WebSocket and TCP.

## 2.2.0

### Minor Changes

- f258a4d: Core stores power in watts, energy in watt-hours, SoC as 0–1, and PV arrays as rated watts. kWp and 0–100 percents remain only at UI, Home Assistant, appproto, calendar titles, and the forecast.solar URL. Loadpoint, calendar, vehicle telemetry, and V2X envelopes use 0–1 without `_pct` names. Pasting watts into the old kWp field is converted on config load. Heat-pump diagnostics emit W/Wh.

### Patch Changes

- 19f9264: An MQTT driver that stops draining its subscription no longer grows the inbound queue without limit. The buffer is bounded at 1024 messages, dropping the oldest half on overflow — the same rule the websocket and TCP capabilities already follow — so a stalled driver on a busy broker can no longer exhaust memory on the box.
- 810fef9: The dashboard escapes driver names and planner reasons before putting them in HTML, so a crafted name cannot run script in the browser.
- 1642fe3: Load forecast slots are hard-cut to the site fuse and cannot sit far below recent days. A 100 W overnight prediction on a lived-in house is lifted to the existing 25% prior floor before it reaches the planner.
- 762e135: When planning cannot start, the Plan view now says why — a missing battery, no prices, or the planner being off — instead of asking you to pick a strategy you already picked.
- f65007e: Public hosts now need the API token for diagnose, series, EV detail, driver list, fleet ping, and similar reads. The live dashboard (status, energy, prices, plan, loadpoints) stays open.
- 1642fe3: A PV forecast can no longer exceed the site nameplate. Pasting watts into array kWp (18960 W → 18960 kWp) is treated as 18.96 kW, and both the stored forecast and the plan are hard-cut at rated watts.
- b8cd2b6: A slew rate of 0 W/cycle no longer freezes battery dispatch. The limiter anchors on the battery's measured power, so a zero budget snapped every target back to whatever the battery was already doing and the site held that power until restart. Non-positive now means "no external ramp limit", the same as `slew_enabled: false`.

## 2.1.0

### Minor Changes

- 928c9d5: Optional `api.lan_auth` asks for a house password on the LAN before config, logs, dumps and writes. Off by default. Loopback and the phone app stay as they are.
- eec4c86: When LAN auth is on, the dashboard asks for the house password and keeps a session cookie. Settings → System turns the lock on and off.
- 60685f6: Core now actually sends the solar surplus to a driver whose Solar PV feed is armed. Every control tick computes the site's solar-attributable export — the smaller of live PV generation and grid export, after subtracting battery/V2X discharge so stored energy is never advertised as sunshine — and hands it, site-signed, to every driver whose operator enabled the write path (the `solar_pv` action, e.g. the NIBE S-series surplus feed). Dispatch runs behind the existing site-meter freshness gate: stale telemetry stops the feed and the driver's default mode / dead-man switch clears the device register. Standing refusals (pump-side enable still off) log once per transition instead of every tick.
- 60685f6: A driver's opt-in write path can be turned on from Settings, instead of by
  hand-editing two keys in config.yaml.

  Everything in the catalog reads. One driver can also write — the NIBE S-series
  solar surplus feed — and arming it meant setting `config.write.solar_pv` on the
  driver _and_ `capabilities.http.allow_write` on the host, neither of which the
  settings screen offered. An owner could install the driver from a card in the
  UI and then had no way to use the one thing it was built for.

  A driver now names its write paths in its `DRIVER` block
  (`write_capabilities = { "solar_pv" }`), and Settings → Devices grows a _Solar
  PV surplus feed_ panel on the drivers that declare one: a switch and the
  maximum surplus to report. A driver that declares nothing gets no panel and no
  markup, so read-only drivers are untouched and nothing about writing is written
  into their config.

  The panel keeps the safety properties the YAML had, where an operator can see
  them. One switch moves both gates, because holding one without the other never
  wrote anything anyway — the host refuses the verb without the grant, and the
  driver disables the feed without the verb — so a half-armed config reads as
  off. The feed will not arm without a maximum above 0: that ceiling is what
  stops a sign error or a telemetry spike from telling a pump there are 100 kW
  going spare, and clearing it disarms a running feed. What the pump needs at its
  own end — installer menu 7.5.15 set to read/write, its Solar PV input on —
  cannot be checked from FTW, so the panel says so rather than letting the writes
  fail silently as `read only value`.

  The local-API help text also stopped telling NIBE owners to enable the API in
  the myUplink app. It is generated on the pump's own screen; there is no app and
  no cloud account in that path.

### Patch Changes

- 1be6c0c: Active arbitrage can buy from the grid again while a surplus-only EV is plugged in.

  Surplus-only still keeps the car off the grid and still forbids feeding it from the home battery. Those two rules already stop "cheap grid laundered through the Pixii into the car". The extra rule that also forbade charging the house battery from the grid, for the whole time the car sat on the charger, is gone — including the automatic surplus-only that kicks in when the EV deadline is past published prices.

  Unpublished hours after the day-ahead cut-off no longer jump to the hour-of-week climatology (often 60–80 öre right after a 200 öre evening). They start from the last known spot and fade toward the typical curve over about six hours, so the planner does not skip charging on a price crash that has not happened yet.

  The load twin's overnight prior is 650 W instead of 300 W, which is closer to a current Swedish house on a cold start or a repaired night bucket.

- 359e080: The setup wizard now installs a discovered device by its self-broadcast mDNS
  (.local) name instead of its raw IP when the device advertises one, so the
  connection survives DHCP lease changes. When only an IP address is used, the
  wizard and device settings now tell the operator to reserve that IP for the
  device in the router's DHCP settings.
- d17141a: Startup no longer hard-fails when GitHub/GHCR is unreachable. `docker compose pull` fetches images from ghcr.io (GitHub Container Registry), and every start path gated `up` on it: `scripts/install.sh` (under `set -e`) aborted before `up -d`, and the Raspberry Pi first-boot provisioner retried the pull forever and never reached `up -d`. During a GitHub outage that left the box unable to start.

  The pull is now best-effort and the stack starts from the locally-present last-known-good images instead: install falls through to `up -d` after a failed pull, and first-boot brings the stack up on local images first, only reaching GHCR for a genuinely missing image. A truly fresh host with no local image still needs GHCR reachable — pre-baking images into the OS image is the follow-up for that.

- 3afa0b4: A brief GitHub outage no longer sticks as the last update-check error for hours. The checker retries 5xx and 429 replies a few times, does not cache a failed check, and the Updates dialog retries on its own and says Check for updates will try again.

## 2.0.0

### Major Changes

- 3de15a0: Home Link is removed. Remote access is the FTW app.

  **What you lose.** Every passkey enrolled with Home Link stops working, and
  there is no migration: the box is no longer a WebAuthn relying party, so those
  credentials now verify against nothing. The browser route is gone with them —
  your `<name>.home.sourceful.energy` address, the page it served and the relay
  behind it no longer exist. The local UI's Remote tab and the
  `/api/home-link/*` endpoints are gone. If you were reading your house from a
  browser away from home, that stops working on this release and the app is the
  only way back.

  **What you get.** One remote path instead of two. In Settings → FTW app, the
  box makes a short-lived, single-use QR code. It carries the box's key optically
  so no server ever sees it, and afterwards the phone reconnects on its own key —
  a photographed code cannot pair a second phone. You can remove one paired phone
  at a time from the same tab; removal drops its live session at once. The relay
  holds no keys and cannot read a frame, and the name the box joins under changes
  every hour, so the protocol carries no stable household ID. The relay still
  sees source IP, timing and connection continuity, which can correlate a
  household across those rotations. Nothing about local control, setup, history
  or fallback planning changes.

  An existing `home_link:` block in your `config.yaml` is ignored — the box boots
  without you editing anything. Home Link's rows in `state.db` are left where
  they are and authorise nothing. `ftw home-link-adopt` is now
  `ftw gateway-identity-adopt`; it does the same thing to the same files, and the
  machine identity it binds is untouched by any of this.

- 138d244: **BREAKING CHANGE:** Sourceful Zap in FTW is now the P1/HAN site meter only. The driver no longer ingests PV, battery or V2X from devices attached to Zap. If Zap lists an inverter, battery or charger, add that device in FTW with its own driver. Sites that used Zap as a proxy for those resources will lose that telemetry until they do.

### Minor Changes

- 8c84981: The box now counts itself. Once a day it tells Sourceful its FTW version and channel, which driver types it runs, roughly how much battery it has, its price zone and roughly how old the install is — enough to answer "of the boxes on beta, how many run sungrow", which is what decides where engineering effort goes.

  The ping carries no gateway ID, no key, no serial, no site name, no counter and no timestamp: nothing in the message says which box sent it. Values are bucketed rather than reported, the version travels only when it is a release tag, so a developer's build reports as unknown rather than as itself, and the send time is drawn fresh each day rather than sitting in one slot. A failed send is forgotten rather than retried.

  Driver names have their own rule, because a driver file is called whatever the thing that installed it called it, and anyone can install their own. A name travels only if it is on one of two lists, and neither list is the contents of a directory on the box. One is the drivers this build ships with, compiled into the binary from the bundled-driver pin rather than found on disk, so every box on a release carries the same list and nothing a running box does adds to it. The other is the box's own record of the install, asked file by file: did this exact filename arrive under a signature made with FTW's own key? Everything else reports as "other": a driver somebody wrote, a file copied into place, a file renamed afterwards, one from any repository but FTW's however carefully it signs its own manifests, and — until it is installed again — one that was already on the box before this release started keeping the record. Settings can say where installed drivers are kept, including inside the directory the bundled ones sit in, and it changes nothing: a directory can take a name off the second list, never put one on it. The one way through is editing the box's own database by hand, which this does not claim to stop.

  Two limits are stated rather than glossed over, in the package doc and on the screen. The six fields still describe a household, so a beta box in a small price zone with a big battery may be the only one of its kind; and Sourceful sees the address the box sends from, as any website does. The payload is what this design makes useless as an identifier, not the connection. The Fleet statistics panel in Settings shows the exact message this box would send, built by the same call that sends it, so the claim is checkable instead of promised; while sharing is switched off that screen says nothing is being sent. On by default; the switch takes effect without a restart.

- 3de15a0: Pair a phone from Settings → FTW app.

  The box could mint an enrollment payload but nothing showed it, so there was no
  way to pair a phone at all. There is now a button that mints a single-use code
  and draws it as a QR, and a local-only endpoint behind it.

  The code is minted on request rather than shown continuously: a QR left on a
  screen for a week is a QR that everyone who walked past has photographed. It is
  never offered as copyable text either — the payload carries the pairing code and
  the rendezvous secret, so the camera is the only path it should take.

- 3de15a0: The box now speaks the FTW app's protocol for real. It mints its own Noise static key, a long-lived rendezvous secret and single-use pairing codes, prints them as the QR payload the app parses, and holds an outbound connection to the content-blind relay under a handle that changes every hour. The rotating handle removes a stable protocol ID; it does not hide the source IP, timing or connection pattern, which the relay can use to correlate a household. Up to four phones share the uplink; each gets its own encrypted session, and the box tells them apart by which one's key authenticates a frame, because the relay cannot say. A phone is let in by a pairing code once and by its own key thereafter, so reconnecting never needs a new code and a photographed code cannot pair a second device.

  The app link is on when an existing config omits the `app_link` section, so
  upgraded stable boxes join the supported relay without a manual YAML edit.
  `app_link.enabled: false` remains an explicit opt-out.

  `controlRev` now means something: it is a fingerprint of the site's controllable state, so it moves when the mode or a target does and holds still through the per-tick churn. A command that expected an older revision is refused, and a session that falls behind is resynced with a fresh snapshot rather than left refusing every command until it reconnects. Site mode changes from every door now go through one function, so none can arrive having set the mode without dropping the manual hold and resetting the PI integrator.

- 309f131: Add the FoxESS H3-Smart and 1K5 driver to the offline recovery bundle. Its telemetry and control paths have been tested on 1K5-HI-10-V1 hardware; H3-Smart hardware remains untested.
- bbc92ee: An EV charging schedule can now be saved from the app. The schedule gets its own route — `PUT /api/loadpoints/{id}/schedule` stores one, `DELETE` clears it — priced Configure where its sibling target route stays Actuate. The split is the point: a schedule is a standing instruction about future days, so one that arrives late is the same instruction, only later, which is what Configure means. The one-shot fields on the target route — target, soc, force_start — move energy now, so they stay on Actuate and the passthrough keeps refusing them. The on-box page keeps saving through the target route unchanged; both routes share one apply path.

  A schedule also learns which days it covers. `days` is a 7-bit mask, bit 0 Monday through bit 6 Sunday; omitted or zero means every day, so every stored schedule and every old client keeps its behaviour. Without it, "full by 07:00" on a work commute also charged for Saturday. The weekday is the household's, read in the box's own time zone: a deadline at 00:30 Saturday in Stockholm is still Friday in UTC, and skipping Saturday has to mean the household's Saturday. The stored time-of-day stays UTC minutes, so a DST change shifts the local deadline by an hour until the schedule is saved again; storing local minutes instead needs a migration and a UI save-path change, and is deferred on purpose.

- 007061d: Resolve device `.local` names, so devices can be configured by name instead of a DHCP-assigned IP.

  Go never resolves `.local` itself: it hands those names to libc only when cgo is
  available, and FTW builds with `CGO_ENABLED=0`, so a configured `zap.local`
  became a unicast DNS query to the site router and failed. That is true on every
  base image and every libc — shipping `libnss-mdns` changes what `getent` and
  `curl` resolve inside the container, not what this process resolves.

  FTW now asks the host's own mDNS responder, `avahi-daemon`, over its
  simple-protocol socket — the same daemon and the same socket
  `libnss_mdns4_minimal.so.2` uses, so a name resolves identically whether FTW
  dials it or an operator checks it from a shell in the container. Where that
  socket cannot be reached, FTW queries the LAN directly instead. The socket has
  to be bind-mounted, and under the Home Assistant Supervisor an add-on cannot
  mount arbitrary host paths at all, so the direct path is what makes the feature
  work there; it is also the default in Compose, where mounting a host runtime
  directory is left to the operator. A successful lookup logs which one answered.

  Every driver transport uses it — Modbus TCP, MQTT (driver and Home Assistant
  bridge), HTTP including TLS-pinned clients, WebSocket and raw TCP.
  HTTP and WebSocket requests to `.local` hosts bypass configured proxies so
  device credentials and control payloads cannot leave through them. Ordinary
  DNS names keep the configured proxy path.

  Resolution happens per dial rather than once at startup, so a device that moves
  to a new DHCP lease is found again on the next reconnect without a config edit.
  Answers are cached (30–120 s, following the record TTL where there is one) so
  reconnect loops do not flood the LAN. If every cached address fails to connect,
  FTW drops that unchanged entry and resolves once more. Failures are cached
  briefly so a device that is still booting is retried soon. A failed resolution
  logs `mDNS resolution failed` and names the mechanism, instead of surfacing as
  a generic dial error.

  Only `.local` names take this path; literal IPs and ordinary DNS names dial
  exactly as before. Multicast still has to reach the LAN, which the Linux
  Compose topology has via `network_mode: host`. Under `docker-compose.macos.yml`
  the container is bridged, so configure devices by IP there.

  Direct queries use each active multicast interface. IPv4 and IPv6 are
  supported; link-local IPv6 addresses carry their interface zone and unscoped
  answers are rejected. The resolver also rejects non-response DNS packets,
  wrong answer classes or families, invalid sources, and Avahi replies whose
  interface, name, address family or address does not match the request. mDNS is
  unauthenticated, so `capabilities.allow_unverified_local: true` for a driver —
  or `homeassistant.allow_unverified_local: true` for the Home Assistant bridge —
  gates whether FTW acts on an answer it obtained itself. It gates the resolution
  path, not the connection: without it a `.local` name still goes to the system
  resolver exactly as it does today, which is what keeps working installs working
  under Home Assistant, where Supervisor answers `.local` through its own DNS
  service. Host allowlists do not prove server identity, and a TLS pin does not
  bypass the gate yet. Literal IP and ordinary DNS endpoints are unchanged.

  Network scanning now reports the name a device answers for itself. It used to
  ask unicast reverse DNS first and only fall back to mDNS, which meant the
  router's label for the lease — `zap-000064963cd51edc.localdomain` on a UniFi
  network — was what reached the setup wizard, and the wizard fell back to the
  raw IP because that is not a `.local` name. Both queries now run together. FTW
  resolves every `.local` candidate forward, including reverse mDNS answers, and
  keeps it only when it maps back to the scanned address. This also covers
  responders that publish a forward `A` record without a reverse PTR, which RFC
  6762 makes optional. Unverified non-local names are still shown as display
  text.

- e29f8d7: New `sim-pcs` development simulator: a Modbus TCP server modeling a multi-rack commercial battery plant, one rack per Modbus unit ID, each with first-order power response, SoC integration with efficiency and full/empty cutoffs, and a documented SunSpec-style register map. A control HTTP port injects rack faults, comms loss and SoC pins so the upcoming plant module and e2e suite can exercise per-unit allocation and derating without hardware. Wired into `make build` and `make run-sim`.

### Patch Changes

- fb34584: The FTW app can reach the box's own HTTP API over its session, and the box now knows which phone is asking. An `api.req` carries a method, a path under `/api/`, a parsed query and an optional body; the answer comes back as a status, then chunks, then an end. It runs in process through the same handler the LAN listener serves, trust boundary included. This is a security improvement rather than a relaxation: that API is already served on the home LAN with no authentication at all, and this door is pinned to an enrolled device.

  Who is asking now exists as a value. `appenroll.Authorise` returns the grant it has always known — device, role, enrolment epoch — instead of throwing it away on a yes-or-no answer, and it reaches the HTTP layer on the request context, never on the wire: `api.req` has no headers field, so there is no client byte that could become a caller claim. `api.SecureMutations` becomes `api.Authenticate`, which keeps a caller a session already authenticated and mints a local owner for anything off the LAN. That second branch writes down what the LAN already is; authenticating it later is a change to that one branch, because every handler from here on reads `apiauth.From`.

  A viewer cannot write, and the box is what refuses it. `cmd` finally checks the scope its own operation table has declared since the day it was written and never read, so `site.mode.set` from a viewer is rejected with the mode controller untouched. Configuration through the HTTP door needs the owner role and a step-up.

  Every registered route names what it costs, beside the handler it governs, and the request's method is never consulted. The method is not asked because it does not know: `GET /api/caldav/credentials` hands out a password that is a write channel back into dispatch, and `POST /api/self_tune/start` pauses control and drives every battery through ±3000 W for minutes. Both read as ordinary from their verb alone.

  Anything that moves energy stays on `cmd`, naming the command to send instead where one exists — a command carries an expiry and the box revalidates against fresh state, and an HTTP request carries neither. Fifteen routes are local: their answer holds a credential or a whole file, or doing them needs somebody standing at the box, and the app is told so with `E_LOCAL_ONLY`. `POST /api/config` is refused for a third reason: it replaces the whole configuration, so a phone a year behind the box would silently drop every field it never knew about.

  The cost of naming every route is that a read view written in the app next year needs the box to have heard of the path. That is the direction worth being wrong in, and two things hold it there: `api.handle` takes the tier as a required argument, so leaving it out does not compile and an unknown value stops the box at startup; and a route that reaches the gate with no tier the gate knows is refused rather than served. The gate is one switch with a branch for every tier and a closed default — it replaced a chain of cases with no read branch at all, which is how a credential reached a shared viewer's phone.

  Revocation bites at once. The grant is re-read on every privileged request, so a socket cannot outlive a revoke, and tearing down a session now cancels the call it is making rather than only the next one. An answer in a media type the session cannot carry is refused before a byte streams, an oversized one stops at the ceiling and says it was truncated, and a handler that panics costs one request instead of the box.

- da6a101: Paired phones can be seen and removed. Settings → The FTW app now lists every paired device — a short key prefix with paired/last-seen stamps, most recently seen first — with a Remove that takes effect immediately: the key is forgotten and any live session is terminated with the reason the app already knows how to show. The stored device list gains timestamps; the old bare-key file still reads, so an update never unpairs a house. The count endpoint's "never a list" stance is deliberately reversed: this page can already mint a pairing code, the strictly stronger power, and without a list there was no way to lock a stray key out at all.
- 41324a5: The FTW app gets history, and the plan no longer kills the session. History tiles are served from the energy ledger over the app protocol — same tile geometry, ids and etags as the app computes, so unchanged tiles are never resent; mean power per bucket, MISSING where nothing was metered, retention gaps named instead of served as silence. The plan answer is truncated to the slots that fit the largest bulk bucket: the optimizer's 193 slots encode past 16 kB, and the encode error used to drop the whole session — which the app experienced as the box hanging up whenever the plan view opened.
- 450b2b5: The FTW app can be turned on from Settings instead of by hand-editing YAML. The app tab now carries a checkbox, and saving it raises the restart dialog the box already shows for settings that only take effect at startup. Because the uplink is connected at startup, what is saved and what is running can differ for a minute, and the tab says which of the two it is in rather than going quiet: the pairing button stays disabled until the box reports the uplink actually running, so nobody presses it and gets nothing back.
- 71b2be4: The FTW app can draw electricity prices. The box answers `price.get` over the app protocol with the slots covering a window, spot and total as whole minor units per kWh — rounded once, here, so the app and the box's own dashboard cannot end up disagreeing about what 18.7 öre is. `price.spot` is advertised only when a zone is configured and rows are stored, so a house with no price feed gets no empty chart instead of a broken one.

  An answer that does not cover the window asked for says so, at either edge or in the middle. Tomorrow's rates publish in the afternoon, a failed midday fetch leaves a hole, and a box that first heard from the market at breakfast holds nothing for the hours before it; all three come back marked stale rather than as a market that went quiet. A window is read eight days at a time — the price table is never pruned and the app derives its window from the phone's clock, so a wrong clock used to mean a query over every row the box had ever stored.

- fb34584: A household can share its home, and the box is what enforces the difference. An enrolment now carries a role — `owner` or `viewer`, from `contract/registry.yaml`, with the role table generated rather than hand-written on either side. A row loaded from a file written before roles existed reads as an owner, so an update never silently demotes every paired phone.

  An invite is not a new cryptographic object. It is the same single-use pairing code with a different role behind it, so the QR payload does not change shape and the app's scanner learns nothing about sharing: a guest scans what an owner scans and is told what they are in `hello_ok`. The role is remembered by the box and stamped when the code is spent, never carried in the payload, because a role its holder can edit is not a role. One code is live at a time, across kinds, so asking for a guest pass cancels a pairing code still on a screen.

  Two rules stop a household locking itself out, both in `appenroll` rather than in the API layer. The first enrolment on a box is an owner whatever code it used, because a box with no owner can never be administered again. The last owner cannot be stepped down through local Settings or an app session. An app session also cannot remove it; local Settings can, because the same page can pair a new phone.

  The app's last-owner refusal now carries a code as well as a sentence. The app owns every word it shows and needs a name to branch on. A 409 alone is a conflict and nothing more specific, so the app read a `code` key — which the API had never sent, leaving the one refusal a household can meet through the app as the one refusal it could not explain. The code is `E_LAST_OWNER_PROTECTED` from `contract/registry.yaml`, through the generated constant, never a literal at the call site.

  Sharing has no screen of its own: a guest's phone is a paired phone, so it is a row in the same device list, with the same Remove. Locking out a stray key and taking a guest's access away are one action. A role change takes effect on a session that is already open, because both doors re-read the grant on every privileged request — a demoted owner loses their writes at the next one and keeps the readings they still have every right to see.

  A household does all of that from the app, and the box decides what the app may hand out. These routes have two doors and the doors prove different things: the LAN proves somebody is in the building, and an app session proves a phone is enrolled while saying nothing about where it is. So a session sees the roster, invites a viewer and locks a phone out — gated on `ftw.members.read` and `ftw.members.write`, neither of which a viewer's grant carries — and making another owner, by minting an owner's code or by promoting a row, still needs somebody at the box.

  The role is no longer defaulted anywhere. A request that named none used to mint an owner, on the reasoning that a page which has not been updated should keep meaning what it used to mean. What that reasoning costs is a default that hands over a house whenever a field goes missing, and the field did go missing: the app sent its role in a query string this endpoint does not read, so every "invite someone to view" arrived here naming no role. It is a 400 now. What a caller did not say is a question, not a blank to fill in on their behalf.

  There is now a way back in without a camera: a code the box shows, `XXXX-XXXX`, forty bits in Crockford base32 so I, L and O fold back to 1 and 0 for whoever wrote down what they heard. It is redeemed where a scanned code is, inside Noise handshake message 1, so there is no new endpoint and no new carrier. It re-admits a phone that already knows this box; a phone that has never seen it still has to scan, because the box's own key travels only in the square, and the page says that rather than offering a path that cannot work. What makes forty spoken bits safe is not their size: it is minted only on the LAN, shown only on the box's own page, spent once, five minutes long, and burned by five wrong guesses. The counter is on the code and not on the caller, because an address-keyed counter would inherit the relay's own bug, where the documented TLS terminator makes the whole fleet one address.

- 393ecdf: Keep an idle FTW app relay connection alive when the relay sends its regular
  WebSocket heartbeat.
- 9d170ac: The box can now speak the FTW web app's client protocol. A new `appproto` package handles the handshake, the telemetry stream, commands and the dispatch plan: version negotiation degrades an old app to a frozen field subset instead of refusing it, telemetry rides a fixed-size lane that sends a tick even when nothing changed, source freshness travels in deltas so a device that goes quiet mid-session is visible immediately, and commands are separated into a receipt from the dispatcher and a result read back from the driver. Shared names — field ids, capabilities, scopes and error codes — are generated from `contract/registry.yaml` rather than typed out, and a test fails when the two drift. This is the protocol used by the app link in this release.
- dcfc1c8: The box can now speak the app's wire: frame codec, Noise IK responder and encrypted transport, in `go/internal/appwire`. Telemetry frames are padded to a fixed bucket and refuse to grow, so a 1 Hz stream does not leak the household's load pattern through its length. Unknown message types and unknown map keys are ignored in both directions, so an app pinned in a service worker degrades instead of showing a white screen. Verified against the official Noise test vector and against bytes generated by the app itself.
- 49f6369: Move the bundled-driver pin to device-drivers@f4ab266e. The recovery snapshot
  now carries the reviewed version bumps for CTEK API v1 and v2 (0.3.2) and
  Sungrow (1.5.8). These upstream changes only update driver versions; telemetry
  and control code stays unchanged.
- 16ddcf8: Cancel no-longer-needed direct-HiGHS solves in the Unix optimizer sidecar so
  the newest request can start before the old solve deadline.
- 5213dd5: Cancel Core's request for an older MPC replan as soon as a newer request
  starts or the service stops. Superseded Core work no longer falls back to Go
  DP or publishes a plan, shadow result, or diagnostic.
- 4b7ad49: Core now keeps a driver out of control when the driver registry has blocked writes pending a safe default, tracks refused battery, PV, and EV actions separately on hybrid devices, and prevents a wallbox resume from crossing a newer command, default, exclusion, or driver shutdown. Charger sends now have a deadline so one slow device cannot hold the other loadpoints' control tick.
- 836880d: EV charging is on the app wire. Field 10, `ev_w`, carries the summed charger draw — frozen in meaning like fields 1–9, conditional in presence like battery_soc: a site without a charger sends nothing and the app draws no EV node rather than a dead one. Charger drivers now also appear in the app's source table, so their freshness is visible. The energy-flow component gains a `static` attribute that holds every animation still — the FTW app sets it while showing a cached snapshot, because a moving particle is a claim that power is flowing right now.
- c3d3701: Promote the validated Core and updater beta images to stable without rebuilding them, while keeping the running release tag correct on both channels.

  Core 2.0.0 and its updater are the components promoted by this release. The
  optimizer keeps its independent release line:
  `ghcr.io/srcfl/ftw-optimizer:latest` remains v1.3.2, while optimizer v1.4.0
  remains on `ghcr.io/srcfl/ftw-optimizer:beta`.

- f9794cf: Make the bundled Huawei and Ferroamp Modbus hybrid drivers telemetry-only.
  Their former 0 W battery commands released the inverter to its own control
  instead of holding the battery idle. Ferroamp battery control remains available
  through its hardware-tested MQTT driver.
- 60057bb: Reject invalid MPC physics before either solver and keep the prior plan. Use one PV uncertainty snapshot per replan, and do not use the Go fallback while a battery is recovering into its operating SoC range.
- 5b9ec17: Reject invalid raw MPC fuse and export limits before slot clamping can hide them from solver input validation.
- 546c8b1: Make the box-to-app link faster and cheaper. The first telemetry subscription can travel with the hello, hidden apps receive the promised 0.2 Hz cadence, and the box dashboard stops its two-second status poll while hidden. History work no longer blocks other app messages and reads each tile from SQLite once. Large API answers stream through a fixed chunk buffer instead of repeatedly copying the remaining body.
- 71b2be4: The price chart can now be handed its data instead of fetching it. A `fed` attribute turns off both the request to /api/prices and the five-minute poll behind it, and `setPrices()` pushes a window in. The FTW app draws this same chart over its encrypted session to the box and has no HTTP origin to fetch from, so without this it would have to keep a fork — and a forked chart is one that stops matching the box's own.

  A slot fed with its own total is shown as sent rather than recomputed from the box's tariff and VAT, since the caller may hold different ones, and the subtitle says "total to import" rather than naming parts it cannot see. The dashboard is unchanged: without the attribute the component fetches, polls and labels exactly as before.

- c6b325d: Fleet statistics now live with the FTW app settings. Fleet sharing stays on by default for existing boxes and remains a separate switch, so it can stay on when the app relay is off. The panel still shows the exact daily payload and its privacy limits.
- f36cd79: Keep storage and meter direction guards when prices, PV rewards, or terminal values would let a relaxed optimizer profit from simultaneous charge and discharge or import and export. Retry a cost-neutral hidden storage cycle with a direction guard, and keep progressive hedging off mixed-integer models.
- 6f01e77: Show the single bundled FTW version in Settings → System when running as the Home Assistant add-on (`FTW_BUNDLE=home_assistant_addon`), instead of the per-container Core/Optimizer breakdown and update buttons that Supervisor-managed installs cannot use. Keep the global update badge hidden when self-update is off, even if component status arrives after the disable response.
- b8cb4ad: The help report now shows the latest accepted plan ID and the plan ID used on
  the last battery control tick. It flags a mismatch instead of mixing two plan
  revisions without saying so.
- 152dc84: Give HTTP drivers a hardware-stable device identity. An HTTP driver's MAC was
  never resolved, so a LAN device that had not yet reported a serial fell back to
  no identity at all and its persistent state (battery model, RLS twin,
  calibration history) was orphaned whenever its address changed. The registry now
  ARP-resolves the driver's own configured address, exactly as it already does for
  MQTT and Modbus.

  Only the driver's own `host`/`url` is probed, never the merged HTTP allowlist,
  so vendor cloud endpoints are never treated as identity candidates. ARP lookups
  are also now skipped for addresses that provably cannot appear in an ARP table
  (loopback, carrier-grade-NAT/tunnel, multicast and broadcast), saving 150 ms of
  pointless dialing. Public addresses stay eligible, so devices on a segment with
  an ISP-routed block keep the MAC-derived identity they have today.

- 6cb3b82: Refuse to render the dashboard inside another site's page, and send nosniff plus no-referrer on every HTTP response.
- 121868a: Raspberry Pi Imager: the repository manifest now declares the hardware it
  supports, so the documented install flow reaches the FTW image instead of
  dead-ending on an empty device chooser.

  Imager 2.x opens on "Select your Raspberry Pi device" and builds that list
  solely from `imager.devices` in whichever manifest it was pointed at — a
  custom repository replaces the stock manifest rather than extending it. FTW
  published neither an `imager` object nor a `devices` array, so `HWListModel`
  bailed with "missing imager", the device list stayed empty, and **Next**
  stayed disabled: the OS list had loaded, so the offline escape hatch
  (`osListUnavailable && hwlist.count === 0`) did not apply. Nothing on the
  device step could be clicked and the FTW entry was never reached.

  The entry itself was also untagged. Imager keeps a `devices`-less OS entry
  only when the selected device matches inclusively, so a Pi 5 — which matches
  exclusively — would have filtered FTW out even once a device was selectable.
  `devices` is required by Imager's published schema for a direct-image entry.

  The manifest now ships `imager.devices` (Pi 5, Pi 4, and "No filtering") and
  tags the FTW entry `pi5-64bit` / `pi4-64bit`, matching the arm64 image it
  actually builds. Both workflows that publish the manifest assert the two
  lists are present and agree, so an entry tagged for a device the chooser
  never offers fails CI rather than shipping unreachable.

- 91ae207: Keep the newest MPC replan when solves finish out of order. Each request now
  keeps its mode and reason together, and an older result cannot replace a plan
  started after it.
- cecb4d3: The FTW app can charge the car. Two new command operations go through the session's door: `loadpoint.hold` pins a loadpoint to a fixed charging power — the same manual hold the operator UI installs over HTTP — and `loadpoint.boost` lets the house battery boost the car under the same bounded lease the HTTP route grants. `clear` releases a hold and `cancel` withdraws a boost, each a distinct signal rather than a zero setpoint, because 0 W is itself a valid hold that pauses the charger. Both ops sit behind every gate the door already holds — expiry, revision, guards, idempotency, scope — plus the dispatch block, since both move energy and stale meter data stops dispatch through this door like any other.

  One code path, not two. The ops call the very controller methods the HTTP routes call, validate the boost lease with the same function the HTTP route answers 400 from, and share the hold-duration cap through a single constant in the loadpoint package. The result reports what the box reads back — the power actually held, the boost actually running — never the echo of the request, and anything applied pushes a fresh plan so the app is not left showing the old intent beside the new state. A box with no loadpoint controller answers `E_UNAVAILABLE`, the session's word for the 503 the HTTP routes give, and `der.ev` stays unsaid so the app hides the buttons rather than drawing dead ones.

- 55d7f37: A mode change from the app is confirmed as soon as it is applied. The forced replan runs off the command path: the Python optimizer can take longer than the app waits for a result, so a change that had already been applied and read back was reported "unconfirmed" purely because the planner was slow. The replan keeps running under a context that survives the session, so a phone dropping its socket right after tapping cannot abort it.
- 6947210: Keep the hourly weather row that covers the current MPC slot, prevent pre-forecast PV carry-forward, and keep cloud fallback on the nearest row.
- c095702: Record the source and local availability of each MPC slot's price input and weather row in diagnostics.
- 1bab766: A box can turn notifications on again when its ntfy is only half-filled. Web push is engine-owned now — keyed by the subscriptions a phone stores, not by the `provider` field — so "notifications on, no provider configured" is a real, working state. But a box carrying the old default (provider `ntfy`, server `https://ntfy.sh`, no topic — the shape most boxes have) was refused at the door: enabling notifications answered `notifications.ntfy.topic required`, and web push could never reach the phone.

  The one ntfy setting nothing works without is the topic; it has no default, and nothing publishes without it. So ntfy counts as active only once a topic is set. Below that it is inactive, not an error: the box enables notifications and delivers over web push, and `NewProvider` installs no ntfy transport that would fail every send — it logs the inactive ntfy once, so the drop is warned rather than silent. A topic with no server to carry it is still a mistake, and still refused. A box that genuinely set both keeps sending over ntfy exactly as before.

- 120278a: Optimizer backtests now compare one causal first action per non-overlapping measured interval. They no longer add overlapping horizon costs, exclude PV-curtail cases that replay cannot model, and label measured-data grid-cost repricing as a counterfactual rather than delivered savings.
- 15acbd1: Bound each optimizer request to one worker deadline so expired queued work no longer blocks newer plans or resets its budget between solver phases.
- d5f1744: Fix two optimizer result rules. The minimum arbitrage spread now applies only in arbitrage modes, so self-consumption and cheap-charge plans can serve load without an unrelated discharge cost. CVXPY plans that stop at the solver time limit now fail unless the solver reports an accepted optimal status.
- 31af437: Keep stable releases draft until their assets and paired Core/updater aliases verify, and preserve the installed release tag with Compose list-form environments.
- abb850d: Core now cancels blocked Lua work, read-only HTTP, or sleep before it runs the driver's autonomous default. Mutating HTTP stays ordered until the host transport returns, and a dedicated default queue keeps the safety request ahead of stale control commands without calling one driver in parallel.
- 203434a: Deadband and holdoff fuse relief now starts from each battery's live power,
  stays within its command limits, and can cancel safe charge without draining
  an empty or discharge-blocked pack.
- 16d33fd: Preserve the last fresh SoC time across power-only and explicitly cached vehicle updates. Do not duplicate long-format SoC samples for those updates. Vehicle control now ages SoC from that observation time and rejects driver-marked stale data.
- 914eb74: Keep explicit zero battery charge and discharge limits disabled through dispatch.
- f55eaa2: The price chart is shorter in the FTW app on a phone. It kept the shape the dashboard uses, which is right for a page about prices and wrong for the app's Plan screen, where a sentence, the mode choice and the hour-by-hour timeline share the screen with it: the chart alone painted 247 px of a 375×812 phone, so nothing else was ever on screen with it. It now paints 151 px, and the whole price block has gone from 57 % of the viewport to 45 %. Only the viewBox height moves — the rendered scale comes from the width — so the axis figures, the NOW marker and the peak and low markers come out at exactly the size they did before. `fed` is what tells the app apart from the dashboard, and the dashboard's Energy tab is unchanged at every width.

  Fixed for both: the bottom y-axis figure lost its leading zero on a phone, rendering "0.00 ö" as ".00 ö". Each label is anchored just inside the left gutter and grows leftwards, and the gutter was a fixed 84 units while the phone's axis font is nearly three times the desktop one — so the widest label ran past the edge of the SVG and the browser clipped it. Even "335 ö" lost a hairline. The gutter is now measured from the labels the chart is about to write, which also covers the currencies whose unit is three characters wide.

- fdef0da: The price chart's tooltip now reads the day it is drawing. The chart shows the horizon its toggle selects — today, tomorrow, or both — but the tooltip looked its slot up in every slot the box had sent, so with **Tomorrow** showing, the bar under your finger was tomorrow's and the price beside it was today's. Both days start at midnight, so the clock time printed correctly over the wrong day's number: on a phone, a bar at the top of a 96 öre axis read "9.00 öre". The slots being drawn now travel with the geometry that hit-tests them, since those are the two things that have to agree.
- e6698eb: Require the same local-or-token check for config, logs, support dumps, device identity, integration status, notification history and local paths that already guards backups and CalDAV passwords. Live status, energy, prices and plan reads stay open.
- 434122a: Require remote API authentication before listing or downloading backups or revealing managed CalDAV credentials.
- 372ef5e: The box can reach a lock screen. A web-push provider joins the notifications engine — hand-rolled VAPID (RFC 8292) and aes128gcm encryption (RFC 8291) on the standard library, one keypair generated on first run beside state.db the way nova.key is — and the engine grows from one transport to many, so a household using ntfy loses nothing when the app enables push. Subscriptions are state, not config: `GET /api/notifications/vapid` hands out the public key and nothing else, `POST /api/notifications/subscriptions` stores a browser's endpoint against the phone that authenticated (never against what the body claims), and revoking that phone sweeps its subscriptions in the same breath. A push service answering 404 or 410 deletes the row it just declared dead. `PUT /api/notifications/rules` is the narrow rules write the passthrough can carry — per-type upserts that cannot wipe a setting their sender never knew about, which is why the whole-config route refuses to travel — and `GET /api/notifications/rules` shows the same document without the write's step-up ceremony: the effective set, seeded defaults when nothing is stored yet, rendered without storing anything.

  Three new facts can reach the phone, worded by `contract/push-catalogue.yaml` — the app's file, paired byte for byte like the registry, and the only place the box may take lock-screen prose from: the charging session completing (published at the loadpoint's own once-per-session latch, with the session meter's kWh), charging interrupted (only after ten steady minutes, a confirmed stop, cable still in, and never when the box itself ordered the pause — a plan parking the car through expensive hours pages nobody), and an update having installed (the first boot of a new version, once).

  And the one sentence the box cannot send about itself — "your box is out of reach" — it now writes down in advance: rendered from the catalogue, encrypted per subscription before it ever leaves home, and handed to the relay as dead man's rows the uplink claims on every connection. Each row carries its own VAPID Authorization header, signed by the box because the relay never holds the key, and re-signed every six hours while connected so the 24-hour signature is always fresh if the switch fires. The relay holds ciphertext it cannot read and posts it once if the box misses its deadline; a reconnect cancels the countdown, and a deleted subscription takes its row with it.

- c61f42f: The pairing QR can be scanned. The vendored encoder produced symbols no reader could decode above type 6: version information was never written, which the standard requires from type 7, and the timing line was drawn before the alignment patterns, so the centres that sit on row 6 and column 6 were skipped as already taken. Both faults are invisible — the symbol looks like a QR code and decodes as nothing. It stayed hidden because every payload the box had until now was short; the calendar link is a type 4, and the app pairing URL is 165 characters and lands on type 9. The settings tab also called the encoder as if it were a constructor, so it drew nothing at all. Covered by a test that decodes what the encoder produces, rather than counting modules — which is what the previous tests did, and why they passed throughout.
- daded6e: The contract registry now names the command operations. `site.mode.set` and `battery.hold` were hand-written twice — here beside the dispatcher, and in the app's simulator — with the scope each demands written twice more, and nothing compared the four. The registry's new `ops` block is the one place the pair is written down: the generator renders it as `RegistryOps`, and a test holds `defaultOps()` to it, the same arrangement mode tiers already have. Containment rather than equality, deliberately — the registry may name an op ahead of the box, and `battery.hold` is exactly that today: an app may say it, this box rejects it with `E_UNKNOWN_OP`, and nothing acts.

  The registry also takes in the last of the app's own error codes. Its header has always said every app-raised code has a home there; three did not — `E_NO_ACK`, `E_NO_ANSWER` and `E_BAD_BODY` sat in the app alone, outside the check that keeps prose and retry rules honest. They now sit in `client_errors` beside `E_RESPONSE_TOO_LARGE`. The box generates nothing from that block and must never send one of them; the copy here exists because the file is one file in two repositories, byte for byte.

- e45cc62: Reject EV charge targets with a negative deadline slot so the primary and fallback planners cannot interpret the same input differently.
- 803ca06: Anonymous daily fleet reports now go to `relay.ftw.energy`, which keeps only daily totals for 90 days. Settings calls the feature fleet statistics, keeps sharing on by default, and lets the box opt out without a restart.

  The sender refuses redirects, refreshes the signed installed-driver list for each report, and shows the endpoint used by the running process.

- c9c7919: A household can get back to no phones paired, from the box's own page. Until now the last owner could not be removed at all: the device list drew a sentence where the Remove button goes — add another before removing this one — so a home that lost its only phone, or wanted to start clean, had no way down to an empty list from anywhere.

  The refusal was right about one door and wrong about the other. What it guards against is a phone emptying the roster from anywhere in the world: remove the last owner over a session and nobody can administer the box, and nothing done remotely can mend that. Standing at the box is a different position. Whoever reads that page is in the building, and the same page mints a fresh pairing code — the way back in is the button above the list. Refusing there protected nothing and stranded the household the rule was written for.

  So `appenroll.Revoke` now takes the presence of whoever is asking, and refuses the last owner over a session only. The decision stays in enrollment rather than moving up to a screen; what is new is that the box is told which door the request came through. That fact comes from the caller the box named when it admitted the request — a LAN caller is minted as a local owner, an app session carries the kind `app` — and never from a field a remote caller could set. Removing the last owner through the app is still `E_LAST_OWNER_PROTECTED`, the same sentence and the same code.

  Stepping the last owner down is still refused at both doors, the box's own page included. Removing the last phone leaves a list somebody at the box can fill again; demoting it leaves a list of phones that can only look, which is the lockout rather than a way out of it.

  The box's device list follows. The last owner's row carries the Remove button every other row has, and the warning lands where it belongs — at the press, saying what is on the other side of it. A household down to one phone is told that nothing will see or change this home until a phone is paired again, with a code from this page. One with guests still paired is told those phones will be left able to look and change nothing. Both are what happens, which the old sentence was not: it described a rule the box no longer keeps.

- d947370: Overview now shows monetary savings for today, the last 7 days, and month to date. The values compare real grid cost with buying the recorded home load without PV or battery, use the site's currency, and mark gaps in price data.
- f675be8: Reject long telemetry gaps in historical cost reports, show history and price coverage, and label savings as total site value.
- 2d775af: Self (manual) now includes EV charging when it drives the site meter toward
  zero. It no longer needs `battery_covers_ev` to stop charging the home battery
  while the full site imports. Other modes keep the setting. A surplus-only
  loadpoint still blocks home-battery discharge into its EV without blocking
  coverage of regular EVs.
- 0985e3c: The optional optimizer now uses highspy instead of CVXPY by default for
  eligible shared storage plans, sending a sparse linear model straight to
  HiGHS. It keeps the same shared-action constraints, service-first solve,
  scenario risk cost and replay checks as the CVXPY model. It checks meter flow
  against the post-curtailment baseline and retries an exact mixed-integer HiGHS
  model within the same time budget when a relaxed candidate crosses import and
  export. Auto mode uses this path only for continuous, cycle-safe HIGHS requests
  with storage alone; commercial constraints, flexible loads, thermal loads,
  guarded tariffs and direct-solver failures stay on CVXPY.
- d8f534d: Stop progressive hedging after its initial scenario solves when their decisions already meet the configured residual tolerance. This avoids a redundant solver iteration that could exhaust the time limit and discard a valid plan.
- 4620091: Keep battery slew from restoring charge or discharge that the live-meter
  clamp removed, while mixed battery fleets stay on the aggregate meter target.
  A battery that ignores commands can no longer pin dispatch on the wrong side
  of the controller's target.
- efd0f08: The stable software identity resolves again. It is anchored on the permanent MAC of whichever interface carries the box's uplink, and the question was asked against `uplink.home.sourceful.energy` — Home Link, retired in August 2026, DNS record and all — so every resolution died at the lookup before a route was ever read. The question now goes to `relay.ftw.energy`, which the box dials anyway. The MAC is the identity and the host never was, so the same box derives the same identity over the live name.
- 68c95ff: Carry a stable decision ID for newly accepted Core MPC plans through diagnostics and restart restore.
- 1bab766: A passkey prompt no longer fires on every configure call. The box refused each configure-tier write until the app carried a fresh step-up, and it remembered nothing about the ceremony that had just run, so a settings screen that subscribes, saves its rules and sends a test cost three Face IDs — and another for every failed attempt.

  A genuine ceremony now opens a short grace window on that session: five minutes, measured on the box's uptime clock, the same monotonic clock a command's expiry is checked against, so a wall-clock jump cannot widen it. Inside the window, further configure calls from the same session are accepted without a fresh ceremony; outside it, the next write pays one again. The window runs only from a real ceremony and is never extended by a call it waved through, so it outlives a ceremony by at most five minutes and no run of writes holds it open unattended. It is bound to the one enrolled device the session serves, so no phone inherits another's. The property is unchanged — a privileged action still needs recent human presence — and only the re-prompting inside that window is gone.

- 1f1d1d0: New notification kinds reach boxes that chose their rules before the kinds existed. The rules document served a stored configuration verbatim, so the first household to ever save a rule was also the last that could ever see a kind added later — the charging and update notifications were invisible on any box with a pre-existing notifications section. The effective document now appends any known type the stored list lacks, at its default and disabled; the stored entries themselves are never touched and nothing is written by reading.
- 8f29c21: The energy flow's house hub is clickable, like its planets. It carries `data-role="load"` and fires the same `ftw-planet-click` event, so a host can open the house's own live reading from a tap on the centre — the app draws a live line for it, the way it already does for grid, solar and battery. Purely additive: nothing that ignores the event changes.
- c86c9e8: Config validation now rejects `fuse.phases` above 3. Dispatch only reads three phase currents while the aggregate power limit used every configured phase, so a larger value overstated the usable fuse budget. It also rejects more than one driver with `is_site_meter: true`; the first match previously won without warning. Existing invalid configs must be corrected before the next restart: set `fuse.phases` to 1, 2 or 3 and keep exactly one site meter.
- ab18152: Notice when a new Debian stable leaves the container base behind.

  The images pin a codename (`debian:trixie-slim`, `python:3.12-slim-trixie`)
  rather than `stable`, so a major-version jump can never arrive silently on a
  rebuild. Nothing noticed when a new stable shipped, and Dependabot cannot: it
  orders numeric tags, and a suite codename has no numeric component to order.

  A weekly check now reads the pin out of the three Dockerfiles and compares it
  with Debian's own `stable` release, failing when the pin falls behind or when
  the three images stop agreeing on one suite.

  No runtime behaviour changes.

- a00c512: Escape loadpoint names and planner text in the dashboard, and ship Leaflet with the box instead of loading it from a CDN.
- 32ac187: Create saved config temp files with an owner-only Windows ACL before writing credentials, including when an atomic save replaces an existing config.

## 1.16.1

### Patch Changes

- 65cad56: Idle mode now stops the batteries instead of stopping the commands.

  Selecting idle used to issue no command at all. A battery holds the last
  setpoint it accepted until it is given another one, so switching to idle while
  a battery ran at 5 kW left it running at 5 kW, and what happened after that was
  the vendor's decision rather than ours: a Ferroamp EnergyHub's forced mode
  expires, and on 2026-06-10 one reverted to its own behaviour and charged 2.6 kW
  from the grid while FTW believed it was idling, while a Sungrow holds until
  told otherwise. Idle now commands 0 W to every battery it may command and
  re-sends it on every control tick, so the hold is ours and cannot decay.

  The mode key stays `idle` — the `/api/modes` and Home Assistant contract is
  unchanged, and so is every automation built on it. The button is now labelled
  "Stop batteries", and its tooltip says what the mode does: the fuse-saver still
  overrides the hold and discharges a battery when the site is about to trip its
  main fuse, and EV charging and PV curtailment are unaffected and keep their own
  controls. To leave a battery to another controller entirely, use the per-driver
  `observe_only` setting, which excludes it from dispatch altogether.

## 1.16.0

### Minor Changes

- fad4752: An operator can now send a driver's declared command and hold it for a bounded
  time. `POST /api/drivers/{name}/control` takes `{control, value, duration_s}`;
  `DELETE` on the same path ends the hold early. The active hold appears on
  `/api/drivers/{name}` so a UI can show what is set and until when.

  Deliberately outside control v2. A signed package binds a RuntimePolicy and
  goes through `CommandV2` with its write scope, lease and evidence, unchanged.
  A bundled or local driver has no policy, and synthesising one would be worse
  than doing nothing: `HostEnv.permissionAllowed` grants everything only while
  the policy is nil, so a policy without permissions silently blocks the driver's
  own MQTT, and `LuaDriver.Command` refuses a control v2 driver on the legacy
  path — v2 wants `driver_command_v2` entrypoints no community driver has. This
  path leaves the policy layer untouched and validates against the catalog
  declaration instead.

  What that costs, stated plainly: no host-enforced write scope, no host-verified
  evidence. What it keeps is the part that protects hardware. Core clamps every
  value to the declared bounds rather than trusting the Lua to do it — a driver
  that forgets to clamp is exactly the driver this protects — and the driver's
  own declaration is the whole allowlist, so an undeclared control is a 400
  rather than a 200 for a command the Lua silently ignored.

  Every hold ends by itself, and ending means calling the driver's own
  `driver_default_mode` rather than writing a value Core invented: only the
  driver knows what neutral is. Default 4 h, maximum 24 h, and nothing survives a
  restart. On process start or driver re-add, a legacy driver must also confirm
  that default before control opens; a failed confirmation keeps control blocked
  and retries with a bounded backoff. An offset left behind by a browser tab that
  closed is a house heated wrong for weeks.

- 603a0d4: Drivers can declare the commands an operator may send, and Core reads them.
  A `controls` list in the `DRIVER` block names the command, gives it a label,
  describes its single input — type, bounds, step, unit — and states what counts
  as proof the device took it. `/api/drivers/{name}` and `/api/drivers/catalog`
  surface it.

  This is the description, not the path: nothing sends these commands yet. It
  exists because there is currently no way to describe one at all. Settings →
  Devices renders a hand-written branch per driver family, so a driver with a
  real control surface — the Heishamon heat pump's curve offset, verified
  against hardware since June — has no way to reach a person, and its author is
  told to write a Home Assistant automation instead (srcfl/ftw#520).

  Signed packages already carry this shape in `RuntimeCommand`, but only for
  drivers shipping through the signed channel. Bundled and local drivers have no
  policy, so the `DRIVER` block is where their declaration has to live.

  A declaration the UI could not render is dropped rather than surfaced half
  formed: no id, an input type outside number/boolean/string, or a number
  missing either bound. A slider with one end is a guess, not a control. Drivers
  that declare nothing are unchanged, and the JSON key stays absent for them, so
  a client can tell "reports only" from "declares an empty list".

- 53b5af5: The Heating view can now set a heat pump's curve offset. A pump whose driver
  declares a control gets a row on its card: the value in force, when the hold
  ends, and buttons to move it or release it. A pump that declares nothing looks
  exactly as it did.

  It lives on the Heating card rather than in Settings → Devices because that is
  where the pump's own state already is — the offset sits next to the
  temperatures it moves. Settings is for connecting a device, not for running it.

  Rendered entirely from the declaration: label, bounds, step and unit come from
  the driver, and nothing in the view knows a driver by name. Stepper buttons
  rather than a slider or a number field, because the card is re-rendered every
  30 s and a control holding input state would lose a half-typed value on each
  refresh.

  With no hold the row reads "Auto" rather than a number. Nothing in the browser
  knows what offset the pump has settled on internally, and printing 0 would
  claim knowledge we do not have. Held state is carried by the text and the
  weight of the value, never by colour: the theme's green/red pair is not
  separable under deuteranopia.

  A driver that declares `evidence: "write_ack"` instead of `"readback"` says so
  in the row — "the pump does not confirm this setting". The weaker guarantee
  belongs where the operator is standing.

- 2defa8e: Move the whole container stack to one base: Debian 13 "trixie" slim.

  Core was `alpine:3.22`, the updater sidecar was `docker:27-cli` (also alpine),
  and the optimizer was `python:3.12-slim-bookworm` — two libcs, three unrelated
  base images and three security streams in one deployment. Core, updater and
  optimizer now all sit on `debian:trixie-slim`, verified to share a single base
  layer, so a host pulls that rootfs once and there is one suite to track. It also
  matches the Raspberry Pi OS release the SD image is built from.

  What the move buys: glibc, so the image can run ordinary prebuilt vendor
  binaries, which musl cannot; a full userland, which makes `docker exec`
  debugging on a live site practical; and `libnss-mdns` wired into
  `/etc/nsswitch.conf`, so `.local` names resolve for glibc tools inside the
  container — `getent hosts zap.local`, `curl`, `wget` — once an avahi socket is
  mounted. Alpine has no NSS plugin mechanism at all, so none of that was
  available before.

  That covers tools in the image, not the FTW process itself: the binary is built
  `CGO_ENABLED=0` and so never consults NSS. It stays fully static and still
  cross-compiles on the build platform.

  `wget` is now installed explicitly and asserted by the container boundary test.
  It is contractual rather than incidental: `ftw-updater` `docker exec`s it inside
  the core image to decide whether an update commits, and updaters already
  deployed in the field will keep doing so. The zoneinfo database is also embedded
  in the binary as a fallback, so a base image without `tzdata` can never silently
  push `time.Local` to UTC and mis-time price and plan windows.

  Size: the core image grows from about 53 MB to about 133 MB uncompressed. The
  updater is unchanged at about 203 MB — `docker:27-cli` was never a small image —
  and now shares its base with the other two, so the per-host download is well
  below the nominal sum.

  Data ownership is unchanged: the process still runs as the bare numeric uid 100
  / gid 101, and gid 101 is still what grants access to the optimizer's socket.

  The optimizer is versioned independently and moves to 1.4.0, because its image
  is a materially different artifact once the base changes. Its release workflow
  verifies that a published image's revision label matches the commit it claims,
  so the new base could not have shipped under the old version number at all.

  The base is pinned to the `trixie` codename rather than a `stable` alias so a
  major-version jump can never arrive silently on a rebuild. A new scheduled
  `debian base currency` workflow watches for a newer Debian stable and opens a
  tracking issue when one appears.

- 10fd54b: A read-only driver may now sign in before it reads.

  A driver that reads a vendor cloud cannot read anything until it has exchanged
  a token, and it exchanges one with a POST issued from `driver_init` or
  `driver_poll` — the phases the write scope refuses, correctly, since nothing
  there carries a command lease. Such a driver could therefore only be published
  control-capable, and its catalog entry then claimed a control path it does not
  have.

  `RuntimePolicy` now carries `auth_post_path` from the signed driver manifest,
  and `host.http_post` skips the write scope only for a URL whose path equals it.
  The exemption requires a read-only policy, a declared path, `http.post` still
  granted, and an exact path match, and it does not consume the write budget — a
  token refresh is driven by expiry rather than by a caller. A driver that
  declares nothing behaves exactly as before.

- a55328d: Let an operator place a short manual hold on one home battery. The hold binds to the battery hardware, stops when that battery is not safe to control, clears on restart or stale site data, and keeps all core power, SoC, slew, and fuse limits in force.
- 6380af0: PV forecasts are now orientation-aware. When per-plane geometry is configured
  (the Weather tab's PV arrays: tilt/azimuth/kWp), a radiation-bearing forecast
  provider's global horizontal irradiance is projected onto each panel plane via
  the physics `sunpos` model and summed, instead of the previous flat
  `rated × (W/m² / 1000)` estimate that ignored panel orientation. Sites with no
  arrays configured keep the existing behaviour, and providers that already return
  site-calibrated watts (Forecast.Solar) are left untouched.

  Providers that publish only global horizontal irradiance get an Erbs correlation
  to split it into direct and diffuse components before projection, so a
  south-facing 35° roof and a flat one no longer receive the same forecast.

### Patch Changes

- 7803081: The setup wizard's driver picker no longer dead-ends when a device has no catalog entry. A "My device is not listed…" option explains that more drivers can be installed from the signed repository after setup (Settings → Devices), links to requesting a driver that doesn't exist yet, and lets onboarding continue without the device.
- b348685: Saving a config through the API now applies it exactly like a file edit. Previously POST /api/config hot-applied only a hand-picked subset of control fields and swapped the shared config pointer itself, which blinded the config watcher's own diff — so a site meter set for the first time (the setup wizard's normal path) never reached the running controller: the dashboard showed Grid 0 W and an inflated Load, and dispatch had no site boundary until a process restart. Both paths now run one shared apply, so hot-reload of the site meter, slew enable, DC-link protection, inverter groups, fuse parameters and the mpc/loadmodel sync all work from the UI too.
- 20b3ea7: Settings → Remote no longer offers passkey setup it cannot start. The section's gating toggled a `hidden` class no stylesheet defines, so the setup controls stayed visible and clickable while the gateway identity wasn't adopted — clicking opened a blank tab that immediately closed itself (a white flicker), and the error text was overwritten by the next status poll. The gating now uses the DOM hidden property, the click refuses with a durable explanation before any tab opens, and enrollment failures land in an error element the poller doesn't rewrite.
- 2aa74bc: Home Link now logs the wrapped local uplink failure, retry attempt, and retry delay while keeping the public runtime error as the fixed `connection-failed` code.
- e04d900: One slow driver can no longer stall dispatch for the whole site. Every command the control tick sends now carries its own deadline, derived from `site.control_interval_s` (half the interval, capped at 2 s and floored at 250 ms). Before this, the tick handed the driver registry the process-lifetime context, which has no deadline, and the driver goroutine runs the device call inline — so a cloud driver waiting on an HTTP or OAuth request that never answered held up every other battery on the site, and the reactive fuse guard with them. A command that runs out of time is logged at Warn with the driver name, so a chronically slow driver shows up in the log instead of quietly eating tick cadence.
- f4eedde: A site sitting inside the reactive deadband is now protected. The reactive control arm stops early when grid power is close enough to its target, and that exit walked away from the cycle before the fuse guard and the fuse-saver ran — so on a site whose grid error was small, no protection ran at all. Two things bind on numbers the deadband never reads. An operator peak ceiling below the plan's grid target: the plan asks for 8 kW of import, the meter delivers 8 kW, the error is zero, and every watt above the ceiling is billed at the peak tariff the operator set it to avoid. And a single phase over the breaker while the three-phase sum sits still — a single-phase EV charger on L1 against three-phase solar export. Both now force the battery to bridge, the same way idle mode and the dispatch holdoff already did. A deadband tick with nothing binding still commands nothing.
- 4007fdb: A battery can no longer keep charging against a charge block that the site has already closed. The reactive control arm stops early when grid power is close enough to its target, and it issued no command when it did — but a battery holds its last setpoint until it gets another one, so an earlier charge command kept running. The trap is that the charge itself is what keeps the meter near target: on a planner slot that forbids charging, a battery absorbing a 2 kW solar surplus holds the meter at −50 W, the error stays inside the deadband, and the tick that would have stopped the charge walks away for as long as the sun holds. The surplus the slot exists to export goes into the pack instead. The same silence kept a battery charging after its own driver reported that it cannot charge. Such a tick now commands zero, and a deadband tick with nothing blocked still commands nothing.
- a4f1300: The rule that a driver which cannot actuate leaves dispatch and gets its autonomous default now covers EV chargers and PV inverters, not just batteries. Until now only the storage loop filed what a driver made of its command: the PV curtail loop threw the error away and the loadpoint controller only logged it. So a wallbox that answered every poll and refused every setpoint held its last current while the plan kept booking the charge, and an inverter that refused every cap kept exporting into a negative price while the plan booked the saving — the same silent failure, one wire over. Which command counts on each path is chosen for what refusing it proves: the PV cap counts but the curtail release does not, and on the EV side the periodic setpoint counts while the safety standdown, the vehicle wake and the contactor cycle do not. A parked car refusing a wake, or a charger that has no pause action, is behaving correctly and stays in dispatch.
- 7a1252a: A driver that cannot actuate now receives its autonomous default mode, and leaves dispatch and the plan while it can't. Two cases were missed before. A driver that reports a device fault — a Ferroamp EnergyHub in Fault Mode with its relays open, a Pixii mid-calibration — kept polling, so the staleness watchdog saw nothing wrong and never asked it for its safe state; it was dropped from dispatch and held its last setpoint indefinitely. And a driver that answered every poll but rejected every command stayed marked healthy, so it stayed in the dispatch set and in the MPC fleet, and the power the plan counted on but never got became grid import instead. Three refused commands in a row now take a driver out of control until it accepts one again, with one command let through every five minutes so a device that recovers on its own comes back without an operator. Both cases send the driver's own declared default exactly once per transition, and both re-arm on recovery. `observe_only` drivers still receive no command of any kind.
- 963fb0d: A settings save now survives a power cut, and stops leaving the config world-readable. `config.yaml` is the file the gateway boots from, and every save from the UI rewrote it with no fsync of the temp file and no fsync of the containing directory — a rename is only atomic for bytes that already reached the disk, so losing power mid-save could publish a truncated or zero-length config and leave an unattended gateway unbootable. The save now fsyncs the temp file, renames, then fsyncs the directory, and reports a failure instead of claiming a config was saved that the next power cut can still take away. The file is also written 0600 rather than 0644: it holds MQTT passwords, API keys and OAuth refresh tokens.
- 1cb49e3: Canonicalize solver-scale state-of-charge noise to the exact operating maximum before building optimizer models, while keeping storage plans replay-consistent when a battery starts above its configured maximum.
- 2aa23c3: Recording a metric name for the first time no longer stalls the API. The time-series intern cache held its exclusive lock across the allocating SQLite INSERT, so on a slow SD card every reader of the metric catalog, metric and driver lists, or any chart series queued behind a disk write issued from inside the control tick — the same shape as the 2026-07-16 prune incident, expressed as a lock instead of a channel. Allocation now writes with no cache lock held and takes the lock only to publish the resulting id, and the boot-time hydrate scans the two intern tables into local maps before swapping them in. Concurrent allocation of the same name still resolves to one row and one id.
- 1e5eb03: Format bare and already-bracketed IPv6 literals, including Nova zone IDs, correctly for CTEK, Nova, and driver-fingerprint endpoints.
- b16016e: The peak-shaving import limit is now checked against the site's fuse. It
  used to be stored exactly as sent, from the API and from the Home
  Assistant number alike, so a limit above the breaker was accepted and
  then never bound: every import clamp already stops at the fuse, so the
  operator read their number back from the status page and believed a
  tariff peak was defended that nothing was defending. A negative limit was
  worse than useless — the shaving arm treats it as an error to correct and
  commands the battery to push power out, from a setting named for import.
  Both are refused now, with a message naming the value sent and the
  ceiling that beat it. A limit of 0 still means what it always meant in
  peak shaving, "correct everything above zero import"; peak shaving is
  switched off by leaving the mode, not by zeroing its threshold. A site
  whose fuse is not described in the config keeps the old behaviour. When a
  config reload lowers the fuse under a limit that was legal when it was
  set, the log says so.
- 1bee6e4: The per-phase fuse guard now sizes its correction from the site's own phase count and voltage. When one phase runs over the breaker, the guard converts that overage into battery watts, and it used to assume every site had three phases and 230 V per phase. On a single-phase site that asked the battery for three times the relief the site needed, enough to push the meter through zero and into a violation the other way; the phase count and voltage the operator configured now do the conversion. The guard also reads only the phases the site has: current reported on an L2 that a single-phase site does not own no longer fires it. A site whose fuse is described by amps alone gets no per-phase clamp rather than one computed from invented numbers — the same rule the fuse safety margin already follows. Three-phase 230 V sites, which is what configuration defaults to, are unaffected.
- c85bfe1: The slew limiter can no longer re-open a charge block another stage closed. Because the limiter anchors each target on the battery's measured output rather than on the previous command, a battery physically charging pulled its own command back up after the tick had already pinned the fleet to 0 W — so a passive-arbitrage idle slot with the meter exporting 2000 W and the battery at +2000 W commanded 1500 W of charging on a tick that forbids charging, and a battery reporting `charge_capable=false` was commanded to charge anyway while a capable sibling absorbed the same share. A charge floor now runs after the limiter, mirroring the discharge-side floor already there: the site-wide charge block (planner_self's export-surplus gate, planner_self's stale plan, the arbitrage-family idle live-export gate) and a driver's own charge-capability report both survive to the hardware.
- bd18d7a: Learned PV and load state is now stored with a fingerprint of the feature vector it was fitted against, and is discarded when that fingerprint no longer matches. Coefficients only mean something against the features that produced them: change the number of time-of-day harmonics, the bucket a moment maps to, or what clear-sky irradiance refers to, and the old model keeps predicting — with a plausible-looking error — from a fit that describes a different world. Nothing in the stored numbers gave that away before. The fingerprint is derived from the feature functions themselves, so a code change to the features moves it without anyone having to remember. On a mismatch the model logs both fingerprints and cold-starts, which both models recover from; wrong coefficients they do not recover from. Existing state is carried over unchanged on upgrade.

## 1.15.2

### Patch Changes

- de94bae: A Modbus device that answers but refuses a register no longer costs the whole
  poll. Only a failure to reach the device does.

  The rule was `attempts == successes`: one register missing out of twenty threw
  away every reading in that poll, including the ones that arrived. That made a
  driver's own tolerance count for nothing — `sungrow.lua` marks 19 of its 20
  reads optional precisely so a partial read still reports — and it made the
  driver permanently useless on a string inverter, which has no battery
  registers and refuses them on every poll for as long as it is installed.

  A device replying "illegal data address" is stronger proof of life than a
  register that read cleanly: it replied. So a poll is now current when
  something was read and nothing failed at the transport. Reads skipped because
  a reconnect backoff was already running are counted separately too — they are
  downstream of one transport failure, not fresh evidence of several, which is
  why a single dropped packet used to report as "8 of 20 modbus reads failed"
  when seven of those eight never reached the wire.

  The guarantee that matters is unchanged: an unreachable device still fails
  every poll, so a stale site meter still stops dispatch. Poll errors now say
  which of the two happened.

- c7fe6c9: Driver installs: the metadata check now reads the identity a signed artifact
  was signed under, so a wrapped FTW-native source installs again.

  A signed artifact assigns DRIVER three times when it wraps a source that
  declares its own table: the generator's alias first, the source's inline
  block, and the alias again at the end — reasserted exactly so the source
  cannot overwrite the identity it was signed under. Lua runs the last
  assignment, but the catalog parser preferred the inline block whenever one
  existed. A v1.15.0 install refused the myuplink 1.1.1 beta with "driver
  metadata id/version myuplink@1.0.0, want myuplink@1.1.1": the manifest and
  the wrapper both said 1.1.1; the stale inline block said 1.0.0. The sungrow
  artifact fails the same way on id — inline sungrow-shx against catalog
  sungrow — so no wrapped FTW-native source could install from the repository
  at all.

  The parser now takes the assignment that appears last, as the VM would. A
  trailing alias that names no parseable table still parses as empty rather
  than borrowing an earlier table's identity, and an inline block written after
  the trailing alias is reported as-is, so the installer refuses the override
  against the manifest.

## 1.15.1

### Patch Changes

- ca4822b: Help report: the forecast check now compares forecast and reality as a ratio,
  and the load-model note no longer repeats an explanation that turned out to be
  wrong.

  A live report from a v1.15.0 install showed a plan slot sized for 1.47 kW
  against a house drawing 3.65 kW — two and a half times out — and Findings said
  nothing. The old measure divided the difference by the larger figure, which
  saturates at 1.0 and therefore cannot express "twice wrong" at all: that case
  scored 0.597 against a 0.6 threshold. A solar forecast of 11.7 kW against
  7.4 kW actual scored 0.584 and was missed the same way. Both are exactly what
  the check exists to catch. It is now `max/min ≥ 1.5`, which has no ceiling, on
  figures above a 500 W floor.

  The load-model paragraph claimed that discarding negative samples makes a
  large-solar site's model skew low. Discarding the lower tail biases the
  surviving mean _high_, so the explanation was backwards. It now describes what
  the model actually does — one sample a minute into 168 hourly buckets — and
  what a real problem looks like: a small average error next to a gap that
  persists across several plan slots.

  A forecast gap on an install whose model has not finished learning is now a
  note rather than a problem, and says so, instead of contradicting the "still
  learning" line two rows below it and suggesting a reset that would only
  restart the clock.

- ca4822b: Overview: the Market now price strip draws its bars from zero, like the
  full chart.

  It used to draw each slot's distance from the mean — the cheapest
  mornings drew the tallest bars, hanging below the line — which read
  backwards next to the full chart one tap away. Height now means price.
  The average ahead stays visible as a dotted line at its own height, the
  same mark the full chart uses for it; a negative-price slot hangs below
  zero in yellow the same way; and a flat day draws level bars instead of
  stretching a small wobble to full height.

- 8b59603: One button, one file when asking for help. The plan card's "Something looks
  wrong?" button now downloads `ftw-help-<stamp>.zip` — the help report as
  `00-help-report.md`, sorted first, with the redacted config, driver health,
  recent logs and an hour of telemetry behind it.

  Before this there were two downloads and the user had to guess which one we
  wanted: the report from the plan card, the log bundle from a driver's Diagnose
  modal. They would send one and we would ask for the other.

  The archive is a zip rather than a `.tar.gz` because its whole purpose is to be
  handed to somebody else, and Windows and every chat client open a zip without a
  second tool. Around 10 kB on a two-driver install.

  `GET /api/support/report` still returns the bare Markdown for anyone who wants
  only the text.

  The report also now carries the slot's energy books — what the plan asked for,
  what the batteries actually moved, and what the energy-allocation path thinks
  it delivered — plus a finding when a slot is a quarter of the way through and
  delivery is under half the rate the plan needs. That is the shape of the
  reports that keep arriving: a plan card reading "charge 4.5 kW, now", a live
  target of 0 W, and nothing in between to show whether the plan reached
  dispatch at all.

## 1.15.0

### Minor Changes

- 54d6530: Prices: pick any of the 46 European bidding zones the price API publishes,
  and be billed in the currency of the country you picked.

  The zone picker offered twelve Nordic codes typed into two `<select>`
  elements and the Go side knew twelve EIC codes, so a household in Belgium,
  the Netherlands or Spain could not choose its own zone even though the
  Sourceful API has served every ENTSO-E area all along. Both lists now come
  from one table, `go/internal/prices/zones.go`, generated from that API's
  `/areas` endpoint and served to the UI at `GET /api/prices/zones`. The
  picker asks for a country first and a zone second, because everyone knows
  they live in Italy and nobody knows their area code is `IT-CENTRE-NORTH`.

  Currency stops being Swedish by assumption. It defaults to the currency of
  the chosen zone, and the price API — which converts to EUR and SEK and
  quietly answers anything else with EUR — is only asked for those two;
  every other currency is converted here from EUR with the ECB rates the
  service already caches. Where no rate is available the fetch fails rather
  than storing a number that is wrong by an exchange rate, which is a number
  the planner would spend money on. The old 11.5 SEK/EUR fallback is gone for
  the same reason.

  Two related faults fixed on the way. The direct ENTSO-E provider assumed
  every day-ahead document is priced in EUR; Poland and Hungary among others
  publish in their own currency, so it now reads `currency_Unit.name` and
  converts from that. Its EIC code for Germany was the country code rather
  than the DE-LU bidding zone, and NO5 was missing outright.

  Prices are stored as minor units per kWh with no currency attached, so
  changing the currency clears the price cache — otherwise cost history would
  add öre to cent. The next fetch refills today and tomorrow. Every price
  label in the UI now follows the configured currency: öre, cent, øre, grosz,
  Rappen, or the major unit where the minor one is out of circulation
  (4.30 Kč/kWh, not 430 haléř).

  Existing installs are untouched: no zone means SE3, no currency means SEK,
  and a Swedish install still asks the API for SEK exactly as before.

- 4212dbb: Help report: `GET /api/support/report` returns a single Markdown file
  describing what FTW is doing and why, reachable from a "Something looks
  wrong?" button under the plan chart and from any driver's Diagnose modal.
  It exists because answering "why is it discharging when the plan says
  charge?" currently takes a screenshot round-trip per question — one thread
  needed nine of them to establish that a load forecast said 383 W while the
  house was drawing 7.9 kW.

  The file opens with `Findings`: automated checks written in the order a
  person would run them — stale plan, fallback solver, offline or faulted
  devices, active safety limits, and a forecast-versus-reality comparison for
  both load and solar. Under that come the live site state, the plan slot
  covering _this moment_ (stated before anything about the next one, since
  confusing the two is what sends these threads sideways), the surrounding
  slots with the solver's reasoning, forecast accuracy, driver health,
  component versions, and the recent warning and error log.

  It is one file rather than a bundle because people paste it into a chat and
  ask for help there; a tarball of JSON does not survive that. The plan window
  is trimmed to a few hours either side of now and logs to warnings and errors,
  which keeps it small enough to upload and to read in full.

  `/api/support/dump` is unchanged and remains the deep bundle for cases the
  report cannot close.

### Patch Changes

- 41e59ef: Load model: replace the MAE-band outlier filter with a physical ceiling
  taken from the main fuse. The band rejected the upper half of the real
  load distribution, and could lock the model out of a level it had not seen
  before, permanently.

  A rejected sample updates neither `MAE` nor `Samples`, so the band
  `max(MAE × 10, 200)` never grew in response to being persistently wrong.
  Measured on a clean model: an hour at 400 W left MAE at 57 W and the band
  at 570 W; a following week at 5 kW was rejected in full, 100% of samples,
  and the prediction never moved off 1794 W.

  The band was the wrong instrument, not merely mistuned. Household load is
  multimodal — a few hundred watts of baseline, then 11 kW when the sauna,
  oven and car overlap — and nothing about a residual's size separates
  "unusual but real" from "wrong". A band fitted to the quiet hours always
  excludes the busy ones. Short-term measurement noise is already handled a
  layer down, by the Kalman filter in telemetry whose smoothed output this
  model reads, so the second filter was both harmful and redundant.

  What remains is the rejection physics licenses: a house cannot draw more
  than its main fuse passes. The ceiling is `fuse capacity × 1.25`, passed in
  from configuration and never derived from what the model has learned, so it
  holds from the first sample and cannot be talked down by a model that has
  mislearned. With no fuse configured the check disables itself rather than
  inventing a limit.

  A sustained shift to a new load level is now learned directly. A one-minute
  spike still trains — it is real consumption — and the bucket EMA damps it
  to a tenth of the gap, which is what keeps an hour from being defined by
  its loudest minute.

## 1.14.0

### Minor Changes

- a342532: Lua host: `host.http_patch(url, body, headers)` — the verb REST device APIs
  use for state-changing writes, added for the NIBE Solar PV surplus feed
  (srcfl/ftw#537). It is gated by a new, explicit `capabilities.http.allow_write`
  beyond the plain `capabilities.http` grant, so granting HTTP for telemetry
  never implicitly grants the ability to mutate a device. Scope is exactly
  PATCH: `http_get` stays a read and `http_post` stays under the plain grant
  unchanged (existing drivers POST to query-style APIs), so no existing HTTP
  driver changes behaviour. Without the grant a driver gets an error string and
  the request never leaves the host.

  The verb shares the allowlist, TLS-pinning, 1 MB response cap and managed-write
  accounting of the other verbs, and — unlike `http_post` — refuses to follow
  redirects: Go re-issues a redirected `PATCH` (301/302/303) as a body-less GET,
  which would otherwise report success for a device write that never landed.

### Patch Changes

- 9d6c1b6: Give the header's status corner three distinct marks.

  A waiting update and a degraded optimizer both rendered as the same pulsing
  amber mark, so a field tester read the optimizer warning as an update icon.
  An update now draws a blue download-to-drive icon and a degraded optimizer
  an orange warning triangle, each fading gently; when neither is pending the
  slot shows a steady green dot. Silhouette, colour and motion all differ, so
  the marks stay apart without relying on colour alone.

  An update and a degraded optimizer pending at once now show both marks —
  previously the warning suppressed the update entirely. The separate
  connection dot moves into the same slot, and a lost connection replaces the
  other marks rather than sitting beside readings we may no longer be able to
  refresh.

- aeb61fd: Move the bundled-driver pin to device-drivers main. A gateway booting offline no longer runs Pixii, SolarEdge legacy or Sungrow with the poll-counter flap on an absent optional register.
- 828eccb: Move the bundled-driver pin to device-drivers@76c968bd. A gateway booting
  offline no longer retries the Sungrow EMS control block on an inverter that
  has already refused it — an SG string inverter logged a failed
  self-consumption reset once per watchdog tick for the life of the session.
  Sungrow is the only bundled driver the move changes (1.5.6 → 1.5.7).
- 4827627: Require a SemVer bump from any bundled driver whose bytes change between the old pin and the new one, asked of the pinned snapshots rather than of this repository's Git history.
- 2ec7f2d: `make drivers` fetches the bundled snapshot from the pinned device-drivers commit, and CI proves a build works from the pin alone.
- a1acf67: Driver source is no longer committed here. `drivers/*.lua` is gitignored and fetched from the pinned device-drivers commit with `make drivers`.
- cbbabae: Clearer optimizer status when the `ftw-optimizer` sidecar is unavailable. The
  containerized core ships no Python, so the `auto`/`process` transport can never
  start the bundled `python3` worker there. Instead of surfacing a bare
  `start optimizer "python3": exec: "python3": executable file not found in $PATH`
  — which reads as a missing core dependency and hides the real remedy — core now
  reports that the optimizer worker is unavailable and points operators at the
  `ftw-optimizer` sidecar, while continuing to plan safely on the built-in Go
  planner. Native/all-in-one builds that set `FTW_OPTIMIZER_PYTHON` are unchanged.
- 28b1870: The Sungrow zero-power test confirms the battery before commanding, matching the driver's refusal to write EMS registers a string inverter does not implement.
- 3fa16c4: Watch for a stale bundled-driver pin. A daily job compares `drivers/` against device-drivers `main` and opens one tracking issue when a bundled driver has changed upstream.

## 1.13.5

### Patch Changes

- 1acface: Let Home Link unlock once per encrypted session and show the remote home in the same dashboard style as local FTW.

## 1.13.4

### Patch Changes

- 4b4c8da: An update now survives the next `docker compose up -d`. Compose resolves `${FTW_IMAGE_TAG:-latest}` fresh every time, and nothing recorded the tag an update installed — so a reboot, adding a service, or any routine compose command on the host silently moved the site back to newest stable. A beta tester lost their beta without touching anything. The updater now records the installed Core and sidecar tags in the project's `.env`, rewriting those two keys in place and leaving every comment, blank line and unrelated setting exactly as it found them. An `.env` that cannot be read is left alone and the update still completes.

## 1.13.3

### Patch Changes

- c7b7639: Fix the sidecar replacement introduced last release: it handed the detached helper a compose file the helper could not read. The updater builds its compose command from the merged config, which during a Core update includes a transient override in the updater's own `/tmp`. The helper is a separate container starting three seconds later, so that path is neither in its mount namespace nor still on disk. The helper now uses only the files that exist on the host, and so does the matching pull, so both resolve the same image. Caught on a Raspberry Pi running the real update path; the Core update itself completed and stayed healthy throughout, exactly as the best-effort design intended.

## 1.13.2

### Patch Changes

- 809e5b6: The amber update badge no longer appears on a site already running the newest release. The badge counts Core, Optimizer and driver updates together, and the Optimizer was claiming one it could not know about: when its version was never learned — the handshake was rejected, or it had not finished starting when Core looked — Core recorded it as `dev`, which the release comparison read as older than every published version. An unknown version now means exactly that, and claims nothing until a handshake reports what is actually running. An unstamped local build still reports a real version, so testing the update flow on a dev machine is unaffected.

## 1.13.1

### Patch Changes

- af438fa: When Core rejects the Optimizer's handshake it now says the Optimizer is too old and to update it in Update Center, instead of naming an internal feature flag. This failure is silent by construction: a Core update never moves Optimizer, and the Optimizer container validates its own handshake against its own constants — so an image older than the champion solver reports itself healthy to Docker and to the updater while Core quietly refuses it and plans on the Go fallback. The rejection string is the only thing an operator ever sees, so it has to name the fix.
- 8495496: Core and the Optimizer now negotiate a protocol window instead of demanding an exact match. Each side declares the range of wire-protocol versions it speaks, and one shared version is enough — the same rule the driver host API already uses. Nothing changes today, because both sides speak exactly protocol 1; the point is that the next protocol change no longer has to land on both sides at the same moment. The contract is meant to move rarely: growing it means adding a feature to the handshake, which costs an older peer nothing, rather than bumping a version, which makes every peer outside the window incompatible at once.

## 1.13.0

### Minor Changes

- 76a46a6: The driver editor is its own full-height view with syntax highlighting, line numbers, find and replace, and two linters. Ace is vendored under `/vendor/ace/` rather than pulled from a CDN, for the same reason three.js is — a gateway has to work without the internet, and a driver editor is most needed exactly when something is wrong. It loads on first open, not on page load. Ace's own Lua linter marks problems as you type; `POST /api/drivers/{id}/lint` then asks gopher-lua, the parser that actually decides whether the driver will start, and that verdict gates running a draft. Problems are listed under the editor and clicking one jumps to its line.
- 76a46a6: Edit a driver's Lua and try it for a fixed window. The edit runs as a local override, the driver restarts against it, and it puts the previous file back on its own unless you keep it — so the failure mode of walking away is the driver you started with. A draft that does not compile, or that renames itself into another driver's slot, never reaches the overlay; one that will not start is undone before the error is reported. Keeping a draft turns it into an ordinary override, which already shadows the channel and already tells you when a newer version exists.
- 76a46a6: Find a driver by the hardware you own. The catalog was a dropdown of 37 entries in alphabetical order, which asked you to translate: you know you have an SH10RT, not that you need "Sungrow SH Hybrid Inverter". There is a search field now that matches the manufacturer, the driver name and the models each driver has actually been run against — type SH10RT and one card comes back. Results are cards showing which DERs the driver covers and whether anyone has run it on hardware, with the four proven drivers first instead of scattered alphabetically among the 33 that are not. Nothing is selected until you select it; Add now says so rather than quietly adding whichever driver happened to be first.
- 76a46a6: See the Lua a driver is actually running. Every driver is one file and the repository is the source of truth, but from the gateway there was no way to read the code — so a working fix for someone's inverter stayed on their machine. Each configured driver now has a Source view showing the file that is running, which of the three overlays it came from, its size and hash, and a link to the same driver in device-drivers.
- 76a46a6: Suggest a driver change back to device-drivers from the gateway. One click opens a pre-filled issue carrying the driver, its version, where the running copy came from, the hash it was based on, and the edit as a diff. The gateway holds no GitHub token and needs none — GitHub accepts a pre-filled issue over a URL and the operator is already signed in to their own browser. The change travels as a diff rather than the whole file: drivers run to tens of kilobytes and a URL is limited to about eight, so sending the file meant the code never travelled at all.

### Patch Changes

- 62fe8e8: The app header is no longer dark in light theme. Eleven base tokens — `--bg`, `--surface`, `--surface2`, `--border`, `--text`, `--text-dim` and the five named colours — predate the oklch palette and were declared only for dark mode, so they kept their dark values when the theme switched. `--surface` is `#1a1a2e`, which is what painted the header and the History disclosures a dark blue-violet on a light page. Each token now maps to its equivalent in the current palette, so they follow the theme and cannot drift from it. Dark mode is untouched.
- 6f9c1af: The dashboard now shows one price. The Electricity prices card applied VAT to bare spot and labelled the result "incl. VAT", leaving the grid tariff out — on a 70 öre/kWh tariff it read 21 öre for a slot the Plan chart correctly priced at 109. Its toggle is now Total / Spot, where Total is (spot + grid tariff) × (1 + VAT), the same arithmetic as the tariff engine and the Plan tooltip, and hovering a slot breaks the total into its three parts. The stored preference carries over, and the header names the tariff when there is one.

  The Plan chart's price band no longer overflows. It drew its bars from the plan's actions — the full horizon, ML-forecast slots included — but scaled them off published prices only, so before the day-ahead release every forecast slot sat above the known maximum: bars were drawn past the top of the band and over the mode strip, and all of them landed above the p75 threshold, painting tomorrow as one solid expensive wall. The scale and the cheap/expensive thresholds now come from the same rows that get drawn, and the band is clipped as a backstop. Predicted slots are marked with a cap on top of the bar instead of a dashed frame around it, which at 15-minute resolution had merged into a hatch that hid the prices behind it.

  Overview gains a price outlook: what a kWh costs now, the cheapest and priciest two-hour window ahead, and a strip of each slot's distance from the 24-hour average. Plotting distance rather than the total keeps the fixed tariff — often four fifths of the bill — from flattening every bar to the same height. Direction against the average carries cheap-versus-dear, so the strip still reads in greyscale and for colour-blind readers, who cannot separate this theme's green and red.

- 173a135: Overview's price card now shows the shape of the day, not just a number. It keeps the current price large and states which two hours ahead are cheapest — a window you can actually run a dishwasher or a charge in, rather than an isolated 15-minute trough. Underneath, each slot is drawn as its distance from the average ahead: the grid tariff is identical every slot and swamps the part that varies, so absolute bars sat in a narrow band near the top and said nothing. Above the line is dearer, below is cheaper, which means the strip still reads in greyscale and for colour-blind readers, who cannot separate this theme's green from its red.

  The card also charges the grid tariff now. It applied VAT to bare spot, reporting 21 öre for a slot that costs 109 on a 70 öre/kWh tariff — the same fault the full price chart had. Both go through one shared calculation, and switching between total and spot on either view now updates the other.

- b183134: A Core update now brings the updater sidecar with it. Core and the updater are built from the same release, but only Core was ever recreated, so the updater kept running whatever image it was installed with — and a fix inside the updater could not reach the sites that needed it, because the broken updater was the thing that had to run the fix. Getting out meant typing a compose command on each machine. The updater cannot recreate its own container without killing the command mid-flight, so it hands that last step to a short-lived detached container started from the image it is already running. This happens after Core is updated and verified healthy, and every failure leaves new Core plus the old updater — exactly where installs sit today, never worse.
- 173a135: Simplify the dashboard with a Values-or-Flow Power now view, a compact price outlook, and a shared plain-language plan summary.
- 173a135: Unify dashboard, setup, history, settings, and component chrome around the neutral terminal-native theme, default Power now to Flow, and reset mobile destination scrolling.
- 87d3cdc: Update Center history now shows the failure message, not only "failed". The updater also ignores non-ID noise when resolving the optimizer/core container, which blocked some stable→beta Core updates after a successful snapshot.

## 1.12.0

### Minor Changes

- 86a6c83: Accept the canonical driver spellings alongside the current ones, so srcfl/device-drivers can convert its catalog one driver at a time without any site losing telemetry. `host.emit` reads `W` and `SoC_nom_fract` when `w` and `soc` are absent, and `write`, `write_registers` and `now_ms` are registered as aliases of `modbus_write`, `modbus_write_multi` and `millis`. Nothing is removed; the older names keep working until the catalog has moved.
- 7673003: Add the four Blixt L1 host services FTW was still missing, so a driver converted in `srcfl/device-drivers` runs here unchanged. `host.set_model(name)` and `host.set_rated_w(watts)` record the rest of the nameplate beside make and serial, and the host repeats both on every emit so they reach Nova's `model` and `rated_power_w` without the driver restating them each poll. `host.set_warmup_s(seconds)` holds off the first poll for a device that answers Modbus before its registers are meaningful. `host.decode_string(registers, start, count)` reads ASCII from a register block — two characters per register, high byte first, trailing padding stripped — replacing the byte loop a dozen catalog drivers hand-roll. Nothing is removed and no existing driver behaves differently.
- a5a797e: Add encrypted Home Link sessions for four bounded, read-only Core views with session-bound one-use grants.
- e1d8055: Add the first Home Link remote transport: a strict versioned wire and a separate invite-only relay that forwards only encrypted session frames.
- 8b16975: A driver downloaded from the signed channel can now control the hardware it was ported to control. FTW refused any device-drivers artifact that was not marked read-only, and the channel marked all of them read-only, so the same source file could drive a battery when it shipped with the build and could not when it was downloaded. A driver published with a control path now runs under the same terms as the bundled copy of that same source. A driver that declares itself read-only — a meter, a telemetry gateway — still gets a read-only policy, and a manifest whose read_only and control_enabled disagree is refused outright.
- a9847e8: Switch driver versions, and switch back when the new one misbehaves. Nothing from the signed channel could be installed at all: the metadata parser only read a DRIVER table written inline, and signed artifacts assign it from a local, so every install failed validation with an empty id and version. The Versions list rendered no rows because it read the version off the wrong object, and its install call omitted the repository id the API requires. Going back to the bundled driver was impossible once a channel version was installed — the bundled copy is not an install, so nothing could activate it — which is the case that matters most, since installing over the bundled driver is the first thing anyone does. Each driver row now says which version runs, whether it came from the channel or your own file, and how well tested it is; the version list offers one click to switch, a standing way back to the copy that shipped with the build, and an undo after a switch.
- 25c5604: Pick which driver version runs, and see when your own copy has fallen behind. The signed channel keeps every version it has ever published, but rollback only stepped back one, so a specific older version was out of reach from the UI. Each managed driver now has a Versions list showing what is downloaded, what the channel offers, and which one is live. A driver you supply yourself is now also told when the channel has something newer — your copy keeps running until you decide otherwise.
- a5f9c23: Add opt-in Home Link remote access with local passkey setup, end-to-end encrypted relay sessions, and four bounded read-only views.
- 1418c00: Add local, revocable Home Link passkey enrollment and verification.
- f83c6df: Setup now says how well tested a driver is before you pick one. The signed channel carries drivers that have run on customer sites for months alongside ones nobody has put on hardware, and both used to be described identically. Each option now ends in plain words — verified on hardware, in testing, untested — and selecting one shows its version, whether it came from your own override, the signed channel or this build, and what the driver says about its own testing.

### Patch Changes

- c1c9fd6: The bundled `drivers/` tree is now a generated snapshot of srcfl/device-drivers, pinned by commit, with CI failing if the two drift. It had become a second source of truth and had already diverged: a Sungrow fix landed upstream while the bundled copy kept reading a battery block on inverters that have no battery, which is what took a customer's SG12RT offline. That copy is now correct, and cannot silently fall behind again.
- f1bd56f: Accept the shipped Home Link route-handle format in remote browser invites.
- 1efb08e: Fix Home Link sessions being rejected over a few milliseconds of clock difference between the gateway and the browser. A gateway now issues a session lifetime below the verifier ceiling, so remote passkey access works instead of failing with "Could not reach this home". Reads also reopen a bounded session instead of leaving the page dead until a reload, and a failed session or read now states its cause.
- b641b2c: Map `rated_W`, `rated_power_W` and `rated_w` onto `rated_power_w`, the name `nova.DerTelemetry` reads. None of the three was mapped, so a device's rated AC power has never reached Nova — including from our own `zap.lua`, which emits `rated_power_W`.
- d39ace3: Map driver emit keys onto the names the Nova payload reads. Catalog drivers emit `import_wh`, `export_wh`, `charge_wh`, `discharge_wh`, `lifetime_wh` and `hz`, while `DerTelemetry` reads `total_import_wh`, `total_export_wh`, `total_charge_wh`, `total_discharge_wh`, `total_generation_wh` and `freq_hz` — so those values never left the gateway. The canonical `@srcful/data-models` spellings map onto the same names, so the driver catalog can convert without a further host change.
- 63b5f8b: The update dialog now leads with what the box is running. Every configured component keeps a row in one table — Core, the optimizer and each driver — whether or not it has an update waiting, so a driver only appeared when it was behind and could never be checked otherwise. The summary counts the whole inventory instead of Core alone, and says when the last check ran, which the dialog knew but never showed. Two fixes came out of the same pass: the optimizer row drew "v1.3.2 → v1.3.2" beside the words "up to date", and the notification dot lit for any listed driver rather than only the ones with work waiting. Both channel controls now sit together, so an optimizer tracking beta while Core tracks stable is visible rather than implied, and the dialog no longer implies that the channel governs drivers: only Core and the optimizer subscribe to one, while a driver is pinned to an exact version and takes its channel per install. Core's version is printed once instead of three times; the two backup lists collapse into one section carrying their counts; and Restart, which drops dispatch until Core is healthy again, asks first and no longer carries the same weight as the primary action.
- bbc3f6e: Update Go network dependencies to include current DNS parser security fixes.
- b2993b5: Show Home Link as a readable remote energy overview instead of raw JSON, and fix its light and dark theme colours.

## 1.11.4

### Patch Changes

- 2b53817: Make History show clear daily home, solar, import and export totals, move technical data behind one section, and reject impossible energy-counter jumps.

## 1.11.3

### Patch Changes

- b92a57d: Make History shorter by showing summaries first and folding raw energy rows and plan diagnostics into paged detail sections.

## 1.11.2

### Patch Changes

- 8c66e46: Show the saved-versus-no-PV-or-battery result on Overview instead of moving it into History.

## 1.11.1

### Patch Changes

- fb9c05a: Show Home Assistant as enabled but disconnected when its MQTT bridge cannot start, and mark unsaved enable changes in Settings.

## 1.11.0

### Minor Changes

- 912c392: Add crash-safe local adoption and startup checks for the software Home Link identity.

### Patch Changes

- 6009831: Skip full history backups when the release uses the same database schema, reduce Core image downloads, and show live backup, download, restart, and health-check progress.
- 2a036d7: Stop stale driver readings from adding to dashboard energy history, and let Modbus drivers reconnect when a device comes online after Core starts.
- 2a036d7: Use the optimizer sidecar without a hidden Python process in Compose, keep its first failure visible when a development fallback also fails, and use the 30-second Core timeout throughout the backend.

## 1.10.5

### Patch Changes

- c563cb5: Add a Settings control that disables duplicate battery readings from multi-resource gateways such as Sourceful Zap.

## 1.10.4

### Patch Changes

- d518600: Show only installed drivers with a different signed stable or beta version in Update Center.

## 1.10.3

### Patch Changes

- 8f26151: Add a GoodWe register-profile picker to the Devices UI so operators can install and configure the GW8KN-ET/HK3000 beta without editing YAML.

## 1.10.2

### Patch Changes

- 94f8ac5: Show only configured drivers in Update Center, let operators try a signed beta for one driver without updating Core, offer stable updates only for newer versions, and move driver support status out of the Devices picker.

## 1.10.1

### Patch Changes

- afd9a81: Add the internal read-only Home Link identity, grant, relay-auth, and energy-ledger contracts.
- b4150d9: Reject unsafe Nova key files and persist first-boot identity atomically.
  Key storage now fails closed without Unix owner and link metadata, hard links,
  no-follow opens, file sync, and directory sync. It creates only the final key
  directory and requires its trusted parent to exist.

## 1.10.0

### Minor Changes

- 3985c82: Use `srcfl/device-drivers` as FTW's default signed driver source, bind its
  read-only manifest policy at runtime, and add serial and AES-GCM host support
  for public P1 drivers.
- 29731f1: Add a read-only Core storage check for SQLite page use and data-volume headroom.

### Patch Changes

- 7e85444: Start the independent Optimizer release line at 1.3.2 so existing 1.3.1 installations see component releases as upgrades.
- 9f98463: Sync the bundled ESPHome DSMR recovery driver with the signed 1.0.2 community asset so name-derived and delivered/returned object IDs keep per-phase meter data available offline.
- 3985c82: Keep Modbus drivers offline when a poll has a failed register read instead of accepting zero-filled telemetry as fresh data, and recover mute TCP sessions with a non-blocking reconnect cooldown.

## 1.9.1

### Patch Changes

- 3352ab0: Block in-app Core updates until the Compose optimizer sidecar is present and healthy. Legacy operator override files remain unchanged and the update error points to the migration guide.
- 3352ab0: Report the mathematical optimizer as degraded when its worker cannot answer a compatible handshake or the active plan uses the Go fallback, and show the fallback reason in the dashboard and system status.
- 3352ab0: Preserve planned PV export when live surplus replaces a later grid charge, honor the configured arbitrage spread, and limit early charging to the later grid-funded energy it can replace.

## 1.9.0

### Minor Changes

- 5d3ec43: Enforce signed read-only driver permissions in the host and add a safe public driver feedback flow.

  Local unsigned drivers remain offline-first and take priority over managed and bundled files. FTW now marks that source in inventory, keeps managed cache state unchanged, and documents the exact test, reload and rollback steps.

## 1.8.1

### Patch Changes

- ce90d5d: Pixii: exclude batteries from dispatch and MPC while SunSpec ChaSt reports `testing` (calibration), using the same device-fault path as Ferroamp Fault Mode. Telemetry and site-meter data stay live.

## 1.8.0

### Minor Changes

- cc7de6d: Add `observe_only` on battery drivers: keep structured telemetry and dashboard visibility while excluding the driver from dispatch, MPC, and watchdog commands. For sites where a retailer VPP owns battery actuation.

### Patch Changes

- bb2d644: Fix the battery self-tune "Run again" button so it reuses the batteries from the completed calibration when the results view no longer shows checkboxes.

## 1.7.0

### Minor Changes

- a49f248: Add the signed Device Support control v2 host with exact site pins, short leases, default-mode recovery, a restricted Lua API, Modbus-only permissions, and local command-result records. Existing bundled, local, and read-only v1 drivers keep their current runtime.

## 1.6.0

### Minor Changes

- eb92509: Report a bounded driver inventory to Nova when federation is enabled. Reports include loaded code hashes and package provenance, but no site config, device IDs, endpoints or credentials.

## 1.5.0

### Minor Changes

- 36ac4f6: Add a per-loadpoint Battery boost lease with a four-hour maximum, explicit home-battery reserve, optional EV target and departure, restart-safe persistence, API controls, and visible stop reasons in the Loadpoints UI.

  Battery boost automatically stops on expiry, reserve, unplug, operator holds, surplus-only policy, stale or unavailable meter/drivers, incompatible core modes, and fuse safety. The legacy site-wide `battery_covers_ev` control remains available for compatibility.

- adb70f2: Consume signed canonical Device Support driver indexes and FTW target packages while preserving explicit Core activation, offline recovery and automatic rollback. The first package gate is read-only; control packages remain blocked pending safety-lifecycle HIL acceptance.
- f7d2da9: Give the dashboard five focused Overview, Energy, Plan, History and More destinations, with a mobile bottom navigation and matching desktop tabs. Add a plain-language active-plan briefing for next actions, fallback or stale operation, forecast uncertainty, expected battery charge and active safety adjustments.
- 22ab07c: Add a versioned energy history ledger keyed by stable asset identity, with separate grid and battery directions, hardware-counter preference, marked integration fallback, data-quality provenance, bounded system/asset APIs, CSV export, and a read-only History view.

  Existing hot/warm/cold history and Parquet roll-off remain unchanged. XLSX export is deferred to a later phase to avoid adding a heavyweight runtime dependency.

  Five-minute ledger detail is retained for 30 days, then atomically rolled into honest hourly buckets and bounded to the two-year API horizon.

### Patch Changes

- bdc47c8: Publish a gated NOW/NEXT/LATER roadmap for the current P0 work, the optional outbound-only FTW Home Link, and evidence required before later product directions can advance.
- 630cc69: Consolidate the FTW logo into matching SVG, PNG, JPEG, and favicon assets, and use the scalable or square format appropriate for the dashboard, setup wizard, README, and Raspberry Pi Imager.
- 5d902a3: Stop EV charging and storage dispatch when the site meter or required per-phase fuse telemetry is stale, while preserving schedules and persistent manual holds for automatic recovery.
- 1d1e852: Harden the LAN/API trust boundary in setup and normal operation: remove wildcard CORS, block browser cross-site mutations and active reads, require JSON content types, and require an opt-in Bearer token for protected requests addressed through public or fully qualified hostnames. Existing loopback and private-LAN UI/API clients remain compatible, with documented remote-access onboarding and local recovery.
- eb6979d: Remove the dormant settlement-aware self-consumption path that could offset earlier import by exporting battery energy later in the same 15-minute window. Quarter-hour import and export remain separate observational totals and no longer have a control path that can net one against the other.

## 1.4.0

### Minor Changes

- 61a15f2: Add verified portable full backups with safe automatic-revert restore, make
  pre-update rollback points mandatory, and replace the updater dialog with an
  Update Center that versions Core, Optimizer, and signed Drivers independently.

  Legacy Compose migration now creates and verifies a full backup before any
  deployment change, health-gates the paired Core/updater phase, treats Optimizer
  as an optional independent phase, and refreshes Driver metadata without
  activating code.

## 1.3.1

### Patch Changes

- b04a4dd: Make update rollback backups complete and compressed, preserve the FTW file owner during restore, clear stale SQLite WAL files, health-check the restored service, and automatically recover the pre-rollback state if the selected backup cannot boot. Incomplete legacy snapshots are no longer restorable because they omitted history.

  Publish Raspberry Pi Imager metadata on stable version releases as well as the permanent installer channel, and harden the legacy Compose migration so it preserves custom project identities and updates or restores an existing optimizer container.

## 1.3.0

### Minor Changes

- ca37bef: Make the official core container a small static runtime and keep Python/CVXPY exclusively in the independently updatable optimizer image.

## 1.2.0

### Minor Changes

- 61c5250: Add Sourceful's keyless European spot-price API and make it the default provider for new FTW setups.
- 61c5250: Promote Sourceful Zap to a first-class production integration with official local-API identity, meter, PV, read-only battery and full firmware-schema V2X telemetry, hot device discovery, a safe local-control activation contract, setup guidance, and explicit Zap-anchored or standalone Sourceful Energy onboarding.

### Patch Changes

- 61c5250: Fix Easee auto phase switching around the 1-phase/3-phase minimum-current gap, and let cheap/arbitrage dispatch absorb unexpected live PV when it economically displaces a later grid-funded battery charge.
- 61c5250: Retire the unused relay, pairing, embedded OCPP and legacy-dashboard paths; reduce project documentation and make beta-to-stable promotion explicit for core and drivers.
- 61c5250: Fix Deye driver initialization by declaring its default SoC limits before they are read.

## 1.1.0

### Minor Changes

- 644d784: Add feature-negotiated commercial reserve, backup, robust forecast, degradation, and demand-charge constraints to optimizer protocol v1 for shared Sourceful Local EMS use.

## 1.0.0

### Major Changes

- 2801fca: Remove the retired Forty Two Watts relay, TURN/WebRTC owner portal, local
  passkey sessions, `ftw-pair` support tunnel, anonymous relay fleet reporter,
  and their API, UI, configuration, deployment and release surfaces. The FTW
  dashboard is now explicitly LAN-local; owner-operated VPN access remains a
  community path, while the planned managed remote experience is the optional
  Sourceful Energy app through outbound-only Novacore integration.

## 0.130.4

### Patch Changes

- ed59d81: Answer health probes during slow boots.

  The API port is now bound before the state DB opens, serving
  `/api/health` with 200 `{"status":"starting"}` (and 503 elsewhere) until
  the real mux takes over on the same listener. Previously a boot that ran
  a one-time VACUUM or a full integrity check on a multi-GB database left
  the port unbound for up to tens of minutes, so the Docker healthcheck
  failed and the self-update sidecar judged the deploy failed and rolled
  back in the middle of the compaction.

## 0.130.3

### Patch Changes

- 00a9da5: Yield between maintenance chunks so live writers are never starved.

  v0.130.2 bounded every maintenance transaction, but back-to-back chunks
  still starved the control loop during a large backlog migration: SQLite's
  busy handler retries without fairness, so the maintenance loop re-acquired
  the write lock before any waiting writer won its retry. Prune chunks,
  rolloff deletes, and diagnostics batch-deletes now pause (250/100 ms)
  between transactions, guaranteeing every waiting writer a window.

## 0.130.2

### Patch Changes

- 1b62749: Critical fix: bounded maintenance transactions (upgrade-lock incident).

  The first history prune after upgrading a long-running install (v0.129.0's
  Prune wiring) could hold SQLite's write lock for hours: the hot→warm
  aggregation used a correlated subquery that re-scanned the hot table once
  per 15-minute bucket, and the whole backlog ran as one transaction. Every
  control-loop write failed with SQLITE_BUSY until it finished.

  - Prune is now linear (single-pass bucket aggregation) and chunked: each
    transaction ages at most ~24 h of rows, so writers interleave. A 93-day
    backlog that previously locked the DB for 4+ hours now completes in
    seconds. Chunk and cutoff boundaries are bucket-aligned, which also fixes
    a pre-existing partial-bucket overwrite at the retention edge.
  - Prune logs its result (rows aged, chunks, duration) — maintenance is no
    longer silent.
  - Parquet rolloff deletes each day's rows right after that day's file is
    durable, in hour-sized transactions, instead of one giant end-of-run
    DELETE that could lose the race against live writers.
  - Planner-diagnostics retention in SQLite reduced 30 → 7 days (measured
    485 MB at 30 days on a real site; Parquet keeps everything), deletes are
    batched, and the table is excluded from state snapshots (snapshots shrink
    from ~470 MB to ~20 MB).

## 0.130.1

### Patch Changes

- d08c4cc: Automatically add and validate the independently updatable optimizer sidecar when upgrading safe existing Linux or macOS Compose installations, with rollback cleanup and fail-closed handling for operator-owned overrides.

## 0.130.0

### Minor Changes

- eba5722: Add independently updatable optimizer and Lua-driver modules with protocol negotiation, signed monorepo driver releases, content-addressed activation, selective restart, health verification, and rollback while retaining bundled and Go-DP safety fallbacks. Add explicit opt-in anonymous fleet statistics for active installations and public driver/component health.

### Patch Changes

- a4f0b33: Repair the setup wizard and pair-session component after the FTW rename, and add CI guards for browser JavaScript, release metadata, and stale Changeset package names.

## 0.129.0

### Minor Changes

- 8d61001: Add Sungrow PV curtail support, reset stale inverter control state when the driver loads, and surface hardware fault states such as thermal shutdowns in diagnostics.
- af005b9: Database hardening and richer history access.

  **Durability & SD-card resilience**

  - Parquet rolloff now fsyncs day files (and their directory) before the atomic rename — a power cut can no longer lose a day of rolled-off samples whose SQLite rows were already deleted.
  - The rolloff streams one UTC day at a time instead of buffering the whole backlog in memory (a multi-week backlog could OOM a Pi and then never complete).
  - Planner-diagnostics day files are merged instead of overwritten — the hourly rolloff previously discarded every earlier hour of the same day from cold storage.
  - One-time `VACUUM` at boot when a large share of state.db is freelist (reclaims the high-water mark left by big prunes), guarded by a free-disk check.
  - Truncating WAL checkpoint after every hourly rolloff; each control-loop tick (history + metrics) is now persisted in a single transaction, halving the WAL commit rate.

  **Faster history queries**

  - Downsampled `/api/history` and `/api/series` queries aggregate per bucket in SQL instead of fetching every raw row into Go (a month view used to materialize >1M rows per request), and buckets carry a min/max envelope so short power spikes stay visible zoomed out.

  **Richer history over REST**

  - `/api/series` windows older than 14 days transparently include the cold Parquet tier.
  - `/api/series` supports comma-separated multi-metric queries, absolute `since`/`until` bounds, and `format=csv` export.
  - `/api/series/catalog` reports each metric's display unit; units from `host.emit_metric` are now persisted across restarts.

  **Growth control**

  - New `state.cold_retention_days` config bounds the cold Parquet tier (default 0 = keep everything).
  - Low-disk warning (log + event feed) when free space drops below 500 MB.

### Patch Changes

- af005b9: Run the wide-history retention tiers during the hourly storage rolloff so old full-resolution dashboard rows are aggregated instead of growing `state.db` indefinitely.
- a4c695a: Decouple the Raspberry Pi installer image from application releases and reduce redundant CI work while retaining required validation.
- 3e1b98a: Fail closed for direct state-changing `p2pFetch` API calls on public relay origins so owner ceremony and control request bodies are never raw-fetched to the relay.

  Enable short TCP keepalive on Modbus TCP driver sockets to make stale inverter sessions recover faster after network/controller interruptions.

  Use MyUplink's known-working OAuth scope set by default and expose an override for installations that can use narrower read-only auth.

  Let `BatteryCoversEV` take effect in passive-arbitrage PV-surplus charge slots by allowing the planned-grid cap to back off charging and cover EV import while preserving deliberate grid-charge slots.

  Resolve failed remote-home P2P attempts to the actionable sign-in/setup gate instead of leaving the page on "Reaching your home..." forever.

## 0.128.1

### Patch Changes

- dcffc61: Add a one-command, rollback-safe migration from legacy Docker Compose and
  local-development images to the official Sourceful images. Include license
  and notice files in Docker build contexts so canonical main and updater images
  publish successfully.
- 43e2d1b: Repair self-updates from legacy or developer Compose layouts by applying a
  temporary canonical image override without rewriting the host deployment, and
  preserve automatic image and state rollback on that path. Add a bilingual
  legacy-upgrade runbook and refresh migration/operator documentation,
  fresh-clone simulator defaults, driver catalog coverage, release-image
  selection, and license payloads after the Sourceful transfer.

## 0.128.0

### Minor Changes

- 49fe04f: Replace the discretized Go MPC as the primary planner with a CVXPY mathematical optimizer using HiGHS for LP/MILP, CLARABEL for continuous convex fallback, scenario/CVaR forecast risk, independently constrained battery fleets, recoverable out-of-band SoC states, multiple jointly optimized EV loadpoints, Go-side trajectory validation, deterministic and historical replay tooling, an always-on diagnostic DP shadow, and automatic Go-DP emergency fallback.
- b10acac: Add an opt-in stochastic storage-recourse shadow planner and stateful champion/challenger evaluation without allowing the challenger to affect dispatch.
- c032cfa: Add an opt-in multistage stochastic optimizer shadow with hierarchical scenario trees, scenario reduction, move blocking, service-risk CVaR, a direct sparse HiGHS path, DPP CVXPY fallback, and guarded Progressive Hedging for large continuous ensembles.
- 1f0f7b4: Rename the project to FTW under the `srcfl` GitHub and GHCR namespaces, add
  canonical `ftw` binaries and fresh-install defaults, retain compatibility
  aliases for existing installations, and update active product documentation
  and branding for Sourceful stewardship.
- 49fe04f: Add persistent stable, beta, and edge update channels with immutable GHCR targets, snapshot-protected channel updates, a dashboard channel selector, automatic edge images from master, and an explicit beta prerelease workflow.

### Patch Changes

- 353c26d: Harden the Python optimizer worker with idle memory release, robust solver tolerances, same-forecast DP evaluation diagnostics, and safe repeated OCPP shutdown.

## 0.127.0

### Minor Changes

- 3cd15fe: Calendar-based planner constraints via a built-in CalDAV calendar (#498). 42W
  hosts its own in-process, LAN-only CalDAV server (pure-Go, `emersion/go-webdav`,
  MIT; objects persist in `state.db`), so no extra container is needed — it even
  works as a single-container Home Assistant add-on. Recurring events are expanded
  server-side. 42W reads a calendar you keep in your normal calendar app and turns
  events into planner intents:

  - An **Away** / **Vacation** event switches the load model to its away profile
    for that interval, so the planner conserves battery while the house is empty.
  - A **"Charge car 80%"** event (with your departure as the event time) sets the
    matching loadpoint's target SoC + deadline, which the MPC already honours.

  42W also **writes** read-only calendars you can subscribe to:

  - an EVSE usage history ("EV charged 12.3 kWh", one event per charge session);
  - the planner's forward-looking plan — upcoming battery charge/discharge
    windows — reconciled each cycle so it stays current without piling up.

  Both read-only calendars can be subscribed to in one tap via a `webcal://`
  link (a read-only `.ics` feed served on the CalDAV port).

  The feature is opt-in (`caldav.enabled`) and fail-soft — a calendar problem
  never blocks control — and stays entirely on your local network. Configure it
  under Settings → Calendar (mobile-friendly), which auto-manages the credential
  and shows it (with a QR) to add to a phone or desktop calendar app.

- 886a426: **The system now understands when a device is reachable but faulted, and stops
  relying on it.** Previously a driver that kept emitting telemetry was treated as
  healthy even if the device had gone into a fault state it couldn't act on — so
  the dispatcher kept commanding it and the MPC kept planning against it. A
  Ferroamp EnergyHub in _Fault Mode_ (relays open, can't charge/discharge) would
  silently turn the battery's commanded share into **grid import**, while a healthy
  second battery sat under-used.

  - **New host capability `host.set_device_fault(faulted, reason)`** lets a driver
    flag a device-level fault. It's orthogonal to the watchdog (which only catches
    "stopped emitting") — the driver keeps emitting, but `IsOnline()` returns false.
  - **Dispatch + MPC exclude a faulted driver** automatically (both already gate on
    `IsOnline()`), so the load is covered by the healthy battery instead of
    imported, and the plan stops counting capacity that isn't there.
  - **`/api/status`** shows the driver as `"fault"` with `device_fault_reason`;
    `/api/health` reports `drivers_faulted`; the transition is logged to `/api/logs`.
  - **The Ferroamp driver** now detects EnergyHub Fault Mode (`ehub.state` bit 15)
    and flags/clears the fault automatically.

- 8733f0f: feat(drivers): driver-level device fingerprinting + scan auto-detect

  Drivers can now identify whether an arbitrary endpoint is one of their own
  devices via a new optional Lua lifecycle hook, `driver_fingerprint()`. It
  returns a deliberate tri-state — `true` (positive signature match), `false`
  (talked to it, it's _not_ mine), or `nil` (inconclusive / not supported) —
  plus an optional `{make, model, serial, confidence}` identity hint. The
  probe is passive: `driver_init`/`driver_cleanup` are never run, so a
  fingerprint can't reconfigure the device (no Sungrow power-limit writes, no
  SolarEdge curtail-register clears).

  New `POST /api/drivers/fingerprint {host, port, protocol?, unit_id?}` takes
  an open endpoint discovered by a network scan (e.g. port 502 or 80), runs
  every catalog driver that speaks that protocol against it, and returns the
  ranked matches (plus every candidate's verdict for transparency).
  `GET /api/scan?fingerprint=1` folds this into discovery: each open Modbus
  or HTTP host comes back annotated with the drivers that recognise it —
  turning "port 502 is open on 10.0.0.7" into "that's a SolarEdge". The
  default `/api/scan` response is unchanged.

  Both Modbus (port 502) and HTTP (port 80) are fingerprintable. The hook
  receives a `target` table (`host`, `port`, `protocol`, `base_url`) so HTTP
  drivers can build their probe URL.

  Ships signatures for four drivers:

  - **SolarEdge** — SunSpec `"SunS"` marker + common-block manufacturer
    string on input registers, with serial extraction.
  - **Pixii** — same SunSpec common block but on holding registers
    (manufacturer "Pixii"), with serial extraction.
  - **Sungrow** — SH-hybrid device-type code.
  - **Zap** (Sourceful) — HTTP `GET /api/devices` device-list signature,
    latching the P1 serial as identity.

  Drivers without a `driver_fingerprint` hook simply report `unknown` and are
  never false-positives.

- 07a5ae5: Add a read-only ESPHome DSMR/P1 meter driver and hot-reload site-meter changes into control, MPC, and load-model services without restarting.

  The driver uses site-sign power, retries serial discovery for stable hardware identity, backs off after failures, and omits optional phase or lifetime-counter fields when their reads fail rather than publishing unsafe zeroes.

- d43ad0d: Expand the Home Assistant MQTT bridge with reliable availability, driver health, live diagnostics, plans, prices, forecasts, phase data, EV/vehicle data, and daily energy totals.

  - **Availability topic (LWT)**: HA entities now show as "Unavailable" when the EMS goes offline. The paho Last Will Testament publishes `offline` to `forty-two-watts/status` on unclean disconnect; a clean shutdown publishes it synchronously before disconnect.
  - **Per-driver binary_sensor**: One `<driver>_online` entity per driver so HA dashboards can alert on a stale driver (e.g. stuck Modbus device).
  - **`peak_limit_w` and `ev_charging_w`**: Both control setpoints are now published as `number` entities and writable from HA.
  - **`emit_metric` sensors**: Any scalar diagnostic emitted by a Lua driver is automatically discovered with its explicit unit preserved and a device class inferred when possible.
  - **MPC plan sensor**: A `plan_action` text sensor shows the current slot's action (charge / discharge / idle), with JSON attributes containing `battery_w`, `grid_w`, `soc_pct`, slot start/end times, and a full 24 h schedule array — so you can see what the EMS plans to do throughout the day directly in HA.
  - **Richer energy data**: Publish current price and forecasts, per-phase meter values, EV and vehicle telemetry, and daily import/export/PV/battery/load energy totals.

- 1789105: Add an experimental MQTT driver for Panasonic Aquarea heat pumps connected through HeishaMon, including live temperature metrics and safe heat-curve offset control.
- 2457429: Improve setup discovery with driver identification, reverse DNS and mDNS labels, small private routed-network scans, and common Modbus proxy ports 503 and 1502.

  The setup wizard shows the highest-confidence driver match and preselects it in the normal configuration form. Routed subnets retain their actual mask so a narrow route is never expanded into a broader scan.

- 5a05d6b: Drive the dashboard mode buttons from a server-side catalog. New
  `GET /api/modes` returns every selectable mode with its label, tooltip, and
  tier (primary / advanced / hidden), derived from `control.ModeCatalog`. The
  web dashboard now builds its Strategy buttons from that endpoint instead of a
  hand-maintained HTML list, so the UI, the `/api/mode` validator, and the Home
  Assistant discovery `select` all derive from the same canonical mode set and
  can't drift apart. Adding a new mode to the enum now surfaces everywhere by
  construction (a completeness test fails if the catalog omits one).

### Patch Changes

- 50a2242: main: classify EV / vehicle drivers via Lua DRIVER catalog instead of filename prefix sniffing

  `driverCapacitiesFrom` and `warnIfEVHasBatteryCapacity` previously fell back
  to a hard-coded filename-prefix allowlist (`easee`, `ocpp`, `ctek`,
  `chargestorm`, `tesla_vehicle`, `vehicle`) to decide whether a YAML driver
  entry pointed at an EV charger or vehicle telemetry source. That coupled
  the controller surface to vendor names and required code edits whenever a
  new EV-charger Lua driver was added.

  Each Lua driver already self-declares its kind via the `DRIVER = { …
capabilities = { … } }` table at the top of the file. EV chargers
  declare `"ev"`; vehicle telemetry drivers declare `"vehicle"`. This PR
  adds `drivers.IsEVOrVehicleDriver(catalog, luaPath)` which consults that
  self-declaration, and routes both pre-flight call sites through it. The
  filename sniffer is deleted.

  The catalog is parsed once at startup (text scan, no Lua VM) and re-
  scanned on every config hot-reload so a hot-edited driver's capability
  change is picked up without a service restart.

  No new schema. No operator action required — every EV/vehicle driver
  that shipped with the repo already declares the right capability.

- 5358f5e: Fix the Ferroamp battery under-charging (and spilling PV surplus to grid) on
  multi-ESO sites where one battery is saturated. The EnergyHub splits a charge
  setpoint evenly across all ESOs; a unit in CV taper near full — or held back by
  the EHub's own SoC balancing — absorbs almost none of its share, so the pack
  caps well below the commanded power (observed on Stefan's 4×ESO site: an 8.3 kW
  command delivered only 4.3 kW, the rest exported).

  Replaces the previous per-unit acceptance threshold (which flapped: a saturated
  ESO trickling ~170 W against a ~650 W share still read "charging", dropping the
  up-scale and re-spilling surplus) with a **delivery-ratio loop**: the driver
  measures how much of its last on-wire setpoint the pack actually absorbed
  (`eff = |delivered| / |on-wire|`, EMA-smoothed) and scales the next command by
  `1/eff`, bounded by `MAX_DISPATCH_SCALE` (2.0×). A saturated unit's trickle is
  simply summed in rather than voted on, so the command rises until the units
  that _can_ take more cover the deficit — converging on the commanded power
  regardless of which units under-pull, with no threshold to flap on. The
  SoC-capable count is retained only for the "every unit floored/ceilinged → idle"
  guard. New `eso_accept_eff_x1000` metric exposes the measured efficiency.
  Verified live: battery charge rose 4.3 kW → ~8 kW and the surplus stopped
  spilling.

- 77aa663: fix(battery): honor configured soc_max at the driver, not just the planner

  A battery's `soc_max` (and `soc_min`) only reached the planner, never the
  driver. The Ferroamp driver therefore applied its own built-in
  `CHARGE_CEIL_SOC` default of 0.95: once every ESO crossed ~95% it reported the
  pack "not charge-capable" and idled the charge command, so a site configured
  with `soc_max: 1.0` plateaued around 95–97% even while dispatch kept asking for
  charge.

  `config.WithBatterySoCBounds` now defaults each battery driver's
  `charge_ceil_soc` / `discharge_floor_soc` from the matching
  `batteries.<name>.soc_max` / `soc_min`, applied at both startup and config
  hot-reload. An explicit value in the driver's own `config:` block still wins,
  and the persisted config is never mutated (so a later `soc_max` change is not
  shadowed by a stale derived value). `soc_max` is now the single source of truth
  for a battery's usable SoC window.

- 76069a5: Fix plain local Docker builds so native `docker build .` does not depend on buildx-only platform args.
- 5c6e8ed: Fix docker pulls failing on slow connections at first boot and in-app update.

  `firstboot.sh` capped retries at 6 attempts (~90 s total) — shorter than a single
  pull on a 0.5 Mbps link. It now retries indefinitely with a 60 s gap; the sentinel
  is only written on success so a reboot is always a safe abort path.

  `ftw-updater` shared one 2-hour context across all 3 pull attempts, leaving almost
  no room for retries after a slow-but-failed download. Each attempt now gets its own
  independent 2-hour window, retries are unbounded, and `compose up -d` gets a
  separate 10-minute timeout since it only recreates an already-pulled container.

- cf0acb1: Use the locked site-meter driver snapshot when idling batteries after stale site-meter telemetry.

## 0.126.0

### Minor Changes

- 33d0608: Add a read-only NIBE S-series heat-pump driver (`drivers/nibe_local.lua`) that reads the pump's on-prem **Local REST API** directly over the LAN — no cloud, no OAuth, no internet round-trip. It auto-detects the device serial, pulls the full ~980-point register map in one bulk request, and emits every point into the long-format TS DB with **exact per-point divisor scaling** (the local API ships each point's unit + divisor, so no °C×10 heuristic). It reuses the same `hp_*` headline metrics as the MyUplink cloud driver (`hp_power_w`, `hp_hw_top_temp_c`, `hp_outdoor_temp_c`, `hp_used_power_w`, `hp_energy_consumed_kwh`, …), so the heating dashboard works with either source. The headline variable ids are auto-selected per pump from a built-in model/`firmwareId` profile map (generic S-series default, config-overridable), so one driver covers the whole S-series. Observe-only — it never writes to the pump.

  Each emitted signal also carries its source **Modbus register id**, surfaced as a **Register** column in the per-driver "all signals" detail view. This is plumbed through a new optional 4th argument to `host.emit_metric(name, value, unit, register)` (generic for any driver with addressable points; drivers that omit it are unaffected).

  Also adds **opt-in TLS certificate pinning** to the Lua HTTP host capability: `capabilities.http.tls_pin_sha256` pins an HTTPS endpoint's leaf certificate by SHA-256 fingerprint. This lets a driver reach a self-signed endpoint (the heat pump's local API) by trusting exactly one certificate — rejecting a swapped cert (LAN MITM) at the handshake — instead of disabling verification. Drivers without a pin are unaffected (standard system-root verification).

- 33d0608: Network scan now probes port 8443 (HTTPS) in addition to Modbus 502 / MQTT 1883 /
  HTTP 80. On-prem device APIs that only listen on HTTPS — notably the NIBE S-series
  heat pump's Local REST API — now show up in Settings → Scan and the setup wizard.
  Previously a NIBE pump was pingable but invisible to discovery because its API
  port wasn't probed.
- 33d0608: The heat-pump "all signals" detail view can now explain every signal.
  `host.emit_metric` gained an optional 5th `title` argument — the device's own
  human-readable point label — which threads through the telemetry snapshot and
  `/api/drivers/{name}` (as `title`) so the UI can show a plain-language line under
  each of the ~960 raw signals. The NIBE local driver passes each point's NIBE
  title (e.g. "Frånluft (BT20)"); other drivers are unaffected (the arg defaults
  to empty).

### Patch Changes

- e8b4bf4: Dashboard light-mode + heat-pump card fixes.

  The live power/energy **charts now render correctly in light mode**. The canvas chrome (axis labels, gridlines, zero/now/hover lines, both tooltips' background+border+text, and the neutral "Load" line + legend swatch) was hard-coded for the dark theme, so it went invisible or wrong on a light background. The charts now resolve the CSS theme tokens (`--fg`, `--fg-dim`, `--fg-muted`, `--line`, `--ink-raised`, `--accent-e`) into concrete canvas colors per draw — cached and re-read when `data-theme` changes. Saturated data-series hues are unchanged.

  The **heat-pump card now re-discovers newly-added drivers** without a manual reload. `heating.js` cached discovery once and never re-checked — and an empty result is truthy, so a site that discovered before its pump reported `hp_power_w` stayed blank. It now re-scans on first load and every 5 minutes, while steady-state polling still only touches already-known heat-pump drivers.

  The heat-pump **"all signals" detail view now shows a Register column** — each signal's source Modbus register id (read from the metric snapshot the driver reports). Signals with no Modbus mapping show "—".

  The **heat-pump card itself now themes in light mode**. It renders into a bare `.card`, whose base style uses the `--surface` token — which the light theme doesn't flip — so the card stayed dark on a light page while every other dashboard card themed correctly. It now uses the same `--ink-raised` palette as the rest.

## 0.125.0

### Minor Changes

- e2fa6d4: Migrate the Raspberry Pi SD-card image to Raspberry Pi OS Trixie with cloud-init, and publish a Raspberry Pi Imager repository JSON so Imager 2.0's customisation panel (hostname, SSH user/password, WiFi) works again.

  Point Raspberry Pi Imager at `https://github.com/frahlg/forty-two-watts/releases/latest/download/os_list.json` (App Options → Content Repository → Use custom file) to flash "Forty-Two Watts" with full per-flash customisation. The repository JSON is rebuilt and uploaded on every release with the new image's URL, sizes, and verified checksum.

  The on-image deploy directory moved from `/home/ftw/forty-two-watts` to `/opt/forty-two-watts` so a user-chosen account name can't orphan it. The `curl | install.sh` and manual docker-compose install paths are unaffected.

### Patch Changes

- af05294: Adopt the Apache License, Version 2.0. The project now ships a `LICENSE` file
  plus a `NOTICE` and `CONTRIBUTING.md` (DCO). Previously the license was only
  declared as "MIT" in the README; prior MIT-licensed contributions are
  acknowledged and preserved in `NOTICE`.
- 7e6e04d: EV Charger modal reworked. The controls are now split into three tabs —
  **PV charging** (surplus-only toggle), **Manual** (amp slider +
  Start/Stop), and **Scheduled** (current-SoC correction + target-SoC-by-
  deadline schedule) — so each charging mode has its own space. The
  current-SoC correction lives under Scheduled because it's a planning
  input. Both SoC inputs (current correction and Target SoC) are now
  0–100% sliders in whole-percent steps with a live mono % readout instead
  of free-text number fields. The "Let battery cover EV" toggle stays as a
  persistent footer. No backend changes.
- ddbba7a: Loadpoint SoC now anchors to the live vehicle BMS reading when a vehicle
  driver (e.g. Tesla via TeslaBLEProxy) is online and matched to the
  loadpoint. Previously the EV card showed the delivered-Wh _inferred_
  estimate labelled "(vehicle)", which drifts from the car's real SoC
  (chargers like Easee can't read the pack) — so an actively charging
  Tesla reading 31% could show e.g. 36% on the card. The control loop now
  re-anchors `current_soc_pct` to the paired vehicle's BMS SoC each tick
  (only when the reading is online, fresh, and not driver-flagged stale),
  so the dashboard, the planner's `InitialSoCPct`, and the MPC all agree on
  BMS ground truth. When the vehicle goes BLE-silent the estimate continues
  from the last known BMS value instead of snapping back to the plug-in
  guess.
- 24b1a5c: A manual EV charge hold ("Start" / amp slider) now auto-releases when the
  vehicle stops requesting current — e.g. it reaches its own charge limit
  and is full. Previously the hold pinned the wallbox at a fixed amperage
  and the loadpoint kept showing "charging" at 0 W until the operator
  pressed Stop. The controller now drops the hold after the vehicle has
  been not-requesting for SessionCompletionTimeout (90 s, debounced against
  brief ramp/handshake dips), falling back to automatic dispatch. Only
  applies to chargers that report "vehicle no longer requesting current"
  (e.g. Easee); chargers that can't distinguish that are unaffected.
- 0d548e6: Fix the RPi image's port 80 → 8080 redirect, which never worked.

  The nftables rules file named its table `42w_redirect`. nftables identifiers
  must match `[a-zA-Z_][a-zA-Z0-9_]*`, so the leading digit was tokenized as a
  number and the entire file failed to parse. `42w-port-redirect.service` exited
  1 on every boot and no redirect was ever installed, leaving the dashboard
  reachable only at `http://42w.local:8080/` rather than the bare
  `http://42w.local/` the README advertises.

  Renamed the table to `ftw_redirect`. The rule logic was otherwise correct.

## 0.124.4

### Patch Changes

- aeac725: MyUplink driver self-heals instead of needing a manual restart. NIBE/MyUplink
  is touchy right after consent (token propagation / rate-limit), so the first
  auth or device-detect can fail — previously the driver then idled forever on a
  nil device_id and only came online after the operator hit Restart. driver_poll
  now retries setup (auth + device detection) with a 30 s backoff, so it recovers
  on its own within a poll or two.

## 0.124.3

### Patch Changes

- 0db6692: Set the car's SoC from the EV Charger modal. Clicking the EV planet now
  shows a "State of charge" section: while the car is plugged in it offers
  an inline % field + Set (re-anchors the inferred SoC via
  POST /api/loadpoints/{id}/soc and replans); unplugged it shows the current
  value with a hint. Previously this lived only in the advanced loadpoints
  panel — now it's where the SoC is naturally looked for.

## 0.124.2

### Patch Changes

- 6e321b3: Driver cards no longer show phantom battery-SoC / PV / meter "0" rows for
  telemetry-only drivers. A driver that emits only scalar metrics (e.g. the
  MyUplink heat pump) has no meter/pv/battery DER reading, but the driver
  card fell through to the meter/pv/battery layout and rendered 0 W / 0 %
  with an empty SoC bar. Such drivers now render a compact "telemetry only"
  body (status + ticks + errors); open Diagnose / the Heat pump card for
  their signals.

## 0.124.1

### Patch Changes

- 33ceac5: Manually correct a vehicle's State of Charge from the UI. The loadpoint
  card (advanced mode) now shows an inline ✎ next to the SoC while the car
  is plugged in — click it, type the real %, and it re-anchors the inferred
  SoC via the existing POST /api/loadpoints/{id}/soc (then triggers an MPC
  replan). Useful when there's no vehicle BMS reading and the inferred SoC
  has drifted.

## 0.124.0

### Minor Changes

- 20375bf: Rich heat-pump telemetry. The MyUplink driver now captures **every** device
  point (not just four), emitting each as a metric with its unit. A new
  click-through **detail view** on the Heat pump dashboard card groups all
  signals by unit class (temperatures / power / frequency / percent / electrical
  / counters & degree-minutes / state), each with its current value and a 24h
  sparkline. `host.emit_metric` gains an optional `unit` argument (carried into
  the live snapshot for UI grouping); metric emission now also registers a driver
  health success, so a read-only telemetry driver no longer shows as offline.

## 0.123.3

### Patch Changes

- d851d8a: Clearer MyUplink onboarding. The device card now shows numbered setup
  steps with a link to the MyUplink developer portal, and renders **Client
  Identifier** and **Client Secret** together using the exact same labels as
  the portal (instead of a separate "Client ID" field and a distant
  "Secrets" section), so the two values can't be swapped. The OAuth-managed
  refresh_token no longer appears as a hand-editable secret field.

## 0.123.2

### Patch Changes

- b58891a: Fix read-only telemetry drivers showing "offline" with "last success:
  never" despite live data. A driver that only calls `host.emit_metric`
  (e.g. the MyUplink heat-pump driver) never recorded a health success, so
  the watchdog flipped it offline even while it polled and emitted metrics
  fine. `emit_metric` now records a health success like the structured
  `host.emit` does. The dispatch stale-meter guard is unaffected — it keys
  on per-reading (DerMeter) freshness, not driver-level last-success.

## 0.123.1

### Patch Changes

- 9483205: Fix MyUplink "connects but finds nothing": the driver read the wrong JSON
  keys from the MyUplink API. Device auto-detection used `systems.objects`
  but the real `/v2/systems/me` response keys the array as `systems`, so no
  device was ever found. Also read the points unit from `parameterUnit`
  (the real field name) instead of `unit`, so kW→W conversion works.

## 0.123.0

### Minor Changes

- 48f972b: MyUplink heat-pump driver now uses the authorization-code OAuth flow the
  MyUplink developer portal actually supports, fixing the `invalid_client`
  startup failure (the old `client_credentials` grant is not offered for portal
  apps). A new in-app consent flow (Settings → Devices → "Connect to MyUplink")
  handles the one-time browser sign-in, stores the refresh token as a masked
  secret, and keeps it fresh — the driver runs `grant_type=refresh_token` at
  runtime and persists Azure-B2C-rotated tokens via the new `host.persist_secret`
  capability so they survive restarts. A manual fallback (paste the redirected
  URL) completes the consent on origins where the auto-callback can't reach the
  Pi (relay/home route, or an http LAN callback the portal rejects) — the Pi
  exchanges the code over its own outbound HTTPS, so no inbound callback is
  needed.

  A new **Heat pump** dashboard card surfaces the driver's telemetry (compressor
  power + hot-water / indoor / outdoor temperatures, with a 24h power sparkline).

  Note: the driver has no `mode` field — it is read-only telemetry for one
  physical pump.

## 0.122.0

### Minor Changes

- c85ad70: Make owner remote access reachable AND fast. The relay now publishes shared
  ICE/TURN configuration (new `GET /signal/ice`, new `-ice-stun`/`-turn-url`/
  `-turn-secret` flags) so hard-NAT/CGNAT owners can reach their Pi over a
  TURN-relayed DTLS channel, while owner API writes stay on the fail-closed P2P
  transport.

  Connection setup is also much snappier. The browser no longer arms its retry
  cooldown on a transient cold-load (directory-not-yet-decrypted) race — the
  single biggest contributor to the old multi-second "Reaching your home" stall —
  and both ends now POST their offer/answer as soon as a usable candidate set is
  gathered (host + server-reflexive, plus a relay candidate when TURN is
  configured so symmetric-NAT owners still traverse) instead of waiting for full
  ICE gathering. The Pi caches the relay ICE config and refreshes it hourly
  instead of refetching it on every offer, retries use exponential backoff, and a
  transient `/signal/ice` failure reuses the last good config instead of silently
  dropping TURN.

## 0.121.0

### Minor Changes

- 941a81f: Add a Tesla-style manual charge control to the EV charging modal: an amp
  slider (range = the loadpoint's min/max charge current) plus Start / Stop.
  Start pins a **persistent** manual hold at the chosen amperage that now
  **overrides `surplus_only`** — when the operator explicitly asks to charge,
  we honour it and import from the grid if PV is short. Stop releases the hold
  and drops straight back to automatic charging (PV-surplus-only when that
  toggle is on).

  Behaviour change: previously `surplus_only` clamped any manual hold down to
  the available PV surplus (a manual "Start" with no sun did nothing). A manual
  hold now takes priority over surplus; the per-phase fuse clamp remains the one
  guard a manual hold can never override. Persistent holds carry no time expiry
  and are auto-released when the vehicle unplugs. `POST .../manual_hold` now
  accepts `hold_s: 0` (or omitted) to mean a persistent hold; `hold_s > 0` is
  still the bounded diagnostic hold. `GET /api/loadpoints` gains `phases`,
  `voltage_v`, `manual_active`, and `manual_charge_w` so the UI can render the
  amp slider and reflect the current override.

  The now-redundant Start / Pause / Resume footer buttons in the EV modal are
  removed — the amp slider's Start/Stop supersedes them (Start is strictly more
  capable: it pins a chosen amperage instead of always MaxChargeW). The
  `POST /api/ev/command` endpoint is retained for Home Assistant / scripts.

- caf07c3: Add a read-only MyUplink heat-pump telemetry driver (`drivers/myuplink.lua`).
  Authenticates to the MyUplink Cloud REST API v2 (OAuth2 client_credentials,
  READSYSTEM scope) and emits compressor power and hot-water / indoor / outdoor
  temperatures into the time-series DB. Observe-only — no control. Configure the
  Client ID in Settings → Devices; the Client Secret is stored as a masked
  config secret.
- 6ec93f8: Add manual V2X pilot support with experimental Ferroamp DC2 and Ambibox MQTT drivers, signed `v2x_charger` telemetry, `/api/v2x/command`, V2X policy readback, dashboard controls, and V2X-aware load/status accounting.

### Patch Changes

- c76ac32: Fix surplus-only EV charging never starting on a "dumb" charger (CTEK and
  other AC wallboxes that don't report the vehicle's BMS SoC). In
  self-consumption mode the home-battery PI absorbs all PV surplus, so the EV
  loadpoint sees nothing to claim. `EVSurplusOnlyReserveW` is supposed to hold
  back export headroom for the EV, but `SurplusReserveW` only reserved a
  bootstrap floor for a plugged-but-not-drawing EV when the vehicle's SoC was
  known and below its limit — a dumb charger reports no SoC, so the reserve was
  0, the battery took everything, and the EV could never bootstrap (chicken-and-
  egg, observed live on Stefan's CTEK).

  `SurplusReserveW` now reserves the loadpoint's `MinChargeW` (or the ramp
  headroom) for a plugged, surplus-only, not-drawing EV **unless the car is known
  to be full** (SoC known and at/above its charge limit). This prioritises PV
  into the EV ahead of the home battery, as intended. Trade-off: a finished-but-
  still-plugged car on a dumb charger holds the reserve (exports rather than
  charging the home battery) until unplugged — surfacing the charger's own "done"
  state into the loadpoint would let us skip that case too (follow-up). Smart
  chargers/paired vehicles are unaffected: a car known to be full still reserves
  nothing.

- 6ec93f8: Fix dashboard stalls on late-day loads by aggregating the `/api/status`
  energy-today totals in SQLite instead of loading every history sample
  since midnight into Go on every 2-second status poll.
- 28080b5: Fix Modbus drivers getting stuck after a device goes mute on a long-lived
  session. The reconnect classifier (`isTransportError`) recognised closed-socket
  errors but not `simonvetter/modbus`'s own deadline sentinel `ErrRequestTimedOut`
  ("request timed out") — a plain string-typed value that is neither a `net.Error`
  nor wraps `syscall.ETIMEDOUT`. When a device kept the TCP socket `ESTABLISHED`
  but stopped answering requests on it, every read/write timed out and the wrapper
  reused the dead socket forever instead of redialing.

  Seen in the field on a CTEK Chargestorm CSOS charger: 2907 consecutive
  charge-limit writes timed out over ~43 h, so the controller could never set the
  EV charge current and the loadpoint never followed PV surplus — while a fresh
  connection to the same charger read and wrote the register instantly. The
  classifier now treats the timeout sentinel as a transport error, so the next
  call tears down the wedged socket and dials a fresh one.

- 6ec93f8: Add a global `site.troubleshooting_mode` for incident diagnostics. The mode exposes its state in `/api/status`, logs dispatch-decision snapshots without changing control behavior, and passes a reserved troubleshooting flag into Lua drivers. Pixii now uses that flag to emit calibration/control status and setpoint readback metrics, while still supporting its legacy per-driver troubleshooting flag. Invalid Pixii SoC values now omit `soc` from the battery emit instead of dropping the whole battery reading.
- bc9e473: fix(loadpoint): resume PV surplus after a self-induced charger stop (NCRQ)

  When a surplus_only loadpoint was paused below its 3-phase floor on a sub-floor
  PV dip, the charger reported the vehicle "not requesting current" (NCRQ). That
  stop is self-induced — we withheld power, the car didn't decline — but it was
  counted toward session completion. After the 90 s timeout the loadpoint latched
  the session "complete" and the planner stopped offering PV surplus for the rest
  of the day, so the charger never restarted when the sun returned (the home
  battery soaked the surplus instead).

  Two complementary fixes, both generic across EV-charger drivers:

  - The controller now tells the loadpoint manager when it is withholding power
    (`SetSurplusWithheld`). A "not requesting current" report during a
    self-induced pause no longer advances the session-completion timer; a genuine
    vehicle-side refusal once power is offered again still completes as before.
  - Chargers with no vehicle-API binding (e.g. a bare CTEK) couldn't be woken
    from NCRQ because the wake path required a bound vehicle driver. The
    controller now drives the wake off the charger's own connector state: when
    surplus recovers and we offer power but the charger is still in a
    self-induced NCRQ, it cycles the contactor (ev_pause → ev_resume) to make the
    vehicle renegotiate, throttled to once per cooldown.

- 6ec93f8: Internal: add the `thermal` package — site-level asset contract types
  (`TemperatureBand`, `MarginalPrice`, `DecideIntent`) for the upcoming heat-pump
  workstream. Not yet wired into control or MPC, so there is no user-visible
  behavior change; it lands as scaffolding the thermal-store model will consume.

## 0.120.9

### Patch Changes

- 4af0caf: Add a UI-controlled global troubleshooting mode for incident diagnostics. It exposes its state in `/api/status`, logs dispatch-decision snapshots without changing control behavior, and passes a reserved troubleshooting flag into Lua drivers. Pixii now uses that flag to emit calibration/control status and setpoint readback metrics, while still supporting its legacy per-driver troubleshooting flag. Invalid Pixii SoC values now omit `soc` from the battery emit instead of dropping the whole battery reading.
- a0ad92a: Prevent surplus-only EV loadpoints from using home battery discharge as synthetic PV surplus, even when "Let battery cover EV" is enabled, and surface the policy in planner diagnostics.

## 0.120.8

### Patch Changes

- 6238d2d: Settings → Planner: the Mode dropdown is gone — it edited a config field that the runtime strategy (set from the dashboard Plan card) overrides, so it showed stale values and confused operators. In its place a read-only "Active strategy" row shows what the planner is actually running. The "PV forecast safety (k)" help text now explains the real mechanism (plans against forecast − k·σ; higher k holds more reserve and charges earlier, it never forces charging), with a live σ/hedge readout under the field.
- 9e5635a: Reaching your dashboard over Tailscale no longer shows the passkey sign-in
  gate. The browser's LAN-origin detection treated Tailscale's CGNAT addresses
  (100.64.0.0/10, RFC 6598) as a public/relay origin, so it waited for a P2P
  channel that a direct connection never opens and fell back to the sign-in gate
  — while the same Pi reached over zerotier (192.168.0.0/16) sailed straight
  through. The CGNAT range is now recognised as a direct-LAN origin in all three
  copies of the check (`p2p.js`, `next-app.js`, `owner-access/owner-fetch.js`),
  matching `p2p.js`'s own `isDirectLAN`. Direct IP access — LAN, zerotier, or
  Tailscale — reaches the dashboard without a passkey prompt.

  The Pi-side LAN-presence check (`isLANClientSource`) now recognises the same
  CGNAT range, so owner-admin actions (manage passkeys, mint the setup PIN,
  bootstrap the first passkey) work over Tailscale exactly as over an RFC1918 LAN.
  An overlay you joined to your Pi is an explicit, authenticated owner decision —
  genuine LAN presence — while the relay path stays excluded by the X-FTW-Tunnel
  marker and the loopback check, so the friend pair-flow still cannot reach
  owner-admin.

## 0.120.7

### Patch Changes

- 05932a3: Fix Home Assistant logging "Invalid option for select.forty_two_watts_mode"
  for the planner modes. The MQTT discovery for the Mode `select` only
  advertised six modes, but the bridge publishes the live mode as state — and
  the default UI choices (`planner_passive_arbitrage` / `planner_arbitrage`)
  weren't in the advertised list, so HA rejected them every cycle. The discovery
  options and the API mode validator now both derive from a single
  `control.AllModes` source of truth, so all ten modes are advertised and the
  two lists can't drift again.

  Also fixes the matching command path: selecting a planner mode from the Home
  Assistant dropdown previously returned "unknown mode" because the HA `SetMode`
  callback (and the boot-time mode restore) carried their own hand-maintained
  mode lists that omitted the planner modes. Both now validate through
  `control.IsValidMode`, and the HA setter mirrors the full `/api/mode`
  side-effects (battery manual-hold clear, PI reset, MPC strategy propagation)
  via a shared `control.PlannerMPCMode` mapping — so a planner mode picked in HA
  behaves identically to one picked in the web UI.

- 9f4eab0: Fix surplus-only EV charging never starting on 3-phase-only chargers (e.g.
  CTEK Chargestorm — 3Φ, 6 A minimum, no phase-switch register). The surplus
  controller's 1Φ fallback assumed every charger can trickle on a single phase
  (true for Easee, false for CTEK): on any day the PV forecast couldn't sustain
  the 3Φ minimum it locked the loadpoint to 1Φ for the day and handed the
  charger a ~1380 W offer, which a 3Φ-only unit can only answer by writing 0 A —
  so it never charged. `pickSurplusSteps` now keeps the 3Φ-only step set and
  never commits the day-long 1Φ lock when the loadpoint is pinned to
  `phase_mode: "3p"`, and `resolvePhaseMode` no longer lets a stale 1Φ lock
  override an explicit `"3p"`. A 3Φ-only charger now pauses cleanly below the
  ~4.1 kW floor and charges in 3Φ steps above it. Configure such chargers with
  `phase_mode: "3p"`, `min_charge_w: 4140`, and 3Φ-only `allowed_steps_w`.

## 0.120.6

### Patch Changes

- Fix self-update snapshots after Remote Access passkeys have been enrolled, and route more public-home dashboard reads through the strict owner transport.

  The state snapshotter now copies SQLite tables in foreign-key dependency order, so remembered browser keys in `trusted_device_pubkeys` no longer make pre-update snapshots fail. Dashboard, update, diagnostics, notification, pair, HA, EV, system, and loadpoint reads used by the public home route now use `ownerFetch`, preventing raw `/api/*` calls from hitting the relay and producing 403 noise while the P2P channel is opening.

## 0.120.5

### Patch Changes

- Fix Remote Access browser persistence and Home Assistant mode discovery.

  Remote owner sessions now last 30 days, and the legacy passkey login page stores
  the browser's remembered device key after a successful passkey login so reloads
  and bookmarks can reuse silent sign-in. The public home loader also explains the
  current synced-passkey limitation when a browser cannot recover the encrypted
  home directory from WebAuthn PRF.

  Home Assistant MQTT discovery now advertises every mode the service can publish,
  including planner modes, and MQTT mode commands accept the same planner values as
  the HTTP API.

## 0.120.4

### Patch Changes

- Fix first-device Remote Access setup for normal Pi releases: the Pi-side tunnel now allows the claim-key-gated enroll start/finish bridge by default, while all other owner API calls remain P2P-only. The tunnel also returns stable `FTW_*` diagnostic codes when it refuses a request.

## 0.120.3

### Patch Changes

- Add Remote Access support diagnostics: stable `FTW_*` error codes on relay/Pi setup failures, clearer passkey enroll/login troubleshooting details, and a browser-local reset button for stale remote routing cache.

## 0.120.2

### Patch Changes

- Fix Remote Access first-passkey setup so official installs use the public relay
  after opt-in, only show a setup QR once the relay has accepted the live
  invitation, and surface clearer Safari/passkey setup errors.

## 0.120.1

### Patch Changes

- f89bfe6: Fix the Raspberry Pi SD-card image release build so pi-gen does not OOM on Docker's apt repository during export.

## 0.120.0

### Minor Changes

- 0174f14: Multi-tenant home-route client + Pi instance descriptor — still behind the relay's `-multi-tenant` flag (NOT yet live in production).

  Completes the browser + Pi half of the multi-tenant home route (the relay half shipped in v0.118.x):

  - **Web:** a PUBLIC landing for anonymous visitors (brand + passkey button only — no instance data); passkey sign-in that derives the directory key from the WebAuthn **PRF** extension, fetches + AES-GCM-decrypts the per-wallet directory blob from the relay, verifies each entry's Pi signature, and routes to the chosen instance's **own** Pi. Identity is pinned **first-key-wins** per `(origin, site_id)` and the relay's `/api/identity` is **never trusted on the public route** (anti-MITM); the Ed25519 directory write key is generated once and synced inside the encrypted blob.
  - **Pi:** `GET /api/owner-access/instance-descriptor` (owner-authed, served over the P2P channel) returns the Pi's signed `{site_id, pi_pubkey, label}` so the browser can build + verify its directory entry; first enrollment seeds the encrypted directory blob.
  - The single-tenant / LAN sign-in flow is **untouched** — the multi-tenant path is additive and only active on the public home route.

  Codex-reviewed: two anti-MITM findings (relay-identity TOFU on the public route; pin-overwrite) found and fixed. Cross-language interop is locked by tests: JS-signed blob PUTs verify in Go, and Go-signed descriptors verify in the browser.

  Cutover (flipping `-multi-tenant` on the relay + deploying this web bundle as `-home-web`) still needs the WebAuthn-PRF determinism device test on real synced devices + live browser validation. See `docs/superpowers/specs/2026-06-05-multi-tenant-home-route-design.md`.

- 0174f14: Multi-tenant onboarding bootstrap on a high-entropy `bootstrap_id` — behind the relay's `-multi-tenant` flag (default OFF, not yet live in production).

  A first-time user with no device key can enroll their first passkey on `home.*` without a prior P2P channel. On the LAN the box mints a 6-digit PIN **and** a high-entropy `bootstrap_id` (≥32 bytes CSPRNG, base64url); the raw secret travels only in the onboarding link's `#fragment` (QR or tap). The relay keys its blind, TTL'd bootstrap store on `claim_key = hex(sha256(bootstrap_id))` — **never** the PIN — so it never holds a guessable secret. The browser derives the same `claim_key`, claims the box's signed descriptor back, verifies its Pi signature, and enrolls through the relay's single enroll-forward (`?claim_key` relay gate + `?pin` validated by the box, 5-try burn). The publish carries `ts_ms` (±30s replay guard) and the enroll-forward is atomic single-use (a 200 finish consumes the window).

  Reworked from the earlier `sha256(PIN)`-keyed store (a Codex audit found the ~10⁶ PIN space brute-forceable offline). A second Codex re-audit then found two more issues, both now closed:

  - **Ceremony-bound, body-bound possession proof** (closes a relay-visible-PIN HIGH **and** a device_pubkey-substitution HIGH). The relay forwards `?pin` to the box, so a compromised relay would see the 6-digit PIN. The browser now also sends `bootstrap_proof = hex(HMAC-SHA256(key=bootstrap_id, msg=ceremony_token + "|" + hex(sha256(finish_body))))` on enroll/finish; the box validates it (constant-time) on the tunneled path before saving any device. Binding a hash of the **exact finish body** authenticates the whole payload — including the top-level `device_pubkey` (the C4 silent-login key), the WebAuthn attestation, and the friendly name — so a MITM relay can no longer swap `device_pubkey` for its own key (which would have made the relay-controlled key a trusted device and let device-PoP mint `ftw_owner` for the relay). The relay holds only `sha256(bootstrap_id)`, so it can neither forge a proof for its own `ceremony_token` nor reuse the user's single-use one, and it cannot recompute the HMAC after tampering with the body. A relay that captured the PIN still cannot run its own WebAuthn enrollment nor substitute a key. An untunneled LAN finish requires no proof.
  - **Single-use before side effects** (closes a concurrent-double-finish BLOCKER). The relay now atomically RESERVES the bootstrap (test-and-set) BEFORE forwarding enroll/finish to the box — a concurrent second finish loses the latch and is refused before its enroll can reach the box. A box 200 burns the window; a box rejection releases it for retry. As a source-of-truth backstop, the box re-checks the zero-device window at finish time and refuses if any device already exists.

  Cross-language interop is locked by tests (Go-signed bootstrap descriptor verifies in the browser `verifyEntry`; the browser's `claim_key` and the body-bound `bootstrap_proof` derivations match the box/relay byte for byte, against Go- and openssl-verified vectors). The relay↔box enroll path is now end-to-end: a full-stack e2e drives the real `ftw-relay` enroll-forward host into the real box enroll handler — software-attested enroll/finish with a valid proof (200), wrong/missing proof (403), a MITM relay that swaps `device_pubkey` in the forwarded body (403, no device saved), concurrent double-finish (exactly one 200 + one 403 via the relay reservation), the box zero-device recheck (403 once a device exists), and the C2 fail-closed cases. Still gated by `-multi-tenant` (default OFF); `home.*` stays a 404 in production.

- 0174f14: Route public dashboard price, history, savings, plan, and loadpoint reads through the strict owner P2P transport so they render on the relay-backed home route.

  Remember multiple browser-local device keys for a synced passkey, so Safari on Mac can silent-login after an iPhone-enrolled passkey has already pinned its own key.

  Add a Settings Access tab for the opt-in remote access switch, passkey management, remembered browser keys, and active session revocation.

  Make `remote_access.enabled` the only remote-access opt-in; `FTW_REMOTE_ACCESS_ENABLED` no longer enables remote access by itself.

  Keep the home-route sign-in gate retrying while the owner P2P channel is still opening, and give Chrome/WebRTC a longer handshake window before retrying.

  Clear stale browser-local `ftw.p2p=off` toggles from older builds on the public home route, where strict owner traffic must use the P2P channel.

  Generate or rotate to a persistent high-entropy owner `site_id`; guessable `site:<name>` routing is not preserved.

  Stop bootstrapping fresh public browsers to `site:Home`; without a cached directory the home route now shows the setup/sign-in landing instead of guessing a site.

  Stop serving the dashboard app bundle from the relay in multi-tenant mode. The relay now serves only a small remote loader/login allowlist; after the browser decrypts its directory, static app GETs are routed to the selected Pi while owner APIs remain P2P-only.

  Publish `ftw-relay-web.tar.gz` as a minimal relay bootstrap asset so relay deploys no longer copy the Pi dashboard `web/` bundle.

  Cache Pi-routed static dashboard assets privately in the browser and pause advanced-panel polling until Advanced is visible, improving repeat-load and remote-route responsiveness.

## 0.119.0

### Minor Changes

- b9ab35b: Multi-tenant home-route client + Pi instance descriptor — still behind the relay's `-multi-tenant` flag (NOT yet live in production).

  Completes the browser + Pi half of the multi-tenant home route (the relay half shipped in v0.118.x):

  - **Web:** a PUBLIC landing for anonymous visitors (brand + passkey button only — no instance data); passkey sign-in that derives the directory key from the WebAuthn **PRF** extension, fetches + AES-GCM-decrypts the per-wallet directory blob from the relay, verifies each entry's Pi signature, and routes to the chosen instance's **own** Pi. Identity is pinned **first-key-wins** per `(origin, site_id)` and the relay's `/api/identity` is **never trusted on the public route** (anti-MITM); the Ed25519 directory write key is generated once and synced inside the encrypted blob.
  - **Pi:** `GET /api/owner-access/instance-descriptor` (owner-authed, served over the P2P channel) returns the Pi's signed `{site_id, pi_pubkey, label}` so the browser can build + verify its directory entry; first enrollment seeds the encrypted directory blob.
  - The single-tenant / LAN sign-in flow is **untouched** — the multi-tenant path is additive and only active on the public home route.

  Codex-reviewed: two anti-MITM findings (relay-identity TOFU on the public route; pin-overwrite) found and fixed. Cross-language interop is locked by tests: JS-signed blob PUTs verify in Go, and Go-signed descriptors verify in the browser.

  Cutover (flipping `-multi-tenant` on the relay + deploying this web bundle as `-home-web`) still needs the WebAuthn-PRF determinism device test on real synced devices + live browser validation. See `docs/superpowers/specs/2026-06-05-multi-tenant-home-route-design.md`.

## 0.118.1

### Patch Changes

- 7382139: Harden the (still dormant, behind `-multi-tenant`) relay wallet-blob endpoints.

  - **Writer authentication on `PUT /wallet/{user_handle}/blob`** (closes a Codex HIGH from the v0.118.0 foundation). Each PUT now carries an Ed25519 `write_pub` + `sig`; the relay TOFU-pins the write key on the first write and rejects any later write whose key differs or whose signature fails to verify over a canonical `handle|version|nonce|sha256(ciphertext)` message. A `userHandle`-knower without the owner's passkey-derived write key can no longer overwrite or take over a blob. Wallet blobs are no longer time-GC'd (eviction would drop the pin and reopen a squat window).
  - **Route gating:** the `/wallet/*` and `/signal/{site_id}/identity` routes are now registered ONLY in multi-tenant mode, and the single-tenant home-host catch-all reserves those paths (404) — so with the flag off the endpoints add no surface (a plain 404, not a 503 or a public-key answer).

  Still dormant: `-multi-tenant` defaults off and the production home route stays disabled. The remaining cutover blocker is the WebAuthn-PRF determinism device test. See `docs/superpowers/specs/2026-06-05-multi-tenant-home-route-design.md`.

## 0.118.0

### Minor Changes

- b0e20da: Relay multi-tenant home-route foundation — behind `-multi-tenant` (default OFF, NOT active in production).

  Server-side groundwork for `home.fortytwowatts.com` to become a public multi-tenant front door (anonymous visitor → landing; a signed-in wallet → its own Pi) instead of a single pinned instance. Adds: a BLIND per-wallet encrypted-directory store (`WalletBlobStore` — opaque ciphertext the relay never decrypts, durable, bounded, version-guarded), the `GET/PUT /wallet/{user_handle}/blob` endpoints, a per-site `GET /signal/{site_id}/identity` public-key read, and a fail-closed `-multi-tenant` mode that serves ONLY the relay-disk landing/shell (never forwards to a Pi), forces `-require-device-key` on, and requires `-home-web`.

  Dormant scaffolding: the flag defaults off, the multi-tenant routes aren't registered unless it is passed, and the production home route stays disabled. Cutover is gated on a WebAuthn-PRF determinism device test and adding write-authentication to the blob PUT (see `docs/superpowers/specs/2026-06-05-multi-tenant-home-route-design.md`). No change to existing single-tenant behaviour.

### Patch Changes

- 1de3026: Clean up stale root documentation, archive retired planning artifacts, and move the legacy home-ems deploy helper out of the active scripts directory.

## 0.117.0

### Minor Changes

- dff16b5: Hardened relay + device-key remote access: no anonymous path to a home Pi.

  The relay now serves the sign-in shell (`-home-web`) and `/api/identity` (from its
  pinned `-home-pubkey`) **itself** — an anonymous internet visitor never causes the
  relay to contact the Pi. To even open a signaling channel, the browser must prove a
  **device-key**: the relay issues a single-use nonce, the browser signs it with a
  non-extractable ECDSA P-256 key (WebCrypto, IndexedDB, minted at LAN enrollment),
  and the relay verifies it against the device-pubkeys the Pi publishes on
  `/me/register` — anything else is 403'd and the Pi is never woken. The same
  device-key mints the owner session **silently** over the channel (device-PoP), so a
  returning device signs in with no Face ID; step-up still requires a passkey, and
  revoking a device drops its key on both Pi and relay. The gate UI now conveys the
  posture (direct + end-to-end + relay-blind + "this device is remembered"). LAN-first
  enrollment; see `docs/superpowers/specs/2026-06-05-hardened-relay-device-key-design.md`.

- dff16b5: Home route: a real sign-in **gate** + inline passkey login (the dashboard IS the
  door). When you open `home.fortytwowatts.com` and aren't signed in, the dashboard
  is fully covered by a clean sign-in card ("Reaching your home…" → "Sign in with
  your passkey") instead of the empty dashboard chrome — which previously rendered
  "No devices configured / run the setup wizard" to logged-out visitors and falsely
  read as an unconfigured instance. The passkey ceremony runs in place over the same
  strict P2P channel (`ownerFetch` / FIX-B) — no redirect to
  `/owner-access/login.html`. Never shown on the LAN (bypass) or once signed in; the
  "no devices" prompt is suppressed while logged out. No owner DATA is ever served
  unauthenticated — the gate is purely the lock's UI.

  Also: the transport indicator is now purely informational (it explains direct vs
  relayed vs connecting) rather than a click-to-toggle that, on the P2P-only route,
  just broke the channel. Part of the #438 seamless-UX layer (device-key silent
  re-auth still to come).

## 0.116.0

### Minor Changes

- 1dc6f35: Arbitrage cycle threshold: a new planner knob, **Min arbitrage spread
  (öre/kWh)** (`planner.min_arbitrage_spread_ore_kwh`), stops the battery
  cycling for marginal gains. The planner won't cycle for grid arbitrage
  unless the price gain beats this many öre/kWh on top of round-trip losses.
  It applies only to the arbitrage modes (`planner_arbitrage` /
  `planner_passive_arbitrage`) — self-consumption is never affected — and
  biases the planner's decision only, so the savings statistics stay on real
  spot economics. Default 0 = off. Configurable from the Planner settings tab.
- ed3cfc2: Capability-aware battery reallocation: when one battery can't move in the
  demanded direction this cycle (e.g. a Ferroamp ESO floored at its discharge
  SoC limit), the dispatcher now hands its share to a capable sibling instead
  of leaking it to the grid. Drivers signal this with two optional battery-emit
  fields, `discharge_capable` / `charge_capable`; absent → assumed capable, so
  every existing driver is unaffected. The Ferroamp driver reports both from its
  per-ESO floor/ceiling counts. Symmetric for charge (a full battery is excluded
  from the charge split).
- b586f09: Local docker E2E harness — tier 2: container-side P2P + passkey proof.

  Adds an automated, fully-in-docker browser test that drives the real home route
  through the relay and proves the WebRTC DataChannel forms **directly**
  container-to-container (where there is no NAT, unlike a Mac-host browser):

  - A headless-Chromium (Playwright) container on the tier-1 bridge net
    (`docker-compose.e2e-tier2.yml`, profile `tier2`) enrolls and logs in with a
    passkey via a **CDP virtual WebAuthn authenticator** (unattended), asserts
    `window.ftwP2P.state()` reaches `direct` and that the selected ICE candidate
    pair is host/srflx (never `relay`), then makes one authenticated owner API
    call (`/api/status`) over `p2pFetch`.
  - New `make e2e-docker-tier2` target brings the stack up, runs the test, and
    exits non-zero on failure.
  - New `FTW_P2P_STUN` env knob on the main app: unset keeps the production STUN
    set; `none`/`off` gathers host candidates only (correct + fast on a closed
    shared-L2 network like the docker bridge); a comma-separated list overrides
    the default. No behaviour change when unset.

  The harness runs the Pi with `FTW_OWNER_ACCESS_RPID=home.fortytwowatts.localhost`
  so the WebAuthn origin check passes against the `*.localhost` secure-context home
  host. Docs: `docs/local-e2e-docker.md`.

- b586f09: Owner remote access: reach your own dashboard from anywhere via a single URL
  (`home.fortytwowatts.com`) + a passkey — over a **direct, end-to-end-encrypted
  browser↔Pi WebRTC DataChannel**. OPT-IN, default OFF (`remote_access.enabled` /
  `FTW_REMOTE_ACCESS_ENABLED`); the Pi makes no outbound connection unless you turn
  it on.

  The relay is a **blind signaling rendezvous** — it brokers the connection and
  serves the static shell, but owner traffic and the session cookie exist only as
  DTLS-encrypted DataChannel frames and never traverse it in cleartext. Hardening
  that shipped with it:

  - **Signed DTLS-fingerprint handshake** (ES256 over the site identity key): the
    browser TOFU-pins the Pi's key from `/api/identity` and verifies every answer,
    so a relay that swaps the fingerprint can't MITM the channel (fail-closed).
  - **Fail-closed gate**: an unauthenticated remote request can never reach owner
    data or control endpoints; the relay forwards only `GET` static assets +
    `/api/identity`, strips the owner cookie, and the Pi's tunnel marker blocks any
    LAN-bypass on a tunnelled request. The LAN enrollment PIN is LAN-only.
  - **Operator-pinned home site** (`-home-pubkey`): the public home host refuses to
    run trust-on-first-use, so a racing attacker can't claim it across relay
    restarts.
  - **Blind TURN** (optional) as a ciphertext-only fallback for hard-NAT/CGNAT
    peers — costs zero trustlessness.
  - DoS-resilience on the relay: per-source-IP signaling throttle (Cloudflare-aware
    via `-trust-cf-ip`), nonce-keyed signaling mailbox, fast unauth-peer reap, and
    principal-bound poll secrets.

### Patch Changes

- b586f09: Dashboard: route every state-changing owner/CONTROL `/api/*` call through the
  fail-closed strict transport (FIX-B).

  The owner-access ceremony pages already rode `ownerFetch` (strict P2P, fail-closed
  503 on a public / `/me/<site>` origin with no DataChannel, raw relay fetch ONLY on
  a genuine LAN). This extends the SAME behaviour to the dashboard's classic scripts

  - web components so a state-changing call's body + owner session can never traverse
    the untrusted relay in cleartext on the public home route:

  * `p2p.js` now exposes `window.ownerFetch = p2pFetchStrict` — the dashboard's one
    shared, fail-closed entry point (not a fork; the identical function the ceremony
    pages use).
  * Converted the remaining bare state-changing calls: config save / restart
    (`settings.js`), self-tune start/cancel (`models.js`), load-twin profile switch
    - PV/load twin reset (`twins.js`), MPC replan (`plan.js`), EV-charger probe /
      Tesla verify / driver test (`settings/tabs/devices.js`), battery + PV manual-hold
      install/clear, pair start/abort, notification test, self-update trigger, and the
      update-badge snapshot-delete + skip/unskip/rollback/update POSTs.
  * Read-only GETs stay plain (no body; the relay strips the owner cookie on the
    P2P-only route, so they can't leak).
  * New web tests: a static guard that fails if any public-route module bare-fetches
    a state-changing `/api` call, plus an `ownerFetch` wiring test. The tier-2 docker
    e2e gains a `window.ownerFetch` fail-closed step + a relay-leak tripwire.

- b586f09: State: skip the boot integrity check when the DB is already known-good so a large
  `state.db` restarts in seconds instead of minutes.

  `heal.go`'s boot-time `PRAGMA quick_check` scans the entire file, which on a
  multi-GB `state.db` is minutes of disk I/O on a Pi — and it ran on every boot,
  making a restart look like a hang. Now a persistent `<db>.clean` "verified-good"
  marker is armed by `Open` after a successful open, and `openChecked` skips the
  boot check whenever it is present. On a 1.3 GB field DB the integrity gate went
  from >5 min to ~40 ms (measured).

  The marker is deliberately NOT a clean-shutdown flag: it persists across both
  clean shutdowns and crashes (a crash doesn't corrupt a WAL database, so it must
  not force a slow re-scan), so fast restarts never depend on how the process
  exited. The only thing that removes it is `Store.VerifyInBackground` finding real
  corruption — that runs the full check off the startup hot path after the app is
  already serving, and on failure removes the marker so the next boot runs the full
  check and heals from snapshot. At-rest SD-card rot is therefore still caught,
  recovery just takes the next boot instead of blocking this one. The background
  scan is cancellable (`Close` interrupts it via `sqlite3_interrupt`) so a shutdown
  isn't blocked by an in-flight multi-minute scan. Startup phases are now timed in
  the logs (`integrity gate complete elapsed=…`, `migrations complete elapsed=…`)
  so a slow phase is visible instead of a silent gap. See `docs/fast-restart.md`.

## 0.115.0

### Minor Changes

- dcacd18: Owner remote-access + relay hardening (pre-release security pass) — closes the
  home.\* exposure and the issues a multi-agent audit surfaced around it.

  **Security**

  - **Authenticated relay registration.** `POST /me/register` is now ES256-signed:
    the Pi signs `(site_id, host_id, ts)` with its self-sovereign site identity and
    the relay verifies it, pins the key per site (trust-on-first-use, or an
    operator-provisioned `-home-pubkey` for the internet-exposed home host), and
    refuses a conflicting key or a stale timestamp. Previously any internet client
    could repoint a site's tunnel mapping to a host it controlled (owner-session
    theft + dashboard MITM).
  - **No friend-flow owner escalation.** The friend pair-flow reverse-proxies from
    loopback and must never inherit owner authority. Owner-credential management
    (enroll an additional passkey, list/delete devices) and pairing control
    (`/api/pair/start`, `/api/pair/abort`) now require a real passkey session or a
    genuine private-range LAN source — never the loopback bypass — so a temporary
    friend grant can't be escalated into a permanent owner passkey, and a friend
    can't lock the owner out by deleting their passkeys. The PIN-less LAN bootstrap
    and the enrollment-PIN endpoint were already source-checked; this extends the
    same discipline to the post-bootstrap credential surface. The owner-remote gate
    continues to key off the unforgeable tunnel marker, regression-guarded by the
    end-to-end `TestOwnerGateThroughRelay`.
  - **Mandatory home-key pin.** The relay refuses to run a public home host
    (`-home-host`/`-home-site`) without `-home-pubkey`, so the internet-exposed home
    route is never left in trust-on-first-use mode (claimable by a racer after a
    relay restart); `-home-allow-tofu` is an explicit testing-only override.
  - **Correct passkey RP-ID default.** The WebAuthn RP-ID now defaults to
    `home.fortytwowatts.com` (the origin the owner visits) instead of the relay
    host, so a deploy that forgets the env var no longer enrolls passkeys bound to
    the wrong, unusable origin (a one-way door).
  - **Bounded request bodies.** Every relay request body is capped (with a tighter
    ceiling on the small unauthenticated control endpoints), and the Pi's WebAuthn
    finish handlers bound the attestation/assertion body, closing memory-exhaustion
    vectors on the public JSON surfaces.
  - **Relay reflected-XSS fix.** The pair-session landing page now charset-validates
    the routing token on registration and JSON-encodes it into the page, so a token
    planted via the open `POST /tunnel/register` can't break out of the page.
  - **On-host liveness.** Loopback `GET /api/health` probes (deploy/CI/docker
    HEALTHCHECK) are exempt from the gate without exposing health detail remotely.

  **Robustness**

  - Relay caps tunneled body size, bounds each forwarded request with a timeout so a
    dead-but-registered host fails fast instead of pinning a goroutine, and GCs
    expired/revoked pair tokens.
  - `home.*` now serves a calm, self-contained **offline page** (with auto-retry)
    when the Pi is offline or hasn't checked in recently, instead of a raw timeout.

  **Onboarding & UX**

  - A persistent **"Run setup wizard"** control in the dashboard (re-run setup
    without a fresh install), an in-UI **"Show enrollment PIN"** affordance on the
    LAN (with copy + live countdown) so first-passkey enrollment isn't a dead end,
    and `/setup?step=N` deep-links now navigate to the requested step.
  - **EV charger setup fix:** the provider dropdown is populated and the
    username/field-id mismatch that made the whole EV section non-functional is
    corrected.

  **Further hardening (independent review)**

  - Owner-credential surfaces fully closed to the friend pair-flow: the P2P offer
    (`/api/p2p/offer`) now uses the strict authorizer (a friend could otherwise
    open a WebRTC DataChannel that outlives the grant), and the ftw-pair
    friend-proxy refuses to forward `/api/pair/*` and `/api/owner-access/*` (so a
    friend can't forge the owner's pair-card or probe owner-access).
  - Relay/Pi memory bounded against unauthenticated floods: the token registry
    clamps TTL + caps live tokens, the owner registry caps TOFU sites and GCs
    stale ones (never the pinned home site), the tunnel queue no longer leaks
    waiter-map entries per polled host_id, and the Pi caps in-flight WebAuthn
    ceremonies and the landing-page hit counter.
  - Deploy docs corrected for the shipped RP-ID cutover (now
    `home.fortytwowatts.com`), the ES256-signed `/me/register`, and the
    `-home-pubkey` requirement — the runbook previously instructed the wrong,
    one-way-door RP-ID.
  - The friend-proxy denylist now normalizes (decodes + cleans) the path before
    matching, so `/api/%70air/status`-style percent-encoding can't smuggle a
    request past it; the relay's token registry evicts the oldest _unapproved_
    token at capacity (a flood can't lock out real pair sessions) and the tunnel
    queue caps total parked long-poll waiters against an unauthenticated flood.

  Note for operators: upgrade the relay and the Pi together — the hardened relay
  requires the signed registration the updated Pi sends.

### Patch Changes

- 36c2404: Fix dashboard stalls on late-day loads by aggregating the `/api/status`
  energy-today totals in SQLite instead of loading every history sample
  since midnight into Go on every 2-second status poll.
- f6aca48: Dashboard: fix the 5–10 s first-load stall and collapse duplicate request
  storms — three related changes to how the live dashboard talks to the backend.

  **P2P no longer stalls the first paint.** The Phase 5 P2P transport
  (`window.p2pFetch`) awaited the WebRTC handshake on the first request, so the
  first `/api/status` poll — which gates the whole live render — blocked on the
  8 s `CONNECT_TIMEOUT_MS` before falling back to plain `fetch`. Two fixes:
  (1) `p2pFetch` is now non-blocking — it uses the DataChannel only once it's open
  and otherwise serves the request over the relay immediately while connecting in
  the background, so no request ever waits on the handshake (on the relay path
  either); (2) P2P is skipped entirely on a direct-LAN connection — detected by
  host (`isDirectLAN`: localhost, private/CGNAT IP, single-label or `*.local`
  name), not by the pathname. The bare-host relay (e.g. `home.fortytwowatts.com`)
  is a public FQDN reached through the relay, so it is correctly treated as a
  remote context and keeps P2P — the earlier `apiBase() === ""` gate wrongly
  disabled it there. On a direct-LAN visit the transport indicator stays hidden
  instead of showing an un-toggleable "Relay" badge.

  **Live 24 h history is deduped.** `/api/history?range=24h&points=288` was
  fetched on boot, the 1-min poll, and every (undebounced) window resize, so a
  first-load layout resize storm fanned out into many identical requests. A small
  in-flight-coalescing + 15 s-TTL cache (`fetchHistory`, mirroring
  `ftw-history-card`'s `dailyFetchCache`) now shares one payload across those
  triggers; the periodic poll forces a fresh sample.

  **Notification-history badge is deduped.** `<ftw-notif-history>` now shares one
  in-flight request and a short-TTL cache for `/api/notifications/history` across
  the badge poll and modal open, collapsing transient bursts to a single request.
  The modal's manual Refresh button forces a fresh fetch, and non-OK responses are
  never cached.

- 64a6fe7: Relay: authenticate the host long-poll with a per-host **poll token** — closes
  the `host_id`-race flagged during the owner-access hardening review.

  `POST /me/register` (ES256-signed) and `POST /tunnel/register` now return a poll
  token that the Pi / pair sidecar must present (header `X-FTW-Poll`) on
  `GET /tunnel/{host_id}/next` and `POST /tunnel/{host_id}/response/{req_id}`. The
  relay verifies it constant-time and rejects unknown-host / wrong-token polls. So
  a caller that merely learns a host's `host_id` can no longer poll for (and steal)
  its tunneled traffic — which carries the owner's session cookie — and an
  unregistered `host_id` can't create long-poll waiters at all. Tokens are minted
  on the verified registration, refresh on re-registration (so they survive a relay
  restart re-mint), and are GC'd after going unused.

  Operators: upgrade the relay and the Pi together — the hardened relay requires
  the token the updated Pi/sidecar sends.

## 0.114.0

### Minor Changes

- 2a67660: Owner remote access — **LAN-PIN first enrollment**. A short-lived 6-digit PIN,
  readable only on the Pi's local network (`GET /api/owner-access/enroll-pin` —
  `403` over the relay) and printed to the Pi's console, authorizes the very
  first passkey enrollment through the relay origin. This resolves the deadlock
  between the WebAuthn RP-ID origin requirement (the first passkey must be
  created at `relay.fortytwowatts.com`) and the bootstrap hardening that blocks
  un-authenticated first-enrollment over the tunnel. `enroll.html` gains an
  optional PIN field. Once one passkey exists the PIN path is inert (further
  enrollment requires a logged-in session).
- 7efc9b3: Owner remote access — single-home **`home.fortytwowatts.com`** cutover. The relay
  gains `-home-host` / `-home-site` flags that forward a bare host (e.g.
  `home.fortytwowatts.com`) verbatim to the single owner Pi, so the dashboard loads
  at the clean root URL with working absolute asset paths (no `/me/<site_id>`
  prefix). The Pi auth-gate is refined to keep static assets (CSS/JS/images) public
  so the login page renders styled, while `/api/*` and the dashboard HTML shell stay
  gated.
- 14f964f: Owner remote access — passkey foundation (home route, Phases 1–3):

  - **Safe floor:** a per-process unforgeable tunnel marker excludes relay-tunnelled
    (remote) requests from LAN-bypass, and a global auth-gate wraps the whole mux —
    remote hits now require a passkey session, while genuine LAN/loopback stays
    frictionless. First-enrollment bootstrap is denied over the tunnel (LAN-only).
  - **Identity spine:** every Pi generates an always-on self-sovereign ES256 identity
    on first boot (Nova reuses it when federation is enabled); `GET /api/identity`
    exposes the public key; the owner's WebAuthn identity is now a stable opaque
    wallet handle decoupled from the mutable site name (rename-safe).
  - **Usernameless login:** discoverable resident-key passkeys + Conditional-UI
    autofill (no username — just Face ID / Touch ID / Windows Hello) with a button
    fallback, plus a backup-passkey recovery nudge.

- ab238ee: Home route Phase 5: **direct browser↔Pi P2P transport**. The dashboard at
  home.fortytwowatts.com now opens a direct, DTLS-end-to-end-encrypted WebRTC
  DataChannel to the Pi and routes its live `/api/status` poll over it, bypassing
  the relay on the data path. A `Direct / Relay` indicator in the header shows
  which transport is live; if the DataChannel can't open (hard NAT, no STUN
  reachability) it falls back to the relay fetch invisibly.

  - **Signaling rides the existing authenticated owner tunnel** — `POST
/api/p2p/offer` is owner-gated, so only an authenticated owner can open a
    channel. No relay changes.
  - **Pi side**: `p2p.Manager` answers SDP offers and serves the channel with a
    `Bridge` over the local API mux; pure Go (`pion/webrtc/v4`, no CGo), with
    PeerConnection lifecycle reaping and a connection cap.
  - The DataChannel carries the existing `tunnel.TunneledRequest/Response`
    frames, so the Pi's mux is unchanged. The data plane is ciphertext even over
    a future TURN relay — closing the "cloud sees plaintext" gap for P2P-routed
    traffic. STUN-only for now; TURN deferred.

- e0eb84c: Owner remote access: **persist sessions** to `state.db` (a new `owner_sessions`
  table) so a Pi restart no longer signs you out — the in-memory session map is
  restored on boot. And the owner-access landing now **manages passkeys** when
  signed in: list your enrolled passkeys, remove (revoke) one, or add a device.
- 3702a27: **Relay: the 4-digit code is now a one-time exchange for a session grant,
  not a standing password.** Previously, once a pair session was approved,
  anyone who got hold of the `/h/<token>/…` URL had full access for the
  rest of the TTL — and for MCP that means powerful tools
  (`run_command`, `modbus_write`, `deploy_driver`, `write_file`). A
  forwarded or leaked-from-history URL was effectively a host handover.

  Now, accepting the code mints a high-entropy session grant (32 bytes,
  CSPRNG). It is handed to the friend exactly once:

  - **MCP**: the landing page prints
    `claude mcp add ftw-friend --transport http <url>/h/<token>/mcp --header "Authorization: Bearer <grant>"`.
    `/h/<token>/mcp` now requires that Bearer grant.
  - **Browser/dashboard**: approval sets an `HttpOnly; Secure;
SameSite=Strict` `ftw_grant` cookie scoped to the session path;
    `/h/<token>/web/…` now requires it.

  A leaked-but-already-active URL is useless without the grant — the
  recipient lands back on the code-entry page and doesn't have the
  out-of-band 4-digit code (5 wrong tries still locks it). The grant is
  validated constant-time, never forwarded to the host, and expires with
  the session. `POST /h/<token>/approve` now responds `200 {"grant":"…"}`
  instead of `204`.

  Works on the existing path-based routes — no subdomains or new domain
  required (the browser-dashboard _rendering_ fix and any subdomain work
  remain deferred; see `docs/goals/relay-subdomain-sessions.md`).

### Patch Changes

- 623a998: Fix the e2e pair-flow tests (`TestPairFlow`, `TestPairFlowThroughRelay`) so
  they bind a dynamic API port instead of a hardcoded `:8080`. On a machine
  where `:8080` is already taken (e.g. an OrbStack / docker control-plane
  publishing `0.0.0.0:8080`), the test's main service couldn't bind, `waitForAPI`
  silently latched onto the squatter, and the friend's request 404'd — a false
  "grant broken" failure. The tests now use the same `freePort` helper
  `stack_test.go` already relies on.
- 5aa164f: Home route Phase 5 groundwork: add the CI-verifiable P2P transport core
  (`go/internal/p2p`). A `Bridge` reads `tunnel.TunneledRequest` JSON frames off
  an open WebRTC `DataChannel`, replays each against the local HTTP handler, and
  writes back a `ResponseFrame` — the same tunnel protocol the relay long-poll
  uses, so the Pi's mux is unchanged. Proven by an in-process pion↔pion loopback
  test (DTLS DataChannel, no browser/network). Pure-Go (`pion/webrtc/v4`, no
  CGo). Not yet wired to any user-facing surface — the relay signaling endpoints
  and browser `p2pClient` are later slices that need a browser harness.
- c333139: Persist the WebAuthn `BackupEligible` / `BackupState` credential flags on enrolled
  passkeys and restore them at login. Without this, go-webauthn rejected logins from
  synced / backed-up passkeys (iCloud Keychain, Google Password Manager) with
  "BackupEligible flag inconsistency during login validation" — the stored credential
  reported BE=false while the live assertion reported BE=true. Existing flag-less
  credentials must be re-enrolled.
- e91bbea: Fix the owner-access sign-in page throwing "OperationError: A request is
  already pending." The page started a Conditional-UI (autofill) WebAuthn
  ceremony on load and a second one on the "Sign in with passkey" button click
  without cancelling the first — browsers allow only one credential request at a
  time (a password manager like Bitwarden grabbing the autofill slot makes the
  collision near-certain). The page now tracks an `AbortController` and aborts any
  in-flight ceremony before starting the next, so the button and autofill no
  longer collide.
- 5a6d1be: Owner remote access: add a real server-side **sign out**. The `ftw_owner`
  session cookie is HttpOnly, so the landing page's old client-side
  `document.cookie` clear never actually logged you out — the session stayed alive
  on the Pi. New `POST /api/owner-access/logout` revokes the session both in
  memory and in the persisted store and expires the cookie; the landing's
  Sign-out button now calls it. `whoami` also returns `can_sign_out` (false on
  LAN-bypass) so the dashboard can show a Sign-out control only on a real remote
  session.
- 75f4579: Owner remote access hardening (security review): (1) deleting a passkey now
  revokes its active sessions immediately, so revoking a lost device actually logs
  it out instead of leaving its session alive until the 24 h TTL; (2) the LAN
  bootstrap enrollment PIN is burned after 5 wrong guesses, so its 6-digit space
  can't be brute-forced within the 10-minute window.
- 2d7f3f1: ui: dashboard banner when the database auto-recovered from corruption

  The dashboard now reads the `storage` field from `GET /api/health` (added in
  the two-tier storage work) and shows a dismissible amber banner when
  `state.db` or `cache.db` was found corrupt and healed at boot — e.g. "cache.db
  was corrupt — rebuilt empty, re-fetching" or "state.db … restored from last
  snapshot". Closes the loop so DB corruption is visible at a glance instead of
  only in the logs.

- 59e33aa: Fix a relay tunnel **poll-waiter** bug: a timed-out long-poll left a dead waiter
  channel in the queue, so a later request was handed off to that dead poller and
  **silently dropped — hanging the caller forever** (the remote dashboard would
  "just load" once a host had idled long enough to accumulate dead waiters).
  Timed-out and cancelled waiters are now removed from the queue, and the channel
  is drained first so a request handed off in the race window is never lost.

## 0.113.0

### Minor Changes

- bba0d1a: prices: implement the ENTSO-E day-ahead XML parser

  The `entsoe` provider previously returned `"entsoe: XML parser not yet
implemented"` for every fetch — selecting it in Settings → Price (or as a
  fallback when elprisetjustnu fails) silently produced no prices at all.

  It now decodes the A44 `Publication_MarketDocument` (TimeSeries > Period >
  Point), handling both PT60M and PT15M resolutions and the sparse
  carry-forward representation, and converts EUR/MWh to the configured
  currency per kWh via the existing FX converter (ballpark 11.5 SEK/EUR when
  rates aren't wired). A day the auction hasn't published yet returns no
  rows, mirroring the elprisetjustnu path so the hourly scheduler just
  retries.

- 285cca0: state: resilient two-tier storage with auto-heal

  Disposable, re-fetchable data (spot prices, weather forecasts) now lives in a
  separate `cache.db`, isolated from the precious `state.db` (trained models,
  energy history, device identity). At boot each database runs `PRAGMA
quick_check`: a corrupt `cache.db` is quarantined and rebuilt empty
  (re-fetched within the hour); a corrupt `state.db` is restored from a daily
  recovery snapshot, or quarantined and started fresh if none exists. Every
  recovery is surfaced on `GET /api/health` under `storage`, so DB corruption is
  never a silent, blank-dashboard failure again. Existing installs migrate
  automatically — `prices`/`forecasts` move from `state.db` to `cache.db` on
  first boot.

### Patch Changes

- e046eb0: ui(flow): drop the "· charging/discharging" suffix on battery nodes

  The battery node in the energy-flow view showed `target −83 W · discharging`,
  which overflowed the node circle. The suffix is now removed — the live W value
  and SoC% already convey direction — so the label reads just `target −83 W`.

## 0.112.0

### Minor Changes

- 3e24a6e: **Settings UI: expose `pv_forecast_safety_k` on the Planner tab.** The
  downside-PV safety factor (v0.111.0) was config-only; it now has a "PV forecast
  safety (k)" field under Settings → Planner (default 1.0, with inline help).
  Operators can dial it down to 0 to use the full battery, or up to keep more
  reserve on uncertain days, without editing config.yaml.

### Patch Changes

- c359527: **planner_arbitrage: the battery now reactively covers a sudden load on a
  charge-from-PV-surplus slot.** Previously, when the DP planned to "absorb PV
  surplus" this slot (a charge slot with `PlannedGridW ≈ 0` — charge from PV,
  not buy from the grid) and a large unforecast load came in, the battery sat
  idle at 0 W while the house imported the deficit from the grid, waiting for the
  slow reactive replan (60 s+ cooldown) to catch up. The existing PlannedGridW
  soft cap correctly _backed the charge off_ toward available PV, but floored at
  0 and never flipped to discharge, so the battery never supported the load.

  The soft cap's back-off may now go **negative (discharge)** on a
  charge-from-PV-surplus slot, driving projected grid back toward the plan's
  `PlannedGridW` (~0) — i.e. the battery covers the load the moment PV can't,
  instead of importing. This is the charge-side mirror of the existing
  discharge-slot cover-load carve-out.

  Three dispatch rails were aligned through a single `coverLoadChargeSlot`
  predicate so the discharge isn't undone downstream: the soft-cap floor,
  `planHasNonDischargeIntent` (so `noSelfDischarge` doesn't re-clamp it), and the
  plan/exec sign floor (so it isn't treated as a sign mismatch).

  **The same cover-load behaviour now also applies to `planner_arbitrage`
  _idle_ slots.** An idle slot (the DP planned neither charge nor discharge,
  expecting PV to cover the load) used to stay on the energy path — which yields
  a 0 W target and can't react — so a forecast miss left the site importing while
  the battery sat idle. Idle `planner_arbitrage` slots now fall through to the
  reactive PI / grid=0 path, the same one `planner_passive_arbitrage` idle slots
  already use: the battery discharges to cover a live import, and the existing
  live-export gate still prevents it from reactively absorbing a live PV surplus
  (the DP's idle choice is honoured on the charge side).

  Scope is deliberately narrow and safe:

  - Only `planner_arbitrage` (mirroring the existing `planner_passive_arbitrage`
    behaviour). `planner_cheap` idle slots keep the non-discharge block — only
    deliberate discharge slots are exempt there.
  - Charge slots: a deliberate grid-charge (`PlannedGridW` ≥ the 100 W import
    band) still floors at 0; only charge-from-PV-surplus and idle slots flip to
    reactive cover-load.
  - Normal sunny charge-from-surplus operation is unchanged (the cap only fires
    on a live import divergence; absorbing surplus is untouched).
  - The SoC floor, fuse guard, and slew limiter still bound the discharge.

  Does not change PV forecasting or any planner mode other than
  `planner_arbitrage`.

- 49a3046: loadpoint: detect CTEK NCRQ (car-side refusal) and stop allocating PV to a phantom EV sink

  When a vehicle hits its onboard SoC target mid-session, the CTEK driver reports
  `CHRG → NCRQ` ("No Charge Request") — the car has decided it's done, even
  though the cable is still plugged in. Before this fix `classify_state` had no
  branch for NCRQ, the loadpoint manager kept inferring a low SoC from the
  session's plug-in anchor, and the MPC kept allocating multi-kW of PV surplus
  to a sink that would never accept it. With a saturated home battery and no
  other dump load, the surplus spilled to the grid — sometimes at negative spot.

  The fix wires car-side refusal end-to-end:

  - `drivers/ctek_hybrid.lua` — `classify_state` recognises `NCRQ` and emits a
    new `request_active` flag in the EV table (false on NCRQ, true otherwise).
  - `internal/loadpoint` — `Manager.Observe` takes a `requestActive bool`. When
    the vehicle holds NCRQ past `NCRQCompletionThreshold` (90 s) on a session
    with a configured target, the inferred SoC pins to `targetSoCPct` and
    `SoCSource` becomes `"ncrq"`. The latch clears on plug-out only — a transient
    EVSE retry isn't enough to reopen the allocation.
  - `cmd/forty-two-watts` — `telAdapter` parses `request_active` from
    `DerReading.Data`, defaulting to `true` so non-NCRQ-aware drivers (Easee,
    Zap, etc.) keep their existing behaviour.

  The pinned SoC then flows naturally into `mpc.LoadpointSpec.InitialSoCPct`
  on the next replan: `InitialSoCPct == TargetSoCPct` means the DP allocates
  0 W to this loadpoint and the PV/battery curtail-vs-export trade-off no
  longer competes against a fictional sink.

- e0ba0bb: **A charge schedule now overrides the surplus 1-phase forecast lock.** On a
  cloudy day the surplus_only logic can pin a loadpoint to 1-phase for the whole
  day (`surplusLockedTo1P`, the "today's PV can't sustain 3Φ" verdict). That lock
  is sticky and was applied even when the operator had set a **deadline-driven
  charge schedule** that needs 3-phase grid power — so an "11 kW by 13:00"
  schedule was silently throttled to ~3.7 kW (1-phase) and could miss its target.

  Phase selection now puts an **active schedule first**: when a schedule SoC
  target is set, the charger is given the operator's explicit phase pin or
  `auto` (never forced to `1p` by the surplus optimisation), so a scheduled
  charge can use 3-phase. With no schedule, the surplus 1-phase lock and the
  30-minute near-term dwell verdict behave exactly as before. The precedence
  lives in a single pure `resolvePhaseMode` helper with a table-driven test.

## 0.111.0

### Minor Changes

- a129137: **Replace the SoC safety floor with downside-PV planning.** The MPC's forecast-
  risk reserve was a `soc_safety_floor_pct` (default 25 %) — a soft cost penalty
  that kept SoC above a percentage on PV-surplus slots. A percentage is the wrong
  unit (25 % of a 5 kWh battery and a 40 kWh battery hedge wildly different
  absolute risk), it couldn't be set low or disabled (`0` was forced back to
  25 %), and as a separate penalty it could fight legitimate "run down now, refill
  cheap later" decisions.

  The planner now instead optimises against **downside PV**: `PV_plan = forecast −
k·σ`, where σ is the live PV forecast-error std (the pvmodel residual std) and
  `k = pv_forecast_safety_k` (default 1.0; `0` disables the hedge). The DP no
  longer runs the battery down betting on PV that may not arrive, so a reserve
  _emerges from the live forecast uncertainty itself_ — large on variable cloudy
  days, ~zero on clear days, and naturally inert in winter / no-sun (so passive
  runs its charge-cheap / discharge-for-self-consumption loop down to the hardware
  floor). No separate magic floor; the robustness comes from the economics.

  **Config:** new `pv_forecast_safety_k` (pointer; unset → 1.0, explicit `0` →
  no hedge). `soc_safety_floor_pct` and `safety_floor_penalty_ore_kwh_hour` are
  deprecated — still parsed so existing config loads, but ignored with a warning.
  Remove them and set `pv_forecast_safety_k` instead.

## 0.110.0

### Minor Changes

- 34335cf: **Document and support running off a Mac mini or a generic Linux server.**
  The Docker stack already ran on any Linux box via `docker-compose.yml`,
  but that file uses `network_mode: host` — a Linux-kernel feature that, on
  macOS, binds to the Docker Desktop VM rather than the Mac, leaving the
  dashboard unreachable and silently breaking device discovery.

  - **`docker-compose.macos.yml`** — a self-contained macOS compose file
    that swaps host networking for bridge networking with published ports
    (`8080`, `1883`). The app reaches the embedded broker by service name
    (`mosquitto:1883`), and the `ftw-updater` sidecar is wired to the
    macOS file so the in-app Update/Restart buttons recreate the right
    containers.
  - **`scripts/install-macos.sh`** — one-shot macOS installer: verifies
    Docker Desktop is up, lays out `~/forty-two-watts`, fetches the macOS
    compose file + broker config, and brings the stack up. The Linux
    installer now bails early with a pointer when run on macOS.
  - **`docs/deploy-platforms.md`** — new guide covering both the generic
    Linux server path (Ubuntu/NUC/VM: install, `ufw`, device-identity
    caveats) and the Mac mini path (Docker Desktop networking caveats:
    point MQTT at `mosquitto`, use explicit driver IPs since mDNS/broadcast
    don't cross the VM boundary, keep-it-running tips). `docker-compose.yml`
    and `operations.md` now cross-reference it.

- f6935e4: **Add `site.max_export_w` — an opt-in site export ceiling below the
  physical fuse.** Some inverters trip into a protective fault on
  _sustained_ grid export well under the breaker rating: the Ferroamp
  EnergyHub faults to state `0x8030` after ~8 kW of continuous midday
  export (battery discharge stacked on PV surplus) and only recovers as PV
  wanes — losing hours of solar. Recurred daily on a live
  `planner_arbitrage` site whose plan discharged the battery into the
  morning price peak while PV was already exporting; grid voltage and
  frequency were both in spec at every trip, ruling out a normal grid
  protection.

  `max_export_w` (W, magnitude; `0` = disabled, the default) is enforced
  on two layers:

  - **Dispatch** — the fuse guard's export side now scales battery
    discharge against `min(fuse − margin, max_export_w)` via the new
    `(*State).effectiveExportCeilingW`, mirroring the import-side
    `effectiveImportCeilingW` / `peak_import_ceiling_w`. Hot-reloadable.
  - **MPC** — every plan slot's export limit becomes
    `min(FuseMaxW, max_export_w)` (`clampSlotGridLimits`), so the DP never
    _schedules_ a discharge that would over-export — fixing the root cause
    rather than only clamping at execution time. Applied at startup
    (parity with the existing per-slot fuse plumbing).

  Off by default; existing sites are unaffected until they set the knob.
  The full-battery, PV-only over-export case still needs PV curtailment —
  the discharge clamp can only scale battery action, not PV.

- b4d3db6: **Savings: baseline now includes EV charging priced at the day's average,
  so EMS-scheduled EV laddning shows up as savings instead of zeroing out.**
  Previously the `BaselineCostOre` returned by `state.DailyCostBreakdown`
  (and surfaced by `/api/savings/daily` as `baseline_cost_ore`) was
  `Σ slot ( house_load_w × spot_total )`, where `house_load_w` was
  explicitly the meter reading minus EV (see
  `main.go`'s `loadW := gridW − batW − pvW − evW`). Two consequences:

  1. When the EMS scheduled EV charging onto a near-zero spot hour, that
     energy contributed ~0 to baseline but the matching grid import still
     went into `ActualCostOre`. Saved-tal looked flat or even negative.
  2. When the EV was charged on a higher-priced hour (cold-start, no
     override), actual rose while baseline didn't move — the metric was
     systematically biased toward "lost" whenever the EV was active.

  The breakdown now treats EV separately:

  - `BaselineHouseOre` keeps the slot-by-slot house pricing (unchanged
    behaviour for the EV-less case).
  - `BaselineEvOre = EVWh × AvgImportOreKwh / 1000` prices the day's EV
    energy at the day's time-weighted average spot. Interpretation: "a
    dumb charger with no timing awareness would have paid the day's avg
    per kWh". Smart scheduling onto cheap hours then surfaces as savings;
    charging on a peak shows up as a penalty. Symmetric.
  - `BaselineCostOre = BaselineHouseOre + BaselineEvOre` (sum exposed for
    back-compat).
  - `EVWh` is derived per history sample as
    `grid_w − bat_w − pv_w − load_w` (clamped non-negative), the inverse
    of `main.go`'s identity. No schema change.

  The `/api/savings/daily` response gains `ev_wh`, `baseline_house_ore`,
  and `baseline_ev_ore` fields so the UI can render the EV share of
  savings separately. Existing fields (`baseline_cost_ore`, `saved_ore`,
  `flat_cost_ore`) keep their names; their values now incorporate the EV
  term.

  Historical days will re-render with the new baseline once a process
  restart clears the savings cache; volume columns are unchanged.

### Patch Changes

- 8df5c11: Fix backend safety edge cases around driver default timeouts, stale site-meter fallback, loadpoint surplus-only persistence, and MPC idle action selection with asymmetric power limits.
- 1cca922: **Easee driver: pause+resume the contactor on a live phase flip so 1Φ→3Φ
  actually takes effect.** The Easee only latches its phase count when a session
  (re)starts — writing `phaseMode=3` while a session is actively charging at 1Φ
  leaves the contactor on a single phase, so a loadpoint that crossed from 1Φ to
  3Φ (e.g. a schedule ramping to 11 kW) stayed throttled to ~3.7 kW. Field-
  confirmed: only a manual pause+resume flipped it.

  The driver now pauses charging before writing the new `phaseMode` on a real
  mid-session flip (`last_sent_phases` already set); the existing auto-resume
  (offer > 0 while paused) re-closes the contactor on the new phase count. The
  first command of a session is unaffected (no live contactor to recycle).

- 32c238e: **surplus_only EV charging: smooth the step setpoint so the EV and home
  battery stop fighting over the same PV surplus.** The surplus*only setpoint
  magnitude tracked the \_instant* surplus and snapped to an `allowed_steps_w`
  step every 5 s tick. Because `surplusW = −gridW + batW + evW` counts the home
  battery's current charge power as EV-available, a single-tick wobble (the
  battery briefly backing off, a cloud edge, a load twitch) ratcheted the EV up
  a step it couldn't hold — it collapsed the next tick, and the repeated
  multi-kW load swing whipsawed the home battery's reactive PI into integrator
  windup, so the battery stopped delivering its planned discharge (an EV↔battery
  limit cycle; observed live as `ev_w` swinging 0–4.7 kW and the battery
  under-delivering to ~4% of plan).

  The step setpoint now uses **asymmetric smoothing**: down-steps still track the
  instant surplus (the no-import promise is unchanged), but an **up-step is gated
  on the rolling average** — the EV only climbs to a higher step when the smoothed
  surplus sustains it. This breaks the limit cycle: the EV ramps up only on a
  genuine surplus rise and the home battery's PI stays stable. Pause/resume
  hysteresis and the no-import guarantee are untouched.

- 990457e: fix(mpc): include planned EV loadpoint power when computing PV curtailment limit

  `annotateCurtailment` previously only considered house load + battery charge when deciding how much PV can be safely absorbed locally before recommending `pv_limit_w`. When the planner had scheduled EV charging (`LoadpointW > 0`) in a negative-export-revenue slot, the limit would be too low and a curtailment-capable driver could starve the EV session the DP itself had chosen.

  The fix adds `max(0, LoadpointW)` to the local-consumption total, matching the accounting already used for battery charging. Updated godoc, docs, and added regression test.

  This only affects sites using both planner strategies that can produce export + a PV-curtailment-capable driver + configured loadpoints.

- 4f2e204: Fix dashboard UI state regressions around settings edits, notification history, history cakes, and the Plan Today horizon.
- 9f10e91: fix(loadpoint): reactive per-phase fuse clamp for the EV charger

  The site-level fuse guard only protects the three-phase _total_ — a single
  phase can still trip from house-load imbalance (a vacuum, kettle or oven on
  one leg) stacked on top of the EV's per-phase draw, which forced manual
  ramp-downs in the Tesla app. The loadpoint now reads the site meter's live
  per-phase currents (`meter_l1_a/l2_a/l3_a`) and reactively caps the EV's
  `max_amps_per_phase`: the worst phase drops by the full overage the instant
  it nears the breaker, and recovers at 1 A/tick once there is headroom
  (fast-down / slow-up servo, deadband below the limit). Pure, table-tested
  `nextFusePhaseCapA`; clamp disabled cleanly when per-phase telemetry is
  absent.

## 0.109.0

### Minor Changes

- af6435c: **Relay: the 4-digit code is now a one-time exchange for a session grant,
  not a standing password.** Previously, once a pair session was approved,
  anyone who got hold of the `/h/<token>/…` URL had full access for the
  rest of the TTL — and for MCP that means powerful tools
  (`run_command`, `modbus_write`, `deploy_driver`, `write_file`). A
  forwarded or leaked-from-history URL was effectively a host handover.

  Now, accepting the code mints a high-entropy session grant (32 bytes,
  CSPRNG). It is handed to the friend exactly once:

  - **MCP**: the landing page prints
    `claude mcp add ftw-friend --transport http <url>/h/<token>/mcp --header "Authorization: Bearer <grant>"`.
    `/h/<token>/mcp` now requires that Bearer grant.
  - **Browser/dashboard**: approval sets an `HttpOnly; Secure;
SameSite=Strict` `ftw_grant` cookie scoped to the session path;
    `/h/<token>/web/…` now requires it.

  A leaked-but-already-active URL is useless without the grant — the
  recipient lands back on the code-entry page and doesn't have the
  out-of-band 4-digit code (5 wrong tries still locks it). The grant is
  validated constant-time, never forwarded to the host, and expires with
  the session. `POST /h/<token>/approve` now responds `200 {"grant":"…"}`
  instead of `204`.

  Works on the existing path-based routes — no subdomains or new domain
  required (the browser-dashboard _rendering_ fix and any subdomain work
  remain deferred; see `docs/goals/relay-subdomain-sessions.md`).

### Patch Changes

- ce92b4a: **Fix: relay landing page rejected every approval code as "Wrong code"
  even when the friend typed the right one.** The `fmt.Fprintf` that
  renders the landing HTML in `ftw-relay`'s `publicLanding` passed format
  arguments in the wrong order, so the embedded JS `const TOKEN` was
  populated with the token state (`"pending"`) instead of the actual
  session token. The Activate button then POSTed to
  `/h/pending/approve`; the relay couldn't find that token and returned
  `403 Forbidden`, which the page surfaced as "Wrong code" regardless of
  what was typed. As a side effect "From:" showed the token, "Intent:"
  was empty, and "State:" showed the intent.

  Argument order is now `as → intent → state → token`, matching the
  positional verbs in `landingHTML`. A regression test
  (`TestLandingPageTokenConstMatchesPath`) pins the JS const + each label
  row so a future reshuffle can't silently regress the approve POST path.

## 0.108.2

### Patch Changes

- 0779ff2: **Hardening: cover-load and passive-arbitrage-idle carve-outs now reset stale
  energy-path bookkeeping on every tick they fire**, mirroring what
  `preparePlannerSelf` already does for `planner_self`.

  Without this, `slotDelivered` / `lastTickTs` / `currentDirective` could
  carry leftover state from a prior energy-path tick into the carve-out
  window. A subsequent transition back to the energy path within the same
  15-min slot (e.g., a mid-slot replan flipping the slot's intent, or an
  operator mode-hop) would then read those stale values and miscompute
  `remainingWh`. Same forward-transition risk that `planner_self` has
  guarded against since PR #131.

  No new behaviour, no signal change in the steady-state cover-load reactive
  path — purely defence-in-depth for plan-refinement / mode-transition
  scenarios. Two regression tests pin the bookkeeping reset for both the
  `planner_arbitrage` cover-load and the `planner_passive_arbitrage` idle
  carve-outs.

## 0.108.1

### Patch Changes

- 1160393: fix(pvmodel): MPC now consumes the unanchored structural PV predictor so the rolling residual correction (PR #381) is not applied twice. Previously `mpcSvc.PV` was wired to `pvSvc.Predict`, which already folds in the live-vs-model now-anchor; combined with `PVResidualCorrect` the planner saw the structural-vs-live bias subtracted twice and could plan as if PV was ~0 W on a sunny day with a heavy downward residual. A new `pvmodel.Service.PredictStructural` returns the RLS-only prediction; the anchored `Predict` is kept for UI overlays and dispatch's live-reading path.

## 0.108.0

### Minor Changes

- b887541: **PV twin now applies a short-horizon residual correction on top of the
  structural RLS prediction.** The RLS model's forgetting factor (~3h
  half-life @ 60s cadence) is tuned to learn site orientation, shading
  and slow soiling drift; it does not respond fast enough to "today's
  persistent NWP bias" — e.g. when measured cloud cover is heavier than
  the forecast assumed for the last 90 minutes, structural predictions
  stay biased high while RLS chews through the samples needed to adapt.

  The new layer keeps a 2-hour rolling buffer of (predicted_at_t,
  actual_at_t) pairs, computes the mean residual, and applies it as an
  additive bias to MPC slot predictions, fading linearly over a 2 h
  horizon (full correction ≤ 30 min, zero by 120 min). Beyond 2 h the
  structural model is again the best estimate — weather fronts roll in,
  time-of-day shifts, and the residual is no longer relevant.

  Gates (`go/internal/pvmodel/residual.go`):

  - ≥ 20 samples in the 2 h window before any correction applies.
  - `|mean residual|` ≥ 25 W → otherwise treated as "no bias detected".
  - `std / |mean|` ≤ 1.0 → variance-dominated streams are skipped.
  - `dt ≤ 0` (past slot) → factor = 0.

  Wiring: `pvmodel.Service.ResidualCorrect` is plumbed into
  `mpc.Service.PVResidualCorrect` (new optional hook). The planner calls
  the corrector on the slot midpoint inside `buildSlots`, after the twin
  prediction and before `selectPlannerPVW` blends with the NWP forecast.
  A nil hook is a hard no-op, so existing wiring without the corrector
  is unchanged.

  **PV only**: load is multimodal (appliances cycling) and a rolling-mean
  correction can chase the noise. Variance gate would catch it most of
  the time, but risk/reward is poor without dedicated diagnostics.
  Revisit when load observability lands.

  Diagnostics exposed via `GET /api/pvmodel`:
  `pv_residual_correction_w` (the value the planner would apply 15 min
  out), `pv_residual_sample_count`, `pv_residual_mean_w`,
  `pv_residual_std_w`, `pv_residual_window_minutes`.

- 2ff3d09: feat(mpc): tighter replan triggers + twin-driven replan signal

  Tightens the reactive replan thresholds (PV 500→250 Wh, load 400→200 Wh,
  half-life 15→8 min, cooldown 60→30 s) and adds a third trigger that fires
  when the PV or load twin's CURRENT prediction has shifted materially (RMSE

  > 250 W PV / 200 W load over the next 16 slots) from the prediction the
  > active plan was built on.

  The twin already self-corrects every cycle through RLS; the planner only
  consumed its output every 15 min. The new signal closes that gap without
  waiting for the integral-of-error to accumulate. Replanning is ~100 ms on
  a Pi 4 (51 × 21 × 193 DP cells, sub-1 % CPU) — being stingy was the wrong
  default.

### Patch Changes

- 55fb0c3: **Codex review follow-ups for v0.107.0** — fixes 2 P1 and 2 P2 review
  findings on the dispatch / loadmodel changes shipped in v0.107.0.

  **P1: Heating coefficient survives restarts.** `main.go` had been calling
  `loadSvc.SetHeatingCoef(cfg.Weather.HeatingWPerDegC)` at startup, which
  unconditionally overwrote any value persisted from previous training.
  After every binary update the adaptive fit was thrown away. New
  `SeedHeatingCoef(w)` only writes the value when the model has no samples
  yet — operator config is the cold-start prior, observation drives the
  value once learning has begun. `SetHeatingCoef` remains for explicit
  operator overrides.

  **P1: Cover-load carve-out actually chases grid=0.** The PR #378
  carve-out only set `useEnergyPath = false`; in production `main.go` wires
  both `SlotDirective` and `PlanTarget`, so the code fell into the legacy
  `!useEnergyPath` branch and called `SetGridTarget(plannedImportW)` —
  chasing the planned positive import instead of grid=0. Result: cover-
  load slot with a 1.7 kW planned import would back the battery off all
  the way to idle instead of covering live load. Fixed by forcing
  `SetGridTarget(0)` for carve-out slots and skipping the legacy
  PlanTarget block when a carve-out predicate fires.

  **P2: Live-export gate predicate tightened.** `passiveArbitrageIdleSlot`
  used `dir.BatteryEnergyWh <= idleWhGate`, which is true for _any_
  negative-energy slot (planned discharge). Tightened to
  `|BatteryEnergyWh| ≤ idleWhGate` so the predicate names what it does
  (true idle only). The planned-discharge case is now folded into
  `coverLoadDischargeSlot`, which was also extended to cover
  `planner_passive_arbitrage` (not just `planner_arbitrage`), and the
  live-export gate now fires on either predicate.

  **P2: SlotDeliveryStats catches sign mismatches.** Planned `-425 Wh`
  discharge vs actual `+425 Wh` charge would have scored `|actual| /
|planned| = 1.0` = "on target" — the largest possible miss, invisible
  on `/api/status`. New `SignMismatchCount` field fires when planned and
  actual have opposite signs (and both exceed the idle cutoff). The
  magnitude over/under counters then only fire on same-sign cases,
  keeping their semantics clean.

## 0.107.0

### Minor Changes

- adf3f86: **Fix: `planner_arbitrage` cover-load discharge slots now chase the live
  zero-grid line instead of rigidly running the planned discharge power.**
  When the DP picks a discharge slot to _offset expensive import_ (rather
  than to _export at peak price_), the energy-allocation path used to lock
  the battery at `remainingWh × 3600 / remainingS` regardless of live
  conditions — exporting at spot price any forecast-load undershoot and
  under-covering any forecast-load overshoot. The EMS now routes these
  slots through reactive PI on grid=0, the same path
  `planner_passive_arbitrage` non-charge slots and `planner_self`
  participant slots already use.

  Detection: `PlannedGridW > -100 W` (no significant planned export) AND
  `BatteryEnergyWh < -50 Wh` (discharge planned). Peak-export slots
  (`PlannedGridW < -100 W`) stay on the energy path — extra export there is
  bonus revenue at the price the DP picked the slot for. Charge slots
  stay on the energy path so deliberate grid-charge intent is honoured.

  Found 2026-05-28: plan estimated baseload 1.7 kW for a slot that scheduled
  the battery to be empty by 23:30. Real load was 0.9 kW; battery sat at
  -1.7 kW exporting 800 W at spot. Then load surged to 3.2 kW and the
  battery stayed at -1.7 kW, forcing 0.5 kW import. Both directions are
  now reactive — the slot's Wh budget guides where the battery is
  generally headed, the meter decides the instantaneous power.

- fdbf53c: **Load model now adapts the heating coefficient online from measurements.**
  Previously `HeatingW_per_degC` was operator-set and never moved — if the
  value drifted from reality (or the house turned out not to track outdoor
  temperature at all), forecasts silently inflated cold-day load and the
  MPC made decisions on phantom heating draw.

  The fit runs as one-parameter SGD on the prediction residual:
  `coef ← coef + α · err / deltaT`. Gated on `bucket.Samples ≥
MinTrustSamples` (residual derives the slope from the bucket baseline)
  and on `deltaT ≥ 3 °C` (warm samples and near-reference samples have no
  heating signal to extract). Clamped to `[0, 1500] W/°C`.

  The fit runs **before** the outlier filter so a wildly stale coefficient
  can recover — without that ordering, every cold sample under a wrong
  coef looks like an outlier vs the warm-day MAE and nothing could ever
  pull the value down.

  Operator config (`Planner.HeatingWPerDegC` / `SetHeatingCoef`) still
  seeds the initial estimate and is re-applied on
  `POST /api/loadmodel/reset`. From there observation drives the value.
  Households whose load is temperature-independent (district heating,
  solar-gain-dominated shoulder seasons, well-insulated homes) converge
  toward 0 W/°C.

  Found 2026-05-28 on site .40: planner predicted 2782 W load for a sunny
  May afternoon (actual 504 W). Root cause was the un-adapted heating
  term — `300 W/°C × (18 − 11.4 °C) = 1980 W` of phantom load applied
  without seasonal / solar-gain awareness. The dispatcher fix in #375
  prevents the _symptom_; this change addresses the _cause_.

- c1cbda7: feat(diagnostics): per-slot Wh delivery tracking for reactive dispatch paths

  Adds an independent per-slot Wh accumulator that runs on every dispatch
  tick regardless of which execution path was taken (planner_self, planner
  passive_arbitrage idle slots, the planner_arbitrage cover-load carve-out
  from PR #378, manual modes, plain self_consumption). At slot rollover
  the actual fleet delivery is compared against the plan's
  `BatteryEnergyWh`; ratios outside [0.5, 1.5] are logged and bump
  `SlotDeliveryStats.OverDeliveryCount` / `UnderDeliveryCount`, surfaced
  on `/api/status`. Idle slots (|planned| ≤ 50 Wh) are skipped — ratio
  against ~0 is meaningless.

  Pure observability — no dispatch decision reads the counters and no
  hard Wh cap is applied to reactive paths. The point is to measure
  first, decide on enforcement later.

### Patch Changes

- bdf2352: **Fix: `planner_passive_arbitrage` no longer absorbs live PV surplus into the
  battery on a plan-idle slot.** When the DP picked idle for a slot
  (`battery_w = 0`) and live conditions turn out to have more PV (or less
  load) than the forecast assumed, the dispatcher now holds the battery at
  0 and lets the surplus export — rather than collapsing to
  self-consumption and chasing `grid = 0` by ramping the charge up.

  The DP picks idle slots deliberately, often to preserve export revenue
  at the current spot when future PV is plentiful and future prices are
  lower. The old behaviour reactively swallowed that surplus because the
  fallback path was symmetric with self-consumption ("balance to zero"),
  which discards the DP's intent. The gate is the mirror of
  `plannerSelfExportSurplusGate`, but triggered on the **live** baseline
  grid (`grid_meter − Σ battery_w`) rather than the plan's forecasted
  grid — for the slot we're already in, live measurements override the
  (possibly-stale) forecast.

  Reactive discharge on live import is unchanged: a passive-arbitrage
  idle slot with the meter importing still allows the battery to cover
  the load. The change is one-sided — block reactive charging when the
  meter shows export potential the forecast missed.

  Found 2026-05-28 on a sunny May afternoon with a wildly over-estimated
  load forecast: planner expected ~2.8 kW load vs. actual ~0.5 kW, picked
  idle on net-≈0 forecast, and the dispatcher charged 2.6 kW into the
  battery despite high current spot (160 öre), low future spot (95 öre),
  and abundant forecast PV in upcoming slots.

## 0.106.0

### Minor Changes

- 9638c78: **Ferroamp self-healing watchdog for the sticky-pplim trap.** When the
  SSO reports the post-incident signature — DC bus voltage > 200 V, zero
  PV current, no fault, relay closed — continuously for ten minutes, the
  driver now auto-publishes `pplim arg=<pplim_release_w>` to release
  the lock. Operator opts in by setting `config.pplim_release_w > 0`;
  without it, the watchdog logs a per-incident warning but does not
  publish (we have no safe release value to send).

  A five-minute cooldown between successive recoveries prevents command-
  spam if the release doesn't take. A new `stuck_pv_recovery_count`
  metric tracks lifetime recovery count so operators can alert on a
  chronic condition.

  Reuses the existing `pplim_release_w` field — same value, dual
  purpose (dispatcher `curtail_disable` release AND watchdog
  self-recovery).

  Layered with [#367](https://github.com/frahlg/forty-two-watts/pull/367)
  (driver hard-fail on `pplim arg=0`) and the dispatcher fix in the
  parallel PR (`fix(curtail): no spurious release ...`) this is the
  third and final layer of defense against the 2026-05-27 brick.

### Patch Changes

- 312e9ba: **Defense-in-depth against the 2026-05-27 Ferroamp brick.** Two
  independent changes that, combined with PR #367's driver-side hard
  fail on `pplim arg=0`, eliminate every known trigger path:

  - **Dispatcher**: `ComputePVCurtail` no longer emits a `curtail_disable`
    release simply because a previously-curtailed driver dropped out of
    the proportional allocation due to its own `|PV|` crashing to ~0
    (often a direct consequence of OUR curtail throttling that driver
    down). The release is now only sent when the curtail directive
    truly clears, or the driver is removed from `SupportsPVCurtail`, or
    the driver goes offline. Also: per-driver allocations rounding to
    `≤ 1 W` are suppressed entirely — never publish a near-zero
    `pplim` that some inverters treat as a hard "limit to 0 W" lock.

  - **Ferroamp driver**: subscribes to `extapi/control/response`
    (was: `extapi/result` — wrong topic, never received anything),
    parses `{"status":"ack|nak", ...}` responses, and exposes
    cumulative `extapi_nak_count` + `extapi_ack_count` metrics. NAK
    responses are also logged as warnings with `transId` + `msg`
    fields. The 2026-05-27 brick was preceded by minutes of
    `nak: no available ESOs detected in system` that we couldn't see
    through ftw telemetry — now the operator can alert on any non-zero
    NAK rate.

  Tests added:

  - Four new dispatcher regressions in `control/pv_curtail_test.go`
    guarding the suppression / release semantics.
  - One driver test in `drivers/lua_ferroamp_curtail_test.go`
    asserting NAK + ACK counter advancement.

- 322ffe2: **Ferroamp safety fix:** the Lua driver now refuses to publish
  `pplim arg=0` from any `curtail` / `curtail_disable` path.

  Ferroamp's extapi treats `{"cmd":{"name":"pplim","arg":0}}` as
  "limit PV output to 0 W" — same wire bytes as a naive release would
  have, opposite semantics. The inverter sticks at 0 W PV until the
  operator clears pplim from the Ferroamp portal or power-cycles the
  EnergyHub. On 2026-05-27 this fired against a live SE4 site after the
  dispatcher's proportional curtail allocation gave a 0-share to
  Ferroamp; recovery required a 30+ minute outage and a portal-side
  reset.

  Changes:

  - `curtail` with `power_w <= 0` is now a logged no-op (was: published
    `pplim arg=0`).
  - `curtail_disable` is a logged no-op by default (was: published
    `pplim arg=0`). To restore automatic release, set
    `config.pplim_release_w` on the driver to the inverter's nominal
    max (e.g. `15000` for a 15 kW SSO). The driver then publishes
    `pplim arg=<release_w>` which Ferroamp accepts as "raise the limit".
  - New unit tests guard the wire payload against any regression that
    reintroduces `pplim arg=0`.
  - Docs in `docs/configuration.md` describe the trap and the new
    config field.

  Operators with `supports_pv_curtail: true` on Ferroamp **should** add
  `config.pplim_release_w: <SSO-rated-watts>` to keep curtailment
  auto-releasing. Without it, curtail still engages correctly, but
  release becomes a portal action.

## 0.105.0

### Minor Changes

- c206f4c: **Friend-types-code redesign of the pair-approval flow.** v0.104.0 shipped the code on both sides (dashboard + friend's landing page) and required the operator to type it back in — confusing UX, and the cross-origin POST from the LAN dashboard to the public relay was blocked by CORS so the Allow button silently did nothing.

  New flow:

  - Dashboard displays the 4-digit code along with the URL for the operator to share. "Copy code" and "Copy URL + code" buttons make the bundle easy to send in one Signal/SMS message.
  - The relay's landing page **no longer shows the code**. It shows an input field. The friend types the code they received separately from the host.
  - POST happens same-origin (browser → relay), no CORS surprises.
  - On success, the page reveals the dashboard URL + the `claude mcp add` one-liner.

  Security model is unchanged in substance — possession of (URL + code) activates the session — but the flow now matches the operator's mental model (share both, friend types code). The host no longer has to be live at connect-time to approve.

  Tests adjusted: relay landing-page test now asserts the code is **NOT** present in the served HTML; component source-hygiene tests assert the operator-side input field is gone. 31 node-tests + Go test suite all green.

## 0.104.0

### Minor Changes

- 8e2c08f: **Pair-card v2 with real relay presence + voice-channel approval.** When the friend opens the relay URL, the dashboard now surfaces the full URL with a Copy button, the 4-digit voice-channel approval code in big numbers, and an inline Allow form that POSTs the typed code straight to the relay's `/h/<token>/approve` once the operator hears the matching digits from their friend on voice. The misleading "0 clients connected" counter is replaced with a live presence indicator (live / active / idle / pending / dead) driven by a new `GET /tunnel/sessions/<token>/info` endpoint on the relay that tracks landing-page hits + last-tunneled-request timestamps; ftw-pair polls it every heartbeat and forwards the snapshot to `/api/pair/status`.

  The friend-message template is rewritten for the URL flow — no more `curl install-ftw-connect.sh` references, no more old binary install path. Operator-facing security: if the friend reads back a code that doesn't match the one shown on the dashboard, the validator refuses to approve and warns "leaked URL".

  Pure render helpers split into `web/components/ftw-pair-card-render.js` and covered by 42 `node --test` cases (state-machine snapshots, golden-string assertions on the friend message, source-hygiene checks that catch regressions where someone re-introduces `ftw-connect` references). Run with `npm test` from the repo root.

### Patch Changes

- cf93ada: Internal groundwork for owner remote access via passkey: adds the `trusted_devices` table in state.db with full CRUD (`SaveTrustedDevice`, `LoadTrustedDevices`, `LookupTrustedDevice`, `UpdateTrustedDeviceSignCount`, `DeleteTrustedDevice`) and pulls in `github.com/go-webauthn/webauthn` as a direct dependency. No user-visible surface yet — the host endpoints, relay `/me/<site-id>` routing, and enrollment/login UIs land in follow-up commits on this branch.

## 0.103.0

### Minor Changes

- 8841201: Disable the passive-arbitrage PV-charge bonus by default (was 30 öre/kWh).

  The bonus credited each kWh of battery charge fed from live PV surplus,
  intended to break ties when the DP saw "store PV now" and "export PV
  now, reimport later" as economically equivalent. In practice the import
  tariff + VAT asymmetry already makes storage strictly preferred under
  typical retail pricing, so the bonus was redundant.

  The redundancy is harmless on flat-price days, but on days with future
  negative-price hours the bonus pulled morning battery charging forward
  to the point where no SoC headroom remained when the negative-price
  window arrived — forcing PV export against negative prices instead of
  absorbing the (paid-to-consume) energy into the battery.

  Behavior change: operators who relied on the bonus can re-enable it
  explicitly via `planner.pv_charge_bonus_ore_kwh` in `config.yaml`.
  The previous fallback that silently reinstated 30 öre/kWh when the
  value was set to 0 has also been removed — 0 now means 0.

- 476a13c: Expose `CHARGE_CEIL_SOC` and `DISCHARGE_FLOOR_SOC` in the Ferroamp Lua
  driver as operator-tunable YAML config fields.

  ```yaml
  - name: ferroamp
    config:
      charge_ceil_soc: 1.0 # default 0.95 — charge all the way to 100%
      discharge_floor_soc: 0.05 # default 0.15 — discharge down to 5%
  ```

  Both fields are optional and default to the existing constants, so
  existing configurations behave identically. Out-of-range or
  non-numeric values are logged as warnings and the default is kept. To
  actually reach 100 % SoC the operator must also raise
  `planner.soc_max_pct` — the planner cap and the driver cap are two
  independent layers.

- bfc1504: **Replace `ftw-connect` with a URL on `relay.fortytwowatts.com`.** Friend opens a browser to `/h/<6-word-token>`, sees a 4-digit code, reads it to the host on voice, host clicks Allow on the dashboard. Then both Claude Code (`--transport http https://relay.../h/<token>/mcp`) and the web dashboard (`/h/<token>/web/`) work for the rest of the TTL.

  Under the hood: new `ftw-relay` HTTPS request-response relay (linux/amd64 + linux/arm64 release assets), new `internal/tunnel` long-poll protocol, rewired `ftw-pair` host loop. Deletes `ftw-connect`, `ftw-subetha`, `internal/subetha`, the curl installer script, and the old `docs/subetha-deploy.md` runbook. Operator deploys the new relay per `docs/relay-deploy.md` (Cloudflare Origin Cert + systemd, ~15 min).

  Known temporary regression: the dashboard's "friend connected" counter always shows 0 until a follow-up PR wires it through a new relay-side sessions endpoint.

### Patch Changes

- 7b95ce9: Switch the release pipeline from semantic-release to Changesets.

  - `.changeset/*.md` files drive the next version bump + CHANGELOG entry.
  - A "Version Packages" PR opens automatically when changesets accumulate
    on master; merging it cuts the tag and runs the binaries / docker /
    rpi-image / Discord jobs unchanged.
  - PRs to master are now gated on the `changeset-check` workflow — add a
    changeset with `npx changeset`, or apply the `no-changeset` label for
    pure docs / CI / chore PRs.
  - Hitchhiker codename header preserved via `scripts/apply-codename.cjs`.

## [0.8.0](https://github.com/frahlg/forty-two-watts/compare/v0.7.0...v0.8.0) (2026-04-16)

### Features

- **drivers/zap:** aggregate PV from attached inverters ([fb8ca88](https://github.com/frahlg/forty-two-watts/commit/fb8ca8869bea4cac079f68fd9d66a96e7428aac3))
- **drivers:** add Sourceful Zap meter driver ([f1877cc](https://github.com/frahlg/forty-two-watts/commit/f1877cc5b6abdfc7634fbfb07ccdedc927342144))

### Bug Fixes

- key local-vs-cloud HTTP on connection_defaults.host ([5b30477](https://github.com/frahlg/forty-two-watts/commit/5b3047711d7410ef68dff75280a4f1f262a4a55b)), closes [#76](https://github.com/frahlg/forty-two-watts/issues/76)

## [0.7.0](https://github.com/frahlg/forty-two-watts/compare/v0.6.1...v0.7.0) (2026-04-16)

### Features

- **drivers:** align Solis + Deye control with Zap reference ([#74](https://github.com/frahlg/forty-two-watts/issues/74)) ([281f4df](https://github.com/frahlg/forty-two-watts/commit/281f4dfc8027acfedb9ac8ea7ad6fba290ee30c0))

## [0.6.1](https://github.com/frahlg/forty-two-watts/compare/v0.6.0...v0.6.1) (2026-04-16)

### Bug Fixes

- add HTTP capability support for catalog drivers + clarify grid tariff label ([#75](https://github.com/frahlg/forty-two-watts/issues/75)) ([d4cc95e](https://github.com/frahlg/forty-two-watts/commit/d4cc95e21df5853af82f0f11fd69d762a96f353e))

## [0.6.0](https://github.com/frahlg/forty-two-watts/compare/v0.5.2...v0.6.0) (2026-04-16)

### Features

- EV driver UI + lifecycle controls + creds visibility ([#73](https://github.com/frahlg/forty-two-watts/issues/73)) ([52a482a](https://github.com/frahlg/forty-two-watts/commit/52a482a81701ec0e9da2bdfa94e06ca03f5fa21b))

### Bug Fixes

- 3 P1 + 1 P2 from Codex + UI cleanup ([48e0d28](https://github.com/frahlg/forty-two-watts/commit/48e0d2865beac703805765ab238058565f1e91e7))

### UI

- move EV credentials to Devices tab, remove EV Charger tab ([7cd2d9f](https://github.com/frahlg/forty-two-watts/commit/7cd2d9f3af4a547cf9370c29614607b764d9e59f))

## [0.5.3](https://github.com/frahlg/forty-two-watts/compare/v0.5.2...v0.5.3) (2026-04-16)

### Bug Fixes

- 3 P1 + 1 P2 from Codex + UI cleanup ([48e0d28](https://github.com/frahlg/forty-two-watts/commit/48e0d2865beac703805765ab238058565f1e91e7))

### UI

- move EV credentials to Devices tab, remove EV Charger tab ([7cd2d9f](https://github.com/frahlg/forty-two-watts/commit/7cd2d9f3af4a547cf9370c29614607b764d9e59f))

## [0.5.2](https://github.com/frahlg/forty-two-watts/compare/v0.5.1...v0.5.2) (2026-04-16)

### Bug Fixes

- 4 wizard review bugs — path traversal, /setup route, scan API, skip validation ([#70](https://github.com/frahlg/forty-two-watts/issues/70)) ([f691015](https://github.com/frahlg/forty-two-watts/commit/f691015fe154f59e4ce24914674ea924184f556a))

## [0.5.1](https://github.com/frahlg/forty-two-watts/compare/v0.5.0...v0.5.1) (2026-04-16)

### Bug Fixes

- prevent driver paths from accumulating "../" on each config save ([790429f](https://github.com/frahlg/forty-two-watts/commit/790429f79b56281e5fe5875cc6c51e2d3e05572e))

## [0.5.0](https://github.com/frahlg/forty-two-watts/compare/v0.4.0...v0.5.0) (2026-04-16)

### Features

- add setup wizard frontend (web/setup.html + web/setup.js) ([#66](https://github.com/frahlg/forty-two-watts/issues/66)) ([bc1a285](https://github.com/frahlg/forty-two-watts/commit/bc1a2850e8f15c2d1d6d483be6ed627df7b76f5b))
- bootstrap mode + network scanner for onboarding wizard ([#67](https://github.com/frahlg/forty-two-watts/issues/67)) ([267cef4](https://github.com/frahlg/forty-two-watts/commit/267cef42481ee8515abe0ef26ebb5721650d414e))
- wizard dashboard trigger + driver catalog enrichment ([#68](https://github.com/frahlg/forty-two-watts/issues/68)) ([78c83cf](https://github.com/frahlg/forty-two-watts/commit/78c83cf207bf0664e17dabca6c988fdb6f0e5e81))

## [0.4.0](https://github.com/frahlg/forty-two-watts/compare/v0.3.0...v0.4.0) (2026-04-16)

### Features

- config/UI improvements — kWh display, secure EV password, planner tab ([#65](https://github.com/frahlg/forty-two-watts/issues/65)) ([35ab03d](https://github.com/frahlg/forty-two-watts/commit/35ab03d7b5f63ffcc471bf28e1409d761bf0f7d2))
- Easee Cloud driver + host.http_get/post for Lua drivers ([#56](https://github.com/frahlg/forty-two-watts/issues/56)) ([4cdc942](https://github.com/frahlg/forty-two-watts/commit/4cdc9421590385e8f00301925d590f6fb093ebaf))
- EV charger config + credential masking in API responses ([#58](https://github.com/frahlg/forty-two-watts/issues/58)) ([c22cb80](https://github.com/frahlg/forty-two-watts/commit/c22cb805af960bcafc353846f62e2406fc791e17))

### Bug Fixes

- 5 Go-side P1 bugs from Codex review ([#46](https://github.com/frahlg/forty-two-watts/issues/46)) ([0cd2885](https://github.com/frahlg/forty-two-watts/commit/0cd2885bdb79d6a4c3116bb4930ec785cea8f944))
- 5 Go-side P1 bugs from Codex review ([#47](https://github.com/frahlg/forty-two-watts/issues/47)) ([4f2eaf6](https://github.com/frahlg/forty-two-watts/commit/4f2eaf69f626caddf2bae456ac047301f9a36840))
- address P2 review comments across control, MPC, drivers, and UI ([#64](https://github.com/frahlg/forty-two-watts/issues/64)) ([fcafa88](https://github.com/frahlg/forty-two-watts/commit/fcafa88f12c714a1930342dd9f28ea07d18440c2))
- **ci:** disable @semantic-release/github PR annotation features ([4020d46](https://github.com/frahlg/forty-two-watts/commit/4020d4606e0f81924cca5d0e06f4ab743bf8f1d5)), closes [#32](https://github.com/frahlg/forty-two-watts/issues/32) [#33](https://github.com/frahlg/forty-two-watts/issues/33) [#34](https://github.com/frahlg/forty-two-watts/issues/34) [#35](https://github.com/frahlg/forty-two-watts/issues/35) [#36](https://github.com/frahlg/forty-two-watts/issues/36) [#39](https://github.com/frahlg/forty-two-watts/issues/39)
- **ci:** switch semantic-release to conventionalcommits preset ([7e0bb89](https://github.com/frahlg/forty-two-watts/commit/7e0bb895f7a8f8271033336899bed8639e772dc4))
- **ci:** upgrade GitHub Actions to Node.js 24 (drop deprecated Node 20) ([4005bd8](https://github.com/frahlg/forty-two-watts/commit/4005bd8b982c091bff4dcd428cebbe1a08447242))
- Lua driver Command() reading wrong field — Sungrow ignored targets ([9237156](https://github.com/frahlg/forty-two-watts/commit/923715691d55c9dc5c3058b72271d00a72d9c93a))
- populate EV Charger tab from driver config when ev_charger is empty ([5e6b116](https://github.com/frahlg/forty-two-watts/commit/5e6b11676bc972a2c983d39a345a3b5f8dbc77dc))
- remove dead evSlider event listeners that crash app.js ([8ae76c7](https://github.com/frahlg/forty-two-watts/commit/8ae76c710b4ca2d15eb71399211849c4ce03a4bb))
- replace wonky Catmull-Rom spline with simple linear forecast ([abea431](https://github.com/frahlg/forty-two-watts/commit/abea431d7895504116600384c6a92e9577675607))
- show '...' instead of stale v0.1.0 while JS loads version ([dc65065](https://github.com/frahlg/forty-two-watts/commit/dc65065784cad8c018f64338284b5f4b6441ac22))
- **solaredge_pv:** read SunSpec scale factors every poll, not cached ([#38](https://github.com/frahlg/forty-two-watts/issues/38)) ([26f8793](https://github.com/frahlg/forty-two-watts/commit/26f8793f22888dc11d29fd157b10b4340da34c8d))

### Drivers

- add Eastron SDM630 Lua driver ([#18](https://github.com/frahlg/forty-two-watts/issues/18)) ([d5ad806](https://github.com/frahlg/forty-two-watts/commit/d5ad8066377371eb63f320969d153ece50d1266a))
- add Ferroamp Modbus driver (alt transport to ferroamp.lua) ([#31](https://github.com/frahlg/forty-two-watts/issues/31)) ([03b802c](https://github.com/frahlg/forty-two-watts/commit/03b802cefcd1f4d2e07ad05f493ca5643585ed0c))
- fix 9 P1 bugs flagged by Codex review ([#44](https://github.com/frahlg/forty-two-watts/issues/44)) ([b20e485](https://github.com/frahlg/forty-two-watts/commit/b20e485f5fa0a5a20d3a4e83d49410528f81ea1e))
- port Deye SUN-SG hybrid inverter to 42W v2.1 Lua host ([#29](https://github.com/frahlg/forty-two-watts/issues/29)) ([df8fbc0](https://github.com/frahlg/forty-two-watts/commit/df8fbc006375dfc2a3abeb2bc8ec0f01f3e1d0e1))
- port Fronius GEN24 (SunSpec) to Lua ([#19](https://github.com/frahlg/forty-two-watts/issues/19)) ([c1fc875](https://github.com/frahlg/forty-two-watts/commit/c1fc87559b404aa0429ed8ca0a71539e634cb59d))
- port Fronius Smart Meter (SunSpec Modbus, read-only) ([#24](https://github.com/frahlg/forty-two-watts/issues/24)) ([575895c](https://github.com/frahlg/forty-two-watts/commit/575895c7469283bd139deb481e601068045f7519))
- port GoodWe hybrid inverter (ET-Plus / EH) to Lua v2.1 ([#28](https://github.com/frahlg/forty-two-watts/issues/28)) ([e43d2d9](https://github.com/frahlg/forty-two-watts/commit/e43d2d92ef1a7fd26c65b839944bc8d98fa4915a))
- port Growatt hybrid inverter driver (read-only) ([#20](https://github.com/frahlg/forty-two-watts/issues/20)) ([92524ac](https://github.com/frahlg/forty-two-watts/commit/92524acdd890507873a6d5f54b3b6d4335b8e610))
- port Huawei SUN2000 hybrid inverter ([#15](https://github.com/frahlg/forty-two-watts/issues/15)) ([09a8855](https://github.com/frahlg/forty-two-watts/commit/09a88558d0ae17c7e6bdd26387c663badb55e37b))
- port Kostal Plenticore / Piko IQ (Lua, read-only) ([#21](https://github.com/frahlg/forty-two-watts/issues/21)) ([bdeca96](https://github.com/frahlg/forty-two-watts/commit/bdeca96e6c3e05cfe968e20ceb298221f2be5c84))
- port Pixii PowerShaper battery driver to v2.1 Lua host ([#22](https://github.com/frahlg/forty-two-watts/issues/22)) ([70a96d1](https://github.com/frahlg/forty-two-watts/commit/70a96d1120b2aab2cb12ef49688fe3cb204789e3))
- port SMA hybrid inverter Lua driver ([#23](https://github.com/frahlg/forty-two-watts/issues/23)) ([dd34555](https://github.com/frahlg/forty-two-watts/commit/dd3455577c7a3adebad252f81d40b81d3b982350))
- port Sofar HYD-ES/HYD-EP from hugin to Lua v2.1 ([#26](https://github.com/frahlg/forty-two-watts/issues/26)) ([14f6131](https://github.com/frahlg/forty-two-watts/commit/14f6131952b033381a5501f76265714a2b985f1c))
- port SolarEdge SunSpec inverter + meter to Lua (read-only) ([#30](https://github.com/frahlg/forty-two-watts/issues/30)) ([1007e63](https://github.com/frahlg/forty-two-watts/commit/1007e63f9d1908f3210d9b80037e4a6e05e3fa78))
- port Solis hybrid inverter ([#27](https://github.com/frahlg/forty-two-watts/issues/27)) ([98b2a50](https://github.com/frahlg/forty-two-watts/commit/98b2a50ccf59c45130de951dd22db4fc17a67a1a))
- port Victron Energy GX Modbus driver ([#25](https://github.com/frahlg/forty-two-watts/issues/25)) ([ad71db2](https://github.com/frahlg/forty-two-watts/commit/ad71db269438e7aa6e11c632ba1db10897db81be))

### UI

- add status bar with driver health indicators ([b048d60](https://github.com/frahlg/forty-two-watts/commit/b048d60a57049385c498cc4e592ee049a3a05809))
- EV status card + Easee control commands ([#59](https://github.com/frahlg/forty-two-watts/issues/59)) ([b03749a](https://github.com/frahlg/forty-two-watts/commit/b03749ac9ae670447a201e65ed4a57e0db4e99d8))
- fix summary cards grid for 7 cards + raise side-by-side breakpoint ([6e19973](https://github.com/frahlg/forty-two-watts/commit/6e1997312df8ca5b889000d286d0b0782059b701))
- inline target on hover + driver card + collapsible model cards ([de88f43](https://github.com/frahlg/forty-two-watts/commit/de88f4326e5aa5587b623cde76371c0f410eff27))
- legend wrap + nice-tick y-axis + cleaner chart labels ([#33](https://github.com/frahlg/forty-two-watts/issues/33)) ([aeb1d1c](https://github.com/frahlg/forty-two-watts/commit/aeb1d1cb2ab6d69984cdcd424cb6c3da7d775407))
- remove manual EV charging slider ([063174c](https://github.com/frahlg/forty-two-watts/commit/063174cc259d46185da34bad827c16994a3c6e33))
- show mode band in plan chart + grid target on status card ([877e0bd](https://github.com/frahlg/forty-two-watts/commit/877e0bde83964ddb26ce4894ab0adc446fd7801b))
- smooth Catmull-Rom spline for forecast + 15min forecast zone ([dba51a5](https://github.com/frahlg/forty-two-watts/commit/dba51a54c26e6329a4eca850b81b4a22974efcfd))

### Control loop

- fold live DerEV readings into the EV clamp ([#36](https://github.com/frahlg/forty-two-watts/issues/36)) ([5d57d68](https://github.com/frahlg/forty-two-watts/commit/5d57d68c50e6a417b45695bd3ccf551e8566277a))
- slew-rate anchors on actual battery power, not stale command ([#41](https://github.com/frahlg/forty-two-watts/issues/41)) ([4f73f19](https://github.com/frahlg/forty-two-watts/commit/4f73f19abfb6e322a4934d9e9bb46b645afd1352))

### MPC planner

- fall back to forecast when learned PV twin collapses ([#39](https://github.com/frahlg/forty-two-watts/issues/39)) ([f3062ac](https://github.com/frahlg/forty-two-watts/commit/f3062acdd54206de8287b0a9af3862a13cb13105))
- log optimize params + ems_mode per action for plan chart ([9e8c14b](https://github.com/frahlg/forty-two-watts/commit/9e8c14bd388b869091c2315bd4a42def648bf987))
- value SoC at import−export spread in self-consumption modes ([#40](https://github.com/frahlg/forty-two-watts/issues/40)) ([a90d525](https://github.com/frahlg/forty-two-watts/commit/a90d5259209ca9fd8094927b060f62633dd3b5d0))

### Telemetry

- add DerEV type for EV charger readings ([#34](https://github.com/frahlg/forty-two-watts/issues/34)) ([65c9e2c](https://github.com/frahlg/forty-two-watts/commit/65c9e2c23b5f3eb7cb55fd952be7e724b2270e17))

### TSDB

- long-format SQLite (14d) + Parquet rolloff for older ([c53c964](https://github.com/frahlg/forty-two-watts/commit/c53c964e825c896fc0cf760a21ee7b0e29421d2f))

### Safety

- watchdog marks stale drivers offline + reverts to autonomous ([519196c](https://github.com/frahlg/forty-two-watts/commit/519196c01255db3947774bb8a267961b755d261e))

## v0.4.0-alpha (2026-04-16)

First public alpha. Running in production on real hardware but API and config format may still change. See the full changelog below or the [README](README.md) for what the system can do.

### Highlights

- **19 Lua drivers** — Sungrow, Solis, Huawei, Deye, SMA, Fronius, SolarEdge, Kostal, GoodWe, Growatt, Sofar, Victron, Ferroamp (MQTT + Modbus), Pixii, Eastron SDM630, Fronius Smart Meter, Easee Cloud
- **MPC planner** — 48h dynamic programming with three strategies (self-consumption, cheap charging, arbitrage)
- **EV charging** — Easee Cloud integration + OCPP 1.6J Central System
- **Digital twins** — self-learning PV, load, and price models
- **Pure Go + Lua** — single static binary, no Rust, no WASM, no CGo
- **Web dashboard** with real-time power flow, planner visualization, and full config UI
- **Home Assistant** MQTT autodiscovery

---

## Auto-generated changelog (internal)

## [2.3.0](https://github.com/frahlg/forty-two-watts/compare/v2.2.6...v2.3.0) (2026-04-16)

### Features

- config/UI improvements — kWh display, secure EV password, planner tab ([#65](https://github.com/frahlg/forty-two-watts/issues/65)) ([35ab03d](https://github.com/frahlg/forty-two-watts/commit/35ab03d7b5f63ffcc471bf28e1409d761bf0f7d2))

## [2.2.6](https://github.com/frahlg/forty-two-watts/compare/v2.2.5...v2.2.6) (2026-04-16)

### Bug Fixes

- populate EV Charger tab from driver config when ev_charger is empty ([5e6b116](https://github.com/frahlg/forty-two-watts/commit/5e6b11676bc972a2c983d39a345a3b5f8dbc77dc))

## [2.2.5](https://github.com/frahlg/forty-two-watts/compare/v2.2.4...v2.2.5) (2026-04-16)

### Bug Fixes

- address P2 review comments across control, MPC, drivers, and UI ([#64](https://github.com/frahlg/forty-two-watts/issues/64)) ([fcafa88](https://github.com/frahlg/forty-two-watts/commit/fcafa88f12c714a1930342dd9f28ea07d18440c2))

## [2.2.4](https://github.com/frahlg/forty-two-watts/compare/v2.2.3...v2.2.4) (2026-04-16)

### Bug Fixes

- replace wonky Catmull-Rom spline with simple linear forecast ([abea431](https://github.com/frahlg/forty-two-watts/commit/abea431d7895504116600384c6a92e9577675607))

### UI

- add status bar with driver health indicators ([b048d60](https://github.com/frahlg/forty-two-watts/commit/b048d60a57049385c498cc4e592ee049a3a05809))
- smooth Catmull-Rom spline for forecast + 15min forecast zone ([dba51a5](https://github.com/frahlg/forty-two-watts/commit/dba51a54c26e6329a4eca850b81b4a22974efcfd))

## [2.2.3](https://github.com/frahlg/forty-two-watts/compare/v2.2.2...v2.2.3) (2026-04-16)

### Bug Fixes

- remove dead evSlider event listeners that crash app.js ([8ae76c7](https://github.com/frahlg/forty-two-watts/commit/8ae76c710b4ca2d15eb71399211849c4ce03a4bb))

### UI

- fix summary cards grid for 7 cards + raise side-by-side breakpoint ([6e19973](https://github.com/frahlg/forty-two-watts/commit/6e1997312df8ca5b889000d286d0b0782059b701))

## [2.2.2](https://github.com/frahlg/forty-two-watts/compare/v2.2.1...v2.2.2) (2026-04-16)

### Bug Fixes

- show '...' instead of stale v0.1.0 while JS loads version ([dc65065](https://github.com/frahlg/forty-two-watts/commit/dc65065784cad8c018f64338284b5f4b6441ac22))

## [2.2.1](https://github.com/frahlg/forty-two-watts/compare/v2.2.0...v2.2.1) (2026-04-16)

### Bug Fixes

- **ci:** disable @semantic-release/github PR annotation features ([4020d46](https://github.com/frahlg/forty-two-watts/commit/4020d4606e0f81924cca5d0e06f4ab743bf8f1d5)), closes [#32](https://github.com/frahlg/forty-two-watts/issues/32) [#33](https://github.com/frahlg/forty-two-watts/issues/33) [#34](https://github.com/frahlg/forty-two-watts/issues/34) [#35](https://github.com/frahlg/forty-two-watts/issues/35) [#36](https://github.com/frahlg/forty-two-watts/issues/36) [#39](https://github.com/frahlg/forty-two-watts/issues/39)
- **ci:** switch semantic-release to conventionalcommits preset ([7e0bb89](https://github.com/frahlg/forty-two-watts/commit/7e0bb895f7a8f8271033336899bed8639e772dc4))
- **ci:** upgrade GitHub Actions to Node.js 24 (drop deprecated Node 20) ([4005bd8](https://github.com/frahlg/forty-two-watts/commit/4005bd8b982c091bff4dcd428cebbe1a08447242))

### UI

- remove manual EV charging slider ([063174c](https://github.com/frahlg/forty-two-watts/commit/063174cc259d46185da34bad827c16994a3c6e33))

# [2.2.0](https://github.com/frahlg/forty-two-watts/compare/v2.1.0...v2.2.0) (2026-04-16)

### Features

- EV charger config + credential masking in API responses ([#58](https://github.com/frahlg/forty-two-watts/issues/58)) ([c22cb80](https://github.com/frahlg/forty-two-watts/commit/c22cb805af960bcafc353846f62e2406fc791e17))

# [2.1.0](https://github.com/frahlg/forty-two-watts/compare/v2.0.1...v2.1.0) (2026-04-16)

### Features

- Easee Cloud driver + host.http_get/post for Lua drivers ([#56](https://github.com/frahlg/forty-two-watts/issues/56)) ([4cdc942](https://github.com/frahlg/forty-two-watts/commit/4cdc9421590385e8f00301925d590f6fb093ebaf))

## [2.0.1](https://github.com/frahlg/forty-two-watts/compare/v2.0.0...v2.0.1) (2026-04-16)

### Bug Fixes

- 5 Go-side P1 bugs from Codex review ([#46](https://github.com/frahlg/forty-two-watts/issues/46)) ([0cd2885](https://github.com/frahlg/forty-two-watts/commit/0cd2885bdb79d6a4c3116bb4930ec785cea8f944))
- 5 Go-side P1 bugs from Codex review ([#47](https://github.com/frahlg/forty-two-watts/issues/47)) ([4f2eaf6](https://github.com/frahlg/forty-two-watts/commit/4f2eaf69f626caddf2bae456ac047301f9a36840))
- **solaredge_pv:** read SunSpec scale factors every poll, not cached ([#38](https://github.com/frahlg/forty-two-watts/issues/38)) ([26f8793](https://github.com/frahlg/forty-two-watts/commit/26f8793f22888dc11d29fd157b10b4340da34c8d))
