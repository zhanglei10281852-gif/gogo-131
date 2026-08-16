// Package service implements the application orchestration for the reefer
// scheduler: booking allocation, conflict resolution, temperature
// monitoring, and background scheduling.
package service

import (
	"sort"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
)

// Clock abstracts time so background loops and monitors can be tested
// deterministically without sleeping.
type Clock interface {
	Now() time.Time
}

// SystemClock returns the wall clock.
type SystemClock struct{}

// Now reports the current wall time.
func (SystemClock) Now() time.Time { return time.Now() }

// SlotDecision is the outcome of attempting to claim a slot that may already
// be held by another scheduler.
type SlotDecision int

const (
	// DecisionFree means the slot is unclaimed.
	DecisionFree SlotDecision = iota
	// DecisionDisplace means the slot is held by a later-timestamp booking
	// that is still in the freshly-locked state; the earlier request wins
	// and the holder is rolled back to the waitlist (conflict rule).
	DecisionDisplace
	// DecisionConflict means the slot is held by an earlier-or-equal
	// timestamp booking (or one that has already progressed past locking);
	// the current request loses and must go to the waitlist.
	DecisionConflict
)

// ConflictResolver encodes the "earliest lock timestamp wins" rule.
type ConflictResolver struct{}

// Decide classifies a slot against the requesting lock timestamp.
func (ConflictResolver) Decide(slot domain.Slot, holder *domain.BookingOrder, ourLockAt time.Time) SlotDecision {
	if slot.Status != domain.SlotStatusLocked || slot.LockedBy == "" {
		return DecisionFree
	}
	if holder == nil {
		return DecisionConflict
	}
	// Only freshly-locked bookings may be displaced; once a booking has
	// progressed in the workflow its slot is considered committed.
	if holder.State == domain.StateBooked && slot.LockedAt.After(ourLockAt) {
		return DecisionDisplace
	}
	return DecisionConflict
}

// ConflictAlarm builds an alarm recording that a scheduler lost a slot race
// and was enqueued to the waitlist.
func (ConflictResolver) ConflictAlarm(bookingID, slotID, message string, at time.Time) domain.Alarm {
	return domain.Alarm{
		Kind:      domain.AlarmConflict,
		BookingID: bookingID,
		SlotID:    slotID,
		Message:   message,
		RaisedAt:  at,
	}
}

// DisplacementAlarm builds an alarm recording that a previously-locked
// booking was displaced because an earlier-timestamp request prevailed.
func (ConflictResolver) DisplacementAlarm(bookingID, message string, at time.Time) domain.Alarm {
	return domain.Alarm{
		Kind:      domain.AlarmConflict,
		BookingID: bookingID,
		Message:   message,
		RaisedAt:  at,
	}
}

// OrderWaitlist returns a copy of the waitlist sorted by priority (desc) then
// enqueue time (asc), yielding the promotion order used when slots free up.
func OrderWaitlist(entries []domain.WaitlistEntry) []domain.WaitlistEntry {
	out := make([]domain.WaitlistEntry, len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].EnqueuedAt.Before(out[j].EnqueuedAt)
	})
	return out
}
