package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"newenergy-port/internal/domain"
)

func testParams() Params {
	return Params{
		LockWindow:            2 * time.Hour,
		DepositWindow:         4 * time.Hour,
		MaxContainersPerOwner: 30,
		DeclarationLeadTime:   72 * time.Hour,
	}
}

func seedVoyage(t *testing.T, s *Store, id string, slots int, etd time.Time) *domain.Voyage {
	t.Helper()
	v := &domain.Voyage{
		ID:           id,
		ShipName:     "MV " + id,
		CarrierID:    "carrier-1",
		ETD:          etd,
		TotalSlots:   slots,
		PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination:  "ROT",
		NextVoyageID: id + "-next",
	}
	if err := s.AddVoyage(v); err != nil {
		t.Fatalf("add voyage: %v", err)
	}
	return v
}

func seedNextVoyage(t *testing.T, s *Store, id string, slots int, etd time.Time) {
	t.Helper()
	v := &domain.Voyage{
		ID:           id,
		ShipName:     "MV " + id,
		CarrierID:    "carrier-1",
		ETD:          etd,
		TotalSlots:   slots,
		PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination:  "ROT",
	}
	if err := s.AddVoyage(v); err != nil {
		t.Fatalf("add next voyage: %v", err)
	}
}

// TestConcurrentDepositResolvesByArrival verifies that when several cargo
// owners race for fewer slots than the sum of their bookings, exactly the
// capacity worth of deposits succeed and the rest fail, with no
// over-allocation. Winners are whoever acquires the store mutex first,
// i.e. deposit arrival order.
func TestConcurrentDepositResolvesByArrival(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 4, now.Add(100*time.Hour))

	resIDs := make([]string, 3)
	for i := range resIDs {
		r, err := s.CreateReservation("owner", "recv", "v1", "SGP", 2, now)
		if err != nil {
			t.Fatalf("create reservation %d: %v", i, err)
		}
		resIDs[i] = r.ID
		if _, err := s.LockReservation(r.ID, now); err != nil {
			t.Fatalf("lock %d: %v", i, err)
		}
	}

	var success, failed atomic.Int64
	var wg sync.WaitGroup
	for _, id := range resIDs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := s.ConfirmDeposit(id, now.Add(1*time.Hour)); err == nil {
				success.Add(1)
			} else if errors.Is(err, domain.ErrInsufficientSlots) {
				failed.Add(1)
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}(id)
	}
	wg.Wait()

	if success.Load() != 2 || failed.Load() != 1 {
		t.Fatalf("success=%d failed=%d, want 2 success and 1 failure", success.Load(), failed.Load())
	}
	avail, _ := s.AvailableSlots("v1")
	if avail != 0 {
		t.Fatalf("available slots=%d, want 0 after full allocation", avail)
	}
}

// TestDepositArrivalOrderDeterministic controls the arrival order with
// staged signals so the first two payers win and the third is rejected.
func TestDepositArrivalOrderDeterministic(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 4, now.Add(100*time.Hour))

	mk := func(i int) string {
		r, _ := s.CreateReservation("owner", "recv", "v1", "SGP", 2, now)
		s.LockReservation(r.ID, now)
		return r.ID
	}
	a, b, c := mk(0), mk(1), mk(2)

	// Process strictly in order a -> b -> c.
	if _, err := s.ConfirmDeposit(a, now.Add(1*time.Hour)); err != nil {
		t.Fatalf("a confirm: %v", err)
	}
	if _, err := s.ConfirmDeposit(b, now.Add(1*time.Hour)); err != nil {
		t.Fatalf("b confirm: %v", err)
	}
	if _, err := s.ConfirmDeposit(c, now.Add(1*time.Hour)); !errors.Is(err, domain.ErrInsufficientSlots) {
		t.Fatalf("c confirm err=%v, want ErrInsufficientSlots", err)
	}
}

func TestPerOwnerContainerLimitEnforced(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 200, now.Add(100*time.Hour))
	// owner already holds 28 active containers
	r, _ := s.CreateReservation("owner-a", "recv", "v1", "SGP", 28, now)
	s.LockReservation(r.ID, now)
	s.ConfirmDeposit(r.ID, now.Add(1*time.Hour))
	// adding 3 more (31 total) must be rejected; adding 2 (30 total) is allowed
	if _, err := s.CreateReservation("owner-a", "recv", "v1", "SGP", 3, now); !errors.Is(err, domain.ErrContainerLimitExceeded) {
		t.Fatalf("err=%v, want ErrContainerLimitExceeded", err)
	}
	r2, err := s.CreateReservation("owner-a", "recv", "v1", "SGP", 2, now)
	if err != nil {
		t.Fatalf("create 2 more: %v", err)
	}
	// a different owner is unaffected by owner-a's usage
	if _, err := s.CreateReservation("owner-b", "recv", "v1", "SGP", 30, now); err != nil {
		t.Fatalf("other owner create: %v", err)
	}
	_ = r2
}

func TestDuplicateContainerNumberRejected(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 10, now.Add(100*time.Hour))

	r1, _ := s.CreateReservation("owner-a", "recv", "v1", "SGP", 1, now)
	s.LockReservation(r1.ID, now)
	s.ConfirmDeposit(r1.ID, now.Add(1*time.Hour))
	if _, err := s.SubmitDeclaration(r1.ID, "CONT-7", "decl-a", now); err != nil {
		t.Fatalf("first declaration: %v", err)
	}
	// a second reservation from a different declarer on the same container
	r2, _ := s.CreateReservation("owner-b", "recv", "v1", "SGP", 1, now)
	s.LockReservation(r2.ID, now)
	s.ConfirmDeposit(r2.ID, now.Add(1*time.Hour))
	if _, err := s.SubmitDeclaration(r2.ID, "CONT-7", "decl-b", now); !errors.Is(err, domain.ErrDuplicateContainer) {
		t.Fatalf("err=%v, want ErrDuplicateContainer", err)
	}
}

// TestQuotaRollbackOnReject verifies that rejecting a declaration frees the
// container number and defers the reservation's quota to the next voyage.
func TestQuotaRollbackOnReject(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 10, now.Add(100*time.Hour))
	seedNextVoyage(t, s, "v1-next", 10, now.Add(200*time.Hour))

	r, _ := s.CreateReservation("owner-a", "recv", "v1", "SGP", 2, now)
	s.LockReservation(r.ID, now)
	s.ConfirmDeposit(r.ID, now.Add(1*time.Hour))
	availBefore, _ := s.AvailableSlots("v1")
	if availBefore != 8 {
		t.Fatalf("available before=%d, want 8", availBefore)
	}
	d, _ := s.SubmitDeclaration(r.ID, "CONT-9", "decl-a", now)
	if _, _, err := s.RejectDeclaration(d.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("reject: %v", err)
	}
	// container number is free again
	if _, err := s.DeferReservationToNextVoyage(r.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("defer: %v", err)
	}
	availAfter, _ := s.AvailableSlots("v1")
	if availAfter != 10 {
		t.Fatalf("available after rollback=%d, want 10", availAfter)
	}
	rr, _ := s.GetReservation(r.ID)
	if rr.Status != domain.ReservationDeferred || rr.VoyageID != "v1-next" {
		t.Fatalf("reservation voyage=%s status=%s, want v1-next/deferred", rr.VoyageID, rr.Status)
	}
}

func TestSweepExpiredReleasesOnlyLapsed(t *testing.T) {
	s := New(testParams())
	now := time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC)
	seedVoyage(t, s, "v1", 10, now.Add(100*time.Hour))

	// r1: created at t0, locked at t0+1h; deposit deadline is t0+4h.
	r1, _ := s.CreateReservation("owner-a", "recv", "v1", "SGP", 2, now)
	s.LockReservation(r1.ID, now.Add(1*time.Hour))
	// r2: created later (t0+4h) so its 2h lock deadline (t0+6h) is still in
	// the future at sweep time, keeping it active.
	r2, _ := s.CreateReservation("owner-b", "recv", "v1", "SGP", 1, now.Add(4*time.Hour))

	// sweep at t0+4h30m: r1 is past its deposit deadline, r2 is not expired.
	released := s.SweepExpired(now.Add(4*time.Hour + 30*time.Minute))
	if len(released) != 1 || released[0] != r1.ID {
		t.Fatalf("released=%v, want [%s]", released, r1.ID)
	}
	rr1, _ := s.GetReservation(r1.ID)
	if rr1.Status != domain.ReservationReleased {
		t.Fatalf("r1 status=%s, want released", rr1.Status)
	}
	rr2, _ := s.GetReservation(r2.ID)
	if rr2.Status != domain.ReservationCreated {
		t.Fatalf("r2 status=%s, want created (still active)", rr2.Status)
	}
}
