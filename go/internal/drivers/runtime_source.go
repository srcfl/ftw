package drivers

import "time"

// RunningSource identifies the Lua that the current registry instance loaded,
// rather than the contents of a file that someone may have edited since.
func (r *Registry) RunningSource(name string) (checksum string, started time.Time, busy bool) {
	r.mu.Lock()
	rd := r.rec[name]
	r.mu.Unlock()
	if rd == nil {
		return "", time.Time{}, false
	}
	runtime, ok := rd.driver.(*luaRuntime)
	if !ok {
		return "", time.Time{}, false
	}
	started = runtime.LuaDriver.Env.Start
	if !runtime.mu.TryLock() {
		return "", started, true
	}
	defer runtime.mu.Unlock()
	return runtime.loadedSourceSHA256, started, false
}
