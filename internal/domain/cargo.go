package domain

// CargoType enumerates the three temperature-sensitive goods handled by the
// scheduler.
type CargoType string

const (
	// CargoTypeEnergyStorage is 储能柜.
	CargoTypeEnergyStorage CargoType = "energy_storage"
	// CargoTypePowerBattery is 动力电池.
	CargoTypePowerBattery CargoType = "power_battery"
	// CargoTypePVModule is 光伏组件.
	CargoTypePVModule CargoType = "pv_module"
)

// AllCargoTypes lists the supported cargo types in stable order.
var AllCargoTypes = []CargoType{
	CargoTypeEnergyStorage,
	CargoTypePowerBattery,
	CargoTypePVModule,
}

// ConflictsWith reports whether two cargo types are forbidden from sharing a
// cabin (Rule 3). Power batteries and PV modules are mutually exclusive;
// energy storage cabinets may share a cabin with either.
func (t CargoType) ConflictsWith(other CargoType) bool {
	if t == CargoTypePowerBattery && other == CargoTypePVModule {
		return true
	}
	if t == CargoTypePVModule && other == CargoTypePowerBattery {
		return true
	}
	return false
}

// Cargo is a single line item of temperature-sensitive freight belonging to a
// customer.
type Cargo struct {
	ID          string    `json:"id"`
	CustomerID  string    `json:"customer_id"`
	Type        CargoType `json:"type"`
	TargetTempC float64   `json:"target_temp_c"`
	ToleranceC  float64   `json:"tolerance_c"`
	Pieces      int       `json:"pieces"`
	VolumeM3    float64   `json:"volume_m3"`
}

// EffectiveTolerance returns the cargo's tolerance, defaulting to 2°C when
// unset (Rule 1 baseline).
func (c Cargo) EffectiveTolerance(defaultTolerance float64) float64 {
	if c.ToleranceC <= 0 {
		return defaultTolerance
	}
	return c.ToleranceC
}

// TempRange returns the [low, high] target band for the cargo.
func (c Cargo) TempRange(defaultTolerance float64) (low, high float64) {
	tol := c.EffectiveTolerance(defaultTolerance)
	return c.TargetTempC - tol, c.TargetTempC + tol
}

// DeviationExceeds reports whether a monitored reading breaches the tolerated
// ± band (Rule 1). A breach freezes the cargo's slot.
func (c Cargo) DeviationExceeds(readingC float64, defaultTolerance float64) bool {
	tol := c.EffectiveTolerance(defaultTolerance)
	delta := readingC - c.TargetTempC
	if delta < 0 {
		delta = -delta
	}
	return delta > tol
}
