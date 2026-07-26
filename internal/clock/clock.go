// Package clock provides UTC time sources for production code and tests.
package clock

import "time"

// Clock supplies the current UTC time.
type Clock interface {
	Now() time.Time
}

// System reads the current time from the system clock.
type System struct{}

// Now returns the current time in UTC.
func (System) Now() time.Time {
	return time.Now().UTC()
}

// Fixed always returns Value, normalized to UTC.
type Fixed struct {
	Value time.Time
}

// Now returns the fixed time in UTC.
func (f Fixed) Now() time.Time {
	return f.Value.UTC()
}
