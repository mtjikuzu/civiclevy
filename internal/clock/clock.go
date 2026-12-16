// Package clock provides a replaceable source of time.
package clock

import "time"

// Clock returns the current time.
type Clock interface {
	Now() time.Time
}

// RealClock returns the actual system time.
type RealClock struct{}

// Now returns the current system time.
func (RealClock) Now() time.Time {
	return time.Now()
}

// FixedClock returns a fixed instant, for deterministic tests.
type FixedClock struct {
	at time.Time
}

// NewFixedClock returns a clock frozen at the given instant.
func NewFixedClock(at time.Time) FixedClock {
	return FixedClock{at: at}
}

// Now returns the fixed instant.
func (f FixedClock) Now() time.Time {
	return f.at
}
