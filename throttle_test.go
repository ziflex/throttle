package throttle_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ziflex/throttle"
)

// mockClock is a test implementation of Clock for testing purposes
type mockClock struct {
	currentTime time.Time
	sleepCalls  []time.Duration
}

func (m *mockClock) Now() time.Time {
	return m.currentTime
}

func (m *mockClock) Sleep(dur time.Duration) {
	m.sleepCalls = append(m.sleepCalls, dur)
	m.currentTime = m.currentTime.Add(dur)
}

func TestWithClock(t *testing.T) {
	mock := &mockClock{currentTime: time.Unix(1, 0)}

	// Create throttler with custom clock
	throttler := throttle.New(1, throttle.WithClock(mock))

	// First call should not sleep
	throttler.Acquire()

	if len(mock.sleepCalls) != 0 {
		t.Fatalf("Expected no sleep calls on first acquire, got %d", len(mock.sleepCalls))
	}

	// Second call should trigger sleep since limit is 1
	throttler.Acquire()

	if len(mock.sleepCalls) != 1 {
		t.Fatalf("Expected 1 sleep call on second acquire, got %d", len(mock.sleepCalls))
	}

	// The mock advances by exactly the requested duration.
	sleepDur := mock.sleepCalls[0]

	if sleepDur != time.Second {
		t.Fatalf("Expected sleep duration of 1 second, got %v", sleepDur)
	}
}

func TestAcquireWindows(t *testing.T) {
	const second = time.Second

	for _, tc := range []struct {
		name       string
		limit      uint64
		start      time.Time
		arrivals   []time.Duration
		admissions []time.Duration
	}{
		{
			name:       "unlimited",
			limit:      0,
			arrivals:   []time.Duration{0, 0, 0, 1},
			admissions: []time.Duration{0, 0, 0, 1},
		},
		{
			name:       "zero clock origin",
			limit:      1,
			arrivals:   []time.Duration{0, second},
			admissions: []time.Duration{0, second},
		},
		{
			name:       "exact boundary with capacity left",
			limit:      2,
			start:      time.Unix(1, 0),
			arrivals:   []time.Duration{0, second, second + 1, second + 2},
			admissions: []time.Duration{0, second, second + 1, 2 * second},
		},
		{
			name:       "bursts and idle time",
			limit:      2,
			start:      time.Unix(1, 0),
			arrivals:   []time.Duration{0, second - 1, second - 1, second, 5 * second, 5 * second, 5 * second},
			admissions: []time.Duration{0, second - 1, second, second, 5 * second, 5 * second, 6 * second},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &mockClock{}
			limiter := throttle.New(tc.limit, throttle.WithClock(clock))

			for i, arrival := range tc.arrivals {
				clock.currentTime = tc.start.Add(arrival)

				limiter.Acquire()

				if got, want := clock.currentTime.Sub(tc.start), tc.admissions[i]; got != want {
					t.Fatalf("call %d arrived at %v and was admitted at %v, want %v", i, arrival, got, want)
				}
			}
		})
	}
}

func TestAcquireConcurrent(t *testing.T) {
	clock := &mockClock{}
	limiter := throttle.New(5, throttle.WithClock(clock))

	start := make(chan struct{})
	var wg sync.WaitGroup

	for range 16 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start
			limiter.Acquire()
		}()
	}

	close(start)
	wg.Wait()

	// Sixteen admissions at five per window require exactly three waits,
	// regardless of which goroutines get the first five slots.
	want := []time.Duration{time.Second, time.Second, time.Second}

	if !slices.Equal(clock.sleepCalls, want) {
		t.Fatalf("sleeps = %v, want %v", clock.sleepCalls, want)
	}
}

func TestAcquireContextAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for _, limit := range []uint64{0, 1} {
		clock := &mockClock{}
		limiter := throttle.New(limit, throttle.WithClock(clock))

		if err := limiter.AcquireContext(ctx); err != context.Canceled {
			t.Fatalf("limit %d: got %v, want context.Canceled", limit, err)
		}

		limiter.Acquire()

		if len(clock.sleepCalls) != 0 {
			t.Fatalf("limit %d: canceled call consumed capacity", limit)
		}
	}
}

type gatedClock struct {
	mockClock
	sleeping chan struct{}
	resume   chan struct{}
}

func newGatedClock(t *testing.T) *gatedClock {
	c := &gatedClock{sleeping: make(chan struct{}), resume: make(chan struct{}, 1)}
	t.Cleanup(func() { close(c.resume) })

	return c
}

func (c *gatedClock) Sleep(d time.Duration) {
	if len(c.sleepCalls) == 0 {
		close(c.sleeping)
		<-c.resume
	}

	c.mockClock.Sleep(d)
}

// The timeout only guards against deadlock. Tests advance the clock explicitly.
func receive[T any](t *testing.T, ch <-chan T) (value T) {
	t.Helper()

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()

	select {
	case value = <-ch:
	case <-timer.C:
		t.Fatal("timed out waiting for the throttler")
	}

	return value
}

func TestAcquireContextWhileWaiting(t *testing.T) {
	clock := newGatedClock(t)
	limiter := throttle.New(1, throttle.WithClock(clock))

	limiter.Acquire()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	waiting := make(chan error, 1)
	go func() { waiting <- limiter.AcquireContext(ctx) }()

	receive(t, clock.sleeping)

	// A second waiter must be able to time out independently, even if
	// the first waiter is still asleep.
	short, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()

	queued := make(chan error, 1)
	go func() { queued <- limiter.AcquireContext(short) }()

	if err := receive(t, queued); err != context.DeadlineExceeded {
		t.Fatalf("queued caller got %v, want context.DeadlineExceeded", err)
	}

	cancel()

	if err := receive(t, waiting); err != context.Canceled {
		t.Fatalf("first caller got %v, want context.Canceled", err)
	}

	clock.resume <- struct{}{}

	if err := limiter.AcquireContext(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(clock.sleepCalls, []time.Duration{time.Second}) {
		t.Fatalf("canceled calls consumed capacity, sleeps = %v", clock.sleepCalls)
	}
}
