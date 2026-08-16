// Package store is the in-memory persistence and concurrency boundary for
// the service. All cross-aggregate invariants that must hold atomically —
// slot allocation by deposit arrival order, per-owner container limits,
// container-number uniqueness, quota rollback and deferral — are enforced
// here under a single mutex. The store depends only on the domain package,
// keeping the application and HTTP layers free of locking concerns.
package store

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"newenergy-port/internal/domain"
)

// Params carries the business windows the store needs to evaluate
// invariants atomically.
type Params struct {
	LockWindow            time.Duration
	DepositWindow         time.Duration
	MaxContainersPerOwner int
	DeclarationLeadTime   time.Duration
}

// Store is a thread-safe in-memory repository for every aggregate. A single
// RWMutex serialises all writes and the read-modify-write transactions that
// span collections; this is intentional for an in-memory store because it
// makes every multi-step invariant provably atomic without external
// dependencies.
type Store struct {
	mu              sync.RWMutex
	voyages         map[string]*domain.Voyage
	reservations    map[string]*domain.Reservation
	declarations    map[string]*domain.Declaration
	transit         map[string]*domain.TransitRecord
	appointments    map[string]*domain.PortAppointment
	declByContainer map[string]string
	usedSlots       map[string]int
	seq             atomic.Int64
	params          Params
}

// New returns an empty store configured with the supplied business windows.
func New(p Params) *Store {
	return &Store{
		voyages:         make(map[string]*domain.Voyage),
		reservations:    make(map[string]*domain.Reservation),
		declarations:    make(map[string]*domain.Declaration),
		transit:         make(map[string]*domain.TransitRecord),
		appointments:    make(map[string]*domain.PortAppointment),
		declByContainer: make(map[string]string),
		usedSlots:       make(map[string]int),
		params:          p,
	}
}

// nextID returns a monotonically increasing identifier. It is lock-free
// because atomic operations suffice for a counter.
func (s *Store) nextID() string {
	return fmt.Sprintf("%d", s.seq.Add(1))
}

// AddVoyage stores a voyage. Overwriting an existing id is rejected.
func (s *Store) AddVoyage(v *domain.Voyage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.voyages[v.ID]; exists {
		return fmt.Errorf("%w: voyage %s already exists", domain.ErrInvalidState, v.ID)
	}
	s.voyages[v.ID] = v
	return nil
}

// GetVoyage returns a copy-safe pointer to the voyage. Callers must not
// mutate it outside the store.
func (s *Store) GetVoyage(id string) (*domain.Voyage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.voyages[id]
	return v, ok
}

// AvailableSlots reports how many public slots remain on a voyage.
func (s *Store) AvailableSlots(voyageID string) (int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.voyages[voyageID]
	if !ok {
		return 0, false
	}
	return v.AvailableSlots(s.usedSlots[voyageID]), true
}

// CreateReservation validates the per-owner-per-voyage container limit and
// persists a new reservation in the Created state. The limit counts all
// active (not released) bookings by the same owner on the same voyage.
func (s *Store) CreateReservation(owner, receiver, voyage, dest string, count int, now time.Time) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.voyages[voyage]
	if !ok {
		return nil, domain.ErrVoyageNotFound
	}
	total := 0
	for _, r := range s.reservations {
		if r.CargoOwnerID == owner && r.VoyageID == voyage && r.IsActive() {
			total += r.ContainerCount
		}
	}
	if total+count > s.params.MaxContainersPerOwner {
		return nil, fmt.Errorf("%w: %d+%d exceeds %d", domain.ErrContainerLimitExceeded, total, count, s.params.MaxContainersPerOwner)
	}
	priority := v.PortPriority(dest)
	r, err := domain.NewReservation(s.nextID(), owner, receiver, voyage, count, dest, priority, now, s.params.LockWindow, s.params.DepositWindow)
	if err != nil {
		return nil, err
	}
	s.reservations[r.ID] = r
	return r, nil
}

// GetReservation returns the reservation with the given id.
func (s *Store) GetReservation(id string) (*domain.Reservation, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.reservations[id]
	return r, ok
}

// ListReservationsByVoyage returns all reservations on a voyage.
func (s *Store) ListReservationsByVoyage(voyageID string) []*domain.Reservation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*domain.Reservation
	for _, r := range s.reservations {
		if r.VoyageID == voyageID {
			out = append(out, r)
		}
	}
	return out
}

// LockReservation transitions a reservation to Locked within its lock
// window.
func (s *Store) LockReservation(id string, now time.Time) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	if err := r.Lock(now); err != nil {
		return nil, err
	}
	return r, nil
}

// ConfirmDeposit is the concurrency-critical path: under the store mutex it
// re-checks the deposit window, verifies that enough public slots remain,
// hard-allocates them and confirms the reservation. Because the whole
// check-and-decrement runs while holding the lock, concurrent deposits
// resolve strictly by the order in which they acquire the mutex — i.e. by
// deposit arrival order. A deposit that finds insufficient slots fails
// without consuming anything, so later payers are not starved.
func (s *Store) ConfirmDeposit(id string, now time.Time) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	if r.Status != domain.ReservationLocked {
		return nil, fmt.Errorf("%w: cannot confirm deposit from %s", domain.ErrInvalidState, r.Status)
	}
	if now.After(r.DepositDeadline) {
		return nil, domain.ErrDepositDeadlineExceeded
	}
	v, ok := s.voyages[r.VoyageID]
	if !ok {
		return nil, domain.ErrVoyageNotFound
	}
	avail := v.AvailableSlots(s.usedSlots[r.VoyageID])
	if avail < r.ContainerCount {
		return nil, fmt.Errorf("%w: need %d, have %d", domain.ErrInsufficientSlots, r.ContainerCount, avail)
	}
	if err := r.ConfirmDeposit(now); err != nil {
		return nil, err
	}
	s.usedSlots[r.VoyageID] += r.ContainerCount
	return r, nil
}

// ReleaseReservation releases a reservation and, if it was confirmed,
// returns its slots to the public pool. It is idempotent and safe to call
// from the sweeper or rollback paths.
func (s *Store) ReleaseReservation(id string, now time.Time) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	if r.Status == domain.ReservationConfirmed {
		used := s.usedSlots[r.VoyageID] - r.ContainerCount
		if used < 0 {
			used = 0
		}
		s.usedSlots[r.VoyageID] = used
	}
	if err := r.Release(now); err != nil {
		return nil, err
	}
	return r, nil
}

// SubmitDeclaration enforces container-number uniqueness and the declaration
// lead time, then persists a declaration linked to its reservation. The
// reservation must already be confirmed so that the declaration protects
// real, paid quota.
func (s *Store) SubmitDeclaration(reservationID, container, declarer string, now time.Time) (*domain.Declaration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[reservationID]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	if r.Status != domain.ReservationConfirmed {
		return nil, fmt.Errorf("%w: reservation %s is %s, not confirmed", domain.ErrInvalidState, reservationID, r.Status)
	}
	if _, exists := s.declByContainer[container]; exists {
		return nil, domain.ErrDuplicateContainer
	}
	v, ok := s.voyages[r.VoyageID]
	if !ok {
		return nil, domain.ErrVoyageNotFound
	}
	d, err := domain.NewDeclaration(s.nextID(), container, declarer, r.VoyageID, r.CargoOwnerID, reservationID, now, v.ETD, s.params.DeclarationLeadTime)
	if err != nil {
		return nil, err
	}
	s.declarations[d.ID] = d
	s.declByContainer[container] = d.ID
	return d, nil
}

// GetDeclaration returns the declaration with the given id.
func (s *Store) GetDeclaration(id string) (*domain.Declaration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.declarations[id]
	return d, ok
}

// DeclarationByContainer returns the declaration occupying a container
// number, if any.
func (s *Store) DeclarationByContainer(container string) (*domain.Declaration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.declByContainer[container]
	if !ok {
		return nil, false
	}
	return s.declarations[id], true
}

// ApproveDeclaration records customs approval and returns the declaration
// so the service can create the corresponding port appointment.
func (s *Store) ApproveDeclaration(id string, now time.Time) (*domain.Declaration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.declarations[id]
	if !ok {
		return nil, domain.ErrDeclarationNotFound
	}
	if err := d.Approve(now); err != nil {
		return nil, err
	}
	return d, nil
}

// RejectDeclaration records a customs rejection and returns the declaration
// together with its reservation so the service can roll back quota and
// defer to the next voyage.
func (s *Store) RejectDeclaration(id string, now time.Time) (*domain.Declaration, *domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.declarations[id]
	if !ok {
		return nil, nil, domain.ErrDeclarationNotFound
	}
	if err := d.Reject(now); err != nil {
		return nil, nil, err
	}
	r := s.reservations[d.ReservationID]
	// Free the container number so it can be re-declared on the next voyage.
	delete(s.declByContainer, d.ContainerNumber)
	return d, r, nil
}

// DeferReservationToNextVoyage releases a confirmed reservation's quota and
// moves it to the next sailing, preserving the destination port and
// priority. The reservation enters the Deferred state and must be
// reactivated before it can be locked again.
func (s *Store) DeferReservationToNextVoyage(id string, now time.Time) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	v, ok := s.voyages[r.VoyageID]
	if !ok {
		return nil, domain.ErrVoyageNotFound
	}
	if v.NextVoyageID == "" {
		return nil, fmt.Errorf("%w: voyage %s has no next sailing", domain.ErrInvalidState, r.VoyageID)
	}
	if r.Status == domain.ReservationConfirmed {
		used := s.usedSlots[r.VoyageID] - r.ContainerCount
		if used < 0 {
			used = 0
		}
		s.usedSlots[r.VoyageID] = used
	}
	if err := r.DeferToNextVoyage(v.NextVoyageID, now, s.params.LockWindow, s.params.DepositWindow); err != nil {
		return nil, err
	}
	return r, nil
}

// ReactivateReservation moves a deferred reservation back to Created.
func (s *Store) ReactivateReservation(id string) (*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return nil, domain.ErrReservationNotFound
	}
	if err := r.Reactivate(); err != nil {
		return nil, err
	}
	return r, nil
}

// HandleShipDelay releases the quota of every confirmed reservation on a
// voyage and defers each to the next sailing, preserving port order and
// destination priority. Non-confirmed reservations are simply released. It
// returns the deferred reservations so callers can audit the move.
func (s *Store) HandleShipDelay(voyageID string, now time.Time) ([]*domain.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.voyages[voyageID]
	if !ok {
		return nil, domain.ErrVoyageNotFound
	}
	var deferred []*domain.Reservation
	for _, r := range s.reservations {
		if r.VoyageID != voyageID || !r.IsActive() {
			continue
		}
		switch r.Status {
		case domain.ReservationConfirmed:
			if v.NextVoyageID == "" {
				if r.Status == domain.ReservationConfirmed {
					used := s.usedSlots[voyageID] - r.ContainerCount
					if used < 0 {
						used = 0
					}
					s.usedSlots[voyageID] = used
				}
				_ = r.Release(now)
				continue
			}
			used := s.usedSlots[voyageID] - r.ContainerCount
			if used < 0 {
				used = 0
			}
			s.usedSlots[voyageID] = used
			if err := r.DeferToNextVoyage(v.NextVoyageID, now, s.params.LockWindow, s.params.DepositWindow); err == nil {
				deferred = append(deferred, r)
			}
		default:
			_ = r.Release(now)
		}
	}
	return deferred, nil
}

// CreateAppointment books a port arrival slot for a container.
func (s *Store) CreateAppointment(container, voyage, receiver string, priority int, now time.Time) (*domain.PortAppointment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.appointments[container]; exists {
		return nil, fmt.Errorf("%w: appointment for %s already exists", domain.ErrInvalidState, container)
	}
	a := domain.NewPortAppointment(container, voyage, receiver, priority, now)
	s.appointments[container] = a
	return a, nil
}

// GetAppointment returns the appointment for a container.
func (s *Store) GetAppointment(container string) (*domain.PortAppointment, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.appointments[container]
	return a, ok
}

// FreezeAppointment suspends a container's port slot.
func (s *Store) FreezeAppointment(container string, now time.Time) (*domain.PortAppointment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.appointments[container]
	if !ok {
		return nil, domain.ErrAppointmentNotFound
	}
	if err := a.Freeze(now); err != nil {
		return nil, err
	}
	return a, nil
}

// ReleaseAppointment clears a container's port slot.
func (s *Store) ReleaseAppointment(container string, now time.Time) (*domain.PortAppointment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.appointments[container]
	if !ok {
		return nil, domain.ErrAppointmentNotFound
	}
	if err := a.Release(now); err != nil {
		return nil, err
	}
	return a, nil
}

// ResolveAppointment lifts a freeze after a deviation has been cleared,
// returning the appointment to the Booked state so it can be released.
func (s *Store) ResolveAppointment(container string, now time.Time) (*domain.PortAppointment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.appointments[container]
	if !ok {
		return nil, domain.ErrAppointmentNotFound
	}
	if err := a.Resolve(now); err != nil {
		return nil, err
	}
	return a, nil
}

// InitTransit creates a transit monitoring record for a container with the
// given temperature band.
func (s *Store) InitTransit(container, voyage string, setRange domain.TempRange, now time.Time) (*domain.TransitRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.transit[container]; exists {
		return nil, fmt.Errorf("%w: transit record for %s already exists", domain.ErrInvalidState, container)
	}
	t, err := domain.NewTransitRecord(container, voyage, setRange, now)
	if err != nil {
		return nil, err
	}
	s.transit[container] = t
	return t, nil
}

// ReportTemperature records a reading and reports whether the container
// newly deviated from its set range.
func (s *Store) ReportTemperature(container string, temp float64, now time.Time) (*domain.TransitRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.transit[container]
	if !ok {
		return nil, false, domain.ErrTransitNotFound
	}
	deviated := t.Report(temp, now)
	return t, deviated, nil
}

// GetTransit returns the transit record for a container.
func (s *Store) GetTransit(container string) (*domain.TransitRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.transit[container]
	return t, ok
}

// SweepExpired releases every reservation that has passed its lock or
// deposit deadline without progressing. It returns the released ids so the
// service can log or notify. This is the failure-recovery entry point used
// by the background scheduler.
func (s *Store) SweepExpired(now time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var released []string
	for _, r := range s.reservations {
		if !r.IsExpired(now) {
			continue
		}
		if r.Status == domain.ReservationConfirmed {
			used := s.usedSlots[r.VoyageID] - r.ContainerCount
			if used < 0 {
				used = 0
			}
			s.usedSlots[r.VoyageID] = used
		}
		if err := r.Release(now); err == nil {
			released = append(released, r.ID)
		}
	}
	return released
}
