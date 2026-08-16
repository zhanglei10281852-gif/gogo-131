package service

import (
	"context"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

// SchedulerConfig is the subset of configuration the scheduler needs.
type SchedulerConfig struct {
	CustomsDeadline  time.Duration
	PortChangeWindow time.Duration
	MonitorInterval  time.Duration
}

// SchedulerService runs the background sweeps that enforce Rule 4 (customs
// deadline auto-release) and Rule 5 (lashing regeneration within the port
// change window). Each sweep is also exposed as a direct method so tests can
// drive them deterministically.
type SchedulerService struct {
	store   *store.Store
	booking *BookingService
	cfg     SchedulerConfig
	clock   Clock
}

// NewSchedulerService constructs a SchedulerService.
func NewSchedulerService(s *store.Store, b *BookingService, cfg SchedulerConfig, clock Clock) *SchedulerService {
	if clock == nil {
		clock = SystemClock{}
	}
	if cfg.MonitorInterval <= 0 {
		cfg.MonitorInterval = 30 * time.Second
	}
	return &SchedulerService{store: s, booking: b, cfg: cfg, clock: clock}
}

// Run launches the background sweep loops until ctx is cancelled.
func (s *SchedulerService) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.MonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := s.clock.Now()
			s.SweepCustomsDeadlines(now)
			s.SweepLashingDeadlines(now)
		}
	}
}

// SweepCustomsDeadlines releases slots for bookings whose customs documents
// have not been returned within the deadline before departure (Rule 4) and
// promotes the waitlist. Returns the number of bookings released.
func (s *SchedulerService) SweepCustomsDeadlines(now time.Time) int {
	cutoff := s.cfg.CustomsDeadline
	var due []string
	s.store.View(func(d *store.StoreData) {
		for id, bk := range d.Bookings {
			if bk.DepartureAt.IsZero() {
				continue
			}
			if !bk.CustomsReturnedAt.IsZero() {
				continue
			}
			if bk.State != domain.StateBooked && bk.State != domain.StateTempPlanConfirmed {
				continue
			}
			if !now.Before(bk.DepartureAt.Add(-cutoff)) {
				due = append(due, id)
			}
		}
	})
	released := 0
	for _, id := range due {
		if _, err := s.booking.Release(context.Background(), id, "customs documents not returned within deadline; slots released"); err == nil {
			released++
		}
	}
	return released
}

// HandlePortChange records a port rerouting event and flags every locked
// booking for lashing-plan regeneration within the configured window
// (Rule 5). Returns the number of bookings flagged.
func (s *SchedulerService) HandlePortChange(_ context.Context, portID, reason string, at time.Time) int {
	if at.IsZero() {
		at = s.clock.Now()
	}
	due := at.Add(s.cfg.PortChangeWindow)
	flagged := 0
	s.store.Apply(func(d *store.StoreData) {
		d.PortEvents = append(d.PortEvents, domain.PortChangeEvent{
			PortID:     portID,
			Reason:     reason,
			OccurredAt: at,
		})
		for id, bk := range d.Bookings {
			if len(bk.Assignments) == 0 {
				continue
			}
			if domain.IsTerminal(bk.State) {
				continue
			}
			bk.LashingRegenDue = due
			bk.LashingRegenDone = false
			bk.LashingOverdue = false
			d.Bookings[id] = bk
			flagged++
		}
	})
	return flagged
}

// RegenerateLashing clears the lashing-regeneration obligation for a booking
// (called by the lashing crew within the 30-minute window).
func (s *SchedulerService) RegenerateLashing(_ context.Context, bookingID string, at time.Time) error {
	if at.IsZero() {
		at = s.clock.Now()
	}
	var err error
	s.store.Apply(func(d *store.StoreData) {
		bk, ok := d.Bookings[bookingID]
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		if len(bk.Assignments) == 0 {
			err = domain.ErrInvalidTransition
			return
		}
		bk.LashingRegenDone = true
		bk.LashingOverdue = false
		bk.UpdatedAt = at
		d.Bookings[bookingID] = bk
	})
	return err
}

// SweepLashingDeadlines raises an overdue alarm for any locked booking whose
// lashing regeneration window has elapsed without completion (Rule 5).
// Returns the number of newly-alarmed bookings.
func (s *SchedulerService) SweepLashingDeadlines(now time.Time) int {
	alarmed := 0
	s.store.Apply(func(d *store.StoreData) {
		for id, bk := range d.Bookings {
			if bk.LashingRegenDue.IsZero() || bk.LashingRegenDone || bk.LashingOverdue {
				continue
			}
			if !now.After(bk.LashingRegenDue) {
				continue
			}
			bk.LashingOverdue = true
			d.Bookings[id] = bk
			d.Alarms = append(d.Alarms, domain.Alarm{
				Kind:      domain.AlarmLashingOverdue,
				BookingID: id,
				Message:   "lashing plan not regenerated within the port-change window",
				RaisedAt:  now,
			})
			alarmed++
		}
	})
	return alarmed
}
