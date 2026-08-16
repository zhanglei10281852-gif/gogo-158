package domain

import (
	"errors"
	"testing"
	"time"
)

func baseTime() time.Time { return time.Date(2026, 8, 16, 8, 0, 0, 0, time.UTC) }

func TestReservationLifecycleCreatedToConfirmed(t *testing.T) {
	now := baseTime()
	r, err := NewReservation("r1", "owner-1", "recv-1", "v1", 5, "SHA", 0, now, 2*time.Hour, 4*time.Hour)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if r.Status != ReservationCreated {
		t.Fatalf("initial status = %s, want created", r.Status)
	}
	if err := r.Lock(now.Add(1 * time.Hour)); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if r.Status != ReservationLocked || r.LockedAt == nil {
		t.Fatalf("status=%s lockedAt=%v", r.Status, r.LockedAt)
	}
	if err := r.ConfirmDeposit(now.Add(2 * time.Hour)); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if r.Status != ReservationConfirmed || r.DepositPaidAt == nil {
		t.Fatalf("status=%s paid=%v", r.Status, r.DepositPaidAt)
	}
}

func TestReservationLockDeadlineExceeded(t *testing.T) {
	now := baseTime()
	r, _ := NewReservation("r1", "owner-1", "recv-1", "v1", 1, "SHA", 0, now, 2*time.Hour, 4*time.Hour)
	if err := r.Lock(now.Add(2*time.Hour + time.Minute)); !errors.Is(err, ErrLockDeadlineExceeded) {
		t.Fatalf("err=%v, want ErrLockDeadlineExceeded", err)
	}
	if r.Status != ReservationCreated {
		t.Fatalf("status should remain created, got %s", r.Status)
	}
}

func TestReservationDepositDeadlineExceeded(t *testing.T) {
	now := baseTime()
	r, _ := NewReservation("r1", "owner-1", "recv-1", "v1", 1, "SHA", 0, now, 2*time.Hour, 4*time.Hour)
	_ = r.Lock(now.Add(1 * time.Hour))
	if err := r.ConfirmDeposit(now.Add(4*time.Hour + time.Minute)); !errors.Is(err, ErrDepositDeadlineExceeded) {
		t.Fatalf("err=%v, want ErrDepositDeadlineExceeded", err)
	}
	if r.Status != ReservationLocked {
		t.Fatalf("status should remain locked, got %s", r.Status)
	}
}

func TestReservationInvalidTransitions(t *testing.T) {
	now := baseTime()
	r, _ := NewReservation("r1", "owner-1", "recv-1", "v1", 1, "SHA", 0, now, 2*time.Hour, 4*time.Hour)
	// cannot confirm before locking
	if err := r.ConfirmDeposit(now.Add(1 * time.Hour)); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("confirm from created: err=%v, want ErrInvalidState", err)
	}
	_ = r.Lock(now.Add(1 * time.Hour))
	_ = r.ConfirmDeposit(now.Add(2 * time.Hour))
	// cannot lock again
	if err := r.Lock(now.Add(2 * time.Hour)); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("lock from confirmed: err=%v, want ErrInvalidState", err)
	}
}

func TestReservationReleaseIdempotent(t *testing.T) {
	now := baseTime()
	r, _ := NewReservation("r1", "owner-1", "recv-1", "v1", 1, "SHA", 0, now, 2*time.Hour, 4*time.Hour)
	if err := r.Release(now); err != nil {
		t.Fatalf("first release: %v", err)
	}
	if r.Status != ReservationReleased {
		t.Fatalf("status=%s, want released", r.Status)
	}
	// releasing again must not error
	if err := r.Release(now); err != nil {
		t.Fatalf("second release: %v", err)
	}
}

func TestReservationDeferPreservesDestinationAndPriority(t *testing.T) {
	now := baseTime()
	r, _ := NewReservation("r1", "owner-1", "recv-1", "v1", 3, "ROT", 2, now, 2*time.Hour, 4*time.Hour)
	_ = r.Lock(now.Add(1 * time.Hour))
	_ = r.ConfirmDeposit(now.Add(2 * time.Hour))
	later := now.Add(7 * 24 * time.Hour)
	if err := r.DeferToNextVoyage("v2", later, 2*time.Hour, 4*time.Hour); err != nil {
		t.Fatalf("defer: %v", err)
	}
	if r.VoyageID != "v2" || r.Status != ReservationDeferred {
		t.Fatalf("after defer: voyage=%s status=%s", r.VoyageID, r.Status)
	}
	if r.DestinationPort != "ROT" || r.Priority != 2 {
		t.Fatalf("preserved fields changed: dest=%s priority=%d", r.DestinationPort, r.Priority)
	}
	if r.LockedAt != nil || r.DepositPaidAt != nil {
		t.Fatalf("defer should clear lock/deposit timestamps")
	}
	if err := r.Reactivate(); err != nil || r.Status != ReservationCreated {
		t.Fatalf("reactivate: err=%v status=%s", err, r.Status)
	}
}

func TestVoyagePortPriorityAndAvailableSlots(t *testing.T) {
	v := Voyage{
		ID:           "v1",
		TotalSlots:   10,
		PortSequence: []string{"SHA", "SGP", "ROT"},
	}
	if got := v.PortPriority("SGP"); got != 1 {
		t.Fatalf("priority SGP=%d, want 1", got)
	}
	if got := v.PortPriority("XXX"); got != 3 {
		t.Fatalf("priority unknown=%d, want 3", got)
	}
	if got := v.AvailableSlots(4); got != 6 {
		t.Fatalf("available=%d, want 6", got)
	}
	if got := v.AvailableSlots(12); got != 0 {
		t.Fatalf("available over capacity=%d, want 0", got)
	}
}
