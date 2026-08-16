package app

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"newenergy-port/internal/config"
	"newenergy-port/internal/domain"
	"newenergy-port/internal/notify"
	"newenergy-port/internal/store"
)

func newTestService(t *testing.T) (*Service, *notify.RecordingNotifier, *FakeClock) {
	t.Helper()
	cfg := config.Default()
	st := store.New(store.Params{
		LockWindow:            cfg.LockWindow,
		DepositWindow:         cfg.DepositWindow,
		MaxContainersPerOwner: cfg.MaxContainersPerOwner,
		DeclarationLeadTime:   cfg.DeclarationLeadTime,
	})
	n := notify.NewRecordingNotifier()
	clock := NewFakeClock(time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC))
	return NewService(st, n, clock, cfg), n, clock
}

func mustVoyage(t *testing.T, svc *Service, id string, slots int, etd time.Time, next string) {
	t.Helper()
	v := &domain.Voyage{
		ID:           id,
		ShipName:     "MV " + id,
		CarrierID:    "carrier-1",
		ETD:          etd,
		TotalSlots:   slots,
		PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination:  "ROT",
		NextVoyageID: next,
	}
	if err := svc.RegisterVoyage(v); err != nil {
		t.Fatalf("register voyage: %v", err)
	}
}

func confirm(t *testing.T, svc *Service, resID string) {
	t.Helper()
	r, err := svc.PayDeposit(resID)
	if err != nil {
		t.Fatalf("pay deposit %s: %v", resID, err)
	}
	if r.Status != domain.ReservationConfirmed {
		t.Fatalf("status=%s, want confirmed", r.Status)
	}
}

// TestTemperatureDeviationFreezesAppointmentAndNotifies exercises the full
// transit chain: approving a declaration books a port slot, a deviating
// temperature reading freezes it and notifies both carrier and receiver.
func TestTemperatureDeviationFreezesAppointmentAndNotifies(t *testing.T) {
	svc, n, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour), "")

	r, err := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 1)
	if err != nil {
		t.Fatalf("place order: %v", err)
	}
	if _, err := svc.LockReservation(r.ID); err != nil {
		t.Fatalf("lock: %v", err)
	}
	confirm(t, svc, r.ID)
	d, err := svc.SubmitDeclaration(r.ID, "CONT-1", "decl-1")
	if err != nil {
		t.Fatalf("submit declaration: %v", err)
	}
	if _, appt, err := svc.ApproveDeclaration(d.ID); err != nil || appt == nil {
		t.Fatalf("approve: err=%v appt=%v", err, appt)
	}
	if _, err := svc.InitTransit("CONT-1", "v1", domain.TempRange{Min: -20, Max: -10}); err != nil {
		t.Fatalf("init transit: %v", err)
	}

	// normal reading first
	if _, dev, err := svc.ReportTemperature("CONT-1", -15); err != nil || dev {
		t.Fatalf("normal report: err=%v dev=%v", err, dev)
	}
	// deviating reading
	_, deviated, err := svc.ReportTemperature("CONT-1", 5)
	if err != nil || !deviated {
		t.Fatalf("deviating report: err=%v dev=%v", err, deviated)
	}
	appt, _ := svc.Store().GetAppointment("CONT-1")
	if appt.Status != domain.AppointmentFrozen {
		t.Fatalf("appointment status=%s, want frozen", appt.Status)
	}
	events := n.Events()
	if len(events) != 1 || events[0].Type != notify.EventTemperatureDeviation {
		t.Fatalf("events=%v, want one deviation event", events)
	}
	if !contains(events[0].Recipients, "carrier-1") || !contains(events[0].Recipients, "recv-1") {
		t.Fatalf("recipients=%v, want carrier-1 and recv-1", events[0].Recipients)
	}
	// a frozen appointment cannot be released directly (must resolve deviation first)
	if _, err := svc.ReleaseAppointment("CONT-1"); !errors.Is(err, domain.ErrAppointmentFrozen) {
		t.Fatalf("err=%v, want ErrAppointmentFrozen", err)
	}
	// after resolving the deviation the slot can be released on arrival
	if _, err := svc.ResolveAppointment("CONT-1"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if appt, _ := svc.Store().GetAppointment("CONT-1"); appt.Status != domain.AppointmentBooked {
		t.Fatalf("status=%s, want booked after resolve", appt.Status)
	}
	if _, err := svc.ReleaseAppointment("CONT-1"); err != nil {
		t.Fatalf("release after resolve: %v", err)
	}
}

// TestRejectDeclarationDefersToNextVoyage verifies that a customs rejection
// rolls back quota and defers the reservation to the next voyage while
// preserving the destination port and priority.
func TestRejectDeclarationDefersToNextVoyage(t *testing.T) {
	svc, n, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour), "v2")
	mustVoyage(t, svc, "v2", 10, clock.Now().Add(200*time.Hour), "")

	r, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "ROT", 2)
	svc.LockReservation(r.ID)
	confirm(t, svc, r.ID)
	priorityBefore := r.Priority
	d, _ := svc.SubmitDeclaration(r.ID, "CONT-2", "decl-1")
	if _, _, err := svc.RejectDeclaration(d.ID); err != nil {
		t.Fatalf("reject: %v", err)
	}
	rr, _ := svc.Store().GetReservation(r.ID)
	if rr.Status != domain.ReservationDeferred || rr.VoyageID != "v2" {
		t.Fatalf("reservation voyage=%s status=%s, want v2/deferred", rr.VoyageID, rr.Status)
	}
	if rr.Priority != priorityBefore || rr.DestinationPort != "ROT" {
		t.Fatalf("priority/dest changed: %d/%s", rr.Priority, rr.DestinationPort)
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 10 {
		t.Fatalf("v1 available=%d, want 10 (quota rolled back)", avail)
	}
	if len(n.Events()) == 0 || n.Events()[0].Type != notify.EventDeclarationRejected {
		t.Fatalf("expected declaration-rejected notification")
	}
}

// TestShipDelayDefersConfirmedReservations verifies that a ship delay
// releases quota and defers every confirmed reservation to the next voyage.
func TestShipDelayDefersConfirmedReservations(t *testing.T) {
	svc, n, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 20, clock.Now().Add(100*time.Hour), "v2")
	mustVoyage(t, svc, "v2", 20, clock.Now().Add(200*time.Hour), "")

	r1, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 5)
	r2, _ := svc.PlaceOrder("owner-2", "recv-2", "v1", "ROT", 3)
	svc.LockReservation(r1.ID)
	svc.LockReservation(r2.ID)
	confirm(t, svc, r1.ID)
	confirm(t, svc, r2.ID)

	deferred, err := svc.HandleShipDelay("v1")
	if err != nil {
		t.Fatalf("ship delay: %v", err)
	}
	if len(deferred) != 2 {
		t.Fatalf("deferred=%d, want 2", len(deferred))
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 20 {
		t.Fatalf("v1 available=%d, want 20 after delay", avail)
	}
	for _, d := range deferred {
		if d.Status != domain.ReservationDeferred || d.VoyageID != "v2" {
			t.Fatalf("deferred reservation voyage=%s status=%s", d.VoyageID, d.Status)
		}
	}
	found := false
	for _, e := range n.Events() {
		if e.Type == notify.EventShipDelayed {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected ship-delayed notification")
	}
}

// TestDuplicateDeclarationRollsBackQuota verifies that a duplicate container
// declaration is rejected and the offending reservation's quota is returned
// to the public pool.
func TestDuplicateDeclarationRollsBackQuota(t *testing.T) {
	svc, _, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour), "")

	r1, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 1)
	r2, _ := svc.PlaceOrder("owner-2", "recv-2", "v1", "SGP", 1)
	svc.LockReservation(r1.ID)
	svc.LockReservation(r2.ID)
	confirm(t, svc, r1.ID)
	confirm(t, svc, r2.ID)

	if _, err := svc.SubmitDeclaration(r1.ID, "CONT-DUP", "decl-1"); err != nil {
		t.Fatalf("first declaration: %v", err)
	}
	_, err := svc.SubmitDeclaration(r2.ID, "CONT-DUP", "decl-2")
	if !errors.Is(err, domain.ErrDuplicateContainer) {
		t.Fatalf("err=%v, want ErrDuplicateContainer", err)
	}
	// r2's quota should have been rolled back
	rr2, _ := svc.Store().GetReservation(r2.ID)
	if rr2.Status != domain.ReservationReleased {
		t.Fatalf("r2 status=%s, want released after rollback", rr2.Status)
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 9 {
		t.Fatalf("available=%d, want 9 (r1 still holds 1)", avail)
	}
}

// TestConcurrentPayDepositNoOverAllocation runs the service-level deposit
// race to ensure the public API never over-allocates slots.
func TestConcurrentPayDepositNoOverAllocation(t *testing.T) {
	svc, _, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 5, clock.Now().Add(100*time.Hour), "")

	ids := make([]string, 4)
	for i := range ids {
		r, _ := svc.PlaceOrder("owner", "recv", "v1", "SGP", 2)
		svc.LockReservation(r.ID)
		ids[i] = r.ID
	}

	var ok, fail atomic.Int64
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := svc.PayDeposit(id); err == nil {
				ok.Add(1)
			} else if errors.Is(err, domain.ErrInsufficientSlots) {
				fail.Add(1)
			}
		}(id)
	}
	wg.Wait()

	// 5 slots, each wants 2 -> at most 2 succeed (4 slots), 2 fail.
	if ok.Load() != 2 || fail.Load() != 2 {
		t.Fatalf("ok=%d fail=%d, want 2/2", ok.Load(), fail.Load())
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 1 {
		t.Fatalf("available=%d, want 1", avail)
	}
}

// TestDeadlineSweepReleasesLapsedBooking drives the failure-recovery path
// through the service sweeper.
func TestDeadlineSweepReleasesLapsedBooking(t *testing.T) {
	svc, _, clock := newTestService(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour), "")

	r, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 2)
	svc.LockReservation(r.ID)
	// advance past the deposit deadline without paying
	clock.Advance(5 * time.Hour)
	released := svc.Sweep()
	if len(released) != 1 || released[0] != r.ID {
		t.Fatalf("released=%v, want [%s]", released, r.ID)
	}
	rr, _ := svc.Store().GetReservation(r.ID)
	if rr.Status != domain.ReservationReleased {
		t.Fatalf("status=%s, want released", rr.Status)
	}
}

func contains(slice []string, v string) bool {
	for _, s := range slice {
		if s == v {
			return true
		}
	}
	return false
}
