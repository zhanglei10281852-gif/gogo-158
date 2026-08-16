package domain

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrDeclarationNotFound    = errors.New("declaration not found")
	ErrDuplicateContainer     = errors.New("container number already declared")
	ErrDeclarationTooLate     = errors.New("declaration submitted within lead time")
	ErrDeclarationNotApproved = errors.New("declaration not approved")
)

// DeclarationStatus models the customs review lifecycle.
type DeclarationStatus string

const (
	DeclarationSubmitted DeclarationStatus = "submitted"
	DeclarationApproved  DeclarationStatus = "approved"
	DeclarationRejected  DeclarationStatus = "rejected"
)

// Declaration is the hazardous-cargo declaration for a single container. The
// container number is globally unique among declarations so that only one
// declarer may occupy a given box at a time; duplicates are rejected and the
// quota they tried to lock is rolled back.
type Declaration struct {
	ID              string
	ContainerNumber string
	DeclarerID      string
	VoyageID        string
	CargoOwnerID    string
	ReservationID   string
	Status          DeclarationStatus
	SubmittedAt     time.Time
	LoadingDeadline time.Time
	ApprovedAt      *time.Time
	RejectedAt      *time.Time
	Version         int
}

// NewDeclaration constructs a declaration in the Submitted state, enforcing
// the seventy-two hour lead time before the voyage departure.
func NewDeclaration(id, container, declarer, voyage, owner, reservation string, now, etd time.Time, leadTime time.Duration) (*Declaration, error) {
	if id == "" || container == "" || declarer == "" || voyage == "" {
		return nil, fmt.Errorf("%w: missing required fields", ErrInvalidState)
	}
	loadingDeadline := etd.Add(-leadTime)
	if now.After(loadingDeadline) {
		return nil, fmt.Errorf("%w: must be submitted %s before ETD", ErrDeclarationTooLate, leadTime)
	}
	return &Declaration{
		ID:              id,
		ContainerNumber: container,
		DeclarerID:      declarer,
		VoyageID:        voyage,
		CargoOwnerID:    owner,
		ReservationID:   reservation,
		Status:          DeclarationSubmitted,
		SubmittedAt:     now,
		LoadingDeadline: loadingDeadline,
	}, nil
}

// Approve records customs approval.
func (d *Declaration) Approve(now time.Time) error {
	if d.Status != DeclarationSubmitted {
		return fmt.Errorf("%w: cannot approve from %s", ErrInvalidState, d.Status)
	}
	d.Status = DeclarationApproved
	d.ApprovedAt = &now
	d.Version++
	return nil
}

// Reject records a customs rejection, which will trigger quota rollback and a
// deferral to the next voyage in the service layer.
func (d *Declaration) Reject(now time.Time) error {
	if d.Status != DeclarationSubmitted {
		return fmt.Errorf("%w: cannot reject from %s", ErrInvalidState, d.Status)
	}
	d.Status = DeclarationRejected
	d.RejectedAt = &now
	d.Version++
	return nil
}
