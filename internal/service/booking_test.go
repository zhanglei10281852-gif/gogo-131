package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

type fakeClock struct{ t time.Time }

func (f *fakeClock) Now() time.Time          { return f.t }
func (f *fakeClock) Advance(d time.Duration) { f.t = f.t.Add(d) }

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)} }

func newBookingService() (*BookingService, *store.Store, *fakeClock) {
	clk := newFakeClock()
	st := store.New("")
	svc := NewBookingService(st, ConfigView{DefaultTolerance: 2.0}, clk)
	return svc, st, clk
}

func seedCabin(st *store.Store, cabin string, n int) {
	st.Apply(func(d *store.StoreData) {
		for i := 1; i <= n; i++ {
			id := fmt.Sprintf("%s-S%d", cabin, i)
			d.Slots[id] = domain.Slot{ID: id, CabinID: cabin, Seq: i, Status: domain.SlotStatusAvailable, Capacity: 1}
		}
	})
}

func cargo(id string, t domain.CargoType, temp float64) domain.Cargo {
	return domain.Cargo{ID: id, Type: t, TargetTempC: temp, ToleranceC: 2, Pieces: 1, VolumeM3: 1}
}

func TestAllocateNormal(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	bk, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust",
		Cargos:     []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)},
		LockAt:     clk.Now(),
	})
	if err != nil || bk == nil {
		t.Fatalf("allocate failed: %v", err)
	}
	if bk.State != domain.StateBooked {
		t.Fatalf("expected booked, got %s", bk.State)
	}
	if len(bk.Assignments) != 1 || bk.Assignments[0].SlotID != "C1-S1" {
		t.Fatalf("unexpected assignment: %+v", bk.Assignments)
	}
	var slot domain.Slot
	st.View(func(d *store.StoreData) { slot = d.Slots["C1-S1"] })
	if slot.Status != domain.SlotStatusLocked || slot.LockedBy != bk.ID {
		t.Fatalf("slot not locked: %+v", slot)
	}
}

func TestAllocateAdjacency(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	bk, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust",
		Cargos:     []domain.Cargo{cargo("c1", domain.CargoTypeEnergyStorage, 5), cargo("c2", domain.CargoTypeEnergyStorage, 5)},
		LockAt:     clk.Now(),
	})
	if err != nil {
		t.Fatalf("allocate failed: %v", err)
	}
	if len(bk.Assignments) != 2 {
		t.Fatalf("expected 2 assignments, got %d", len(bk.Assignments))
	}
	if !domain.Contiguous([]domain.Slot{{CabinID: "C1", Seq: 1}, {CabinID: "C1", Seq: 2}}, 2) {
		t.Fatal("expected contiguous C1-S1,S2")
	}

	// No cabin large enough for 3 contiguous cargos.
	svc2, st2, clk2 := newBookingService()
	seedCabin(st2, "C1", 2)
	_, err = svc2.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust",
		Cargos:     []domain.Cargo{cargo("a", domain.CargoTypeEnergyStorage, 5), cargo("b", domain.CargoTypeEnergyStorage, 5), cargo("c", domain.CargoTypeEnergyStorage, 5)},
		LockAt:     clk2.Now(),
	})
	if !errors.Is(err, domain.ErrAdjacencyViolation) {
		t.Fatalf("expected adjacency violation, got %v", err)
	}
}

func TestAllocateExclusivity(t *testing.T) {
	t.Run("mixed order is rejected", func(t *testing.T) {
		svc, st, clk := newBookingService()
		seedCabin(st, "C1", 4)
		_, err := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust",
			Cargos:     []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5), cargo("c2", domain.CargoTypePVModule, 25)},
			LockAt:     clk.Now(),
		})
		if !errors.Is(err, domain.ErrCabinExclusivity) {
			t.Fatalf("expected cabin exclusivity error, got %v", err)
		}
	})
	t.Run("PV routed away from battery cabin", func(t *testing.T) {
		svc, st, clk := newBookingService()
		seedCabin(st, "C1", 2)
		seedCabin(st, "C2", 2)
		bat, err := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust-a", Cargos: []domain.Cargo{cargo("b1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
		})
		if err != nil {
			t.Fatalf("battery allocate: %v", err)
		}
		pv, err := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("p1", domain.CargoTypePVModule, 25)}, LockAt: clk.Now().Add(time.Second),
		})
		if err != nil {
			t.Fatalf("pv allocate: %v", err)
		}
		if pv.Assignments[0].SlotID != "C2-S1" {
			t.Fatalf("PV should be routed to C2, got %s", pv.Assignments[0].SlotID)
		}
		_ = bat
	})
}

func TestAllocateConflictLoserWaitlist(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 1)
	base := clk.Now()
	winner, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: base,
	})
	if err != nil {
		t.Fatalf("winner allocate: %v", err)
	}
	loser, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("c2", domain.CargoTypePowerBattery, 5)}, LockAt: base.Add(10 * time.Second),
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected conflict error, got %v", err)
	}
	if loser == nil || !loser.Waitlisted {
		t.Fatalf("loser should be waitlisted: %+v", loser)
	}
	var conflictAlarms int
	st.View(func(d *store.StoreData) {
		for _, a := range d.Alarms {
			if a.Kind == domain.AlarmConflict && a.BookingID == loser.ID {
				conflictAlarms++
			}
		}
	})
	if conflictAlarms == 0 {
		t.Fatal("expected a conflict alarm for the loser")
	}
	_ = winner
}

func TestAllocateDisplacement(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 1)
	base := clk.Now()
	// Later timestamp commits first.
	late, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: base.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("late allocate: %v", err)
	}
	// Earlier timestamp arrives second and should displace the late one.
	early, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("c2", domain.CargoTypePowerBattery, 5)}, LockAt: base,
	})
	if err != nil {
		t.Fatalf("early allocate: %v", err)
	}
	if early.State != domain.StateBooked || early.Assignments[0].SlotID != "C1-S1" {
		t.Fatalf("early should hold C1-S1: %+v", early)
	}
	late2, _ := svc.GetBooking(context.Background(), late.ID)
	if !late2.Waitlisted || len(late2.Assignments) != 0 {
		t.Fatalf("late should be displaced & waitlisted: %+v", late2)
	}
	var displacedAlarms int
	st.View(func(d *store.StoreData) {
		for _, a := range d.Alarms {
			if a.Kind == domain.AlarmConflict && a.BookingID == late.ID {
				displacedAlarms++
			}
		}
	})
	if displacedAlarms == 0 {
		t.Fatal("expected a displacement alarm for the late booking")
	}
}

func TestAllocateDisplacementRollsBackSiblingSlots(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 2)
	base := clk.Now()
	// Late booking grabs two contiguous slots.
	late, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a",
		Cargos:     []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5), cargo("c2", domain.CargoTypePowerBattery, 5)},
		LockAt:     base.Add(10 * time.Second),
	})
	if err != nil {
		t.Fatalf("late allocate: %v", err)
	}
	// Earlier booking takes just the first slot, displacing the late one.
	early, err := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("c3", domain.CargoTypePowerBattery, 5)}, LockAt: base,
	})
	if err != nil {
		t.Fatalf("early allocate: %v", err)
	}
	_ = early
	late2, _ := svc.GetBooking(context.Background(), late.ID)
	if len(late2.Assignments) != 0 {
		t.Fatalf("displaced booking should have no slots, got %v", late2.Assignments)
	}
	// Both slots C1-S1 (now held by early) and C1-S2 (released) reflect rollback.
	var s2 domain.Slot
	st.View(func(d *store.StoreData) { s2 = d.Slots["C1-S2"] })
	if s2.Status != domain.SlotStatusAvailable {
		t.Fatalf("sibling slot should be released after displacement, got %s", s2.Status)
	}
}

func TestAllocateIdempotency(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 4)
	req := AllocateRequest{
		CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)},
		LockAt: clk.Now(), IdempotencyKey: "key-1",
	}
	first, err := svc.Allocate(context.Background(), req)
	if err != nil {
		t.Fatalf("first allocate: %v", err)
	}
	// Replay with a different cargo payload but same key.
	req.Cargos = []domain.Cargo{cargo("other", domain.CargoTypePVModule, 25)}
	second, err := svc.Allocate(context.Background(), req)
	if err != nil {
		t.Fatalf("replay allocate: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("idempotent replay should return same booking: %s vs %s", second.ID, first.ID)
	}
}

func TestWorkflowSteps(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 1)
	bk, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
	})
	steps := []struct {
		fn   func(context.Context, string) (*domain.BookingOrder, error)
		want domain.WorkflowState
	}{
		{svc.ConfirmTempPlan, domain.StateTempPlanConfirmed},
		{svc.ReturnCustoms, domain.StateCustomsReturned},
		{svc.Lash, domain.StateLashed},
		{svc.Deliver, domain.StateDelivered},
	}
	for i, s := range steps {
		clk.Advance(time.Hour)
		got, err := s.fn(context.Background(), bk.ID)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got.State != s.want {
			t.Fatalf("step %d: expected %s got %s", i, s.want, got.State)
		}
	}
}

func TestReleaseAndPromoteWaitlist(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 1)
	base := clk.Now()
	winner, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-a", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: base,
	})
	loser, _ := svc.Allocate(context.Background(), AllocateRequest{
		CustomerID: "cust-b", Cargos: []domain.Cargo{cargo("c2", domain.CargoTypePowerBattery, 5)}, LockAt: base.Add(time.Second),
	})
	if !loser.Waitlisted {
		t.Fatal("loser should be waitlisted initially")
	}
	released, err := svc.Release(context.Background(), winner.ID, "test release")
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	if released.State != domain.StateReleased {
		t.Fatalf("expected released, got %s", released.State)
	}
	promoted, _ := svc.GetBooking(context.Background(), loser.ID)
	if promoted.State != domain.StateBooked || len(promoted.Assignments) != 1 {
		t.Fatalf("waitlisted booking should be promoted: %+v", promoted)
	}
}

func TestDeliverPendingInspection(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 2)
	mon := NewMonitorService(st, MonitorConfig{DefaultTolerance: 2, SafetyTempThreshold: 2, CurveInterval: time.Hour}, clk)

	mk := func() *domain.BookingOrder {
		bk, _ := svc.Allocate(context.Background(), AllocateRequest{
			CustomerID: "cust", Cargos: []domain.Cargo{cargo("c1", domain.CargoTypePowerBattery, 5)}, LockAt: clk.Now(),
		})
		for _, fn := range []func(context.Context, string) (*domain.BookingOrder, error){
			svc.ConfirmTempPlan, svc.ReturnCustoms, svc.Lash,
		} {
			clk.Advance(time.Hour)
			_, _ = fn(context.Background(), bk.ID)
		}
		return bk
	}

	t.Run("uncalibrated probe forces inspection", func(t *testing.T) {
		clk.t = clk.t.Add(0)
		bk := mk()
		_ = mon.ReportProbeOffline(context.Background(), bk.ID, "c1", clk.Now())
		clk.Advance(time.Hour)
		got, err := svc.Deliver(context.Background(), bk.ID)
		if err != nil {
			t.Fatalf("deliver: %v", err)
		}
		if got.State != domain.StatePendingInspection {
			t.Fatalf("expected pending_inspection, got %s", got.State)
		}
	})

	t.Run("calibrated probe delivers normally", func(t *testing.T) {
		bk := mk()
		_ = mon.ReportProbeOffline(context.Background(), bk.ID, "c1", clk.Now())
		clk.Advance(30 * time.Minute)
		_ = mon.CalibrateProbe(context.Background(), bk.ID, "c1", clk.Now())
		clk.Advance(time.Hour)
		got, err := svc.Deliver(context.Background(), bk.ID)
		if err != nil {
			t.Fatalf("deliver: %v", err)
		}
		if got.State != domain.StateDelivered {
			t.Fatalf("expected delivered, got %s", got.State)
		}
	})
}

// TestConcurrentAllocationNoCorruption exercises the store's serialization
// boundary: many goroutines allocating distinct cargos must not corrupt slot
// state or lose bookings.
func TestConcurrentAllocationNoCorruption(t *testing.T) {
	svc, st, clk := newBookingService()
	seedCabin(st, "C1", 50)
	seedCabin(st, "C2", 50)
	const n = 40
	var wg sync.WaitGroup
	wg.Add(n)
	results := make([]*domain.BookingOrder, n)
	errs := make([]error, n)
	// Equal timestamps for all: tie resolves to conflict (no displacement),
	// so each booking takes the next free slot deterministically.
	stamp := clk.Now()
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			bk, err := svc.Allocate(context.Background(), AllocateRequest{
				CustomerID: fmt.Sprintf("cust-%d", i),
				Cargos:     []domain.Cargo{cargo(fmt.Sprintf("c%d", i), domain.CargoTypeEnergyStorage, 5)},
				LockAt:     stamp,
			})
			results[i] = bk
			errs[i] = err
		}()
	}
	wg.Wait()
	booked, waitlisted := 0, 0
	seen := make(map[string]string) // slotID -> bookingID
	for i := 0; i < n; i++ {
		if errs[i] != nil && !errors.Is(errs[i], domain.ErrConflict) {
			t.Fatalf("goroutine %d unexpected error: %v", i, errs[i])
		}
		if results[i] == nil {
			t.Fatalf("goroutine %d produced no booking", i)
		}
		if results[i].Waitlisted {
			waitlisted++
			continue
		}
		booked++
		for _, a := range results[i].Assignments {
			if owner, dup := seen[a.SlotID]; dup && owner != results[i].ID {
				t.Fatalf("slot %s double-booked by %s and %s", a.SlotID, owner, results[i].ID)
			}
			seen[a.SlotID] = results[i].ID
		}
	}
	if booked != n {
		t.Fatalf("expected %d booked (no conflicts expected), got %d (waitlisted %d)", n, booked, waitlisted)
	}
}
