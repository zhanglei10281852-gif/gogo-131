package domain

import "time"

// WorkflowState enumerates the positions on the five-step cold-chain
// workflow (订舱锁舱 → 温控方案确认 → 报关单证回传 → 装船绑扎 → 到港交付)
// plus the side states that model failures and recovery.
type WorkflowState string

const (
	// StatePending means the booking has been created but no slot locked yet.
	StatePending WorkflowState = "pending"
	// StateBooked: 订舱锁舱 complete.
	StateBooked WorkflowState = "booked"
	// StateTempPlanConfirmed: 温控方案确认 complete.
	StateTempPlanConfirmed WorkflowState = "temp_plan_confirmed"
	// StateCustomsReturned: 报关单证回传 complete.
	StateCustomsReturned WorkflowState = "customs_returned"
	// StateLashed: 装船绑扎 complete.
	StateLashed WorkflowState = "lashed"
	// StateDelivered: 到港交付 complete.
	StateDelivered WorkflowState = "delivered"
	// StateFrozen: a temperature excursion froze the slot pending engineer
	// review (Rule 1).
	StateFrozen WorkflowState = "frozen"
	// StateReleased: the slot was released to the waitlist (Rule 4).
	StateReleased WorkflowState = "released"
	// StatePendingInspection: delivered but held for inspection because a
	// probe was not calibrated before arrival.
	StatePendingInspection WorkflowState = "pending_inspection"
)

// forwardTransitions captures the legal forward moves of the happy path. A
// booking may only advance through these in order.
var forwardTransitions = map[WorkflowState]WorkflowState{
	StatePending:           StateBooked,
	StateBooked:            StateTempPlanConfirmed,
	StateTempPlanConfirmed: StateCustomsReturned,
	StateCustomsReturned:   StateLashed,
	StateLashed:            StateDelivered,
}

// freezableStates are states in which a temperature excursion may freeze the
// cargo. Delivered/released bookings are terminal and cannot freeze.
var freezableStates = map[WorkflowState]bool{
	StateBooked:            true,
	StateTempPlanConfirmed: true,
	StateCustomsReturned:   true,
	StateLashed:            true,
}

// CanFreeze reports whether a booking in s may transition to StateFrozen.
func CanFreeze(s WorkflowState) bool { return freezableStates[s] }

// CanAdvance reports whether s has a defined forward step.
func CanAdvance(s WorkflowState) bool {
	_, ok := forwardTransitions[s]
	return ok
}

// NextState returns the happy-path successor of s, or false if none.
func NextState(s WorkflowState) (WorkflowState, bool) {
	n, ok := forwardTransitions[s]
	return n, ok
}

// IsTerminal reports whether s is a terminal state.
func IsTerminal(s WorkflowState) bool {
	return s == StateDelivered || s == StateReleased || s == StatePendingInspection
}

// BookingOrder is the aggregate root binding cargos, slot assignments and the
// workflow state.
type BookingOrder struct {
	ID                  string           `json:"id"`
	CustomerID          string           `json:"customer_id"`
	Cargos              []Cargo          `json:"cargos"`
	Assignments         []SlotAssignment `json:"assignments"`
	State               WorkflowState    `json:"state"`
	PrevState           WorkflowState    `json:"prev_state,omitempty"`
	CreatedAt           time.Time        `json:"created_at"`
	UpdatedAt           time.Time        `json:"updated_at"`
	LockedAt            time.Time        `json:"locked_at,omitempty"`
	DepartureAt         time.Time        `json:"departure_at"`
	TempPlanConfirmedAt time.Time        `json:"temp_plan_confirmed_at,omitempty"`
	CustomsReturnedAt   time.Time        `json:"customs_returned_at,omitempty"`
	LashedAt            time.Time        `json:"lashed_at,omitempty"`
	DeliveredAt         time.Time        `json:"delivered_at,omitempty"`
	IdempotencyKey      string           `json:"idempotency_key,omitempty"`
	Waitlisted          bool             `json:"waitlisted"`
	Frozen              bool             `json:"frozen"`
	FrozenReason        string           `json:"frozen_reason,omitempty"`
	ProbeOffline        bool             `json:"probe_offline"`
	ProbeCalibrated     bool             `json:"probe_calibrated"`
	LashingRegenDue     time.Time        `json:"lashing_regen_due,omitempty"`
	LashingRegenDone    bool             `json:"lashing_regen_done"`
	LashingOverdue      bool             `json:"lashing_overdue"`
}

// SlotAssignment links a cargo line to a slot.
type SlotAssignment struct {
	CargoID string `json:"cargo_id"`
	SlotID  string `json:"slot_id"`
}

// Advance moves the booking one happy-path step forward, recording the
// corresponding timestamp.
func (b *BookingOrder) Advance(at time.Time, marker func(*BookingOrder)) error {
	if b.Frozen {
		return ErrInvalidTransition
	}
	next, ok := NextState(b.State)
	if !ok {
		return ErrInvalidTransition
	}
	b.State = next
	b.UpdatedAt = at
	if marker != nil {
		marker(b)
	}
	return nil
}

// Freeze moves the booking into StateFrozen, remembering the origin state for
// later restoration (Rule 1).
func (b *BookingOrder) Freeze(reason string, at time.Time) error {
	if !CanFreeze(b.State) {
		return ErrInvalidTransition
	}
	b.PrevState = b.State
	b.State = StateFrozen
	b.Frozen = true
	b.FrozenReason = reason
	b.UpdatedAt = at
	return nil
}

// Unfreeze restores the booking to its pre-freeze state after engineer
// review clears the excursion.
func (b *BookingOrder) Unfreeze(at time.Time) error {
	if b.State != StateFrozen {
		return ErrInvalidTransition
	}
	if b.PrevState == "" {
		b.State = StateBooked
	} else {
		b.State = b.PrevState
	}
	b.Frozen = false
	b.FrozenReason = ""
	b.UpdatedAt = at
	return nil
}

// Release marks the booking released (Rule 4). Only pre-customs active
// states are releasable.
func (b *BookingOrder) Release(at time.Time) error {
	switch b.State {
	case StateBooked, StateTempPlanConfirmed:
		b.PrevState = b.State
		b.State = StateReleased
		b.Waitlisted = false
		b.UpdatedAt = at
		return nil
	default:
		return ErrInvalidTransition
	}
}

// SlotIDs returns the slot identifiers assigned to this booking.
func (b *BookingOrder) SlotIDs() []string {
	ids := make([]string, 0, len(b.Assignments))
	for _, a := range b.Assignments {
		ids = append(ids, a.SlotID)
	}
	return ids
}

// CargoByID looks up a cargo line by id.
func (b *BookingOrder) CargoByID(id string) (Cargo, bool) {
	for _, c := range b.Cargos {
		if c.ID == id {
			return c, true
		}
	}
	return Cargo{}, false
}

// AssignmentForSlot returns the cargo assigned to a slot, if any.
func (b *BookingOrder) AssignmentForSlot(slotID string) (SlotAssignment, bool) {
	for _, a := range b.Assignments {
		if a.SlotID == slotID {
			return a, true
		}
	}
	return SlotAssignment{}, false
}
