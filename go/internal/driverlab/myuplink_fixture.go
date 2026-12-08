package driverlab

import (
	"math"

	lua "github.com/yuin/gopher-lua"
)

const myUplinkFixtureHost = "https://api.myuplink.com"
const myUplinkFixtureDevice = "SYNTHETIC"

// Include real-number edge cases without using readings or OAuth state from a
// home. The fixture should reject both forms of the unavailable-temperature
// marker and preserve a measured zero, a negative temperature and SI units.
const myUplinkFixturePoints = `[
  {"parameterId":"10012","value":0.35,"parameterUnit":"kW"},
  {"parameterId":"40013","value":-32768,"parameterUnit":"°C"},
  {"parameterId":"40033","value":-5,"parameterUnit":"°C"},
  {"parameterId":"40004","value":0,"parameterUnit":"°C"},
  {"parameterId":"80001","value":-32768,"parameterUnit":"°C","parameterName":"Current temperature system 1"},
  {"parameterId":"80002","value":294,"parameterUnit":"°C","parameterName":"Flow temperature"},
  {"parameterId":"80003","value":"unavailable","parameterUnit":"W","parameterName":"Auxiliary power"},
  {"parameterId":"80004","value":-3276.8,"parameterUnit":"°C","parameterName":"Supply temperature system 1"}
]`

var myUplinkExpectedMetrics = map[string]ReplayMetric{
	"hp_power_w":          {Name: "hp_power_w", Value: 350, Unit: "W"},
	"hp_indoor_temp_c":    {Name: "hp_indoor_temp_c", Value: -5, Unit: "°C"},
	"hp_outdoor_temp_c":   {Name: "hp_outdoor_temp_c", Value: 0, Unit: "°C"},
	"hp_flow_temperature": {Name: "hp_flow_temperature", Value: 29.4, Unit: "°C"},
}

func setMyUplinkFixtureConfig(config *lua.LTable) {
	config.RawSetString("client_id", lua.LString("fixture-id"))
	config.RawSetString("client_secret", lua.LString("fixture-secret"))
	config.RawSetString("refresh_token", lua.LString("fixture-refresh"))
}

func (p *sampleReplay) myUplinkPost(L *lua.LState) int {
	if p.fixtureAuth || L.Get(1) != lua.LString(myUplinkFixtureHost+"/oauth/token") {
		return p.refuse(L, "fixture_request_not_allowed")
	}
	p.fixtureAuth = true
	L.Push(lua.LString(`{"access_token":"fixture-access","expires_in":3600}`))
	return 1
}

func (p *sampleReplay) myUplinkGet(L *lua.LState) int {
	headers, ok := L.Get(2).(*lua.LTable)
	if !p.fixtureAuth || !ok || headers.RawGetString("Authorization") != lua.LString("Bearer fixture-access") {
		return p.refuse(L, "fixture_request_not_allowed")
	}
	switch L.Get(1) {
	case lua.LString(myUplinkFixtureHost + "/v2/systems/me"):
		if p.fixtureDevice {
			return p.refuse(L, "fixture_request_not_allowed")
		}
		p.fixtureDevice = true
		L.Push(lua.LString(`{"systems":[{"devices":[{"id":"SYNTHETIC"}]}]}`))
	case lua.LString(myUplinkFixtureHost + "/v2/devices/" + myUplinkFixtureDevice + "/points"):
		if !p.fixtureDevice || !p.polling || p.consumed {
			return p.refuse(L, "fixture_request_not_allowed")
		}
		p.consumed = true
		L.Push(lua.LString(myUplinkFixturePoints))
	default:
		return p.refuse(L, "fixture_request_not_allowed")
	}
	return 1
}

func (p *sampleReplay) myUplinkEmit(L *lua.LState) int {
	if !p.consumed {
		return p.refuse(L, "emit_before_sample")
	}
	name, nameOK := L.Get(1).(lua.LString)
	value, valueOK := L.Get(2).(lua.LNumber)
	unit, unitOK := L.Get(3).(lua.LString)
	if !nameOK || !valueOK || !unitOK || (unit != "W" && unit != "°C") ||
		math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) || math.Abs(float64(value)) > maxAbsPowerW {
		return p.refuse(L, "invalid_reading")
	}
	if _, expected := myUplinkExpectedMetrics[string(name)]; !expected {
		switch name {
		case "hp_hw_top_temp_c", "hp_current_temperature_system_1", "hp_supply_temperature_system_1", "hp_auxiliary_power":
		default:
			return p.refuse(L, "invalid_reading")
		}
	}
	for _, metric := range p.metrics {
		if metric.Name == string(name) {
			return p.refuse(L, "invalid_reading")
		}
	}
	p.metrics = append(p.metrics, ReplayMetric{Name: string(name), Value: float64(value), Unit: string(unit)})
	return 0
}

func (p *sampleReplay) myUplinkResult() ReplayResult {
	result := ReplayResult{SampleConsumed: true, Metrics: p.metrics}
	if len(p.metrics) != len(myUplinkExpectedMetrics) {
		result.Problem = "fixture_expectation_failed"
		return result
	}
	for _, metric := range p.metrics {
		if metric != myUplinkExpectedMetrics[metric.Name] {
			result.Problem = "fixture_expectation_failed"
			break
		}
	}
	return result
}
