// Package throttle limits concurrent callers using fixed one-second windows.
package throttle

import (
	"context"
	"sync"
	"time"
)

const windowSize = time.Second

// Throttler limits admissions in fixed one-second windows. It is safe for
// concurrent use. Its zero value allows all operations.
type Throttler struct {
	mu      sync.Mutex
	window  time.Time
	ready   <-chan struct{}
	clock   Clock
	counter uint64
	limit   uint64
}

// New allows up to limit admissions per window. A limit of zero disables
// throttling. Each window starts with the first admission after the last
// window expires.
func New(limit uint64, setters ...Option) *Throttler {
	opts := buildOptions(setters)

	return &Throttler{
		limit: limit,
		clock: opts.clock,
	}
}

// Acquire waits for one admission without a deadline.
func (t *Throttler) Acquire() {
	_ = t.AcquireContext(context.Background())
}

// AcquireContext waits for one admission or returns ctx.Err() if canceled
// before admission. A canceled wait consumes no capacity.
func (t *Throttler) AcquireContext(ctx context.Context) error {
	if t.limit == 0 {
		return ctx.Err()
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		ready, err := t.tryAcquire(ctx)

		if ready == nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
			// The window may have filled again before we were scheduled.
		}
	}
}

// tryAcquire admits one caller or returns a shared wake-up signal. No
// capacity is reserved while waiting, and clock calls stay serialized.
func (t *Throttler) tryAcquire(ctx context.Context) (<-chan struct{}, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.ready != nil {
		select {
		case <-t.ready:
			t.ready = nil
		default:
			return t.ready, nil
		}
	}

	now := t.clock.Now()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	elapsed := now.Sub(t.window)

	if t.counter == 0 || elapsed >= windowSize {
		t.window = now
		t.counter = 0
	}

	if t.counter < t.limit {
		t.counter++

		return nil, nil
	}

	t.ready = after(t.clock, windowSize-elapsed)

	return t.ready, nil
}
