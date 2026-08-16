// Package domain contains the pure business entities, value objects and
// state machines for the new-energy export coordination domain. It has no
// dependencies on storage, transport or scheduling: every transition is a
// method on an aggregate that validates its own invariants, which keeps the
// concurrency and persistence layers thin and easy to reason about.
package domain

import (
	"errors"
	"fmt"
	"time"
)

// Common invariant errors. Callers match against these with errors.Is so
// that wrapping does not break error handling.
var (
	ErrVoyageNotFound          = errors.New("voyage not found")
	ErrReservationNotFound     = errors.New("reservation not found")
	ErrInvalidState            = errors.New("invalid state transition")
	ErrInsufficientSlots       = errors.New("insufficient slots")
	ErrLockDeadlineExceeded    = errors.New("lock deadline exceeded")
	ErrDepositDeadlineExceeded = errors.New("deposit deadline exceeded")
	ErrContainerLimitExceeded  = errors.New("container limit per owner exceeded")
)

// ReservationStatus models the lifecycle of a slot reservation.
type ReservationStatus string

const (
	// ReservationCreated: order placed, slots not yet locked.
	ReservationCreated ReservationStatus = "created"
	// ReservationLocked: cargo owner committed to the voyage within the
	// lock window. Slots are still public until the deposit lands.
	ReservationLocked ReservationStatus = "locked"
	// ReservationConfirmed: deposit received, slots hard-allocated to this
	// reservation and removed from the public pool.
	ReservationConfirmed ReservationStatus = "confirmed"
	// ReservationReleased: lapsed or rolled back; slots returned to pool.
	ReservationReleased ReservationStatus = "released"
	// ReservationDeferred: moved to the next voyage after a customs
	// rejection or ship delay, awaiting a fresh lock/deposit cycle.
	ReservationDeferred ReservationStatus = "deferred"
)

// Voyage describes a single sailing of a ship. It owns the slot capacity
// and the ordered sequence of ports of call, which drives the release
// priority of containers destined for each port.
type Voyage struct {
	ID           string
	ShipName     string
	CarrierID    string
	ETD          time.Time
	TotalSlots   int
	PortSequence []string
	Destination  string
	// NextVoyageID is the sailing that reservations are deferred to when a
	// customs rejection or ship delay releases their quota. An empty value
	// means there is no onward voyage and reservations stay released.
	NextVoyageID string
}

// AvailableSlots returns how many slots remain in the public pool given the
// number already consumed by confirmed reservations.
func (v Voyage) AvailableSlots(used int) int {
	avail := v.TotalSlots - used
	if avail < 0 {
		return 0
	}
	return avail
}

// PortPriority returns the position of a destination port in the voyage's
// call sequence. A port not listed ranks last; a smaller number means a
// higher (earlier) release priority.
func (v Voyage) PortPriority(port string) int {
	for i, p := range v.PortSequence {
		if p == port {
			return i
		}
	}
	return len(v.PortSequence)
}

// Reservation is the aggregate root for a cargo owner's booking on a
// voyage. It tracks the slot lifecycle, the destination priority that must
// survive a deferral, and the time windows enforced by the business rules.
type Reservation struct {
	ID              string
	CargoOwnerID    string
	ReceiverID      string
	VoyageID        string
	ContainerCount  int
	DestinationPort string
	Priority        int
	Status          ReservationStatus
	CreatedAt       time.Time
	LockedAt        *time.Time
	DepositPaidAt   *time.Time
	ReleasedAt      *time.Time
	LockDeadline    time.Time
	DepositDeadline time.Time
	Version         int
}

// NewReservation constructs a reservation in the Created state. The lock
// and deposit deadlines are derived from the supplied windows so that the
// sweeper can release lapsed bookings deterministically.
func NewReservation(id, owner, receiver, voyage string, count int, dest string, priority int, now time.Time, lockWindow, depositWindow time.Duration) (*Reservation, error) {
	if count <= 0 {
		return nil, fmt.Errorf("%w: container count must be positive", ErrInvalidState)
	}
	if id == "" || owner == "" || voyage == "" {
		return nil, fmt.Errorf("%w: id, owner and voyage are required", ErrInvalidState)
	}
	return &Reservation{
		ID:              id,
		CargoOwnerID:    owner,
		ReceiverID:      receiver,
		VoyageID:        voyage,
		ContainerCount:  count,
		DestinationPort: dest,
		Priority:        priority,
		Status:          ReservationCreated,
		CreatedAt:       now,
		LockDeadline:    now.Add(lockWindow),
		DepositDeadline: now.Add(depositWindow),
	}, nil
}

// Lock moves the reservation from Created to Locked, enforcing the two-hour
// window measured from order creation.
func (r *Reservation) Lock(now time.Time) error {
	if r.Status != ReservationCreated {
		return fmt.Errorf("%w: cannot lock from %s", ErrInvalidState, r.Status)
	}
	if now.After(r.LockDeadline) {
		return ErrLockDeadlineExceeded
	}
	r.Status = ReservationLocked
	r.LockedAt = &now
	r.Version++
	return nil
}

// ConfirmDeposit moves the reservation from Locked to Confirmed, enforcing
// the four-hour deposit window. Slot allocation itself happens in the store
// under a mutex so that concurrent deposits resolve by arrival order.
func (r *Reservation) ConfirmDeposit(now time.Time) error {
	if r.Status != ReservationLocked {
		return fmt.Errorf("%w: cannot confirm deposit from %s", ErrInvalidState, r.Status)
	}
	if now.After(r.DepositDeadline) {
		return ErrDepositDeadlineExceeded
	}
	r.Status = ReservationConfirmed
	r.DepositPaidAt = &now
	r.Version++
	return nil
}

// Release moves the reservation to Released regardless of its current state.
// It is idempotent so the sweeper and rollback paths can call it safely.
func (r *Reservation) Release(now time.Time) error {
	if r.Status == ReservationReleased {
		return nil
	}
	r.Status = ReservationReleased
	r.ReleasedAt = &now
	r.Version++
	return nil
}

// DeferToNextVoyage moves the reservation to the next sailing, preserving
// the destination port and priority while resetting the booking lifecycle
// for a fresh lock and deposit. It is used after a customs rejection or a
// ship delay releases the current quota.
func (r *Reservation) DeferToNextVoyage(nextVoyageID string, now time.Time, lockWindow, depositWindow time.Duration) error {
	if nextVoyageID == "" {
		return fmt.Errorf("%w: no next voyage to defer to", ErrInvalidState)
	}
	r.VoyageID = nextVoyageID
	r.Status = ReservationDeferred
	r.LockedAt = nil
	r.DepositPaidAt = nil
	r.ReleasedAt = nil
	r.CreatedAt = now
	r.LockDeadline = now.Add(lockWindow)
	r.DepositDeadline = now.Add(depositWindow)
	r.Version++
	return nil
}

// Reactivate transitions a deferred reservation back to Created so it can
// be locked and confirmed again on its new voyage.
func (r *Reservation) Reactivate() error {
	if r.Status != ReservationDeferred {
		return fmt.Errorf("%w: cannot reactivate from %s", ErrInvalidState, r.Status)
	}
	r.Status = ReservationCreated
	r.Version++
	return nil
}

// IsActive reports whether the reservation still holds or may hold quota,
// i.e. it has not been released and is not awaiting reactivation.
func (r *Reservation) IsActive() bool {
	switch r.Status {
	case ReservationCreated, ReservationLocked, ReservationConfirmed, ReservationDeferred:
		return true
	default:
		return false
	}
}

// IsExpired reports whether the reservation has passed a deadline without
// progressing, which is what the sweeper uses to release lapsed bookings.
func (r *Reservation) IsExpired(now time.Time) bool {
	switch r.Status {
	case ReservationCreated:
		return now.After(r.LockDeadline)
	case ReservationLocked:
		return now.After(r.DepositDeadline)
	default:
		return false
	}
}
