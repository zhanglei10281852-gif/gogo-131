// Package transport exposes the reefer scheduler over HTTP using only the
// standard library router (Go 1.22+ pattern routing).
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/service"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

// API wires the HTTP endpoints to the application services.
type API struct {
	booking   *service.BookingService
	monitor   *service.MonitorService
	scheduler *service.SchedulerService
	store     *store.Store
}

// NewAPI constructs an API.
func NewAPI(b *service.BookingService, m *service.MonitorService, s *service.SchedulerService, st *store.Store) *API {
	return &API{booking: b, monitor: m, scheduler: s, store: st}
}

// Routes returns the configured mux.
func (a *API) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)

	mux.HandleFunc("POST /api/slots", a.seedSlots)
	mux.HandleFunc("GET /api/slots", a.listSlots)

	mux.HandleFunc("POST /api/bookings", a.createBooking)
	mux.HandleFunc("GET /api/bookings/{id}", a.getBooking)
	mux.HandleFunc("POST /api/bookings/{id}/temp-plan", a.confirmTempPlan)
	mux.HandleFunc("POST /api/bookings/{id}/customs", a.returnCustoms)
	mux.HandleFunc("POST /api/bookings/{id}/lash", a.lash)
	mux.HandleFunc("POST /api/bookings/{id}/deliver", a.deliver)
	mux.HandleFunc("POST /api/bookings/{id}/unfreeze", a.unfreeze)
	mux.HandleFunc("POST /api/bookings/{id}/release", a.release)
	mux.HandleFunc("POST /api/bookings/{id}/readings", a.recordReading)
	mux.HandleFunc("POST /api/bookings/{id}/probe-offline", a.probeOffline)
	mux.HandleFunc("POST /api/bookings/{id}/calibrate", a.calibrate)
	mux.HandleFunc("POST /api/bookings/{id}/lashing", a.regenerateLashing)

	mux.HandleFunc("POST /api/ports/{id}/change", a.portChange)
	mux.HandleFunc("GET /api/alarms", a.listAlarms)
	mux.HandleFunc("GET /api/waitlist", a.listWaitlist)
	return mux
}

func (a *API) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type seedSlotsRequest struct {
	CabinID  string  `json:"cabin_id"`
	Count    int     `json:"count"`
	Capacity float64 `json:"capacity"`
}

func (a *API) seedSlots(w http.ResponseWriter, r *http.Request) {
	var req seedSlotsRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	slots, err := a.booking.SeedSlots(r.Context(), req.CabinID, req.Count, req.Capacity)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"slots": slots, "count": len(slots)})
}

func (a *API) listSlots(w http.ResponseWriter, _ *http.Request) {
	var slots []domain.Slot
	a.store.View(func(d *store.StoreData) {
		slots = make([]domain.Slot, 0, len(d.Slots))
		for _, s := range d.Slots {
			slots = append(slots, s)
		}
	})
	writeJSON(w, http.StatusOK, map[string]any{"slots": slots})
}

type createBookingRequest struct {
	CustomerID     string         `json:"customer_id"`
	Cargos         []domain.Cargo `json:"cargos"`
	DepartureAt    time.Time      `json:"departure_at"`
	IdempotencyKey string         `json:"idempotency_key"`
	LockAt         time.Time      `json:"lock_at"`
}

func (a *API) createBooking(w http.ResponseWriter, r *http.Request) {
	var req createBookingRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	bk, err := a.booking.Allocate(r.Context(), service.AllocateRequest{
		CustomerID:     req.CustomerID,
		Cargos:         req.Cargos,
		DepartureAt:    req.DepartureAt,
		IdempotencyKey: req.IdempotencyKey,
		LockAt:         req.LockAt,
	})
	if err != nil {
		if errors.Is(err, domain.ErrConflict) && bk != nil {
			writeJSON(w, http.StatusAccepted, bk)
			return
		}
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusCreated, bk)
}

func (a *API) getBooking(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.GetBooking(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, bk)
}

func (a *API) confirmTempPlan(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.ConfirmTempPlan(r.Context(), r.PathValue("id"))
	respondWorkflow(w, bk, err)
}

func (a *API) returnCustoms(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.ReturnCustoms(r.Context(), r.PathValue("id"))
	respondWorkflow(w, bk, err)
}

func (a *API) lash(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.Lash(r.Context(), r.PathValue("id"))
	respondWorkflow(w, bk, err)
}

func (a *API) deliver(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.Deliver(r.Context(), r.PathValue("id"))
	respondWorkflow(w, bk, err)
}

func (a *API) unfreeze(w http.ResponseWriter, r *http.Request) {
	bk, err := a.booking.Unfreeze(r.Context(), r.PathValue("id"))
	respondWorkflow(w, bk, err)
}

type releaseRequest struct {
	Reason string `json:"reason"`
}

func (a *API) release(w http.ResponseWriter, r *http.Request) {
	var req releaseRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	bk, err := a.booking.Release(r.Context(), r.PathValue("id"), req.Reason)
	respondWorkflow(w, bk, err)
}

type readingRequest struct {
	CargoID string    `json:"cargo_id"`
	ValueC  float64   `json:"value_c"`
	At      time.Time `json:"at"`
}

func (a *API) recordReading(w http.ResponseWriter, r *http.Request) {
	var req readingRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := a.monitor.RecordReading(r.Context(), r.PathValue("id"), req.CargoID, req.ValueC, req.At); err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

type probeRequest struct {
	CargoID string    `json:"cargo_id"`
	At      time.Time `json:"at"`
}

func (a *API) probeOffline(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := a.monitor.ReportProbeOffline(r.Context(), r.PathValue("id"), req.CargoID, req.At); err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "substitute_curve_engaged"})
}

func (a *API) calibrate(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := a.monitor.CalibrateProbe(r.Context(), r.PathValue("id"), req.CargoID, req.At); err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "calibrated"})
}

func (a *API) regenerateLashing(w http.ResponseWriter, r *http.Request) {
	if err := a.scheduler.RegenerateLashing(r.Context(), r.PathValue("id"), time.Time{}); err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "lashing_regenerated"})
}

type portChangeRequest struct {
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

func (a *API) portChange(w http.ResponseWriter, r *http.Request) {
	var req portChangeRequest
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	count := a.scheduler.HandlePortChange(r.Context(), r.PathValue("id"), req.Reason, req.At)
	writeJSON(w, http.StatusAccepted, map[string]int{"flagged": count})
}

func (a *API) listAlarms(w http.ResponseWriter, _ *http.Request) {
	var alarms []domain.Alarm
	a.store.View(func(d *store.StoreData) {
		alarms = append([]domain.Alarm(nil), d.Alarms...)
	})
	if alarms == nil {
		alarms = []domain.Alarm{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alarms": alarms})
}

func (a *API) listWaitlist(w http.ResponseWriter, _ *http.Request) {
	var entries []domain.WaitlistEntry
	a.store.View(func(d *store.StoreData) {
		entries = service.OrderWaitlist(d.Waitlist)
	})
	if entries == nil {
		entries = []domain.WaitlistEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"waitlist": entries})
}

func respondWorkflow(w http.ResponseWriter, bk *domain.BookingOrder, err error) {
	if err != nil {
		writeError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, bk)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, domain.ErrBookingNotFound), errors.Is(err, domain.ErrSlotNotFound):
		return http.StatusNotFound
	case errors.Is(err, domain.ErrInvalidTransition), errors.Is(err, domain.ErrProbeOffline):
		return http.StatusConflict
	case errors.Is(err, domain.ErrCabinExclusivity), errors.Is(err, domain.ErrAdjacencyViolation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadRequest
	}
}

// Server wraps the http.Server with graceful shutdown.
type Server struct {
	httpSrv *http.Server
}

// NewServer builds a Server bound to addr.
func NewServer(addr string, handler http.Handler) *Server {
	return &Server{
		httpSrv: &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}
}

// Start blocks until the server stops.
func (s *Server) Start() error { return s.httpSrv.ListenAndServe() }

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error { return s.httpSrv.Shutdown(ctx) }
