package service

import (
	"context"
	"errors"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

// MonitorConfig is the subset of configuration the monitor needs.
type MonitorConfig struct {
	DefaultTolerance    float64
	SafetyTempThreshold float64
	CurveInterval       time.Duration
}

// MonitorService records temperature readings, enforces the ±2°C freeze rule
// (Rule 1), and synthesises a substitute monitoring curve when a probe goes
// offline mid-voyage.
type MonitorService struct {
	store *store.Store
	cfg   MonitorConfig
	clock Clock
}

// NewMonitorService constructs a MonitorService.
func NewMonitorService(s *store.Store, cfg MonitorConfig, clock Clock) *MonitorService {
	if clock == nil {
		clock = SystemClock{}
	}
	if cfg.CurveInterval <= 0 {
		cfg.CurveInterval = time.Hour
	}
	return &MonitorService{store: s, cfg: cfg, clock: clock}
}

// RecordReading ingests a probe sample. When the reading breaches the cargo's
// tolerated band the booking is frozen and a temperature-excursion alarm is
// raised for the temperature-control engineer (Rule 1).
func (m *MonitorService) RecordReading(_ context.Context, bookingID, cargoID string, valueC float64, at time.Time) error {
	if at.IsZero() {
		at = m.clock.Now()
	}
	reading := domain.TempReading{CargoID: cargoID, ValueC: valueC, At: at, Valid: true}
	var err error
	m.store.Apply(func(d *store.StoreData) {
		bk, cargo, ok := lookupCargo(d, bookingID, cargoID)
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		d.Readings[cargoID] = append(d.Readings[cargoID], reading)

		probe := d.Probes[cargoID]
		probe.CargoID = cargoID
		probe.Online = true
		probe.LastValidReading = reading
		d.Probes[cargoID] = probe

		if cargo.DeviationExceeds(valueC, m.cfg.DefaultTolerance) {
			if domain.CanFreeze(bk.State) && !bk.Frozen {
				reason := "temperature excursion beyond tolerated band"
				_ = bk.Freeze(reason, at)
				d.Alarms = append(d.Alarms, domain.Alarm{
					Kind:      domain.AlarmTempExcursion,
					BookingID: bookingID,
					SlotID:    firstSlot(bk),
					Message:   reason,
					RaisedAt:  at,
				})
			}
		}
		d.Bookings[bookingID] = bk
	})
	return err
}

// ReportProbeOffline marks a cargo's probe as lost and generates a substitute
// monitoring curve from the last valid reading clamped to the safety band.
// The cargo must be calibrated before arrival or it is held for inspection at
// delivery.
func (m *MonitorService) ReportProbeOffline(_ context.Context, bookingID, cargoID string, at time.Time) error {
	if at.IsZero() {
		at = m.clock.Now()
	}
	var err error
	m.store.Apply(func(d *store.StoreData) {
		bk, cargo, ok := lookupCargo(d, bookingID, cargoID)
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		probe := d.Probes[cargoID]
		probe.CargoID = cargoID
		probe.Online = false
		probe.OfflineSince = at
		probe.Calibrated = false
		if probe.LastValidReading.CargoID == "" {
			probe.LastValidReading = domain.TempReading{
				CargoID: cargoID, ValueC: cargo.TargetTempC, At: at, Valid: true,
			}
		}
		horizonEnd := bk.DepartureAt
		if !horizonEnd.After(at) {
			horizonEnd = at.Add(24 * time.Hour)
		}
		probe.SubstituteCurve = GenerateSubstituteCurve(
			cargo.TargetTempC, m.cfg.SafetyTempThreshold,
			probe.LastValidReading.ValueC, at, horizonEnd, m.cfg.CurveInterval,
		)
		d.Probes[cargoID] = probe

		bk.ProbeOffline = true
		bk.ProbeCalibrated = false
		d.Bookings[bookingID] = bk
		d.Alarms = append(d.Alarms, domain.Alarm{
			Kind:      domain.AlarmProbeOffline,
			BookingID: bookingID,
			Message:   "temperature probe offline; substitute monitoring curve engaged",
			RaisedAt:  at,
		})
	})
	return err
}

// CalibrateProbe marks a probe as manually calibrated, clearing the
// pending-inspection obligation at delivery.
func (m *MonitorService) CalibrateProbe(_ context.Context, bookingID, cargoID string, at time.Time) error {
	if at.IsZero() {
		at = m.clock.Now()
	}
	var err error
	m.store.Apply(func(d *store.StoreData) {
		bk, _, ok := lookupCargo(d, bookingID, cargoID)
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		probe := d.Probes[cargoID]
		probe.Online = true
		probe.Calibrated = true
		d.Probes[cargoID] = probe
		bk.ProbeCalibrated = true
		d.Bookings[bookingID] = bk
	})
	return err
}

// GetProbe returns the probe state for a cargo.
func (m *MonitorService) GetProbe(_ context.Context, cargoID string) (domain.ProbeState, error) {
	var out domain.ProbeState
	found := false
	m.store.View(func(d *store.StoreData) {
		if p, ok := d.Probes[cargoID]; ok {
			out = p
			found = true
		}
	})
	if !found {
		return domain.ProbeState{}, errors.New("probe not found")
	}
	return out, nil
}

// GenerateSubstituteCurve synthesises a monitoring record from the last valid
// reading toward the target temperature, clamped to the safety band. Points
// are marked invalid because they are not measured.
func GenerateSubstituteCurve(target, safetyThreshold, lastReading float64, from, to time.Time, interval time.Duration) []domain.TempReading {
	if interval <= 0 {
		interval = time.Hour
	}
	low := target - safetyThreshold
	high := target + safetyThreshold
	start := clamp(lastReading, low, high)

	var points []domain.TempReading
	for t := from; !t.After(to); t = t.Add(interval) {
		frac := 0.0
		span := to.Sub(from)
		if span > 0 {
			frac = float64(t.Sub(from)) / float64(span)
		}
		val := start + (target-start)*frac
		val = clamp(val, low, high)
		points = append(points, domain.TempReading{
			ValueC: val,
			At:     t,
			Valid:  false,
		})
	}
	if len(points) == 0 {
		points = append(points, domain.TempReading{ValueC: start, At: from, Valid: false})
	}
	return points
}

func clamp(v, low, high float64) float64 {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

func lookupCargo(d *store.StoreData, bookingID, cargoID string) (domain.BookingOrder, domain.Cargo, bool) {
	bk, ok := d.Bookings[bookingID]
	if !ok {
		return domain.BookingOrder{}, domain.Cargo{}, false
	}
	cargo, ok := bk.CargoByID(cargoID)
	if !ok {
		return domain.BookingOrder{}, domain.Cargo{}, false
	}
	return bk, cargo, true
}

func firstSlot(bk domain.BookingOrder) string {
	if len(bk.Assignments) == 0 {
		return ""
	}
	return bk.Assignments[0].SlotID
}
