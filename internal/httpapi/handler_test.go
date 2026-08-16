package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"newenergy-port/internal/app"
	"newenergy-port/internal/config"
	"newenergy-port/internal/domain"
	"newenergy-port/internal/notify"
	"newenergy-port/internal/store"
)

func newEnv(t *testing.T) (http.Handler, *app.Service, *app.FakeClock) {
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
	return NewRouter(NewHandler(svc)), svc, clock
}

func mustRegisterVoyage(t *testing.T, h http.Handler, id string, slots int, etd time.Time) {
	t.Helper()
	body := voyageRequest{
		ID:           id,
		ShipName:     "MV " + id,
		CarrierID:    "carrier-1",
		ETD:          etd.Format(time.RFC3339),
		TotalSlots:   slots,
		PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination:  "ROT",
		NextVoyageID: "",
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/voyages", bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register voyage: %d %s", rec.Code, rec.Body.String())
	}
}

func doPost(t *testing.T, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPReservationFullFlow(t *testing.T) {
	h, svc, clock := newEnv(t)
	mustRegisterVoyage(t, h, "v1", 10, clock.Now().Add(100*time.Hour))

	rec := doPost(t, h, "/api/reservations", reservationRequest{
		CargoOwnerID: "owner-1", ReceiverID: "recv-1", VoyageID: "v1", Destination: "SGP", ContainerCount: 2,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("place order: %d %s", rec.Code, rec.Body.String())
	}
	var res reservationResponse
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Status != "created" {
		t.Fatalf("status=%s, want created", res.Status)
	}

	// lock
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/reservations/"+res.ID+"/lock", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("lock: %d %s", rec.Code, rec.Body.String())
	}

	// deposit
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/reservations/"+res.ID+"/deposit", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("deposit: %d %s", rec.Code, rec.Body.String())
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Status != "confirmed" {
		t.Fatalf("status=%s, want confirmed", res.Status)
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 8 {
		t.Fatalf("available=%d, want 8", avail)
	}
}

func TestHTTPDeclarationRejectConflictAndRollback(t *testing.T) {
	h, svc, clock := newEnv(t)
	mustRegisterVoyage(t, h, "v1", 10, clock.Now().Add(100*time.Hour))

	// two orders, both confirmed
	r1, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 1)
	r2, _ := svc.PlaceOrder("owner-2", "recv-2", "v1", "SGP", 1)
	svc.LockReservation(r1.ID)
	svc.LockReservation(r2.ID)
	svc.PayDeposit(r1.ID)
	svc.PayDeposit(r2.ID)

	// first declaration succeeds
	rec := doPost(t, h, "/api/declarations", declarationRequest{
		ReservationID: r1.ID, Container: "CONT-X", DeclarerID: "decl-1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("first declaration: %d %s", rec.Code, rec.Body.String())
	}
	// duplicate container number -> 409 conflict and quota rollback
	rec = doPost(t, h, "/api/declarations", declarationRequest{
		ReservationID: r2.ID, Container: "CONT-X", DeclarerID: "decl-2",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate declaration: %d, want 409", rec.Code)
	}
	rr2, _ := svc.Store().GetReservation(r2.ID)
	if rr2.Status != domain.ReservationReleased {
		t.Fatalf("r2 status=%s, want released after rollback", rr2.Status)
	}
}

func TestHTTPTemperatureDeviationFreezesAppointment(t *testing.T) {
	h, svc, clock := newEnv(t)
	mustRegisterVoyage(t, h, "v1", 10, clock.Now().Add(100*time.Hour))

	r, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 1)
	svc.LockReservation(r.ID)
	svc.PayDeposit(r.ID)
	d, _ := svc.SubmitDeclaration(r.ID, "CONT-T", "decl-1")
	svc.ApproveDeclaration(d.ID)
	// init transit
	rec := doPost(t, h, "/api/transit/init", transitInitRequest{
		ContainerNumber: "CONT-T", VoyageID: "v1", MinTemp: -20, MaxTemp: -10,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("init transit: %d %s", rec.Code, rec.Body.String())
	}
	// deviating report
	rec = doPost(t, h, "/api/transit/report", transitReportRequest{
		ContainerNumber: "CONT-T", Temperature: 5,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Deviated bool `json:"deviated"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.Deviated {
		t.Fatalf("expected deviated=true")
	}
	appt, _ := svc.Store().GetAppointment("CONT-T")
	if appt.Status != domain.AppointmentFrozen {
		t.Fatalf("appointment status=%s, want frozen", appt.Status)
	}
}

func TestHTTPShipDelayDefersReservations(t *testing.T) {
	h, svc, clock := newEnv(t)
	// register v1 with a next voyage v2
	rec := httptest.NewRecorder()
	b, _ := json.Marshal(voyageRequest{
		ID: "v1", ShipName: "MV v1", CarrierID: "carrier-1",
		ETD:        clock.Now().Add(100 * time.Hour).Format(time.RFC3339),
		TotalSlots: 10, PortSequence: []string{"SHA", "SGP", "ROT"},
		Destination: "ROT", NextVoyageID: "v2",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/voyages", bytes.NewReader(b))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register v1: %d %s", rec.Code, rec.Body.String())
	}
	mustRegisterVoyage(t, h, "v2", 10, clock.Now().Add(200*time.Hour))

	r1, _ := svc.PlaceOrder("owner-1", "recv-1", "v1", "SGP", 3)
	svc.LockReservation(r1.ID)
	svc.PayDeposit(r1.ID)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/voyages/v1/delay", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ship delay: %d %s", rec.Code, rec.Body.String())
	}
	var resp shipDelayResponse
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Deferred) != 1 {
		t.Fatalf("deferred=%v, want 1", resp.Deferred)
	}
	avail, _ := svc.Store().AvailableSlots("v1")
	if avail != 10 {
		t.Fatalf("v1 available=%d, want 10 after delay", avail)
	}
}

func TestHTTPHealth(t *testing.T) {
	h, _, _ := newEnv(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health: %d", rec.Code)
	}
}
