package cloudlink

import (
	"sync"
	"time"
)

// clockBound is the most the wall clock may be off and still be trusted:
// the bound on the kernel's error estimate that kernelSynced uses.
const clockBound = 16 * time.Second

// ClockSynced reports whether the wall clock can be trusted. A box without
// an RTC reads 1970 until NTP has set it, and a wall time from then must not
// anchor any age. The kernel decides when it says NTP has synchronised the
// clock. Some hosts never say so while their time is right, such as a
// container on a NAS or a host that steps its clock; there the time FTW
// Cloud signs in hello_ok can confirm the clock instead. Core never sets its
// clock from the service.
func ClockSynced() bool {
	return kernelSynced() || cloudClock.trusted(time.Now())
}

// cloudClock is this process's latest check of the wall clock against FTW
// Cloud. A restart begins without one.
var cloudClock clockCheck

type clockCheck struct {
	mu sync.Mutex
	ok bool
	// at is when the check was made, with its monotonic reading.
	at time.Time
}

// record keeps the check made at one hello_ok and returns how far the wall
// clock was from the service's time. sent is just before hello went, recv
// when hello_ok arrived. A failed check, or a service that sent no time,
// ends the trust an earlier check gave.
func (c *clockCheck) record(serviceMs int64, sent, recv time.Time) (bool, time.Duration) {
	ok, off := clockAgrees(serviceMs, sent, recv)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ok, c.at = ok, recv
	return ok, off
}

func (c *clockCheck) trusted(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ok && clockHeld(now.Round(0).Sub(c.at.Round(0)), now.Sub(c.at))
}

// clockAgrees reports whether the wall clock at recv is within clockBound of
// the service's time, and how far off it is. The service read its clock
// between sent and recv, so half the round trip counts as error too.
func clockAgrees(serviceMs int64, sent, recv time.Time) (bool, time.Duration) {
	rtt := recv.Sub(sent)
	if serviceMs <= 0 || rtt < 0 {
		return false, 0
	}
	half := rtt / 2
	off := recv.Round(0).Sub(time.UnixMilli(serviceMs).Add(half))
	return magnitude(off)+half < clockBound, off
}

// clockHeld reports whether the wall clock has kept pace with the monotonic
// clock since the check: wall and mono are how far each moved. It allows
// clockBound plus 0.01 % of the time since, the drift margin of rule U, so
// the small steps of a host that keeps time by stepping pass, and a step to
// 1970 or a day away does not.
func clockHeld(wall, mono time.Duration) bool {
	return mono >= 0 && magnitude(wall-mono) <= clockBound+mono/10_000
}

func magnitude(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
