package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"newenergy-port/internal/config"
	"newenergy-port/internal/domain"
	"newenergy-port/internal/notify"
	"newenergy-port/internal/store"
)

// Service is the application layer. Each method is a use case that
// coordinates domain state changes with quota accounting, notifications and
// failure recovery. Methods are safe for concurrent use because every
// mutating step delegates to an atomic store operation.
type Service struct {
	store    *store.Store
	notifier notify.Notifier
	clock    Clock
	cfg      config.Config
}

// NewService wires a service with the given dependencies.
func NewService(s *store.Store, n notify.Notifier, c Clock, cfg config.Config) *Service {
	return &Service{store: s, notifier: n, clock: c, cfg: cfg}
}

// Store exposes the underlying store for the scheduler and tests.
func (s *Service) Store() *store.Store { return s.store }

// now is a shorthand for the service clock.
func (s *Service) now() time.Time { return s.clock.Now() }

// RegisterVoyage stores a new sailing.
func (s *Service) RegisterVoyage(v *domain.Voyage) error {
	return s.store.AddVoyage(v)
}

// PlaceOrder creates a reservation for a cargo owner, enforcing the
// per-owner-per-voyage container limit.
func (s *Service) PlaceOrder(owner, receiver, voyage, dest string, count int) (*domain.Reservation, error) {
	return s.store.CreateReservation(owner, receiver, voyage, dest, count, s.now())
}

// LockReservation locks a reservation within its lock window.
func (s *Service) LockReservation(id string) (*domain.Reservation, error) {
	return s.store.LockReservation(id, s.now())
}

// PayDeposit confirms a reservation and hard-allocates slots. Under
// contention, the first deposit to land grabs the remaining slots; later
// payers that find insufficient slots fail without consuming anything.
func (s *Service) PayDeposit(id string) (*domain.Reservation, error) {
	r, err := s.store.ConfirmDeposit(id, s.now())
	if err != nil {
		return nil, err
	}
	return r, nil
}

// SubmitDeclaration registers a hazardous-cargo declaration. A duplicate
// container number is rejected and the reservation's already-occupied
// quota is rolled back, forcing the offending declarer to rebook.
func (s *Service) SubmitDeclaration(reservationID, container, declarer string) (*domain.Declaration, error) {
	d, err := s.store.SubmitDeclaration(reservationID, container, declarer, s.now())
	if err == nil {
		return d, nil
	}
	if errors.Is(err, domain.ErrDuplicateContainer) {
		// Roll back the quota the duplicate declaration tried to protect.
		if _, relErr := s.store.ReleaseReservation(reservationID, s.now()); relErr != nil && !errors.Is(relErr, domain.ErrReservationNotFound) {
			return nil, fmt.Errorf("rollback failed: %w (original: %v)", relErr, err)
		}
		_ = s.notifier.Notify(context.Background(), notify.Event{
			Type:       notify.EventDeclarationRejected,
			Container:  container,
			Recipients: []string{declarer},
			Message:    "duplicate container number; quota rolled back",
		})
		return nil, err
	}
	return nil, err
}

// ApproveDeclaration records customs approval and books the container's
// port arrival slot, deriving its release priority from the reservation's
// destination port.
func (s *Service) ApproveDeclaration(id string) (*domain.Declaration, *domain.PortAppointment, error) {
	d, err := s.store.ApproveDeclaration(id, s.now())
	if err != nil {
		return nil, nil, err
	}
	r, _ := s.store.GetReservation(d.ReservationID)
	receiver := ""
	priority := 0
	if r != nil {
		receiver = r.ReceiverID
		priority = r.Priority
	}
	appt, err := s.store.CreateAppointment(d.ContainerNumber, d.VoyageID, receiver, priority, s.now())
	if err != nil {
		return d, nil, err
	}
	return d, appt, nil
}

// RejectDeclaration records a customs rejection, rolls back the
// reservation's quota and defers it to the next voyage, preserving the
// original port order and destination priority.
func (s *Service) RejectDeclaration(id string) (*domain.Declaration, *domain.Reservation, error) {
	d, r, err := s.store.RejectDeclaration(id, s.now())
	if err != nil {
		return nil, nil, err
	}
	if r != nil {
		if _, derr := s.store.DeferReservationToNextVoyage(r.ID, s.now()); derr != nil {
			// If there is no onward voyage, simply release the quota.
			if !errors.Is(derr, domain.ErrInvalidState) {
				_, _ = s.store.ReleaseReservation(r.ID, s.now())
			}
		}
	}
	_ = s.notifier.Notify(context.Background(), notify.Event{
		Type:       notify.EventDeclarationRejected,
		VoyageID:   d.VoyageID,
		Container:  d.ContainerNumber,
		Recipients: []string{d.DeclarerID},
		Message:    "declaration rejected by customs; quota released and deferred",
	})
	return d, r, nil
}

// HandleShipDelay releases the quota of every reservation on a delayed
// voyage and defers confirmed bookings to the next sailing, preserving
// port order and destination priority. Non-confirmed bookings are
// released outright.
func (s *Service) HandleShipDelay(voyageID string) ([]*domain.Reservation, error) {
	deferred, err := s.store.HandleShipDelay(voyageID, s.now())
	if err != nil {
		return nil, err
	}
	_ = s.notifier.Notify(context.Background(), notify.Event{
		Type:       notify.EventShipDelayed,
		VoyageID:   voyageID,
		Recipients: []string{},
		Message:    "ship delayed; reservations deferred to next sailing",
	})
	return deferred, nil
}

// InitTransit starts temperature monitoring for a loaded container.
func (s *Service) InitTransit(container, voyage string, setRange domain.TempRange) (*domain.TransitRecord, error) {
	return s.store.InitTransit(container, voyage, setRange, s.now())
}

// ReportTemperature records a reading. On a fresh deviation it freezes the
// container's port appointment and notifies both the carrier and the
// receiver, exactly as the business rule requires.
func (s *Service) ReportTemperature(container string, temp float64) (*domain.TransitRecord, bool, error) {
	t, deviated, err := s.store.ReportTemperature(container, temp, s.now())
	if err != nil {
		return nil, false, err
	}
	if !deviated {
		return t, false, nil
	}
	v, _ := s.store.GetVoyage(t.VoyageID)
	appt, _ := s.store.GetAppointment(container)
	recipients := []string{}
	if v != nil && v.CarrierID != "" {
		recipients = append(recipients, v.CarrierID)
	}
	if appt != nil && appt.ReceiverID != "" {
		recipients = append(recipients, appt.ReceiverID)
	}
	if appt != nil {
		if _, ferr := s.store.FreezeAppointment(container, s.now()); ferr != nil && !errors.Is(ferr, domain.ErrInvalidState) {
			return t, deviated, fmt.Errorf("freeze appointment: %w", ferr)
		}
	}
	_ = s.notifier.Notify(context.Background(), notify.Event{
		Type:       notify.EventTemperatureDeviation,
		VoyageID:   t.VoyageID,
		Container:  container,
		Recipients: recipients,
		Message:    "in-transit temperature deviation; appointment frozen",
	})
	return t, deviated, nil
}

// ReleaseAppointment clears a container's port slot on arrival clearance.
// A frozen appointment cannot be released directly: the deviation must be
// resolved first, which models the manual override the business expects.
func (s *Service) ReleaseAppointment(container string) (*domain.PortAppointment, error) {
	appt, err := s.store.ReleaseAppointment(container, s.now())
	if err != nil {
		return nil, err
	}
	return appt, nil
}

// ResolveAppointment lifts an in-transit freeze after the deviation has been
// investigated and cleared, returning the slot to the Booked state.
func (s *Service) ResolveAppointment(container string) (*domain.PortAppointment, error) {
	return s.store.ResolveAppointment(container, s.now())
}

// Sweep is the failure-recovery entry point invoked by the scheduler. It
// releases every reservation that has passed its lock or deposit deadline.
func (s *Service) Sweep() []string {
	released := s.store.SweepExpired(s.now())
	for _, id := range released {
		r, _ := s.store.GetReservation(id)
		voyage := ""
		owner := ""
		if r != nil {
			voyage = r.VoyageID
			owner = r.CargoOwnerID
		}
		_ = s.notifier.Notify(context.Background(), notify.Event{
			Type:       notify.EventReservationReleased,
			VoyageID:   voyage,
			Recipients: []string{owner},
			Message:    fmt.Sprintf("reservation %s released after deadline", id),
		})
	}
	return released
}

// Config returns the active configuration.
func (s *Service) Config() config.Config { return s.cfg }
