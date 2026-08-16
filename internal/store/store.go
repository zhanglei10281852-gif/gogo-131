// Package store provides the in-memory, concurrency-safe persistence layer
// for the reefer scheduler. All access is funnelled through View (shared
// read lock) and Apply (exclusive write lock) so that compound domain
// operations execute atomically.
package store

import (
	"sync"
	"sync/atomic"

	"github.com/coldchain/reefer-scheduler/internal/domain"
)

// StoreData is the mutable in-memory dataset. It is only ever accessed while
// the owning Store's mutex is held.
type StoreData struct {
	Slots      map[string]domain.Slot
	Bookings   map[string]domain.BookingOrder
	IdemIndex  map[string]string
	Waitlist   []domain.WaitlistEntry
	Alarms     []domain.Alarm
	Readings   map[string][]domain.TempReading
	Probes     map[string]domain.ProbeState
	PortEvents []domain.PortChangeEvent
}

// Store is the thread-safe repository.
type Store struct {
	mu       sync.RWMutex
	d        StoreData
	snapshot string
	alarmSeq atomic.Int64
}

// New creates an empty Store. When snapshot is non-empty the store will keep
// a JSON mirror at that path (see snapshot.go).
func New(snapshot string) *Store {
	return &Store{
		d: StoreData{
			Slots:     make(map[string]domain.Slot),
			Bookings:  make(map[string]domain.BookingOrder),
			IdemIndex: make(map[string]string),
			Readings:  make(map[string][]domain.TempReading),
			Probes:    make(map[string]domain.ProbeState),
		},
		snapshot: snapshot,
	}
}

// View runs f against the dataset under a shared read lock. Callers must not
// mutate the data.
func (s *Store) View(f func(*StoreData)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f(&s.d)
}

// Apply runs f against the dataset under an exclusive write lock. After a
// successful mutation the snapshot (if configured) is refreshed.
func (s *Store) Apply(f func(*StoreData)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.d)
	if s.snapshot != "" {
		_ = writeSnapshot(s.snapshot, &s.d)
	}
}

// LoadSnapshot restores state from the configured snapshot path, if any.
func (s *Store) LoadSnapshot() error {
	if s.snapshot == "" {
		return nil
	}
	return readSnapshot(s.snapshot, s)
}

// Restore replaces the dataset with the supplied data (used by snapshot load).
func (s *Store) Restore(d StoreData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.Slots == nil {
		d.Slots = make(map[string]domain.Slot)
	}
	if d.Bookings == nil {
		d.Bookings = make(map[string]domain.BookingOrder)
	}
	if d.IdemIndex == nil {
		d.IdemIndex = make(map[string]string)
	}
	if d.Readings == nil {
		d.Readings = make(map[string][]domain.TempReading)
	}
	if d.Probes == nil {
		d.Probes = make(map[string]domain.ProbeState)
	}
	s.d = d
}

// NextAlarmID returns a process-unique, monotonically increasing alarm id.
func (s *Store) NextAlarmID() string {
	return "alm-" + itoa(s.alarmSeq.Add(1))
}

// AddAlarm appends an alarm under the write lock and returns it.
func (s *Store) AddAlarm(a domain.Alarm) domain.Alarm {
	if a.ID == "" {
		a.ID = s.NextAlarmID()
	}
	s.Apply(func(d *StoreData) {
		d.Alarms = append(d.Alarms, a)
	})
	return a
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
