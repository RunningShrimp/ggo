package host

import "github.com/RunningShrimp/ggo/core/contract"

// Suite groups Host options into a reusable bundle.
type Suite []Option

// WithSuite applies every option in s to a Host in order.
func WithSuite(s Suite) Option {
	return func(h *Host) error { return contract.ApplyOptions(h, s, "host: nil option") }
}
