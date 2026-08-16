package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

// BookingService orchestrates the five-step cold-chain workflow and the slot
// allocation that starts it.
type BookingService struct {
	store      *store.Store
	cfg        ConfigView
	clock      Clock
	resolver   ConflictResolver
	bookingSeq atomic.Int64
}

// ConfigView is the subset of configuration the booking service needs.
type ConfigView struct {
	DefaultTolerance float64
}

// NewBookingService constructs a BookingService.
func NewBookingService(s *store.Store, cfg ConfigView, clock Clock) *BookingService {
	if clock == nil {
		clock = SystemClock{}
	}
	return &BookingService{store: s, cfg: cfg, clock: clock}
}

// AllocateRequest describes a booking creation + lock attempt.
type AllocateRequest struct {
	CustomerID     string
	Cargos         []domain.Cargo
	DepartureAt    time.Time
	IdempotencyKey string
	LockAt         time.Time
}

// Allocate creates a booking order and attempts to lock contiguous slots for
// it (订舱锁舱). On a slot conflict the loser is enqueued to the waitlist and
// a conflict alarm is raised; the returned booking is non-nil with
// Waitlisted=true and error ErrConflict.
func (s *BookingService) Allocate(_ context.Context, req AllocateRequest) (*domain.BookingOrder, error) {
	if req.CustomerID == "" {
		return nil, errors.New("customer id is required")
	}
	if len(req.Cargos) == 0 {
		return nil, errors.New("at least one cargo is required")
	}
	if mixedBatteryAndPV(req.Cargos) {
		return nil, domain.ErrCabinExclusivity
	}
	for i := range req.Cargos {
		if req.Cargos[i].ToleranceC <= 0 {
			req.Cargos[i].ToleranceC = s.cfg.DefaultTolerance
		}
	}

	lockAt := req.LockAt
	if lockAt.IsZero() {
		lockAt = s.clock.Now()
	}

	var out *domain.BookingOrder
	var outErr error

	s.store.Apply(func(d *store.StoreData) {
		if req.IdempotencyKey != "" {
			if existing, ok := d.IdemIndex[req.IdempotencyKey]; ok {
				bk := d.Bookings[existing]
				out = &bk
				return
			}
		}

		bookingID := fmt.Sprintf("bkg-%03d", s.bookingSeq.Add(1))
		bk := domain.BookingOrder{
			ID:             bookingID,
			CustomerID:     req.CustomerID,
			Cargos:         append([]domain.Cargo(nil), req.Cargos...),
			DepartureAt:    req.DepartureAt,
			State:          domain.StatePending,
			CreatedAt:      lockAt,
			UpdatedAt:      lockAt,
			IdempotencyKey: req.IdempotencyKey,
		}

		window, displaced, outcome := s.findWindow(d, bk.Cargos, lockAt)
		switch outcome {
		case outcomePlaced:
			s.commitAllocation(d, &bk, window, lockAt, displaced)
			bk.State = domain.StateBooked
			bk.LockedAt = lockAt
			bk.UpdatedAt = lockAt
			d.Bookings[bookingID] = bk
			if req.IdempotencyKey != "" {
				d.IdemIndex[req.IdempotencyKey] = bookingID
			}
			out = &bk
		case outcomeConflict:
			bk.Waitlisted = true
			bk.UpdatedAt = lockAt
			d.Bookings[bookingID] = bk
			if req.IdempotencyKey != "" {
				d.IdemIndex[req.IdempotencyKey] = bookingID
			}
			d.Waitlist = append(d.Waitlist, domain.WaitlistEntry{
				BookingID:  bookingID,
				CustomerID: req.CustomerID,
				EnqueuedAt: lockAt,
				Priority:   1,
			})
			d.Alarms = append(d.Alarms, s.resolver.ConflictAlarm(
				bookingID, "", "slot allocation conflict; enqueued to waitlist", lockAt))
			out = &bk
			outErr = domain.ErrConflict
		case outcomeNoCapacity:
			outErr = domain.ErrAdjacencyViolation
		}
	})

	return out, outErr
}

type allocOutcome int

const (
	outcomePlaced allocOutcome = iota
	outcomeConflict
	outcomeNoCapacity
)

// findWindow searches for a contiguous run of slots in a compatible cabin.
// A slot is claimable when it is free or held by a later-timestamp
// freshly-locked booking (which will be displaced).
func (s *BookingService) findWindow(d *store.StoreData, cargos []domain.Cargo, lockAt time.Time) ([]domain.Slot, []string, allocOutcome) {
	n := len(cargos)
	ourTypes := cargoTypeSet(cargos)

	// Group slots by cabin, preserving sequence order. Cabin ids are sorted
	// so allocation is deterministic across runs and easy to assert in tests.
	cabins := make(map[string][]domain.Slot)
	for _, sl := range d.Slots {
		cabins[sl.CabinID] = append(cabins[sl.CabinID], sl)
	}
	cabinIDs := make([]string, 0, len(cabins))
	for cid, slots := range cabins {
		cabinIDs = append(cabinIDs, cid)
		sortBySeq(slots)
		cabins[cid] = slots
	}
	sort.Strings(cabinIDs)

	hasStructuralRoom := false
	sawConflictHolder := false

	for _, cid := range cabinIDs {
		slots := cabins[cid]
		if len(slots) < n {
			continue
		}
		hasStructuralRoom = true

		// Cabin exclusivity: any non-displaceable holder's type must not
		// conflict with our types.
		if !cabinCompatible(slots, ourTypes, lockAt) {
			continue
		}

		for start := 0; start+n <= len(slots); start++ {
			window := slots[start : start+n]
			displaced := map[string]struct{}{}
			ok := true
			for _, sl := range window {
				switch s.classify(d, sl, lockAt) {
				case "free":
					// claimable as-is
				case "displace":
					displaced[sl.LockedBy] = struct{}{}
				case "conflict":
					sawConflictHolder = true
					ok = false
				}
			}
			if ok {
				ids := make([]string, 0, len(displaced))
				for id := range displaced {
					ids = append(ids, id)
				}
				win := make([]domain.Slot, n)
				copy(win, window)
				return win, ids, outcomePlaced
			}
		}
	}

	if !hasStructuralRoom {
		return nil, nil, outcomeNoCapacity
	}
	if sawConflictHolder {
		return nil, nil, outcomeConflict
	}
	return nil, nil, outcomeNoCapacity
}

// classify returns "free", "displace" or "conflict" for a slot given the
// requesting lock timestamp.
func (s *BookingService) classify(d *store.StoreData, sl domain.Slot, lockAt time.Time) string {
	if sl.Status != domain.SlotStatusLocked || sl.LockedBy == "" {
		return "free"
	}
	holder, ok := d.Bookings[sl.LockedBy]
	if !ok {
		return "conflict"
	}
	if holder.State == domain.StateBooked && sl.LockedAt.After(lockAt) {
		return "displace"
	}
	return "conflict"
}

// commitAllocation locks the chosen window and rolls back any displaced
// holders, sending them to the waitlist with a conflict alarm.
func (s *BookingService) commitAllocation(d *store.StoreData, bk *domain.BookingOrder, window []domain.Slot, lockAt time.Time, displaced []string) {
	bk.Assignments = make([]domain.SlotAssignment, 0, len(window))
	for i, sl := range window {
		cargo := bk.Cargos[i]
		updated := sl
		updated.Status = domain.SlotStatusLocked
		updated.LockedBy = bk.ID
		updated.LockedAt = lockAt
		updated.CargoType = cargo.Type
		d.Slots[sl.ID] = updated
		bk.Assignments = append(bk.Assignments, domain.SlotAssignment{
			CargoID: cargo.ID,
			SlotID:  sl.ID,
		})
	}

	for _, holderID := range displaced {
		holder, ok := d.Bookings[holderID]
		if !ok {
			continue
		}
		// Release every slot the displaced booking held.
		for _, a := range holder.Assignments {
			if sl, ok := d.Slots[a.SlotID]; ok && sl.LockedBy == holderID {
				sl.Status = domain.SlotStatusAvailable
				sl.LockedBy = ""
				sl.LockedAt = time.Time{}
				sl.CargoType = ""
				d.Slots[a.SlotID] = sl
			}
		}
		holder.Assignments = nil
		holder.State = domain.StatePending
		holder.Waitlisted = true
		holder.LockedAt = time.Time{}
		holder.UpdatedAt = lockAt
		d.Bookings[holderID] = holder
		d.Waitlist = append(d.Waitlist, domain.WaitlistEntry{
			BookingID:  holderID,
			CustomerID: holder.CustomerID,
			EnqueuedAt: lockAt,
			Priority:   1,
		})
		d.Alarms = append(d.Alarms, s.resolver.DisplacementAlarm(
			holderID, "displaced by earlier-timestamp booking; enqueued to waitlist", lockAt))
	}
}

// ConfirmTempPlan advances a booked booking to the temp-plan-confirmed step
// (温控方案确认). A frozen booking cannot advance.
func (s *BookingService) ConfirmTempPlan(_ context.Context, bookingID string) (*domain.BookingOrder, error) {
	return s.advance(bookingID, func(b *domain.BookingOrder, at time.Time) {
		b.TempPlanConfirmedAt = at
	})
}

// ReturnCustoms advances to the customs-returned step (报关单证回传).
func (s *BookingService) ReturnCustoms(_ context.Context, bookingID string) (*domain.BookingOrder, error) {
	return s.advance(bookingID, func(b *domain.BookingOrder, at time.Time) {
		b.CustomsReturnedAt = at
	})
}

// Lash advances to the lashed step (装船绑扎) and clears any pending
// lashing-regeneration obligation (Rule 5).
func (s *BookingService) Lash(_ context.Context, bookingID string) (*domain.BookingOrder, error) {
	return s.advance(bookingID, func(b *domain.BookingOrder, at time.Time) {
		b.LashedAt = at
		b.LashingRegenDone = true
	})
}

// Deliver completes the workflow (到港交付). If the probe was offline and has
// not been calibrated the cargo is forced into pending-inspection state.
func (s *BookingService) Deliver(_ context.Context, bookingID string) (*domain.BookingOrder, error) {
	at := s.clock.Now()
	var out *domain.BookingOrder
	var err error
	s.store.Apply(func(d *store.StoreData) {
		bk, ok := d.Bookings[bookingID]
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		if bk.Frozen {
			err = domain.ErrInvalidTransition
			return
		}
		if bk.State != domain.StateLashed {
			err = domain.ErrInvalidTransition
			return
		}
		if bk.ProbeOffline && !bk.ProbeCalibrated {
			bk.State = domain.StatePendingInspection
			bk.DeliveredAt = at
			bk.UpdatedAt = at
			d.Alarms = append(d.Alarms, domain.Alarm{
				Kind:      domain.AlarmProbeOffline,
				BookingID: bookingID,
				Message:   "probe not calibrated before arrival; delivery held for inspection",
				RaisedAt:  at,
			})
			out = &bk
			return
		}
		if err = bk.Advance(at, func(b *domain.BookingOrder) {
			b.DeliveredAt = at
		}); err == nil {
			out = &bk
		}
	})
	return out, err
}

// Unfreeze restores a frozen booking after engineer review (Rule 1).
func (s *BookingService) Unfreeze(_ context.Context, bookingID string) (*domain.BookingOrder, error) {
	at := s.clock.Now()
	var out *domain.BookingOrder
	var err error
	s.store.Apply(func(d *store.StoreData) {
		bk, ok := d.Bookings[bookingID]
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		if err = bk.Unfreeze(at); err == nil {
			out = &bk
		}
	})
	return out, err
}

// Release releases a booking's slots (Rule 4) and promotes the waitlist.
func (s *BookingService) Release(_ context.Context, bookingID, reason string) (*domain.BookingOrder, error) {
	at := s.clock.Now()
	var out *domain.BookingOrder
	var err error
	s.store.Apply(func(d *store.StoreData) {
		bk, ok := d.Bookings[bookingID]
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		if rerr := bk.Release(at); rerr != nil {
			err = rerr
			return
		}
		for _, a := range bk.Assignments {
			if sl, ok := d.Slots[a.SlotID]; ok {
				sl.Status = domain.SlotStatusAvailable
				sl.LockedBy = ""
				sl.LockedAt = time.Time{}
				sl.CargoType = ""
				d.Slots[a.SlotID] = sl
			}
		}
		bk.Assignments = nil
		d.Alarms = append(d.Alarms, domain.Alarm{
			Kind:      domain.AlarmCustomsDeadline,
			BookingID: bookingID,
			Message:   reason,
			RaisedAt:  at,
		})
		d.Bookings[bookingID] = bk
		s.promoteWaitlistLocked(d, at)
		out = &bk
	})
	return out, err
}

// PromoteWaitlist attempts to re-allocate the earliest waitlisted booking
// that fits the currently free slots.
func (s *BookingService) PromoteWaitlist(_ context.Context) int {
	at := s.clock.Now()
	promoted := 0
	s.store.Apply(func(d *store.StoreData) {
		promoted = s.promoteWaitlistLocked(d, at)
	})
	return promoted
}

// promoteWaitlistLocked walks the ordered waitlist and re-allocates any
// booking whose contiguous window is now satisfiable. It must be called with
// the store write lock held.
func (s *BookingService) promoteWaitlistLocked(d *store.StoreData, at time.Time) int {
	ordered := OrderWaitlist(d.Waitlist)
	promoted := 0
	remaining := d.Waitlist[:0]
	consumed := make(map[string]bool)

	for _, entry := range ordered {
		bk, ok := d.Bookings[entry.BookingID]
		if !ok || !bk.Waitlisted {
			continue
		}
		window, displaced, outcome := s.findWindow(d, bk.Cargos, at)
		if outcome != outcomePlaced {
			if !consumed[entry.BookingID] {
				remaining = append(remaining, entry)
			}
			continue
		}
		s.commitAllocation(d, &bk, window, at, displaced)
		bk.State = domain.StateBooked
		bk.LockedAt = at
		bk.Waitlisted = false
		bk.UpdatedAt = at
		d.Bookings[entry.BookingID] = bk
		consumed[entry.BookingID] = true
		promoted++
	}

	// Rebuild waitlist excluding promoted entries, preserving order.
	next := make([]domain.WaitlistEntry, 0, len(remaining))
	for _, e := range d.Waitlist {
		if consumed[e.BookingID] {
			continue
		}
		next = append(next, e)
	}
	d.Waitlist = next
	return promoted
}

// SeedSlots creates slots for a cabin. It is idempotent: re-seeding an
// existing slot id is a no-op for that slot.
func (s *BookingService) SeedSlots(_ context.Context, cabinID string, count int, capacity float64) ([]domain.Slot, error) {
	if cabinID == "" || count <= 0 {
		return nil, errors.New("cabin id and positive count required")
	}
	created := make([]domain.Slot, 0, count)
	s.store.Apply(func(d *store.StoreData) {
		for i := 1; i <= count; i++ {
			id := fmt.Sprintf("%s-S%d", cabinID, i)
			if _, exists := d.Slots[id]; exists {
				continue
			}
			sl := domain.Slot{
				ID:       id,
				CabinID:  cabinID,
				Seq:      i,
				Status:   domain.SlotStatusAvailable,
				Capacity: capacity,
			}
			d.Slots[id] = sl
			created = append(created, sl)
		}
	})
	return created, nil
}

// GetBooking returns a copy of a booking.
func (s *BookingService) GetBooking(_ context.Context, id string) (*domain.BookingOrder, error) {
	var out *domain.BookingOrder
	s.store.View(func(d *store.StoreData) {
		if bk, ok := d.Bookings[id]; ok {
			b := bk
			out = &b
		}
	})
	if out == nil {
		return nil, domain.ErrBookingNotFound
	}
	return out, nil
}

// advance is the shared implementation for the forward workflow steps.
func (s *BookingService) advance(bookingID string, marker func(*domain.BookingOrder, time.Time)) (*domain.BookingOrder, error) {
	at := s.clock.Now()
	var out *domain.BookingOrder
	var err error
	s.store.Apply(func(d *store.StoreData) {
		bk, ok := d.Bookings[bookingID]
		if !ok {
			err = domain.ErrBookingNotFound
			return
		}
		if aerr := bk.Advance(at, func(b *domain.BookingOrder) {
			marker(b, at)
		}); aerr != nil {
			err = aerr
			return
		}
		d.Bookings[bookingID] = bk
		out = &bk
	})
	return out, err
}

func mixedBatteryAndPV(cargos []domain.Cargo) bool {
	hasBat, hasPV := false, false
	for _, c := range cargos {
		switch c.Type {
		case domain.CargoTypePowerBattery:
			hasBat = true
		case domain.CargoTypePVModule:
			hasPV = true
		}
	}
	return hasBat && hasPV
}

func cargoTypeSet(cargos []domain.Cargo) map[domain.CargoType]struct{} {
	set := make(map[domain.CargoType]struct{})
	for _, c := range cargos {
		set[c.Type] = struct{}{}
	}
	return set
}

// cabinCompatible reports whether placing our types in the cabin would violate
// Rule 3 against the cabin's non-displaceable (committed) occupants.
func cabinCompatible(slots []domain.Slot, ourTypes map[domain.CargoType]struct{}, lockAt time.Time) bool {
	// Collect committed occupant types (held by earlier-or-progressed bookings).
	committed := make(map[domain.CargoType]struct{})
	for _, sl := range slots {
		if sl.Status != domain.SlotStatusLocked || sl.LockedBy == "" {
			continue
		}
		if sl.LockedAt.After(lockAt) {
			// Displaceable holder: will be removed, does not count.
			continue
		}
		committed[sl.CargoType] = struct{}{}
	}
	for t := range ourTypes {
		for c := range committed {
			if t.ConflictsWith(c) {
				return false
			}
		}
	}
	return true
}

func sortBySeq(slots []domain.Slot) {
	for i := 1; i < len(slots); i++ {
		for j := i; j > 0 && slots[j-1].Seq > slots[j].Seq; j-- {
			slots[j-1], slots[j] = slots[j], slots[j-1]
		}
	}
}
