//go:build ftw_modbus_only

package drivers

// A Modbus-only build (ftw_modbus_only, used for the Homey core) leaves out
// the Lua host's HTTP and WebSocket capabilities and with them net/http and
// crypto/tls. Their functions stay defined so a driver that calls one gets
// an error it can report, not a Lua runtime error.

import lua "github.com/yuin/gopher-lua"

// httpRoundTripper is the type of HostEnv.TrialHTTP, unused without HTTP.
type httpRoundTripper = any

const leanBuildRefusal = "not available in this FTW build (Modbus only)"

func registerHTTP(L *lua.LState, host *lua.LTable, env *HostEnv) {
	for _, name := range []string{"http_get", "http_post", "http_patch", "http_put", "http_request", "http_cookies_clear"} {
		host.RawSetString(name, L.NewFunction(refuseLean(name)))
	}
}

func registerWS(L *lua.LState, host *lua.LTable, env *HostEnv) {
	for _, name := range []string{"ws_open", "ws_send", "ws_messages", "ws_is_open", "ws_close"} {
		host.RawSetString(name, L.NewFunction(refuseLean(name)))
	}
}

// NewGorillaWS has no WebSocket client to offer in this build.
func NewGorillaWS(driverName string, allowUnverifiedLocal ...bool) WSCap { return nil }

func refuseLean(name string) lua.LGFunction {
	return func(L *lua.LState) int {
		L.Push(lua.LNil)
		L.Push(lua.LString(name + ": " + leanBuildRefusal))
		return 2
	}
}
