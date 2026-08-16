package domain

import (
	"errors"
	"testing"
	"time"
)

func TestDeclarationSubmitWithinLeadTime(t *testing.T) {
	now := baseTime()
	etd := now.Add(72 * time.Hour)
	d, err := NewDeclaration("d1", "CONT-1", "decl-1", "v1", "owner-1", "r1", now, etd, 72*time.Hour)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if d.Status != DeclarationSubmitted {
		t.Fatalf("status=%s, want submitted", d.Status)
	}
	if !d.LoadingDeadline.Equal(now) {
		t.Fatalf("loading deadline=%v, want %v", d.LoadingDeadline, now)
	}
}

func TestDeclarationSubmitTooLate(t *testing.T) {
	now := baseTime()
	etd := now.Add(72 * time.Hour)
	// one minute inside the lead-time window -> must be rejected
	_, err := NewDeclaration("d1", "CONT-1", "decl-1", "v1", "owner-1", "r1", now.Add(time.Minute), etd, 72*time.Hour)
	if !errors.Is(err, ErrDeclarationTooLate) {
		t.Fatalf("err=%v, want ErrDeclarationTooLate", err)
	}
}

func TestDeclarationApproveRejectTransitions(t *testing.T) {
	now := baseTime()
	etd := now.Add(72 * time.Hour)
	d, _ := NewDeclaration("d1", "CONT-1", "decl-1", "v1", "owner-1", "r1", now, etd, 72*time.Hour)
	if err := d.Approve(now.Add(time.Hour)); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if d.Status != DeclarationApproved || d.ApprovedAt == nil {
		t.Fatalf("status=%s approved=%v", d.Status, d.ApprovedAt)
	}
	// cannot reject an already approved declaration
	if err := d.Reject(now.Add(2 * time.Hour)); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reject from approved: err=%v, want ErrInvalidState", err)
	}
}

func TestDeclarationRejectFromSubmitted(t *testing.T) {
	now := baseTime()
	etd := now.Add(72 * time.Hour)
	d, _ := NewDeclaration("d1", "CONT-1", "decl-1", "v1", "owner-1", "r1", now, etd, 72*time.Hour)
	if err := d.Reject(now.Add(time.Hour)); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if d.Status != DeclarationRejected || d.RejectedAt == nil {
		t.Fatalf("status=%s rejected=%v", d.Status, d.RejectedAt)
	}
}

func TestTransitReportDeviationDetection(t *testing.T) {
	now := baseTime()
	tr, _ := NewTransitRecord("CONT-1", "v1", TempRange{Min: -20, Max: -10}, now)
	if dev := tr.Report(-15, now.Add(time.Hour)); dev {
		t.Fatalf("first normal reading should not report deviation")
	}
	if dev := tr.Report(5, now.Add(2*time.Hour)); !dev {
		t.Fatalf("out-of-range reading should report fresh deviation")
	}
	if tr.Status != TransitDeviated || tr.DeviatedAt == nil {
		t.Fatalf("status=%s deviated=%v", tr.Status, tr.DeviatedAt)
	}
	// a second deviated reading must not re-report
	if dev := tr.Report(8, now.Add(3*time.Hour)); dev {
		t.Fatalf("repeated deviation should not re-report")
	}
}

func TestPortAppointmentFreezeRelease(t *testing.T) {
	now := baseTime()
	a := NewPortAppointment("CONT-1", "v1", "recv-1", 1, now)
	if err := a.Freeze(now.Add(time.Hour)); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if a.Status != AppointmentFrozen {
		t.Fatalf("status=%s, want frozen", a.Status)
	}
	// freezing again is idempotent
	if err := a.Freeze(now.Add(2 * time.Hour)); err != nil {
		t.Fatalf("idempotent freeze: %v", err)
	}
	// a frozen appointment cannot be released directly
	if err := a.Release(now.Add(3 * time.Hour)); !errors.Is(err, ErrAppointmentFrozen) {
		t.Fatalf("release frozen: err=%v, want ErrAppointmentFrozen", err)
	}
	// after resolving the deviation it can be released
	if err := a.Resolve(now.Add(3 * time.Hour)); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := a.Release(now.Add(4 * time.Hour)); err != nil {
		t.Fatalf("release: %v", err)
	}
	if a.Status != AppointmentReleased {
		t.Fatalf("status=%s, want released", a.Status)
	}
}
