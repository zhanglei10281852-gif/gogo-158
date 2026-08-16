// Package config holds tunable runtime parameters for the new-energy export
// coordination service. Keeping the values in one place makes the business
// windows (lock, deposit, declaration lead time, container limits) explicit
// and easy to override from configuration without touching domain code.
package config

import "time"

// Config is the full set of operational knobs used across packages.
type Config struct {
	// HTTPAddr is the address the API server listens on.
	HTTPAddr string
	// LockWindow is how long after an order a cargo owner has to lock the
	// booked slots before the order lapses.
	LockWindow time.Duration
	// DepositWindow is how long after an order the deposit must arrive before
	// the reservation is released back to the public slot pool.
	DepositWindow time.Duration
	// MaxContainersPerOwner bounds the number of energy-storage cabinets a
	// single cargo owner may place on a single voyage.
	MaxContainersPerOwner int
	// DeclarationLeadTime is the minimum interval between a hazardous cargo
	// declaration and the voyage departure (loading).
	DeclarationLeadTime time.Duration
	// SchedulerInterval is how often the background sweeper runs to release
	// expired reservations and roll back unfulfilled declarations.
	SchedulerInterval time.Duration
}

// Default returns the production configuration mandated by the business:
// two hours to lock, four hours to pay the deposit, thirty cabinets per
// owner per voyage and a seventy-two hour declaration lead time. The
// service listens on the fixed port 52047.
func Default() Config {
	return Config{
		HTTPAddr:              ":52047",
		LockWindow:            2 * time.Hour,
		DepositWindow:         4 * time.Hour,
		MaxContainersPerOwner: 30,
		DeclarationLeadTime:   72 * time.Hour,
		SchedulerInterval:     30 * time.Second,
	}
}
