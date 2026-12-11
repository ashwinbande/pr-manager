package engine

import "time"

// Clock is the minimal time source for derivation (SPEC section 7).
// Derive itself takes an explicit now for determinism; DeriveWithClock
// and tests use this interface. The full reminder lifecycle (SPEC
// section 7.3) is Task 8 and does not live here.
type Clock interface {
	Now() time.Time
}

// SystemClock is the real wall clock.
type SystemClock struct{}

// Now returns the current time.
func (SystemClock) Now() time.Time { return time.Now() }

// FakeClock is a fixed, manually advanced clock for tests.
type FakeClock struct{ now time.Time }

// NewFakeClock returns a FakeClock pinned at now.
func NewFakeClock(now time.Time) *FakeClock { return &FakeClock{now: now} }

// Now returns the pinned time (zero for a nil clock).
func (c *FakeClock) Now() time.Time {
	if c == nil {
		return time.Time{}
	}
	return c.now
}

// Set pins the clock at now.
func (c *FakeClock) Set(now time.Time) {
	if c != nil {
		c.now = now
	}
}

// Advance moves the pinned time by d.
func (c *FakeClock) Advance(d time.Duration) {
	if c != nil {
		c.now = c.now.Add(d)
	}
}
