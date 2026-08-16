package scheduler

import (
	"testing"
	"time"

	"newenergy-port/internal/app"
	"newenergy-port/internal/config"
	"newenergy-port/internal/domain"
	"newenergy-port/internal/notify"
	"newenergy-port/internal/store"
)

func newEnv(t *testing.T) (*Scheduler, *app.Service, *app.FakeClock, *notify.RecordingNotifier) {
	t.Helper()
	cfg := config.Default()
	st := store.New(store.Params{
		LockWindow:            cfg.LockWindow,
		DepositWindow:         cfg.DepositWindow,
		MaxContainersPerOwner: cfg.MaxContainersPerOwner,
		DeclarationLeadTime:   cfg.DeclarationLeadTime,
	})
	n := notify.NewRecordingNotifier()
	clock := app.NewFakeClock(time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC))
	svc := app.NewService(st, n, clock, cfg)
	return New(svc, 10*time.Millisecond), svc, clock, n
}

func mustVoyage(t *testing.T, svc *app.Service, id string, slots int, etd time.Time) {
	t.Helper()
	if err := svc.RegisterVoyage(&domain.Voyage{
		ID:           id,
		ShipName:     "MV " + id,
		CarrierID:    "carrier-1",
		ETD:          etd,
		TotalSlots:   slots,
		PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination:  "ROT",
	}); err != nil {
		t.Fatalf("register voyage: %v", err)
	}
}

func TestSweepReleasesExpiredReservations(t *testing.T) {
	sched, svc, clock, n := newEnv(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour))

	r, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 2)
	svc.LockReservation(r.ID)
	// created reservation still inside lock window -> nothing released yet
	if got := sched.Step(); len(got) != 0 {
		t.Fatalf("step before deadline released=%v, want none", got)
	}
	// advance past deposit deadline (4h) without paying
	clock.Advance(5 * time.Hour)
	if got := sched.Step(); len(got) != 1 || got[0] != r.ID {
		t.Fatalf("step after deadline released=%v, want [%s]", got, r.ID)
	}
	rr, _ := svc.Store().GetReservation(r.ID)
	if rr.Status != domain.ReservationReleased {
		t.Fatalf("status=%s, want released", rr.Status)
	}
	// a release notification should have been dispatched
	found := false
	for _, e := range n.Events() {
		if e.Type == notify.EventReservationReleased {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected reservation-released notification")
	}
}

func TestSweepKeepsConfirmedReservations(t *testing.T) {
	sched, svc, clock, _ := newEnv(t)
	mustVoyage(t, svc, "v1", 10, clock.Now().Add(100*time.Hour))

	r, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 2)
	svc.LockReservation(r.ID)
	if _, err := svc.PayDeposit(r.ID); err != nil {
		t.Fatalf("pay deposit: %v", err)
	}
	// advance well past the deadlines; a confirmed reservation must survive
	clock.Advance(48 * time.Hour)
	if got := sched.Step(); len(got) != 0 {
		t.Fatalf("confirmed reservation should not be swept, got=%v", got)
	}
	rr, _ := svc.Store().GetReservation(r.ID)
	if rr.Status != domain.ReservationConfirmed {
		t.Fatalf("status=%s, want confirmed", rr.Status)
	}
}
