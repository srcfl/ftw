package driverlab

import (
	"strings"
	"testing"
	"time"
)

const myUplinkFixtureDriver = `
local auth
local device
function driver_init(config)
  assert(os == nil and io == nil and package == nil and debug == nil)
  assert(host.persist_secret == nil and host.mqtt_publish == nil)
  assert(config.refresh_token == "fixture-refresh")
  local token = host.json_decode(host.http_post("https://api.myuplink.com/oauth/token"))
  auth = {Authorization = "Bearer " .. token.access_token}
  local systems = host.json_decode(host.http_get("https://api.myuplink.com/v2/systems/me", auth))
  device = systems.systems[1].devices[1].id
end
function driver_poll()
  local points = host.json_decode(host.http_get("https://api.myuplink.com/v2/devices/" .. device .. "/points", auth))
  for _, point in ipairs(points) do
    if point.parameterId == "10012" then host.emit_metric("hp_power_w", point.value * 1000, "W") end
    if point.parameterId == "40033" then host.emit_metric("hp_indoor_temp_c", point.value, "°C") end
    if point.parameterId == "40004" then host.emit_metric("hp_outdoor_temp_c", point.value, "°C") end
    if point.parameterId == "80002" then host.emit_metric("hp_flow_temperature", point.value / 10, "°C") end
    TEST_EXTRA
  end
end
`

func TestMyUplinkFixtureChecksValuesAndRefusesAnyOtherURL(t *testing.T) {
	run := func(extra string) ReplayResult {
		t.Helper()
		return replayLua(t.Context(), request{
			Source:  strings.Replace(myUplinkFixtureDriver, "TEST_EXTRA", extra, 1),
			Fixture: MyUplinkTemperatureFixture,
		}, time.Now())
	}
	good := run("")
	if good.Problem != "" || !good.SampleConsumed || len(good.Metrics) != 4 {
		t.Fatalf("valid temperatures, measured zero and scaled power did not pass: %+v", good)
	}
	bad := run(`if point.parameterId == "80001" then host.emit_metric("hp_current_temperature_system_1", point.value / 10, "°C") end`)
	if bad.Problem != "fixture_expectation_failed" || len(bad.Metrics) != 5 ||
		bad.Metrics[3].Name != "hp_current_temperature_system_1" || bad.Metrics[3].Value != -3276.8 {
		t.Fatalf("the old driver failure did not produce visible output: %+v", bad)
	}
	denied := run(`host.http_get("https://example.invalid/", auth)`)
	if denied.Problem != "fixture_request_not_allowed" {
		t.Fatalf("fixture accepted a non-fixture request: %+v", denied)
	}
}

func TestMyUplinkFixtureUsesTheLinuxWorker(t *testing.T) {
	if !workerSupported {
		t.Skip("the replay worker supports Linux")
	}
	source := strings.Replace(myUplinkFixtureDriver, "TEST_EXTRA", "", 1)
	result, err := ReplayFixture(t.Context(), source, MyUplinkTemperatureFixture)
	if err != nil || result.Problem != "" || len(result.Metrics) != 4 || !result.SampleConsumed {
		t.Fatalf("the isolated worker did not replay the HTTP fixture: %+v (%v)", result, err)
	}
}
