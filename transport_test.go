package throttle_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ziflex/throttle"
)

func TestNewRoundTripper(t *testing.T) {
	// Create a test server that responds immediately
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("test response"))
	}))
	defer server.Close()

	// Create a throttled round tripper
	clock := &mockClock{}
	transport := throttle.NewRoundTripper(http.DefaultTransport, 2, throttle.WithClock(clock))

	// Create a client with the throttled transport
	client := &http.Client{Transport: transport}

	// Make multiple requests to test throttling
	start := clock.Now()

	for i := 0; i < 3; i++ {
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatalf("Request %d failed: %v", i+1, err)
		}

		resp.Body.Close()
	}

	elapsed := clock.Now().Sub(start)

	// With a limit of 2 RPS, 3 requests should take exactly 1 second
	if elapsed != time.Second {
		t.Fatalf("Expected exactly 1 second for 3 requests with 2 RPS limit, got %v", elapsed)
	}
}

func TestNewRoundTripperWith(t *testing.T) {
	// Create a test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("test response"))
	}))
	defer server.Close()

	// Create a throttler and transport separately
	clock := &mockClock{}
	throttler := throttle.New(1, throttle.WithClock(clock))
	transport := throttle.NewRoundTripperWith(http.DefaultTransport, throttler)

	// Create a client with the throttled transport
	client := &http.Client{Transport: transport}

	// Make multiple requests to test throttling
	start := clock.Now()

	for i := 0; i < 2; i++ {
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatalf("Request %d failed: %v", i+1, err)
		}

		resp.Body.Close()
	}

	elapsed := clock.Now().Sub(start)

	// With a limit of 1 RPS, 2 requests should take exactly 1 second
	if elapsed != time.Second {
		t.Fatalf("Expected exactly 1 second for 2 requests with 1 RPS limit, got %v", elapsed)
	}
}

func TestThrottledRoundTripper_RoundTrip(t *testing.T) {
	// Create a test server that counts requests
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("test response"))
	}))
	defer server.Close()

	// Create a throttled transport with limit of 2 RPS
	clock := &mockClock{}
	transport := throttle.NewRoundTripper(http.DefaultTransport, 2, throttle.WithClock(clock))

	// Create requests manually
	req1, _ := http.NewRequest("GET", server.URL, nil)
	req2, _ := http.NewRequest("GET", server.URL, nil)
	req3, _ := http.NewRequest("GET", server.URL, nil)

	// Execute requests and measure timing
	start := clock.Now()

	resp1, err1 := transport.RoundTrip(req1)
	if err1 != nil {
		t.Fatalf("First request failed: %v", err1)
	}

	resp1.Body.Close()

	resp2, err2 := transport.RoundTrip(req2)
	if err2 != nil {
		t.Fatalf("Second request failed: %v", err2)
	}

	resp2.Body.Close()

	resp3, err3 := transport.RoundTrip(req3)
	if err3 != nil {
		t.Fatalf("Third request failed: %v", err3)
	}

	resp3.Body.Close()

	elapsed := clock.Now().Sub(start)

	// With 2 RPS limit, 3 requests should take exactly 1 second
	if elapsed != time.Second {
		t.Fatalf("Expected exactly 1 second for 3 requests with 2 RPS limit, got %v", elapsed)
	}

	// Verify we got exactly 3 requests
	if requests.Load() != 3 {
		t.Fatalf("Expected 3 requests, got %d", requests.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type countingBody struct {
	io.Reader
	closes int
}

func (b *countingBody) Close() error {
	b.closes++

	return nil
}

func TestRoundTripCancellation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  uint64
		queued bool
	}{
		{"before admission", 1, false},
		{"unlimited", 0, false},
		{"while waiting", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newGatedClock(t)
			limiter := throttle.New(tc.limit, throttle.WithClock(clock))

			rt := throttle.NewRoundTripperWith(roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("canceled request reached the transport")

				return nil, context.Canceled
			}), limiter)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			body := &countingBody{Reader: strings.NewReader("payload")}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com", body)
			if err != nil {
				t.Fatal(err)
			}

			if tc.queued {
				limiter.Acquire()
			} else {
				cancel()
			}

			result := make(chan error, 1)
			go func() {
				resp, err := rt.RoundTrip(req)

				if resp != nil {
					t.Error("unexpected response for canceled request")
				}

				result <- err
			}()

			if tc.queued {
				receive(t, clock.sleeping)
				cancel()
			}

			if err := receive(t, result); err != context.Canceled {
				t.Fatalf("got %v, want context.Canceled", err)
			}

			if body.closes != 1 {
				t.Fatalf("body closed %d times, want once", body.closes)
			}

			clock.resume <- struct{}{}
			limiter.Acquire()

			wantSleeps := 0
			if tc.queued {
				wantSleeps = 1
			}

			if len(clock.sleepCalls) != wantSleeps {
				t.Fatalf("got %d sleeps, want %d", len(clock.sleepCalls), wantSleeps)
			}
		})
	}
}

func TestClientTimeout(t *testing.T) {
	limiter := throttle.New(1)
	limiter.Acquire()

	client := &http.Client{
		Timeout: 10 * time.Millisecond,
		Transport: throttle.NewRoundTripperWith(roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("timed out request reached the transport")

			return nil, context.DeadlineExceeded
		}), limiter),
	}

	resp, err := client.Get("https://example.com")

	if resp != nil {
		resp.Body.Close()
		t.Fatal("unexpected response for timed out request")
	}

	var timeout net.Error

	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("got %v, want a client timeout", err)
	}
}

func TestRoundTripDelegation(t *testing.T) {
	clock := &mockClock{}
	response := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}
	failure := errors.New("transport error")
	calls := 0

	rt := throttle.NewRoundTripper(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		req.Body.Close()

		if calls == 1 {
			return response, nil
		}

		return nil, failure
	}), 1, throttle.WithClock(clock))

	for i := range 2 {
		body := &countingBody{Reader: strings.NewReader("payload")}
		req, err := http.NewRequest(http.MethodPost, "https://example.com", body)
		if err != nil {
			t.Fatal(err)
		}

		got, err := rt.RoundTrip(req)

		if i == 0 && (got != response || err != nil) {
			t.Fatalf("first request got (%v, %v), want original response", got, err)
		}

		if i == 1 && (got != nil || err != failure) {
			t.Fatalf("second request got (%v, %v), want original error", got, err)
		}

		if body.closes != 1 {
			t.Fatalf("body closed %d times, want once", body.closes)
		}
	}

	if calls != 2 || clock.currentTime.Sub(time.Time{}) != time.Second {
		t.Fatalf("got %d calls at %v, want two calls one second apart", calls, clock.currentTime)
	}
}
