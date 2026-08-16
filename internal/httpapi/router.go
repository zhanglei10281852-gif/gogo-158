package httpapi

import (
	"net/http"
)

// NewRouter wires every route to its handler using the enhanced ServeMux
// method+pattern syntax. Path parameters ({id}, {container}) are read with
// r.PathValue, which keeps routing dependency-free.
func NewRouter(h *Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/voyages", h.RegisterVoyage)
	mux.HandleFunc("GET /api/voyages/{id}", h.GetVoyage)

	mux.HandleFunc("POST /api/reservations", h.PlaceOrder)
	mux.HandleFunc("GET /api/reservations/{id}", h.GetReservation)
	mux.HandleFunc("POST /api/reservations/{id}/lock", h.LockReservation)
	mux.HandleFunc("POST /api/reservations/{id}/deposit", h.PayDeposit)
	mux.HandleFunc("POST /api/reservations/{id}/reactivate", h.ReactivateReservation)

	mux.HandleFunc("POST /api/declarations", h.SubmitDeclaration)
	mux.HandleFunc("POST /api/declarations/{id}/approve", h.ApproveDeclaration)
	mux.HandleFunc("POST /api/declarations/{id}/reject", h.RejectDeclaration)

	mux.HandleFunc("POST /api/transit/init", h.InitTransit)
	mux.HandleFunc("POST /api/transit/report", h.ReportTemperature)

	mux.HandleFunc("POST /api/appointments/{container}/release", h.ReleaseAppointment)
	mux.HandleFunc("POST /api/appointments/{container}/resolve", h.ResolveAppointment)
	mux.HandleFunc("POST /api/voyages/{id}/delay", h.ShipDelay)
	mux.HandleFunc("POST /api/sweep", h.Sweep)

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	return mux
}
