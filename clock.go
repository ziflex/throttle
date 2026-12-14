package throttle

import "time"

// Clock supplies the time used to measure windows. Sleep must eventually
// return and Now must reflect the passage of time. Each throttler calls its
// clock serially, even when multiple callers are waiting.
type Clock interface {
	Now() time.Time
	Sleep(dur time.Duration)
}

// DefaultClock uses the system clock.
type DefaultClock struct{}

func (c *DefaultClock) Now() time.Time {
	return time.Now()
}

func (c *DefaultClock) Sleep(dur time.Duration) {
	time.Sleep(dur)
}

// All callers wait on the same signal and can cancel independently. A custom
// clock's Sleep cannot be interrupted, so it runs at most once per throttler
// at a time, even if every caller cancels.
func after(clock Clock, d time.Duration) <-chan struct{} {
	ready := make(chan struct{})

	if _, ok := clock.(*DefaultClock); ok {
		time.AfterFunc(d, func() { close(ready) })
	} else {
		go func() {
			clock.Sleep(d)
			close(ready)
		}()
	}

	return ready
}
