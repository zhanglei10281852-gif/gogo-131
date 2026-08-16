package service

import (
	"context"
	"testing"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

func TestSweepCustomsDeadlines(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 1)
	depart := clk.Now().Add(30 * time.Minute)
	winner, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)},
		LockAt: clk.Now(), DepartureAt: depart,
	})
	loser, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("c2", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now().Add(time.Second),
	})
	if !loser.Waitlisted {
		t.Fatal("loser should be waitlisted before sweep")
	}

	sched := NewSchedulerService(st, svc, SchedulerConfig{CustomsDeadline: time.Hour, PortChangeWindow: 30 * time.Minute}, clk)
	released := sched.SweepCustomsDeadlines(clk.Now())
	if released != 1 {
		t.Fatalf("expected 1 released, got %d", released)
	}
	gotWinner, _ := svc.GetBooking(context.Background(), winner.ID)
	if gotWinner.State != domain.StateReleased {
		t.Fatalf("winner should be released, got %s", gotWinner.State)
	}
	gotLoser, _ := svc.GetBooking(context.Background(), loser.ID)
	if gotLoser.State != domain.StateBooked {
		t.Fatalf("waitlisted booking should be promoted, got %s", gotLoser.State)
	}
}

func TestPortChangeLashingRegen(t *testing.T) {
	t.Run("regeneration clears obligation", func(t *testing.T) {
		svc, st, clk := newBookingService()
		seedCabin(st, "C1", 4)
		bk, _ := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
		})
		sched := NewSchedulerService(st, svc, SchedulerConfig{PortChangeWindow: time.Minute}, clk)
		if flagged := sched.HandlePortChange(context.Background(), "PORT-X", "storm reroute", clk.Now()); flagged != 1 {
			t.Fatalf("expected 1 flagged, got %d", flagged)
		}
		got, _ := svc.GetBooking(context.Background(), bk.ID)
		if got.LashingRegenDue.IsZero() || got.LashingRegenDone {
			t.Fatalf("booking should be flagged for regen: %+v", got)
		}
		if err := sched.RegenerateLashing(context.Background(), bk.ID, clk.Now()); err != nil {
			t.Fatalf("regen: %v", err)
		}
		clk.Advance(2 * time.Minute)
		if alarmed := sched.SweepLashingDeadlines(clk.Now()); alarmed != 0 {
			t.Fatalf("expected no overdue alarm after regen, got %d", alarmed)
		}
	})

	t.Run("missed window raises overdue alarm", func(t *testing.T) {
		svc, st, clk := newBookingService()
		seedCabin(st, "C1", 4)
		bk, _ := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
		})
		sched := NewSchedulerService(st, svc, SchedulerConfig{PortChangeWindow: time.Minute}, clk)
		sched.HandlePortChange(context.Background(), "PORT-Y", "berth change", clk.Now())
		clk.Advance(2 * time.Minute)
		alarmed := sched.SweepLashingDeadlines(clk.Now())
		if alarmed != 1 {
			t.Fatalf("expected 1 overdue alarm, got %d", alarmed)
		}
		got, _ := svc.GetBooking(context.Background(), bk.ID)
		if !got.LashingOverdue {
			t.Fatal("booking should be marked lashing overdue")
		}
		var overdue int
		st.View(func(d *store.StoreData) {
			for _, a := range d.Alarms {
				if a.Kind == domain.AlarmLashingOverdue {
					overdue++
				}
			}
		})
		if overdue == 0 {
			t.Fatal("expected a lashing-overdue alarm")
		}
		// A second sweep must not duplicate the alarm.
		sched.SweepLashingDeadlines(clk.Now())
		var overdue2 int
		st.View(func(d *store.StoreData) {
			for _, a := range d.Alarms {
				if a.Kind == domain.AlarmLashingOverdue {
					overdue2++
				}
			}
		})
		if overdue2 != 1 {
			t.Fatalf("alarm should not be duplicated, got %d", overdue2)
		}
	})
}
