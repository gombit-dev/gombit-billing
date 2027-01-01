// Package billingtest helps to test code that uses package billing: a clock that
// tests move, and a deterministic provider that fails on request. It does not
// simulate payments, and passing against it does not prove that an integration works.
package billingtest

import (
	"sync"
	"time"
)

// Clock is a billing.Clock that only moves when told to.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a Clock that shows now.
func NewClock(now time.Time) *Clock { return &Clock{now: now.UTC()} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
