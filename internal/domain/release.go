package domain

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrAppointmentNotFound = errors.New("port appointment not found")
	ErrAppointmentFrozen   = errors.New("appointment is frozen; resolve deviation first")
)

// AppointmentStatus models the port-side release lifecycle.
type AppointmentStatus string

const (
	// AppointmentBooked: the container has a port slot waiting for arrival.
	AppointmentBooked AppointmentStatus = "booked"
	// AppointmentFrozen: an in-transit deviation has suspended release.
	AppointmentFrozen AppointmentStatus = "frozen"
	// AppointmentReleased: the container has been released at the port.
	AppointmentReleased AppointmentStatus = "released"
)

// PortAppointment represents a container's booked arrival slot. It is
// created when a declaration is approved, frozen when the container
// deviates in transit, and released on arrival clearance.
type PortAppointment struct {
	ContainerNumber string
	VoyageID        string
	ReceiverID      string
	Status          AppointmentStatus
	Priority        int
	CreatedAt       time.Time
	FrozenAt        *time.Time
	ResolvedAt      *time.Time
	ReleasedAt      *time.Time
	Version         int
}

// NewPortAppointment constructs a booked appointment with the release
// priority derived from the reservation's destination port.
func NewPortAppointment(container, voyage, receiver string, priority int, now time.Time) *PortAppointment {
	return &PortAppointment{
		ContainerNumber: container,
		VoyageID:        voyage,
		ReceiverID:      receiver,
		Status:          AppointmentBooked,
		Priority:        priority,
		CreatedAt:       now,
	}
}

// Freeze suspends the appointment. It is idempotent.
func (a *PortAppointment) Freeze(now time.Time) error {
	if a.Status == AppointmentReleased {
		return fmt.Errorf("%w: cannot freeze released appointment", ErrInvalidState)
	}
	if a.Status == AppointmentFrozen {
		return nil
	}
	a.Status = AppointmentFrozen
	a.FrozenAt = &now
	a.Version++
	return nil
}

// Resolve lifts a freeze after the deviation has been investigated and
// cleared, returning the appointment to the Booked state so it can be
// released on arrival.
func (a *PortAppointment) Resolve(now time.Time) error {
	if a.Status != AppointmentFrozen {
		return fmt.Errorf("%w: cannot resolve from %s", ErrInvalidState, a.Status)
	}
	a.Status = AppointmentBooked
	a.ResolvedAt = &now
	a.Version++
	return nil
}

// Release clears the appointment. A frozen appointment cannot be released
// directly: the in-transit deviation must be resolved first, which models
// the manual override the business expects before cargo is allowed to
// discharge.
func (a *PortAppointment) Release(now time.Time) error {
	if a.Status == AppointmentReleased {
		return nil
	}
	if a.Status == AppointmentFrozen {
		return ErrAppointmentFrozen
	}
	a.Status = AppointmentReleased
	a.ReleasedAt = &now
	a.Version++
	return nil
}
