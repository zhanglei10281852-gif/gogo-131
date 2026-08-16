package store

import (
	"encoding/json"
	"os"
	"sync"

	"github.com/coldchain/reefer-scheduler/internal/domain"
)

// snapshotFile is a JSON-serialisable mirror of StoreData.
type snapshotFile struct {
	Slots      map[string]any    `json:"slots"`
	Bookings   map[string]any    `json:"bookings"`
	IdemIndex  map[string]string `json:"idem_index"`
	Waitlist   []any             `json:"waitlist"`
	Alarms     []any             `json:"alarms"`
	Readings   map[string][]any  `json:"readings"`
	Probes     map[string]any    `json:"probes"`
	PortEvents []any             `json:"port_events"`
}

var snapMu sync.Mutex

// writeSnapshot serialises the dataset to the configured path. The caller
// already holds s.mu; the extra mutex guards the file write against
// concurrent snapshot readers.
func writeSnapshot(path string, d *StoreData) error {
	snapMu.Lock()
	defer snapMu.Unlock()
	raw, err := json.MarshalIndent(snapshotPayload(d), "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func snapshotPayload(d *StoreData) snapshotFile {
	f := snapshotFile{
		Slots:      make(map[string]any, len(d.Slots)),
		Bookings:   make(map[string]any, len(d.Bookings)),
		IdemIndex:  d.IdemIndex,
		Waitlist:   make([]any, len(d.Waitlist)),
		Alarms:     make([]any, len(d.Alarms)),
		Readings:   make(map[string][]any, len(d.Readings)),
		Probes:     make(map[string]any, len(d.Probes)),
		PortEvents: make([]any, len(d.PortEvents)),
	}
	for k, v := range d.Slots {
		f.Slots[k] = v
	}
	for k, v := range d.Bookings {
		f.Bookings[k] = v
	}
	for i, v := range d.Waitlist {
		f.Waitlist[i] = v
	}
	for i, v := range d.Alarms {
		f.Alarms[i] = v
	}
	for k, v := range d.Readings {
		row := make([]any, len(v))
		for i, r := range v {
			row[i] = r
		}
		f.Readings[k] = row
	}
	for k, v := range d.Probes {
		f.Probes[k] = v
	}
	for i, v := range d.PortEvents {
		f.PortEvents[i] = v
	}
	return f
}

// readSnapshot loads a JSON mirror into the store.
func readSnapshot(path string, s *Store) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var f snapshotFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	d := StoreData{
		Slots:     make(map[string]domain.Slot),
		Bookings:  make(map[string]domain.BookingOrder),
		IdemIndex: make(map[string]string),
		Readings:  make(map[string][]domain.TempReading),
		Probes:    make(map[string]domain.ProbeState),
	}
	for k, v := range f.Slots {
		b, _ := json.Marshal(v)
		var slot domain.Slot
		_ = json.Unmarshal(b, &slot)
		d.Slots[k] = slot
	}
	for k, v := range f.Bookings {
		b, _ := json.Marshal(v)
		var bk domain.BookingOrder
		_ = json.Unmarshal(b, &bk)
		d.Bookings[k] = bk
	}
	for k, v := range f.IdemIndex {
		d.IdemIndex[k] = v
	}
	for _, v := range f.Waitlist {
		b, _ := json.Marshal(v)
		var w domain.WaitlistEntry
		_ = json.Unmarshal(b, &w)
		d.Waitlist = append(d.Waitlist, w)
	}
	for _, v := range f.Alarms {
		b, _ := json.Marshal(v)
		var a domain.Alarm
		_ = json.Unmarshal(b, &a)
		d.Alarms = append(d.Alarms, a)
	}
	for k, row := range f.Readings {
		for _, v := range row {
			b, _ := json.Marshal(v)
			var r domain.TempReading
			_ = json.Unmarshal(b, &r)
			d.Readings[k] = append(d.Readings[k], r)
		}
	}
	for k, v := range f.Probes {
		b, _ := json.Marshal(v)
		var p domain.ProbeState
		_ = json.Unmarshal(b, &p)
		d.Probes[k] = p
	}
	for _, v := range f.PortEvents {
		b, _ := json.Marshal(v)
		var pe domain.PortChangeEvent
		_ = json.Unmarshal(b, &pe)
		d.PortEvents = append(d.PortEvents, pe)
	}
	s.Restore(d)
	return nil
}
