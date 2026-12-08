package driverlab

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"
)

const maxAbsPowerW = 1_000_000

func replayLua(ctx context.Context, r request, now time.Time) ReplayResult {
	L := lua.NewState(lua.Options{
		CallStackSize: 128, RegistrySize: 512, RegistryMaxSize: 4096, RegistryGrowStep: 256,
		SkipOpenLibs: true, MinimizeStackMemory: true,
	})
	defer L.Close()
	L.SetContext(ctx)
	openReplayLibs(L)
	probe := &sampleReplay{request: r, now: now}
	probe.installHost(L)

	chunk, err := L.Load(strings.NewReader(r.Source), "replay")
	if err != nil {
		return probe.fail(ctx, "syntax_error", err)
	}
	if err := L.CallByParam(lua.P{Fn: chunk, Protect: true}); err != nil {
		return probe.fail(ctx, "runtime_error", err)
	}
	init, ok := L.GetGlobal("driver_init").(*lua.LFunction)
	if !ok {
		return probe.fail(ctx, "missing_driver_init", nil)
	}
	poll, ok := L.GetGlobal("driver_poll").(*lua.LFunction)
	if !ok {
		return probe.fail(ctx, "missing_driver_poll", nil)
	}
	config := L.NewTable()
	if r.Fixture == MyUplinkTemperatureFixture {
		setMyUplinkFixtureConfig(config)
	} else {
		config.RawSetString("state_topic", lua.LString(r.Topic))
	}
	if err := L.CallByParam(lua.P{Fn: init, Protect: true}, config); err != nil {
		return probe.fail(ctx, "runtime_error", err)
	}
	probe.polling = true
	if err := L.CallByParam(lua.P{Fn: poll, Protect: true}); err != nil {
		return probe.fail(ctx, "runtime_error", err)
	}
	if ctx.Err() != nil || probe.problem != "" {
		return probe.fail(ctx, "timeout", nil)
	}
	if !probe.consumed {
		return probe.fail(ctx, "sample_not_consumed", nil)
	}
	if r.Fixture == MyUplinkTemperatureFixture {
		return probe.myUplinkResult()
	}
	if probe.reading == nil {
		return probe.fail(ctx, "no_reading", nil)
	}
	return ReplayResult{SampleConsumed: true, Reading: probe.reading}
}

func openReplayLibs(L *lua.LState) {
	for _, lib := range []struct {
		name string
		open lua.LGFunction
	}{
		{lua.BaseLibName, lua.OpenBase},
		{lua.MathLibName, lua.OpenMath},
		{lua.StringLibName, lua.OpenString},
		{lua.TabLibName, lua.OpenTable},
	} {
		L.Push(L.NewFunction(lib.open))
		L.Push(lua.LString(lib.name))
		L.Call(1, 0)
	}
	// Keep an explicit set, including when a library update adds globals.
	allowed := map[string]bool{
		"_G": true, "_VERSION": true, "assert": true, "error": true,
		"getmetatable": true, "ipairs": true, "math": true, "next": true,
		"pairs": true, "pcall": true, "rawequal": true, "rawget": true,
		"rawset": true, "select": true, "setmetatable": true, "string": true,
		"table": true, "tonumber": true, "tostring": true, "type": true,
		"unpack": true, "xpcall": true,
	}
	globals := L.Get(lua.GlobalsIndex).(*lua.LTable)
	var strip []lua.LValue
	globals.ForEach(func(key, _ lua.LValue) {
		if !allowed[key.String()] {
			strip = append(strip, key)
		}
	})
	for _, key := range strip {
		globals.RawSet(key, lua.LNil)
	}
}

type sampleReplay struct {
	request
	now           time.Time
	polling       bool
	subscribed    bool
	consumed      bool
	problem       string
	reading       *ReplayReading
	metrics       []ReplayMetric
	fixtureAuth   bool
	fixtureDevice bool
}

func (p *sampleReplay) installHost(L *lua.LState) {
	host := L.NewTable()
	for _, name := range []string{
		"log", "set_make", "set_model", "set_sn", "set_rated_w", "set_poll_interval",
		"set_warmup_s", "set_watchdog_timeout_s", "set_command_timeout_s",
	} {
		host.RawSetString(name, L.NewFunction(func(*lua.LState) int { return 0 }))
	}
	host.RawSetString("millis", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LNumber(0))
		return 1
	}))
	host.RawSetString("unix_ms", L.NewFunction(func(L *lua.LState) int {
		L.Push(lua.LNumber(p.now.UnixMilli()))
		return 1
	}))
	host.RawSetString("json_decode", L.NewFunction(decodeJSON))
	if p.Fixture == MyUplinkTemperatureFixture {
		host.RawSetString("http_get", L.NewFunction(p.myUplinkGet))
		host.RawSetString("http_post", L.NewFunction(p.myUplinkPost))
		host.RawSetString("emit_metric", L.NewFunction(p.myUplinkEmit))
		L.SetGlobal("host", host)
		return
	}
	subscribe := L.NewFunction(p.subscribe)
	host.RawSetString("mqtt_subscribe", subscribe)
	host.RawSetString("mqtt_sub", subscribe)
	host.RawSetString("mqtt_messages", L.NewFunction(p.messages))
	publish := L.NewFunction(func(L *lua.LState) int {
		return p.refuse(L, "write_not_allowed")
	})
	host.RawSetString("mqtt_publish", publish)
	host.RawSetString("mqtt_pub", publish)
	host.RawSetString("emit", L.NewFunction(p.emit))
	L.SetGlobal("host", host)
}

func (p *sampleReplay) subscribe(L *lua.LState) int {
	if topic, ok := L.Get(1).(lua.LString); !ok || string(topic) != p.Topic {
		return p.refuse(L, "topic_not_allowed")
	}
	p.subscribed = true
	return 0
}

func (p *sampleReplay) messages(L *lua.LState) int {
	results := L.NewTable()
	if p.polling && p.subscribed && !p.consumed {
		sample := L.NewTable()
		sample.RawSetString("topic", lua.LString(p.Topic))
		sample.RawSetString("payload", lua.LString(p.Payload))
		results.RawSetInt(1, sample)
		p.consumed = true
	}
	L.Push(results)
	return 1
}

func (p *sampleReplay) refuse(L *lua.LState, reason string) int {
	if p.problem == "" {
		p.problem = reason
	}
	L.Push(lua.LString(reason))
	return 1
}

func (p *sampleReplay) emit(L *lua.LState) int {
	if !p.consumed {
		return p.refuse(L, "emit_before_sample")
	}
	kind, kindOK := L.Get(1).(lua.LString)
	data, tableOK := L.Get(2).(*lua.LTable)
	if !kindOK || !tableOK || (kind != "meter" && kind != "ev") || p.reading != nil {
		return p.refuse(L, "invalid_reading")
	}
	watts, number := data.RawGetString("w").(lua.LNumber)
	w := float64(watts)
	if !number || math.IsNaN(w) || math.IsInf(w, 0) || math.Abs(w) > maxAbsPowerW {
		return p.refuse(L, "invalid_reading")
	}
	reading := &ReplayReading{Kind: string(kind), PowerW: w}
	if kind == "ev" {
		for _, field := range []struct {
			key   string
			value **bool
		}{{"connected", &reading.Connected}, {"charging", &reading.Charging}} {
			value := data.RawGetString(field.key)
			if value == lua.LNil {
				continue
			}
			b, ok := value.(lua.LBool)
			if !ok {
				return p.refuse(L, "invalid_reading")
			}
			parsed := bool(b)
			*field.value = &parsed
		}
	}
	p.reading = reading
	return 0
}

var replayLine = regexp.MustCompile(`(?m)^replay(?::| line:)([0-9]+)[(:]`)

func (p *sampleReplay) fail(ctx context.Context, problem string, err error) ReplayResult {
	result := ReplayResult{SampleConsumed: p.consumed, Problem: problem}
	if ctx.Err() != nil {
		result.Problem = "timeout"
		return result
	}
	if p.problem != "" {
		result.Problem = p.problem
		return result
	}
	if err != nil {
		if loc := replayLine.FindStringSubmatch(err.Error()); len(loc) == 2 {
			line, _ := strconv.Atoi(loc[1])
			if line > 0 && line <= strings.Count(p.Source, "\n")+1 {
				result.Line = line
			}
		}
	}
	return result
}

func decodeJSON(L *lua.LState) int {
	text := L.CheckString(1)
	var raw any
	if len(text) <= MaxSampleBytes && json.Unmarshal([]byte(text), &raw) == nil {
		if value, ok := toLuaJSON(L, raw, 0); ok {
			L.Push(value)
			return 1
		}
	}
	L.Push(lua.LNil)
	L.Push(lua.LString("invalid_replay_json"))
	return 2
}

func toLuaJSON(L *lua.LState, v any, depth int) (lua.LValue, bool) {
	if depth >= 32 {
		return lua.LNil, false
	}
	switch v := v.(type) {
	case bool:
		return lua.LBool(v), true
	case float64:
		return lua.LNumber(v), true
	case string:
		return lua.LString(v), true
	case []any:
		t := L.NewTable()
		for i, item := range v {
			value, ok := toLuaJSON(L, item, depth+1)
			if !ok {
				return lua.LNil, false
			}
			t.RawSetInt(i+1, value)
		}
		return t, true
	case map[string]any:
		t := L.NewTable()
		for key, item := range v {
			value, ok := toLuaJSON(L, item, depth+1)
			if !ok {
				return lua.LNil, false
			}
			t.RawSetString(key, value)
		}
		return t, true
	default:
		return lua.LNil, true
	}
}
