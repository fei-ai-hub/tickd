package clock

import "time"

// Clock is the minimal time source used by the scheduler and runner.
type Clock interface {
	Now() time.Time
}

// System is a Clock backed by the wall clock.
type System struct{}

// Now returns the current time.
func (System) Now() time.Time { return time.Now() }

// Fake is a manually advanced Clock for tests.
type Fake struct {
	T time.Time
}

// Now returns the fake time.
func (f *Fake) Now() time.Time { return f.T }

// Advance moves the fake time forward.
func (f *Fake) Advance(d time.Duration) { f.T = f.T.Add(d) }
