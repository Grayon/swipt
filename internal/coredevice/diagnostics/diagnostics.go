package diagnostics

import (
	"context"
	"fmt"
	"math"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice"
)

const (
	// Service is the CoreDevice RSD shim for com.apple.mobile.diagnostics_relay.
	Service = "com.apple.mobile.diagnostics_relay.shim.remote"

	entryClassSmartBattery = "AppleSmartBattery"
)

type UsbPowerProfile struct {
	Index        int `json:"index"`
	MaxVoltageMv int `json:"maxVoltageMv"`
	MaxCurrentMa int `json:"maxCurrentMa"`
	MaxWatts     int `json:"maxWatts"`
}

type PowerAdapterInfo struct {
	Connected          bool              `json:"connected"`
	Wireless           bool              `json:"wireless"`
	Description        string            `json:"description,omitempty"`
	Name               string            `json:"name,omitempty"`
	Manufacturer       string            `json:"manufacturer,omitempty"`
	Watts              *int              `json:"watts,omitempty"`
	VoltageMv          *int              `json:"voltageMv,omitempty"`
	CurrentMa          *int              `json:"currentMa,omitempty"`
	PowerTier          *int              `json:"powerTier,omitempty"`
	FamilyCode         *int64            `json:"familyCode,omitempty"`
	ActiveProfileIndex *int              `json:"activeProfileIndex,omitempty"`
	Profiles           []UsbPowerProfile `json:"profiles,omitempty"`
}

type PowerTelemetry struct {
	SystemPowerInMw         *int64 `json:"systemPowerInMw,omitempty"`
	SystemVoltageInMv       *int64 `json:"systemVoltageInMv,omitempty"`
	SystemCurrentInMa       *int64 `json:"systemCurrentInMa,omitempty"`
	BatteryPowerMw          *int64 `json:"batteryPowerMw,omitempty"`
	SystemLoadMw            *int64 `json:"systemLoadMw,omitempty"`
	AdapterEfficiencyLossMw *int64 `json:"adapterEfficiencyLossMw,omitempty"`
	WallEnergyEstimateMw    *int64 `json:"wallEnergyEstimateMw,omitempty"`
}

type BatteryInfo struct {
	Level                    int               `json:"level"`
	Charging                 bool              `json:"charging"`
	ExternalConnected        bool              `json:"externalConnected"`
	FullyCharged             bool              `json:"fullyCharged"`
	VoltageMv                int64             `json:"voltageMv"`
	AmperageMa               int64             `json:"amperageMa"`
	InstantAmperageMa        int64             `json:"instantAmperageMa"`
	InstantBatteryPowerMw    int64             `json:"instantBatteryPowerMw"`
	BatteryDataPowerMw       *int64            `json:"batteryDataPowerMw,omitempty"`
	CycleCount               *int              `json:"cycleCount,omitempty"`
	CurrentCapacityMah       *int64            `json:"currentCapacityMah,omitempty"`
	FullChargeCapacityMah    *int64            `json:"fullChargeCapacityMah,omitempty"`
	DesignCapacityMah        *int64            `json:"designCapacityMah,omitempty"`
	NominalChargeCapacityMah *int64            `json:"nominalChargeCapacityMah,omitempty"`
	HealthPercent            *float64          `json:"healthPercent,omitempty"`
	TimeRemainingMinutes     *int64            `json:"timeRemainingMinutes,omitempty"`
	NotChargingReason        *int64            `json:"notChargingReason,omitempty"`
	SlowChargingReason       *int64            `json:"slowChargingReason,omitempty"`
	ThermallyLimitedSeconds  *int64            `json:"thermallyLimitedSeconds,omitempty"`
	UpdatedAt                *int64            `json:"updatedAt,omitempty"`
	Adapter                  *PowerAdapterInfo `json:"adapter,omitempty"`
	Telemetry                *PowerTelemetry   `json:"telemetry,omitempty"`
}

// IORegistry queries a read-only IORegistry entry via diagnostics_relay.
func IORegistry(ctx context.Context, device *coredevice.Device, entryClass, entryName string) (map[string]any, error) {
	if entryClass == "" && entryName == "" {
		return nil, E.New("diagnostics: either entryClass or entryName is required")
	}
	conn, err := device.DialShim(ctx, Service)
	if err != nil {
		return nil, E.Cause(err, "diagnostics: connect to ", Service)
	}
	defer func() {
		_ = conn.Send(map[string]any{"Request": "Goodbye"})
		_ = conn.Close()
	}()
	request := map[string]any{"Request": "IORegistry"}
	if entryClass != "" {
		request["EntryClass"] = entryClass
	}
	if entryName != "" {
		request["EntryName"] = entryName
	}
	reply, err := conn.Request(ctx, request)
	if err != nil {
		return nil, E.Cause(err, "diagnostics: read IORegistry")
	}
	if status, _ := reply["Status"].(string); status != "Success" {
		if message, failed := reply["Error"]; failed {
			return nil, E.New("diagnostics: IORegistry failed: ", fmt.Sprint(message))
		}
		return nil, E.New("diagnostics: IORegistry returned status ", fmt.Sprint(reply["Status"]))
	}
	diag, _ := reply["Diagnostics"].(map[string]any)
	ioreg, ok := diag["IORegistry"].(map[string]any)
	if !ok || len(ioreg) == 0 {
		return nil, E.New("diagnostics: empty IORegistry response")
	}
	return ioreg, nil
}

func Battery(ctx context.Context, device *coredevice.Device) (BatteryInfo, error) {
	ioreg, err := IORegistry(ctx, device, entryClassSmartBattery, "")
	if err != nil {
		return BatteryInfo{}, E.Cause(err, "read battery telemetry")
	}
	return ParseSmartBattery(ioreg), nil
}

func ParseSmartBattery(ioreg map[string]any) BatteryInfo {
	level, _ := int64Of(ioreg, "CurrentCapacity")
	voltage, _ := int64Of(ioreg, "Voltage")
	if voltage == 0 {
		voltage, _ = int64Of(ioreg, "AppleRawBatteryVoltage")
	}
	amperage, _ := int64Of(ioreg, "Amperage")
	instantAmperage, hasInstant := int64Of(ioreg, "InstantAmperage")
	if !hasInstant {
		instantAmperage = amperage
	}
	instantPower := int64(math.Round(float64(voltage) * float64(instantAmperage) / 1000.0))

	info := BatteryInfo{
		Level:                 int(level),
		Charging:              boolOf(ioreg, "IsCharging"),
		ExternalConnected:     boolOf(ioreg, "ExternalConnected"),
		FullyCharged:          boolOf(ioreg, "FullyCharged"),
		VoltageMv:             voltage,
		AmperageMa:            amperage,
		InstantAmperageMa:     instantAmperage,
		InstantBatteryPowerMw: instantPower,
		CycleCount:            intPtr(ioreg, "CycleCount"),
		TimeRemainingMinutes:  int64Ptr(ioreg, "TimeRemaining"),
		UpdatedAt:             int64Ptr(ioreg, "UpdateTime"),
	}

	if data, ok := ioreg["BatteryData"].(map[string]any); ok {
		info.BatteryDataPowerMw = int64Ptr(data, "BatteryPower")
		info.CurrentCapacityMah = firstInt64Ptr(data, "AppleRawCurrentCapacity", "RemainingCapacity", "TrueRemainingCapacity")
		info.FullChargeCapacityMah = firstInt64Ptr(data, "FullChargeCapacity", "AppleRawMaxCapacity")
		info.DesignCapacityMah = int64Ptr(data, "DesignCapacity")
		info.NominalChargeCapacityMah = int64Ptr(data, "NominalChargeCapacity")
		if info.FullChargeCapacityMah != nil && info.DesignCapacityMah != nil && *info.DesignCapacityMah > 0 {
			health := math.Round(float64(*info.FullChargeCapacityMah)/float64(*info.DesignCapacityMah)*1000.0) / 10.0
			info.HealthPercent = &health
		}
	}

	if charger, ok := ioreg["ChargerData"].(map[string]any); ok {
		info.NotChargingReason = int64Ptr(charger, "NotChargingReason")
		info.SlowChargingReason = int64Ptr(charger, "SlowChargingReason")
		info.ThermallyLimitedSeconds = int64Ptr(charger, "TimeChargingThermallyLimited")
	}

	if rawAdapter, ok := ioreg["AdapterDetails"].(map[string]any); ok {
		adapter := parseAdapter(rawAdapter, info.ExternalConnected)
		info.Adapter = &adapter
	}

	if rawTelemetry, ok := ioreg["PowerTelemetryData"].(map[string]any); ok {
		telemetry := PowerTelemetry{
			SystemPowerInMw:         int64Ptr(rawTelemetry, "SystemPowerIn"),
			SystemVoltageInMv:       int64Ptr(rawTelemetry, "SystemVoltageIn"),
			SystemCurrentInMa:       int64Ptr(rawTelemetry, "SystemCurrentIn"),
			BatteryPowerMw:          int64Ptr(rawTelemetry, "BatteryPower"),
			SystemLoadMw:            int64Ptr(rawTelemetry, "SystemLoad"),
			AdapterEfficiencyLossMw: int64Ptr(rawTelemetry, "AdapterEfficiencyLoss"),
			WallEnergyEstimateMw:    int64Ptr(rawTelemetry, "WallEnergyEstimate"),
		}
		info.Telemetry = &telemetry
	}

	return info
}

func parseAdapter(raw map[string]any, externalConnected bool) PowerAdapterInfo {
	adapter := PowerAdapterInfo{
		Connected:          externalConnected,
		Wireless:           boolOf(raw, "IsWireless"),
		Description:        stringOf(raw, "Description"),
		Name:               stringOf(raw, "Name"),
		Manufacturer:       stringOf(raw, "Manufacturer"),
		Watts:              intPtr(raw, "Watts"),
		VoltageMv:          intPtr(raw, "AdapterVoltage"),
		CurrentMa:          intPtr(raw, "Current"),
		PowerTier:          intPtr(raw, "AdapterPowerTier"),
		FamilyCode:         int64Ptr(raw, "FamilyCode"),
		ActiveProfileIndex: intPtr(raw, "UsbHvcHvcIndex"),
	}
	if menu, ok := raw["UsbHvcMenu"].([]any); ok && len(menu) > 0 {
		profiles := make([]UsbPowerProfile, 0, len(menu))
		for _, item := range menu {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			index, hasIndex := int64Of(entry, "Index")
			voltage, hasVoltage := int64Of(entry, "MaxVoltage")
			current, hasCurrent := int64Of(entry, "MaxCurrent")
			if !hasIndex || !hasVoltage || !hasCurrent {
				continue
			}
			watts := int(math.Round(float64(voltage) * float64(current) / 1_000_000.0))
			profiles = append(profiles, UsbPowerProfile{
				Index:        int(index),
				MaxVoltageMv: int(voltage),
				MaxCurrentMa: int(current),
				MaxWatts:     watts,
			})
		}
		if len(profiles) > 0 {
			adapter.Profiles = profiles
		}
	}
	return adapter
}

func int64Of(m map[string]any, key string) (int64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case uint64:
		return int64(n), true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case uint32:
		return int64(n), true
	case float64:
		return int64(n), true
	default:
		return 0, false
	}
}

func int64Ptr(m map[string]any, key string) *int64 {
	v, ok := int64Of(m, key)
	if !ok {
		return nil
	}
	return &v
}

func firstInt64Ptr(m map[string]any, keys ...string) *int64 {
	for _, k := range keys {
		if ptr := int64Ptr(m, k); ptr != nil {
			return ptr
		}
	}
	return nil
}

func intPtr(m map[string]any, key string) *int {
	v, ok := int64Of(m, key)
	if !ok {
		return nil
	}
	i := int(v)
	return &i
}

func boolOf(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case int64:
		return b != 0
	case uint64:
		return b != 0
	case int:
		return b != 0
	default:
		return false
	}
}

func stringOf(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}
