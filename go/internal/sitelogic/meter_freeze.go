package sitelogic

import (
	"math"
	"time"
)

// A site meter can answer every poll with the same numbers. Each answer is
// a new sample, so every check that keys on its time calls it fresh. In rig
// seed 207537 a meter repeated one sample for 39.9 s; dispatch wound the
// battery from +4 kW to -5 kW on it and raised an EV.
//
// A live meter must show a large move of FTW's own devices. When FTW's
// orders move, the devices' own readings follow, and the meter still repeats
// the same total and phase values long after that, the meter is frozen and
// counts as stale. An order a device does not follow (a full battery, a car
// that does not draw, a charger that has not applied it yet) does not count,
// and moves that cancel each other out do not count, since the meter sees
// only their sum.
const (
	// MeterFreezeMoveW is how far FTW's devices must move in sum, by order
	// and by their own readings, from where they stood when the meter last
	// changed. Site meters resolve the total to 1-10 W and phase currents
	// to 0.01-1 A (1 A is 230 W). Batteries follow an order to within tens
	// of watts, and inverters ignore steps below about 100-200 W. 500 W is
	// 50 times the coarsest total step and above every inverter dead band.
	// Each EV step is at least 1380 W.
	MeterFreezeMoveW = 500.0
	// MeterFreezeAfter is how long a live meter may take to show that move.
	// Swedish HAN and DSMR 4 meters send a reading every 10 s, so a driver
	// polling every second sees up to 10 identical samples by design. A
	// telegram lost to a CRC error leaves the last values in place for 20 s,
	// and FTW makes its large moves right after a telegram that shows a load
	// step. 30 s is three telegram periods, so one lost telegram cannot trip
	// it. Seed 207537's freeze is still caught before its EV rise at 38 s.
	MeterFreezeAfter = 30 * time.Second
	// MeterFreezeSamples is how many identical samples after the move the
	// verdict needs, so a slow poller is judged on several answers.
	MeterFreezeSamples = 3
)

// MeterSample is the total and per-phase values a site meter reports:
// slot 0 the total W, then L1-L3 current, L1-L3 power and L1-L3 voltage.
// Absent fields compare as absent.
type MeterSample struct {
	Vals [10]float64
	Has  [10]bool
}

// NewMeterSample builds a sample from the total and the optional phase
// values in the order l1_a, l2_a, l3_a, l1_w, l2_w, l3_w, l1_v, l2_v, l3_v.
func NewMeterSample(totalW float64, phases [9]*float64) MeterSample {
	var out MeterSample
	out.Vals[0], out.Has[0] = totalW, true
	for i, p := range phases {
		if p != nil {
			out.Vals[i+1], out.Has[i+1] = *p, true
		}
	}
	return out
}

// DeviceKind tells batteries and chargers apart in a DeviceKey.
type DeviceKind uint8

const (
	DeviceBattery DeviceKind = iota + 1
	DeviceEV
)

// DeviceKey names one of FTW's own devices.
type DeviceKey struct {
	Kind DeviceKind
	Name string
}

// Device is one battery or charger: FTW's last order to it and its own
// latest reading, both in site sign.
type Device struct {
	OrderW, ReadW float64
}

// FreezeEventKind says what an Observe call changed.
type FreezeEventKind uint8

const (
	FreezeNone FreezeEventKind = iota
	// FreezeCleared: a frozen meter's values moved again.
	FreezeCleared
	// FreezeFrozen: the meter now counts as frozen.
	FreezeFrozen
)

// FreezeEvent is what the caller logs after Observe. MovedW, Since and
// Samples describe a FreezeFrozen verdict.
type FreezeEvent struct {
	Kind    FreezeEventKind
	MovedW  float64
	Since   time.Duration
	Samples int
}

// MeterFreeze finds a site meter that repeats one reading while FTW's own
// devices move. The zero value is ready to use.
type MeterFreeze struct {
	driver string
	at     time.Time // update time of the last sample seen
	sample MeterSample
	// devices are FTW's devices when the sample last changed.
	devices map[DeviceKey]Device
	movedAt time.Time // when the devices first moved past MeterFreezeMoveW
	repeats int       // identical samples since movedAt
	// repeatAfterMove: the sample at `at` repeats the values from before
	// the devices moved past MeterFreezeMoveW. See RepeatsAfterMove.
	repeatAfterMove bool
	frozen          bool
}

// Observe compares the site meter's newest sample with the one before it,
// and FTW's own devices with where they stood when the meter last changed.
// meter is the configured site meter; ok is false while it has no online
// sample, and at is the newest sample's time. read is called only for a
// new sample and returns that sample and FTW's devices now. Call Observe
// every control tick, before the gate reads Frozen. A quiet site whose
// devices do not move is never frozen, and any change in the meter's
// values clears it.
func (f *MeterFreeze) Observe(meter string, ok bool, at time.Time, read func() (MeterSample, map[DeviceKey]Device), now time.Time) FreezeEvent {
	if !ok || f.driver != meter {
		// An offline meter is stale on its own; start over once it returns.
		*f = MeterFreeze{driver: meter}
		if !ok {
			return FreezeEvent{}
		}
	}
	// No new sample: the caller's hold and watchdog checks handle that.
	if !at.After(f.at) {
		return FreezeEvent{}
	}
	sample, devices := read()
	if f.at.IsZero() || sample != f.sample {
		ev := FreezeEvent{}
		if f.frozen {
			ev.Kind = FreezeCleared
		}
		*f = MeterFreeze{driver: f.driver, at: at, sample: sample, devices: devices}
		return ev
	}
	f.at = at
	if f.frozen {
		return FreezeEvent{} // only a change in the meter's values clears it
	}
	moved := devicesMovedW(f.devices, devices)
	if math.Abs(moved) <= MeterFreezeMoveW {
		// Not moved, or moved back: a live meter may repeat itself here.
		f.movedAt, f.repeats, f.repeatAfterMove = time.Time{}, 0, false
		return FreezeEvent{}
	}
	f.repeatAfterMove = true
	if f.movedAt.IsZero() {
		f.movedAt = now
		return FreezeEvent{}
	}
	f.repeats++
	if f.repeats >= MeterFreezeSamples && now.Sub(f.movedAt) >= MeterFreezeAfter {
		f.frozen = true
		return FreezeEvent{Kind: FreezeFrozen, MovedW: moved, Since: now.Sub(f.movedAt), Samples: f.repeats}
	}
	return FreezeEvent{}
}

// Frozen reports whether Observe found the site meter repeating one
// reading while FTW's devices moved.
func (f *MeterFreeze) Frozen() bool {
	return f != nil && f.frozen
}

// RepeatsAfterMove reports whether the sample from meter at updatedAt is
// the one Observe judged last, and it repeats the values from before FTW's
// devices moved by more than MeterFreezeMoveW. A live meter shows such a
// move, so the repeat carries no new error. Battery dispatch treats it as a
// held sample from the first repeat, not only once the meter counts as
// stale. On a meter that sends a reading every 10 s, this waits for the
// next reading instead of acting on the old one again.
func (f *MeterFreeze) RepeatsAfterMove(meter string, updatedAt time.Time) bool {
	return f.driver == meter && f.repeatAfterMove && updatedAt.Equal(f.at)
}

// devicesMovedW is the net power FTW moved its devices by between a and b,
// in the site's sign, which is what the meter should show. Each device
// counts the smaller of its order's move and its reading's move, in the
// reading's direction, so only an order the device followed counts. A
// device that moved against its order, or was absent from a, counts 0.
func devicesMovedW(a, b map[DeviceKey]Device) float64 {
	moved := 0.0
	for k, now := range b {
		then, ok := a[k]
		if !ok {
			continue
		}
		order, read := now.OrderW-then.OrderW, now.ReadW-then.ReadW
		if order*read <= 0 {
			continue
		}
		moved += math.Copysign(min(math.Abs(order), math.Abs(read)), read)
	}
	return moved
}
