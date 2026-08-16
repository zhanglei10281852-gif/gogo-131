package domain

import "time"

// AlarmKind classifies the operational alarms the system raises.
type AlarmKind string

const (
	AlarmConflict        AlarmKind = "conflict"         // two schedulers fought a slot
	AlarmTempExcursion   AlarmKind = "temp_excursion"   // Rule 1 freeze + engineer notice
	AlarmCustomsDeadline AlarmKind = "customs_deadline" // Rule 4 auto-release
	AlarmProbeOffline    AlarmKind = "probe_offline"    // probe lost mid-voyage
	AlarmLashingOverdue  AlarmKind = "lashing_overdue"  // Rule 5 regeneration exceeded window
)

// Alarm is an append-only audit record surfaced through the API and consumed
// by operators (temperature engineers, dispatchers).
type Alarm struct {
	ID        string    `json:"id"`
	Kind      AlarmKind `json:"kind"`
	BookingID string    `json:"booking_id,omitempty"`
	SlotID    string    `json:"slot_id,omitempty"`
	Message   string    `json:"message"`
	RaisedAt  time.Time `json:"raised_at"`
	Resolved  bool      `json:"resolved"`
}

// TempReading is a single probe sample for a cargo.
type TempReading struct {
	CargoID string    `json:"cargo_id"`
	ValueC  float64   `json:"value_c"`
	At      time.Time `json:"at"`
	Valid   bool      `json:"valid"` // false for substitute-curve points
}

// ProbeState tracks the health of a cargo's temperature probe.
type ProbeState struct {
	CargoID          string        `json:"cargo_id"`
	Online           bool          `json:"online"`
	Calibrated       bool          `json:"calibrated"`
	OfflineSince     time.Time     `json:"offline_since,omitempty"`
	LastValidReading TempReading   `json:"last_valid_reading"`
	SubstituteCurve  []TempReading `json:"substitute_curve,omitempty"`
}

// WaitlistEntry is a customer booking waiting for a released slot.
type WaitlistEntry struct {
	BookingID  string    `json:"booking_id"`
	CustomerID string    `json:"customer_id"`
	EnqueuedAt time.Time `json:"enqueued_at"`
	Priority   int       `json:"priority"`
}

// PortChangeEvent records a temporary rerouting of a port of call.
type PortChangeEvent struct {
	PortID     string    `json:"port_id"`
	Reason     string    `json:"reason"`
	OccurredAt time.Time `json:"occurred_at"`
}
