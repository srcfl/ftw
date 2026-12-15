//go:build ftw_modbus_only

package modbus

// isSVRequestTimeout: a Modbus-only build (the Homey core) links no
// simonvetter client, and the text match in isTransportError still catches
// its "request timed out" message.
func isSVRequestTimeout(error) bool { return false }
