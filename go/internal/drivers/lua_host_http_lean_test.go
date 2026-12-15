//go:build ftw_modbus_only

package drivers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// go test -tags ftw_modbus_only -run ModbusOnly ./internal/drivers
func TestModbusOnlyBuildRefusesHTTPAndWS(t *testing.T) {
	src := `
		function driver_init() end
		function driver_poll()
			local calls = {
				function() return host.http_get("http://127.0.0.1:1/") end,
				function() return host.http_post("http://127.0.0.1:1/", "{}") end,
				function() return host.http_request({method = "GET", url = "http://127.0.0.1:1/"}) end,
				function() return host.http_cookies_clear() end,
				function() return host.ws_open("ws://127.0.0.1:1/") end,
				function() return host.ws_send("x") end,
			}
			local refused = 0
			for i, call in ipairs(calls) do
				local v, err = call()
				if v == nil and type(err) == "string" and string.find(err, "Modbus only", 1, true) then
					refused = refused + 1
				else
					host.log("error", "call " .. i .. " was not refused: " .. tostring(err))
				end
			end
			host.emit_metric("refused", refused)
			return 60000
		end
		function driver_command() end
		function driver_default_mode() end
		function driver_cleanup() end
	`
	path := filepath.Join(t.TempDir(), "drv.lua")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	env := NewHostEnv("lean", telemetry.NewStore()).WithHTTP().WithWS(NewGorillaWS("lean"))
	if env.WS != nil {
		t.Fatal("NewGorillaWS gave a WebSocket client in a Modbus-only build")
	}
	d, err := NewLuaDriver(path, env)
	if err != nil {
		t.Fatalf("load driver: %v", err)
	}
	defer d.Cleanup()
	if err := d.Init(context.Background(), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := d.Poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if v, _, ok := env.Telemetry.LatestMetric(env.DriverName, "refused"); !ok || v != 6 {
		t.Fatalf("refused %v of 6 calls (reported %v)", v, ok)
	}
	if !strings.Contains(leanBuildRefusal, "Modbus only") {
		t.Fatal("refusal text changed; update the Lua check above")
	}
}
