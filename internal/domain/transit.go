package domain

import (
	"errors"
	"time"
)

var (
	ErrTransitNotFound = errors.New("transit record not found")
	ErrTempOutOfRange  = errors.New("temperature out of set range")
)

// TransitStatus models the monitored state of a container in transit.
type TransitStatus string

const (
	TransitNormal   TransitStatus = "normal"
	TransitDeviated TransitStatus = "deviated"
)

// TempRange is the acceptable temperature band for a container, set at
// loading and used to detect in-transit deviations.
type TempRange struct {
	Min float64
	Max float64
}

// Contains reports whether a reading falls inside the inclusive band.
func (t TempRange) Contains(v float64) bool {
	return v >= t.Min && v <= t.Max
}

// TransitRecord tracks the latest temperature reading for a container and
// whether it has deviated from the set range. A deviation freezes the
// container's port appointment and notifies both ends of the chain.
type TransitRecord struct {
	ContainerNumber string
	VoyageID        string
	SetRange        TempRange
	LastTemp        float64
	Status          TransitStatus
	LastReportedAt  time.Time
	DeviatedAt      *time.Time
	Version         int
}

// NewTransitRecord creates a record in the Normal state with the given band.
func NewTransitRecord(container, voyage string, setRange TempRange, now time.Time) (*TransitRecord, error) {
	if container == "" {
		return nil, ErrInvalidState
	}
	return &TransitRecord{
		ContainerNumber: container,
		VoyageID:        voyage,
		SetRange:        setRange,
		Status:          TransitNormal,
		LastReportedAt:  now,
	}, nil
}

// Report records a temperature reading. It returns true when the container
// newly transitions into a deviated state, which is the signal the service
// uses to freeze the appointment and dispatch notifications. Once deviated
// the appointment stays frozen even if readings return to normal; recovery
// requires an explicit manual release.
func (t *TransitRecord) Report(temp float64, now time.Time) bool {
	t.LastTemp = temp
	t.LastReportedAt = now
	if !t.SetRange.Contains(temp) {
		if t.Status != TransitDeviated {
			t.Status = TransitDeviated
			t.DeviatedAt = &now
			t.Version++
			return true
		}
		return false
	}
	return false
}
