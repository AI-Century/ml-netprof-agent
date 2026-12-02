//go:build !linux

// Added in the AI-Century fork (O1, O8): portable system clock for the
// sampler on non-Linux builds (macOS development).

package sampler

import "time"

var clockBase = time.Now()

// SystemClock uses Go's monotonic clock reading. Timestamps count from
// process start rather than from boot, so they are only comparable within
// this process. Sleeps are computed from the absolute deadline each time, so
// the period does not drift.
type SystemClock struct{}

// Now returns nanoseconds on Go's monotonic clock since process start.
func (SystemClock) Now() int64 { return int64(time.Since(clockBase)) }

// SleepUntil sleeps until the absolute deadline.
func (c SystemClock) SleepUntil(deadline int64) {
	if d := deadline - c.Now(); d > 0 {
		time.Sleep(time.Duration(d))
	}
}
