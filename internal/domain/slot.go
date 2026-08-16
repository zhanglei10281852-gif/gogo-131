package domain

import "time"

// SlotStatus describes the lifecycle of a single cold-box slot.
type SlotStatus string

const (
	SlotStatusAvailable SlotStatus = "available"
	SlotStatusLocked    SlotStatus = "locked"
	SlotStatusReleased  SlotStatus = "released"
)

// Slot is a physical reefer slot identified by cabin and sequence number.
// The sequence number defines adjacency within a cabin (Rule 2).
type Slot struct {
	ID        string     `json:"id"`
	CabinID   string     `json:"cabin_id"`
	Seq       int        `json:"seq"`
	Status    SlotStatus `json:"status"`
	LockedBy  string     `json:"locked_by,omitempty"`
	LockedAt  time.Time  `json:"locked_at,omitempty"`
	CargoType CargoType  `json:"cargo_type,omitempty"`
	Capacity  float64    `json:"capacity"`
}

// IsAdjacent reports whether two slots are neighbours inside the same cabin.
func (s Slot) IsAdjacent(other Slot) bool {
	if s.CabinID != other.CabinID {
		return false
	}
	d := s.Seq - other.Seq
	if d < 0 {
		d = -d
	}
	return d == 1
}

// Contiguous reports whether the supplied slots (assumed same cabin) form a
// contiguous run of the given length.
func Contiguous(slots []Slot, length int) bool {
	if len(slots) != length || length == 0 {
		return false
	}
	if length == 1 {
		return true
	}
	// insertion sort by Seq (n is tiny)
	cp := make([]Slot, len(slots))
	copy(cp, slots)
	for i := 1; i < len(cp); i++ {
		for j := i; j > 0 && cp[j-1].Seq > cp[j].Seq; j-- {
			cp[j-1], cp[j] = cp[j], cp[j-1]
		}
	}
	cabin := cp[0].CabinID
	for i := 1; i < len(cp); i++ {
		if cp[i].CabinID != cabin {
			return false
		}
		if cp[i].Seq != cp[i-1].Seq+1 {
			return false
		}
	}
	return true
}
