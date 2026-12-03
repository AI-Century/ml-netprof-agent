//go:build linux

// Added in the AI-Century fork (O1, O8): Linux system clock for the sampler.

package sampler

import "golang.org/x/sys/unix"

// SystemClock reads CLOCK_MONOTONIC, so sample timestamps are directly
// comparable with other tools on the same host that use it (for example
// Python's time.monotonic_ns). Sleeps use clock_nanosleep on an absolute
// deadline, so the sampling period does not drift.
type SystemClock struct{}

// Now returns CLOCK_MONOTONIC in nanoseconds.
func (SystemClock) Now() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		panic("clock_gettime(CLOCK_MONOTONIC): " + err.Error())
	}
	return ts.Nano()
}

// SleepUntil sleeps until the absolute CLOCK_MONOTONIC deadline. EINTR (the
// Go runtime's preemption signals cause it often) restarts the same absolute
// sleep, so an interrupted sleep never shifts the deadline.
func (SystemClock) SleepUntil(deadline int64) {
	ts := unix.NsecToTimespec(deadline)
	for {
		err := unix.ClockNanosleep(unix.CLOCK_MONOTONIC, unix.TIMER_ABSTIME, &ts, nil)
		if err != unix.EINTR {
			return
		}
	}
}
