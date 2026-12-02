// Added in the AI-Century fork (O1, O8): the clock the fixed-rate sampler
// sleeps on and stamps samples with.

package sampler

// Clock is a monotonic clock in nanoseconds with an absolute-deadline sleep.
// The system implementation is in clock_linux.go (CLOCK_MONOTONIC and
// clock_nanosleep with TIMER_ABSTIME) and clock_other.go (Go's monotonic
// clock). Tests use a fake.
type Clock interface {
	// Now returns the current monotonic time in nanoseconds.
	Now() int64
	// SleepUntil blocks until Now() >= deadline. It returns at once if the
	// deadline has already passed.
	SleepUntil(deadline int64)
}
