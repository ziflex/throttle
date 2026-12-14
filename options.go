package throttle

type (
	// options holds configuration settings for the throttler.
	options struct {
		clock Clock
	}

	// Option configures a Throttler.
	Option func(opts *options)
)

func buildOptions(setters []Option) *options {
	opts := &options{}

	for _, setter := range setters {
		setter(opts)
	}

	if opts.clock == nil {
		opts.clock = &DefaultClock{}
	}

	return opts
}

// WithClock supplies a custom clock in place of DefaultClock.
func WithClock(clock Clock) Option {
	return func(opts *options) {
		opts.clock = clock
	}
}
