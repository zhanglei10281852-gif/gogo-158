// Package scheduler runs the periodic background work that enforces the
// time-based business rules: releasing reservations that missed their lock
// or deposit deadlines. It drives the failure-recovery path in the
// application layer on a fixed cadence.
package scheduler

import (
	"context"
	"sync"
	"time"

	"newenergy-port/internal/app"
)

// Scheduler periodically calls the service sweeper to release expired
// reservations. It can run on a real ticker or be stepped manually in
// tests.
type Scheduler struct {
	service  *app.Service
	interval time.Duration
	mu       sync.Mutex
	running  bool
	stop     chan struct{}
}

// New creates a scheduler bound to the given service and cadence.
func New(svc *app.Service, interval time.Duration) *Scheduler {
	return &Scheduler{service: svc, interval: interval, stop: make(chan struct{})}
}

// Run starts the periodic sweep loop. It blocks until ctx is cancelled or
// Stop is called, and is safe to run in its own goroutine.
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.stop:
			return nil
		case <-ticker.C:
			_ = s.service.Sweep()
		}
	}
}

// Stop signals the run loop to exit.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		select {
		case <-s.stop:
		default:
			close(s.stop)
		}
	}
}

// Step performs one sweep immediately. It is the test-friendly entry point
// and returns the ids of the reservations that were released.
func (s *Scheduler) Step() []string {
	return s.service.Sweep()
}
