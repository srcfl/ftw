package research

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

// Slot series hold NaN where the box has no value. They encode NaN as null
// and round to what the quantity can honestly claim.
type (
	Watts    []float64 // whole watts
	Ore      []float64 // hundredths of an öre
	Fraction []float64 // thousandths
	Tenths   []float64 // °C or percent, one decimal
)

func (s Watts) MarshalJSON() ([]byte, error)    { return encodeSeries(s, 0) }
func (s Ore) MarshalJSON() ([]byte, error)      { return encodeSeries(s, 2) }
func (s Fraction) MarshalJSON() ([]byte, error) { return encodeSeries(s, 3) }
func (s Tenths) MarshalJSON() ([]byte, error)   { return encodeSeries(s, 1) }

func encodeSeries(xs []float64, decimals int) ([]byte, error) {
	var b strings.Builder
	b.Grow(len(xs) * 6)
	b.WriteByte('[')
	for i, x := range xs {
		if i > 0 {
			b.WriteByte(',')
		}
		if math.IsNaN(x) || math.IsInf(x, 0) {
			b.WriteString("null")
			continue
		}
		v := strconv.FormatFloat(x, 'f', decimals, 64)
		if strings.Contains(v, ".") {
			v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
		}
		if v == "-0" {
			v = "0"
		}
		b.WriteString(v)
	}
	b.WriteByte(']')
	return []byte(b.String()), nil
}

// Forbidden names a key that must never appear anywhere in an upload, in
// any case. The schema is closed as well; this list is the box's own last
// check before a byte leaves.
var Forbidden = []string{
	"site_id", "gateway_id", "device_id", "device_name", "latitude", "longitude",
	"lat", "lon", "occupancy", "hostname", "ip", "mac", "serial", "token",
	"password", "secret", "endpoint", "decision_id", "config_version", "email", "address",
}

var errForbidden = errors.New("research upload holds a forbidden key")

// CheckForbidden walks encoded JSON and refuses any forbidden key.
func CheckForbidden(data []byte) error {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	banned := make(map[string]bool, len(Forbidden))
	for _, k := range Forbidden {
		banned[k] = true
	}
	var walk func(any) error
	walk = func(v any) error {
		switch t := v.(type) {
		case map[string]any:
			for k, child := range t {
				if banned[strings.ToLower(k)] {
					return errors.Join(errForbidden, errors.New(k))
				}
				if err := walk(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range t {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(v)
}
