// Package app implements the application services that orchestrate the
// domain aggregates, the persistence store, the notifier and the
// scheduler. It is the seam where HTTP requests become coordinated state
// changes and where cross-cutting failure recovery (quota rollback,
// deferral, deadline sweeps) is wired together.
package app

import "time"

// Clock returns the current time. Replacing it in tests gives deterministic
// control over the lock and deposit windows without sleeping.
type Clock interface {
	Now() time.Time
}

// SystemClock uses time.Now.
type SystemClock struct{}

// Now returns the wall clock time.
func (SystemClock) Now() time.Time { return time.Now() }

// FakeClock is a manually advanced clock for tests.
type FakeClock struct {
	t time.Time
}

// NewFakeClock returns a fake clock starting at t.
func NewFakeClock(t time.Time) *FakeClock {
	return &FakeClock{t: t}
}

// Now returns the clock's current time.
func (c *FakeClock) Now() time.Time { return c.t }

// Advance moves the clock forward by d.
func (c *FakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// Set jumps the clock to t.
func (c *FakeClock) Set(t time.Time) { c.t = t }
