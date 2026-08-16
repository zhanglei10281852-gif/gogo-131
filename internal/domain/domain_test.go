package domain

import (
	"testing"
	"time"
)

func TestCargoTempRange(t *testing.T) {
	c := Cargo{TargetTempC: 5, ToleranceC: 2}
	low, high := c.TempRange(2)
	if low != 3 || high != 7 {
		t.Fatalf("expected [3,7], got [%v,%v]", low, high)
	}
	// Default tolerance kicks in when cargo omits it.
	c2 := Cargo{TargetTempC: 5}
	if got := c2.EffectiveTolerance(2); got != 2 {
		t.Fatalf("expected default tolerance 2, got %v", got)
	}
}

func TestCargoDeviationExceeds(t *testing.T) {
	c := Cargo{TargetTempC: 5, ToleranceC: 2}
	cases := []struct {
		reading float64
		want    bool
	}{
		{5.0, false}, {6.9, false}, {7.0, false}, {7.01, true},
		{3.0, false}, {2.99, true}, {2.0, true},
	}
	for _, tc := range cases {
		if got := c.DeviationExceeds(tc.reading, 2); got != tc.want {
			t.Errorf("reading %v: got %v want %v", tc.reading, got, tc.want)
		}
	}
}

func TestCargoConflictsWith(t *testing.T) {
	if !CargoTypePowerBattery.ConflictsWith(CargoTypePVModule) {
		t.Error("battery should conflict with PV")
	}
	if !CargoTypePVModule.ConflictsWith(CargoTypePowerBattery) {
		t.Error("PV should conflict with battery")
	}
	if CargoTypeEnergyStorage.ConflictsWith(CargoTypePowerBattery) ||
		CargoTypeEnergyStorage.ConflictsWith(CargoTypePVModule) {
		t.Error("energy storage should be compatible with both")
	}
}

func TestSlotAdjacency(t *testing.T) {
	a := Slot{CabinID: "C1", Seq: 1}
	b := Slot{CabinID: "C1", Seq: 2}
	c := Slot{CabinID: "C1", Seq: 3}
	d := Slot{CabinID: "C2", Seq: 2}
	if !a.IsAdjacent(b) {
		t.Error("seq 1 and 2 in same cabin should be adjacent")
	}
	if a.IsAdjacent(c) {
		t.Error("seq 1 and 3 should not be adjacent")
	}
	if a.IsAdjacent(d) {
		t.Error("different cabins should not be adjacent")
	}
}

func TestContiguous(t *testing.T) {
	if !Contiguous([]Slot{{CabinID: "C1", Seq: 1}, {CabinID: "C1", Seq: 2}, {CabinID: "C1", Seq: 3}}, 3) {
		t.Error("1,2,3 should be contiguous")
	}
	// Unsorted input should still pass.
	if !Contiguous([]Slot{{CabinID: "C1", Seq: 3}, {CabinID: "C1", Seq: 1}, {CabinID: "C1", Seq: 2}}, 3) {
		t.Error("unsorted contiguous run should pass")
	}
	if Contiguous([]Slot{{CabinID: "C1", Seq: 1}, {CabinID: "C1", Seq: 3}}, 2) {
		t.Error("gap should not be contiguous")
	}
	if Contiguous([]Slot{{CabinID: "C1", Seq: 1}, {CabinID: "C2", Seq: 2}}, 2) {
		t.Error("mixed cabins should not be contiguous")
	}
}

func TestWorkflowAdvance(t *testing.T) {
	at := time.Now()
	bk := BookingOrder{State: StatePending}
	steps := []struct {
		next   WorkflowState
		marker func(*BookingOrder)
	}{
		{StateBooked, func(b *BookingOrder) { b.LockedAt = at }},
		{StateTempPlanConfirmed, func(b *BookingOrder) { b.TempPlanConfirmedAt = at }},
		{StateCustomsReturned, func(b *BookingOrder) { b.CustomsReturnedAt = at }},
		{StateLashed, func(b *BookingOrder) { b.LashedAt = at }},
		{StateDelivered, func(b *BookingOrder) { b.DeliveredAt = at }},
	}
	for _, s := range steps {
		if err := bk.Advance(at, s.marker); err != nil {
			t.Fatalf("advance to %s: %v", s.next, err)
		}
		if bk.State != s.next {
			t.Fatalf("expected %s, got %s", s.next, bk.State)
		}
	}
	if !IsTerminal(bk.State) {
		t.Fatal("delivered should be terminal")
	}
	// Cannot advance past terminal.
	if err := bk.Advance(at, nil); err == nil {
		t.Fatal("expected error advancing from terminal")
	}
}

func TestWorkflowInvalidTransition(t *testing.T) {
	bk := BookingOrder{State: StateDelivered}
	if err := bk.Advance(time.Now(), nil); err == nil {
		t.Fatal("advance from delivered should fail")
	}
	bk2 := BookingOrder{State: StatePending}
	// Freeze is only allowed on active states.
	if err := bk2.Freeze("x", time.Now()); err == nil {
		t.Fatal("freeze from pending should fail")
	}
}

func TestWorkflowFreezeUnfreeze(t *testing.T) {
	at := time.Now()
	bk := BookingOrder{State: StateBooked}
	if err := bk.Freeze("excursion", at); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	if bk.State != StateFrozen || !bk.Frozen || bk.PrevState != StateBooked {
		t.Fatalf("freeze state wrong: %+v", bk)
	}
	// A frozen booking cannot advance.
	if err := bk.Advance(at, nil); err == nil {
		t.Fatal("frozen booking should not advance")
	}
	if err := bk.Unfreeze(at); err != nil {
		t.Fatalf("unfreeze: %v", err)
	}
	if bk.State != StateBooked || bk.Frozen {
		t.Fatalf("unfreeze did not restore: %+v", bk)
	}
}

func TestWorkflowRelease(t *testing.T) {
	bk := BookingOrder{State: StateBooked}
	if err := bk.Release(time.Now()); err != nil {
		t.Fatalf("release from booked: %v", err)
	}
	if bk.State != StateReleased {
		t.Fatalf("expected released, got %s", bk.State)
	}
	// Customs-returned bookings are past the releasable window.
	bk2 := BookingOrder{State: StateCustomsReturned}
	if err := bk2.Release(time.Now()); err == nil {
		t.Fatal("release from customs_returned should fail")
	}
}

func TestBookingAccessors(t *testing.T) {
	bk := BookingOrder{
		Cargos:      []Cargo{{ID: "c1"}, {ID: "c2"}},
		Assignments: []SlotAssignment{{CargoID: "c1", SlotID: "s1"}, {CargoID: "c2", SlotID: "s2"}},
	}
	if c, ok := bk.CargoByID("c2"); !ok || c.ID != "c2" {
		t.Fatal("CargoByID failed")
	}
	if _, ok := bk.CargoByID("nope"); ok {
		t.Fatal("unknown cargo should not be found")
	}
	ids := bk.SlotIDs()
	if len(ids) != 2 || ids[0] != "s1" || ids[1] != "s2" {
		t.Fatalf("SlotIDs wrong: %v", ids)
	}
	if a, ok := bk.AssignmentForSlot("s2"); !ok || a.CargoID != "c2" {
		t.Fatal("AssignmentForSlot failed")
	}
}
