// Package config holds runtime configuration for the reefer scheduler.
package config

import (
	"os"
	"strconv"
	"time"
)

// Config groups all tunable runtime parameters.
type Config struct {
	// HTTPAddr is the listen address for the HTTP server.
	HTTPAddr string
	// CustomsDeadline is how long before departure customs documents
	// must be returned (Rule 4). Slots whose booking has not completed
	// the customs step by this point are released to the waitlist.
	CustomsDeadline time.Duration
	// PortChangeWindow is the maximum time allowed to regenerate a
	// lashing plan after a port rerouting event (Rule 5).
	PortChangeWindow time.Duration
	// MonitorInterval is how often the background monitor sweeps
	// pending temperature readings and probe-recovery deadlines.
	MonitorInterval time.Duration
	// SnapshotPath, when non-empty, enables JSON snapshot persistence.
	SnapshotPath string
	// SafetyTempThreshold is the maximum allowed deviation (°C) used
	// when synthesising a substitute monitoring curve after a probe
	// goes offline.
	SafetyTempThreshold float64
	// DefaultTolerance is the ±°C fluctuation that triggers a freeze
	// (Rule 1) when a cargo does not declare its own tolerance.
	DefaultTolerance float64
}

// Default returns a production-ready configuration listening on 52334.
func Default() Config {
	return Config{
		HTTPAddr:            ":52334",
		CustomsDeadline:     24 * time.Hour,
		PortChangeWindow:    30 * time.Minute,
		MonitorInterval:     30 * time.Second,
		SnapshotPath:        "",
		SafetyTempThreshold: 2.0,
		DefaultTolerance:    2.0,
	}
}

// Load reads configuration from environment variables, falling back to
// Default() for anything that is unset or unparsable.
func Load() Config {
	c := Default()
	if v := os.Getenv("REEFER_HTTP_ADDR"); v != "" {
		c.HTTPAddr = v
	}
	if v := os.Getenv("REEFER_SNAPSHOT_PATH"); v != "" {
		c.SnapshotPath = v
	}
	if v := os.Getenv("REEFER_CUSTOMS_DEADLINE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.CustomsDeadline = d
		}
	}
	if v := os.Getenv("REEFER_PORT_CHANGE_WINDOW"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.PortChangeWindow = d
		}
	}
	if v := os.Getenv("REEFER_MONITOR_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.MonitorInterval = d
		}
	}
	if v := os.Getenv("REEFER_SAFETY_THRESHOLD"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			c.SafetyTempThreshold = f
		}
	}
	if v := os.Getenv("REEFER_DEFAULT_TOLERANCE"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			c.DefaultTolerance = f
		}
	}
	return c
}
