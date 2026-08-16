package store

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/coldchain/reefer-scheduler/internal/domain"
)

func TestStoreApplyView(t *testing.T) {
	s := New("")
	s.Apply(func(d *StoreData) {
		d.Slots["s1"] = domain.Slot{ID: "s1", CabinID: "C1", Seq: 1, Status: domain.SlotStatusAvailable}
		d.Bookings["b1"] = domain.BookingOrder{ID: "b1", State: domain.StatePending}
	})
	var gotSlot domain.Slot
	var gotBooking domain.BookingOrder
	s.View(func(d *StoreData) {
		gotSlot = d.Slots["s1"]
		gotBooking = d.Bookings["b1"]
	})
	if gotSlot.CabinID != "C1" || gotBooking.State != domain.StatePending {
		t.Fatal("view did not reflect applied state")
	}
}

func TestStoreConcurrency(t *testing.T) {
	s := New("")
	const n = 200
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			s.Apply(func(d *StoreData) {
				id := domain.Slot{ID: "slot", CabinID: "C1", Seq: i + 1}
				id.ID = "slot-" + itoa(int64(i))
				d.Slots[id.ID] = id
			})
		}(i)
	}
	wg.Wait()
	count := 0
	s.View(func(d *StoreData) {
		count = len(d.Slots)
	})
	if count != n {
		t.Fatalf("expected %d slots, got %d (lost updates)", n, count)
	}
}

func TestSnapshotRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snap.json")
	s := New(path)
	s.Apply(func(d *StoreData) {
		d.Slots["s1"] = domain.Slot{ID: "s1", CabinID: "C1", Seq: 1, Status: domain.SlotStatusLocked, LockedBy: "b1"}
		d.Bookings["b1"] = domain.BookingOrder{ID: "b1", CustomerID: "cust", State: domain.StateBooked}
		d.IdemIndex["k1"] = "b1"
		d.Alarms = append(d.Alarms, domain.Alarm{ID: "a1", Kind: domain.AlarmConflict})
	})
	s.AddAlarm(domain.Alarm{Kind: domain.AlarmTempExcursion, Message: "x"})

	// Reload into a fresh store.
	s2 := New(path)
	if err := s2.LoadSnapshot(); err != nil {
		t.Fatalf("load: %v", err)
	}
	var slot domain.Slot
	var booking domain.BookingOrder
	var alarms int
	var idem string
	s2.View(func(d *StoreData) {
		slot = d.Slots["s1"]
		booking = d.Bookings["b1"]
		alarms = len(d.Alarms)
		idem = d.IdemIndex["k1"]
	})
	if slot.Status != domain.SlotStatusLocked || slot.LockedBy != "b1" {
		t.Fatalf("slot not restored: %+v", slot)
	}
	if booking.CustomerID != "cust" || booking.State != domain.StateBooked {
		t.Fatalf("booking not restored: %+v", booking)
	}
	if idem != "b1" {
		t.Fatal("idempotency index not restored")
	}
	if alarms != 2 {
		t.Fatalf("expected 2 alarms, got %d", alarms)
	}
}

func TestAddAlarm(t *testing.T) {
	s := New("")
	a := s.AddAlarm(domain.Alarm{Kind: domain.AlarmConflict, Message: "race"})
	if a.ID == "" {
		t.Fatal("alarm id should be assigned")
	}
	var count int
	s.View(func(d *StoreData) { count = len(d.Alarms) })
	if count != 1 {
		t.Fatalf("expected 1 alarm, got %d", count)
	}
}
