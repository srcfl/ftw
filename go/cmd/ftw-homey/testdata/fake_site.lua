-- Test fixture for cmd/ftw-homey: a house with a steady load behind one
-- meter, and a battery that takes every command at once. No I/O.
DRIVER = {
  host_api_min = 1,
  host_api_max = 1,
  id           = "fake_site",
  name         = "Fake site",
  manufacturer = "FTW test",
  version      = "0.0.1",
  protocols    = { },
  capabilities = { "meter", "battery" },
  description  = "Fixture: steady house load and a battery that follows commands.",
}

local load_w, battery_w, soc = 600, 0, 0.5
local meter_live = true
local defaults = 0

function driver_init(config)
  host.set_poll_interval(100)
  if config.load_w then load_w = config.load_w end
  if config.meter_live == false then meter_live = false end
  return true
end

function driver_poll()
  if meter_live then
    host.emit("meter", { w = load_w + battery_w })
  end
  host.emit("battery", { w = battery_w, soc = soc })
  host.emit_metric("commanded_w", battery_w)
  host.emit_metric("defaults", defaults)
  return 100
end

function driver_command(action, power_w, cmd)
  if action == "battery" then
    battery_w = power_w
    return true
  end
  return false
end

function driver_default_mode()
  battery_w = 0
  defaults = defaults + 1
  return true
end
