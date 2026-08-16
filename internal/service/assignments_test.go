package service

import (
	"context"
	"testing"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

// TestAllocationAssignsOneSlotPerCargo checks that locking a booking produces exactly one
// assignment per cargo line and nothing else. The assignment list is the only record of which
// cold box a cargo sits in: releasing, displacing, freezing and the port-change sweep all walk
// it, so a list padded with blank rows silently points those operations at a slot that does not
// exist while every count that operators read stays plausible.
func TestAllocationAssignsOneSlotPerCargo(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)

	single, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a",
		Cargos:     []domain.Cargo{cargo("c1", domain.CargoTypeEnergyStorage, 5)},
		LockAt:     clk.Now(),
	})
	if err != nil {
		t.Fatalf("allocate one cargo: %v", err)
	}
	if len(single.Assignments) != 1 {
		t.Fatalf("one cargo produced %d assignments: %+v", len(single.Assignments), single.Assignments)
	}
	if single.Assignments[0].CargoID != "c1" || single.Assignments[0].SlotID != "C1-S1" {
		t.Fatalf("assignment is %+v, want c1 -> C1-S1", single.Assignments[0])
	}

	pair, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b",
		Cargos: []domain.Cargo{
			cargo("d1", domain.CargoTypeEnergyStorage, 5),
			cargo("d2", domain.CargoTypeEnergyStorage, 5),
		},
		LockAt: clk.Now(),
	})
	if err != nil {
		t.Fatalf("allocate two cargos: %v", err)
	}
	if len(pair.Assignments) != 2 {
		t.Fatalf("two cargos produced %d assignments: %+v", len(pair.Assignments), pair.Assignments)
	}
	want := []domain.SlotAssignment{{CargoID: "d1", SlotID: "C1-S2"}, {CargoID: "d2", SlotID: "C1-S3"}}
	for i := range want {
		if pair.Assignments[i] != want[i] {
			t.Fatalf("assignment %d is %+v, want %+v", i, pair.Assignments[i], want[i])
		}
	}

	// Every assignment names a cargo the booking carries and a slot the store knows, and no
	// two assignments name the same slot.
	seen := make(map[string]bool)
	for _, a := range pair.Assignments {
		if a.CargoID == "" || a.SlotID == "" {
			t.Fatalf("blank assignment %+v in %+v", a, pair.Assignments)
		}
		if _, ok := pair.CargoByID(a.CargoID); !ok {
			t.Fatalf("assignment names cargo %q which the booking does not carry", a.CargoID)
		}
		var slot domain.Slot
		st.View(func(d *store.StoreData) { slot = d.Slots[a.SlotID] })
		if slot.ID != a.SlotID {
			t.Fatalf("assignment names slot %q which the store does not have", a.SlotID)
		}
		if slot.LockedBy != pair.ID {
			t.Fatalf("slot %s is locked by %q, want %s", a.SlotID, slot.LockedBy, pair.ID)
		}
		if seen[a.SlotID] {
			t.Fatalf("slot %s assigned twice", a.SlotID)
		}
		seen[a.SlotID] = true
	}

	// SlotIDs and AssignmentForSlot read the same list, so they agree with it.
	ids := pair.SlotIDs()
	if len(ids) != 2 || ids[0] != "C1-S2" || ids[1] != "C1-S3" {
		t.Fatalf("SlotIDs()=%v want [C1-S2 C1-S3]", ids)
	}
	if a, ok := pair.AssignmentForSlot("C1-S3"); !ok || a.CargoID != "d2" {
		t.Fatalf("AssignmentForSlot(C1-S3)=%+v ok=%v", a, ok)
	}

	// A booking promoted off the waitlist is assigned the same way.
	svc2, st2, clk2 := newBookingService()
	seedCabin(st2, "C1", 1)
	base := clk2.Now()
	winner, err := svc2.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-c", Cargos: []domain.Cargo{cargo("w1", domain.CargoTypePowerBattery, 5)}, LockAt: base,
	})
	if err != nil {
		t.Fatalf("winner allocate: %v", err)
	}
	loser, _ := svc2.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-d", Cargos: []domain.Cargo{cargo("w2", domain.CargoTypePowerBattery, 5)},
		LockAt: base.Add(time.Second),
	})
	if loser == nil || !loser.Waitlisted {
		t.Fatalf("second booking should be waitlisted: %+v", loser)
	}
	if _, err := svc2.Release(context.Background(), winner.ID, "make room"); err != nil {
		t.Fatalf("release: %v", err)
	}
	promoted, _ := svc2.GetBooking(context.Background(), loser.ID)
	if len(promoted.Assignments) != 1 {
		t.Fatalf("promoted booking has %d assignments: %+v", len(promoted.Assignments), promoted.Assignments)
	}
	if promoted.Assignments[0].CargoID != "w2" || promoted.Assignments[0].SlotID != "C1-S1" {
		t.Fatalf("promoted assignment is %+v, want w2 -> C1-S1", promoted.Assignments[0])
	}
}
