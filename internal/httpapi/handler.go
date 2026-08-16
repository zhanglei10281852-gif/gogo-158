// Package httpapi exposes the application service over JSON/HTTP. It is
// intentionally thin: it decodes requests, calls the application layer and
// maps domain errors to appropriate HTTP status codes. All business
// invariants live behind the service boundary.
package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"newenergy-port/internal/app"
	"newenergy-port/internal/domain"
)

// Handler holds the dependencies needed to serve HTTP requests.
type Handler struct {
	svc *app.Service
}

// NewHandler returns a handler bound to the given service.
func NewHandler(svc *app.Service) *Handler {
	return &Handler{svc: svc}
}

// --- DTOs ---

type voyageRequest struct {
	ID           string   `json:"id"`
	ShipName     string   `json:"ship_name"`
	CarrierID    string   `json:"carrier_id"`
	ETD          string   `json:"etd"` // RFC3339
	TotalSlots   int      `json:"total_slots"`
	PortSequence []string `json:"port_sequence"`
	Destination  string   `json:"destination"`
	NextVoyageID string   `json:"next_voyage_id"`
}

type voyageResponse struct {
	voyageRequest
	AvailableSlots int `json:"available_slots"`
}

type reservationRequest struct {
	CargoOwnerID   string `json:"cargo_owner_id"`
	ReceiverID     string `json:"receiver_id"`
	VoyageID       string `json:"voyage_id"`
	Destination    string `json:"destination"`
	ContainerCount int    `json:"container_count"`
}

type reservationResponse struct {
	ID              string     `json:"id"`
	CargoOwnerID    string     `json:"cargo_owner_id"`
	VoyageID        string     `json:"voyage_id"`
	ContainerCount  int        `json:"container_count"`
	DestinationPort string     `json:"destination_port"`
	Priority        int        `json:"priority"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	LockDeadline    time.Time  `json:"lock_deadline"`
	DepositDeadline time.Time  `json:"deposit_deadline"`
	LockedAt        *time.Time `json:"locked_at,omitempty"`
	DepositPaidAt   *time.Time `json:"deposit_paid_at,omitempty"`
}

type declarationRequest struct {
	ReservationID string `json:"reservation_id"`
	Container     string `json:"container_number"`
	DeclarerID    string `json:"declarer_id"`
}

type declarationResponse struct {
	ID              string    `json:"id"`
	ContainerNumber string    `json:"container_number"`
	DeclarerID      string    `json:"declarer_id"`
	VoyageID        string    `json:"voyage_id"`
	ReservationID   string    `json:"reservation_id"`
	Status          string    `json:"status"`
	SubmittedAt     time.Time `json:"submitted_at"`
	LoadingDeadline time.Time `json:"loading_deadline"`
}

type transitInitRequest struct {
	ContainerNumber string  `json:"container_number"`
	VoyageID        string  `json:"voyage_id"`
	MinTemp         float64 `json:"min_temp"`
	MaxTemp         float64 `json:"max_temp"`
}

type transitReportRequest struct {
	ContainerNumber string  `json:"container_number"`
	Temperature     float64 `json:"temperature"`
}

type appointmentResponse struct {
	ContainerNumber string     `json:"container_number"`
	VoyageID        string     `json:"voyage_id"`
	ReceiverID      string     `json:"receiver_id"`
	Status          string     `json:"status"`
	Priority        int        `json:"priority"`
	FrozenAt        *time.Time `json:"frozen_at,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

type sweepResponse struct {
	Released []string `json:"released"`
}

type shipDelayResponse struct {
	VoyageID string   `json:"voyage_id"`
	Deferred []string `json:"deferred"`
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, domain.ErrVoyageNotFound), errors.Is(err, domain.ErrReservationNotFound),
		errors.Is(err, domain.ErrDeclarationNotFound), errors.Is(err, domain.ErrAppointmentNotFound),
		errors.Is(err, domain.ErrTransitNotFound):
		status = http.StatusNotFound
	case errors.Is(err, domain.ErrDuplicateContainer):
		status = http.StatusConflict
	case errors.Is(err, domain.ErrInsufficientSlots), errors.Is(err, domain.ErrContainerLimitExceeded):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, domain.ErrLockDeadlineExceeded), errors.Is(err, domain.ErrDepositDeadlineExceeded),
		errors.Is(err, domain.ErrDeclarationTooLate), errors.Is(err, domain.ErrInvalidState),
		errors.Is(err, domain.ErrAppointmentFrozen):
		status = http.StatusUnprocessableEntity
	}
	writeJSON(w, status, errorBody{Error: err.Error()})
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func toReservationResponse(r *domain.Reservation) reservationResponse {
	return reservationResponse{
		ID:              r.ID,
		CargoOwnerID:    r.CargoOwnerID,
		VoyageID:        r.VoyageID,
		ContainerCount:  r.ContainerCount,
		DestinationPort: r.DestinationPort,
		Priority:        r.Priority,
		Status:          string(r.Status),
		CreatedAt:       r.CreatedAt,
		LockDeadline:    r.LockDeadline,
		DepositDeadline: r.DepositDeadline,
		LockedAt:        r.LockedAt,
		DepositPaidAt:   r.DepositPaidAt,
	}
}

func toDeclarationResponse(d *domain.Declaration) declarationResponse {
	return declarationResponse{
		ID:              d.ID,
		ContainerNumber: d.ContainerNumber,
		DeclarerID:      d.DeclarerID,
		VoyageID:        d.VoyageID,
		ReservationID:   d.ReservationID,
		Status:          string(d.Status),
		SubmittedAt:     d.SubmittedAt,
		LoadingDeadline: d.LoadingDeadline,
	}
}

func toAppointmentResponse(a *domain.PortAppointment) appointmentResponse {
	return appointmentResponse{
		ContainerNumber: a.ContainerNumber,
		VoyageID:        a.VoyageID,
		ReceiverID:      a.ReceiverID,
		Status:          string(a.Status),
		Priority:        a.Priority,
		FrozenAt:        a.FrozenAt,
	}
}

// --- handlers ---

func (h *Handler) RegisterVoyage(w http.ResponseWriter, r *http.Request) {
	var req voyageRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	etd, err := time.Parse(time.RFC3339, req.ETD)
	if err != nil {
		writeError(w, errors.New("invalid etd, use RFC3339"))
		return
	}
	v := &domain.Voyage{
		ID:           req.ID,
		ShipName:     req.ShipName,
		CarrierID:    req.CarrierID,
		ETD:          etd,
		TotalSlots:   req.TotalSlots,
		PortSequence: req.PortSequence,
		Destination:  req.Destination,
		NextVoyageID: req.NextVoyageID,
	}
	if err := h.svc.RegisterVoyage(v); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

func (h *Handler) GetVoyage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, ok := h.svc.Store().GetVoyage(id)
	if !ok {
		writeError(w, domain.ErrVoyageNotFound)
		return
	}
	avail, _ := h.svc.Store().AvailableSlots(id)
	writeJSON(w, http.StatusOK, voyageResponse{
		voyageRequest: voyageRequest{
			ID:           v.ID,
			ShipName:     v.ShipName,
			CarrierID:    v.CarrierID,
			ETD:          v.ETD.Format(time.RFC3339),
			TotalSlots:   v.TotalSlots,
			PortSequence: v.PortSequence,
			Destination:  v.Destination,
			NextVoyageID: v.NextVoyageID,
		},
		AvailableSlots: avail,
	})
}

func (h *Handler) PlaceOrder(w http.ResponseWriter, r *http.Request) {
	var req reservationRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := h.svc.PlaceOrder(req.CargoOwnerID, req.ReceiverID, req.VoyageID, req.Destination, req.ContainerCount)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toReservationResponse(res))
}

func (h *Handler) GetReservation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, ok := h.svc.Store().GetReservation(id)
	if !ok {
		writeError(w, domain.ErrReservationNotFound)
		return
	}
	writeJSON(w, http.StatusOK, toReservationResponse(res))
}

func (h *Handler) LockReservation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := h.svc.LockReservation(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toReservationResponse(res))
}

func (h *Handler) PayDeposit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := h.svc.PayDeposit(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toReservationResponse(res))
}

func (h *Handler) ReactivateReservation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := h.svc.Store().ReactivateReservation(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toReservationResponse(res))
}

func (h *Handler) SubmitDeclaration(w http.ResponseWriter, r *http.Request) {
	var req declarationRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	d, err := h.svc.SubmitDeclaration(req.ReservationID, req.Container, req.DeclarerID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDeclarationResponse(d))
}

func (h *Handler) ApproveDeclaration(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, appt, err := h.svc.ApproveDeclaration(id)
	if err != nil {
		writeError(w, err)
		return
	}
	resp := struct {
		Declaration declarationResponse  `json:"declaration"`
		Appointment *appointmentResponse `json:"appointment,omitempty"`
	}{
		Declaration: toDeclarationResponse(d),
	}
	if appt != nil {
		resp.Appointment = ptr(toAppointmentResponse(appt))
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) RejectDeclaration(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, _, err := h.svc.RejectDeclaration(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toDeclarationResponse(d))
}

func (h *Handler) InitTransit(w http.ResponseWriter, r *http.Request) {
	var req transitInitRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	t, err := h.svc.InitTransit(req.ContainerNumber, req.VoyageID, domain.TempRange{Min: req.MinTemp, Max: req.MaxTemp})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"container_number": t.ContainerNumber,
		"status":           string(t.Status),
		"set_range":        t.SetRange,
	})
}

func (h *Handler) ReportTemperature(w http.ResponseWriter, r *http.Request) {
	var req transitReportRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	t, deviated, err := h.svc.ReportTemperature(req.ContainerNumber, req.Temperature)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"container_number": t.ContainerNumber,
		"status":           string(t.Status),
		"last_temp":        t.LastTemp,
		"deviated":         deviated,
	})
}

func (h *Handler) ReleaseAppointment(w http.ResponseWriter, r *http.Request) {
	container := r.PathValue("container")
	appt, err := h.svc.ReleaseAppointment(container)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toAppointmentResponse(appt))
}

func (h *Handler) ResolveAppointment(w http.ResponseWriter, r *http.Request) {
	container := r.PathValue("container")
	appt, err := h.svc.ResolveAppointment(container)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toAppointmentResponse(appt))
}

func (h *Handler) ShipDelay(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deferred, err := h.svc.HandleShipDelay(id)
	if err != nil {
		writeError(w, err)
		return
	}
	ids := make([]string, 0, len(deferred))
	for _, d := range deferred {
		ids = append(ids, d.ID)
	}
	writeJSON(w, http.StatusOK, shipDelayResponse{VoyageID: id, Deferred: ids})
}

func (h *Handler) Sweep(w http.ResponseWriter, r *http.Request) {
	released := h.svc.Sweep()
	writeJSON(w, http.StatusOK, sweepResponse{Released: released})
}

func ptr[T any](v T) *T { return &v }
