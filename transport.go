package throttle

import "net/http"

type throttledRoundTripper struct {
	transport http.RoundTripper
	throttler *Throttler
}

func (t *throttledRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if err := t.throttler.AcquireContext(request.Context()); err != nil {
		// The wrapped transport only owns the body once we delegate.
		if request.Body != nil {
			_ = request.Body.Close()
		}

		return nil, err
	}

	return t.transport.RoundTrip(request)
}

// NewRoundTripper throttles outgoing requests and observes each request's
// context while waiting for admission.
func NewRoundTripper(transport http.RoundTripper, limit uint64, setters ...Option) http.RoundTripper {
	return NewRoundTripperWith(transport, New(limit, setters...))
}

// NewRoundTripperWith shares an existing throttler with the wrapped transport.
func NewRoundTripperWith(transport http.RoundTripper, throttler *Throttler) http.RoundTripper {
	return &throttledRoundTripper{
		transport: transport,
		throttler: throttler,
	}
}
