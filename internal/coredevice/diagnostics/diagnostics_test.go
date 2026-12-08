package diagnostics

import "testing"

func TestParseSmartBatteryWiredPD(t *testing.T) {
	raw := map[string]any{
		"CurrentCapacity":   uint64(54),
		"IsCharging":        true,
		"ExternalConnected": true,
		"FullyCharged":      false,
		"Voltage":           uint64(4120),
		"Amperage":          int64(4500),
		"InstantAmperage":   int64(4610),
		"CycleCount":        uint64(429),
		"TimeRemaining":     uint64(25),
		"UpdateTime":        uint64(1796146823),
		"BatteryData": map[string]any{
			"AppleRawCurrentCapacity": uint64(1560),
			"FullChargeCapacity":      uint64(2889),
			"DesignCapacity":          uint64(3116),
			"NominalChargeCapacity":   uint64(2858),
			"BatteryPower":            int64(18993),
		},
		"ChargerData": map[string]any{
			"NotChargingReason":            uint64(0),
			"SlowChargingReason":           uint64(0),
			"TimeChargingThermallyLimited": uint64(0),
		},
		"AdapterDetails": map[string]any{
			"IsWireless":       false,
			"Description":      "pd charger",
			"Name":             "96W USB-C Power Adapter",
			"Manufacturer":     "Apple Inc.",
			"Watts":            uint64(45),
			"AdapterVoltage":   uint64(15000),
			"Current":          uint64(3000),
			"AdapterPowerTier": uint64(2),
			"FamilyCode":       int64(-536854518),
			"UsbHvcHvcIndex":   uint64(2),
			"UsbHvcMenu": []any{
				map[string]any{"Index": uint64(0), "MaxVoltage": uint64(5000), "MaxCurrent": uint64(3000)},
				map[string]any{"Index": uint64(1), "MaxVoltage": uint64(9000), "MaxCurrent": uint64(3000)},
				map[string]any{"Index": uint64(2), "MaxVoltage": uint64(15000), "MaxCurrent": uint64(3000)},
			},
		},
		"PowerTelemetryData": map[string]any{
			"SystemPowerIn":         uint64(21500),
			"SystemVoltageIn":       uint64(14950),
			"SystemCurrentIn":       uint64(1438),
			"BatteryPower":          int64(18800),
			"SystemLoad":            uint64(1800),
			"AdapterEfficiencyLoss": uint64(900),
			"WallEnergyEstimate":    uint64(23000),
		},
	}

	got := ParseSmartBattery(raw)
	if got.Level != 54 || !got.Charging || !got.ExternalConnected {
		t.Fatalf("unexpected basic fields: %+v", got)
	}
	if got.InstantBatteryPowerMw != 18993 {
		t.Fatalf("InstantBatteryPowerMw = %d, want 18993", got.InstantBatteryPowerMw)
	}
	if got.HealthPercent == nil || *got.HealthPercent != 92.7 {
		t.Fatalf("HealthPercent = %v, want 92.7", got.HealthPercent)
	}
	if got.Adapter == nil || got.Adapter.Wireless || len(got.Adapter.Profiles) != 3 {
		t.Fatalf("unexpected adapter: %+v", got.Adapter)
	}
	if got.Adapter.ActiveProfileIndex == nil || *got.Adapter.ActiveProfileIndex != 2 {
		t.Fatalf("ActiveProfileIndex = %v, want 2", got.Adapter.ActiveProfileIndex)
	}
	if got.Adapter.Profiles[2].MaxWatts != 45 {
		t.Fatalf("profile[2].MaxWatts = %d, want 45", got.Adapter.Profiles[2].MaxWatts)
	}
	if got.Telemetry == nil || *got.Telemetry.SystemPowerInMw != 21500 {
		t.Fatalf("unexpected telemetry: %+v", got.Telemetry)
	}
}

func TestParseSmartBatteryDischarging(t *testing.T) {
	raw := map[string]any{
		"CurrentCapacity":   uint64(70),
		"IsCharging":        false,
		"ExternalConnected": false,
		"Voltage":           uint64(4096),
		"Amperage":          int64(-146),
		"InstantAmperage":   int64(-89),
		"PowerTelemetryData": map[string]any{
			"BatteryPower": int64(-376),
			"SystemLoad":   uint64(376),
		},
	}

	got := ParseSmartBattery(raw)
	if got.Charging || got.ExternalConnected {
		t.Fatalf("expected discharging, got %+v", got)
	}
	if got.InstantBatteryPowerMw != -365 {
		t.Fatalf("InstantBatteryPowerMw = %d, want -365", got.InstantBatteryPowerMw)
	}
	if got.Telemetry == nil || *got.Telemetry.BatteryPowerMw != -376 {
		t.Fatalf("unexpected telemetry: %+v", got.Telemetry)
	}
}
