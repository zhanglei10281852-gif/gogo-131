// Package domain models the cold-chain reefer slot scheduling bounded context.
package domain

import "errors"

// Sentinel errors returned by the domain. They are intentionally coarse so
// that the transport layer can map them to HTTP status codes.
var (
	ErrSlotNotFound       = errors.New("slot not found")
	ErrBookingNotFound    = errors.New("booking not found")
	ErrInvalidTransition  = errors.New("invalid workflow transition")
	ErrTempOutOfRange     = errors.New("temperature reading out of tolerated range")
	ErrAdjacencyViolation = errors.New("adjacency violation: same-customer cargos must occupy contiguous slots")
	ErrCabinExclusivity   = errors.New("cabin exclusivity violation: power battery and PV modules cannot share a cabin")
	ErrCapacityExceeded   = errors.New("slot capacity exceeded")
	ErrProbeOffline       = errors.New("temperature probe offline")
	ErrNotCalibrated      = errors.New("probe not calibrated before arrival")
	ErrWaitlistEmpty      = errors.New("waitlist empty")
	ErrConflict           = errors.New("slot allocation conflict")
	ErrAlreadyExists      = errors.New("entity already exists")
)
