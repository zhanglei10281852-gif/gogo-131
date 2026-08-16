package service

import (
	"context"
	"testing"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

func TestRecordReadingFreeze(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	bk, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
	})
	mon := NewMonitorService(st, MonitorConfig{DefaultTolerance: 2, SafetyTempThreshold: 2, CurveInterval: time.Hour}, clk)

	if err := mon.RecordReading(context.Background(), bk.ID, "c1", 9.0, clk.Now()); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, _ := svc.GetBooking(context.Background(), bk.ID)
	if got.State != domain.StateFrozen || !got.Frozen {
		t.Fatalf("expected frozen, got %+v", got)
	}
	var excursion int
	st.View(func(d *store.StoreData) {
		for _, a := range d.Alarms {
			if a.Kind == domain.AlarmTempExcursion {
				excursion++
			}
		}
	})
	if excursion == 0 {
		t.Fatal("expected a temperature-excursion alarm")
	}

	// A second, in-range reading must not unfreeze or re-freeze.
	_ = mon.RecordReading(context.Background(), bk.ID, "c1", 5.0, clk.Now())
	got2, _ := svc.GetBooking(context.Background(), bk.ID)
	if got2.State != domain.StateFrozen {
		t.Fatalf("still frozen expected, got %s", got2.State)
	}
	if _, err := svc.Unfreeze(context.Background(), bk.ID); err != nil {
		t.Fatalf("unfreeze: %v", err)
	}
}

func TestProbeOfflineSubstituteCurve(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	bk, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
	})
	mon := NewMonitorService(st, MonitorConfig{DefaultTolerance: 2, SafetyTempThreshold: 2, CurveInterval: time.Hour}, clk)
	_ = mon.RecordReading(context.Background(), bk.ID, "c1", 5.0, clk.Now())

	if err := mon.ReportProbeOffline(context.Background(), bk.ID, "c1", clk.Now()); err != nil {
		t.Fatalf("probe offline: %v", err)
	}
	probe, err := mon.GetProbe(context.Background(), "c1")
	if err != nil {
		t.Fatalf("get probe: %v", err)
	}
	if probe.Online || len(probe.SubstituteCurve) == 0 {
		t.Fatalf("probe should be offline with a substitute curve: %+v", probe)
	}
	if probe.LastValidReading.ValueC != 5.0 {
		t.Fatalf("last valid reading wrong: %+v", probe.LastValidReading)
	}
	got, _ := svc.GetBooking(context.Background(), bk.ID)
	if !got.ProbeOffline || got.ProbeCalibrated {
		t.Fatalf("booking should reflect uncalibrated probe: %+v", got)
	}
	var probeAlarms int
	st.View(func(d *store.StoreData) {
		for _, a := range d.Alarms {
			if a.Kind == domain.AlarmProbeOffline {
				probeAlarms++
			}
		}
	})
	if probeAlarms == 0 {
		t.Fatal("expected a probe-offline alarm")
	}
}

func TestGenerateSubstituteCurve(t *testing.T) {
	from := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(3 * time.Hour)
	// Reading above the safety band is clamped to the upper edge.
	curve := GenerateSubstituteCurve(5, 2, 9, from, to, time.Hour)
	if len(curve) != 4 {
		t.Fatalf("expected 4 points, got %d", len(curve))
	}
	if curve[0].ValueC != 7 {
		t.Fatalf("first point should be clamped to 7, got %v", curve[0].ValueC)
	}
	if curve[len(curve)-1].ValueC != 5 {
		t.Fatalf("last point should converge to target 5, got %v", curve[len(curve)-1].ValueC)
	}
	for _, p := range curve {
		if p.Valid {
			t.Fatal("substitute points must be marked invalid")
		}
		if p.ValueC < 3 || p.ValueC > 7 {
			t.Fatalf("point %v outside safety band", p.ValueC)
		}
	}
}

func TestCalibrateProbe(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	bk, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
	})
	mon := NewMonitorService(st, MonitorConfig{DefaultTolerance: 2, SafetyTempThreshold: 2, CurveInterval: time.Hour}, clk)
	_ = mon.ReportProbeOffline(context.Background(), bk.ID, "c1", clk.Now())
	if err := mon.CalibrateProbe(context.Background(), bk.ID, "c1", clk.Now()); err != nil {
		t.Fatalf("calibrate: %v", err)
	}
	probe, _ := mon.GetProbe(context.Background(), "c1")
	if !probe.Calibrated || !probe.Online {
		t.Fatalf("probe should be calibrated & online: %+v", probe)
	}
	got, _ := svc.GetBooking(context.Background(), bk.ID)
	if !got.ProbeCalibrated {
		t.Fatal("booking should be marked calibrated")
	}
}
