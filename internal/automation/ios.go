//go:build !android && cgo

package automation

import (
	"context"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/version"
)

const (
	hostOS      = IOS
	springBoard = "com.apple.springboard"
)

type Device struct {
	phone       *device.Phone
	lease       *foregroundLease
	location    *locationSimulation
	appVersions *sync.Map
}

func NewDevice(phone *device.Phone, dialogApp string) Device {
	return Device{
		phone: phone, lease: &foregroundLease{phone: phone, app: dialogApp},
		location: &locationSimulation{changed: make(chan struct{})}, appVersions: &sync.Map{},
	}
}

var deviceFailures = map[string][]error{
	"UnavailableError": {device.ErrLocked, device.ErrStalled, accessibility.ErrStalled},
	"NotFoundError":    {accessibility.ErrGone},
	"AbortError":       {ErrDismissed},
}

var deviceOperations = map[string]operationFunc{
	"dialog":         presentDialog,
	"device.info":    deviceInfo,
	"device.battery": deviceBattery,
	"device.state":   deviceState,
	"device.unlock": screenAction(func(ctx context.Context, phone *device.Phone, _ *operation) error {
		return phone.Unlock(ctx)
	}),
	"device.installedApplications": deviceApps,
	"device.applicationIcon":       deviceAppIcon,
	"device.launchApplication":     screenAction(deviceLaunch),
	"device.pasteboard":            deviceClipboard,
	"device.setPasteboard":         deviceSetClipboard,
	"device.setSimulatedLocation":  deviceSetLocation,
	"device.enableJIT":             deviceEnableJIT,
	"input.tap":                    screenAction(deviceTap),
	"input.swipe":                  screenAction(deviceGesture),
	"input.drag":                   screenAction(deviceGesture),
	"input.pinch":                  screenAction(devicePinch),
	"input.touch":                  screenAction(deviceTouch),
	"input.pressKey":               screenAction(devicePressKey),
	"input.button":                 screenAction(deviceButton),
	"accessibility.snapshot":       uiSnapshot,
	"accessibility.find":           uiFind,
	"accessibility.changed":        uiChanged,
	"accessibility.setText":        screenAction(uiSetText),
	"accessibility.perform":        screenAction(uiPerform),
	"accessibility.tap":            screenAction(uiTap),
	"process.list":                 processList,
	"process.kill":                 processKill,
}

var deviceSubscriptions = map[string]subscriptionFunc{
	"device.state":             watchDeviceState,
	"device.applicationEvents": watchApplicationEvents,
	"process.resourceUsage":    watchResourceUsage,
}

var retriedOperations = []string{
	"device.info", "device.battery", "device.state", "device.installedApplications", "device.applicationIcon", "device.pasteboard", "process.list",
	"accessibility.snapshot", "accessibility.find", "accessibility.changed",
}

type connectionWatch struct {
	phone *device.Phone
}

func (w connectionWatch) interrupted(since time.Time) bool {
	return w.phone != nil && w.phone.Interrupted(since)
}

func (w connectionWatch) dropCause() error {
	if w.phone == nil {
		return nil
	}
	return w.phone.DropCause()
}

func (o *operation) phone() *device.Phone {
	o.connection.phone = o.engine.host.options.Device.phone
	return o.connection.phone
}

func (o *operation) screen(ctx context.Context) (*device.Phone, error) {
	if err := o.engine.host.options.Device.lease.wait(ctx); err != nil {
		return nil, err
	}
	return o.phone(), nil
}

func screenAction(act func(ctx context.Context, phone *device.Phone, call *operation) error) operationFunc {
	return func(ctx context.Context, call *operation) (any, error) {
		phone, err := call.screen(ctx)
		if err != nil {
			return nil, err
		}
		return nil, act(ctx, phone, call)
	}
}

func (c *GraphicsCall) Screenshot(int) ([]byte, float64, error) {
	capture := func() ([]byte, float64, error) {
		phone, err := c.call.screen(c.ctx)
		if err != nil {
			return nil, 0, err
		}
		return phone.Capture(c.ctx)
	}
	attempted := time.Now()
	data, scale, err := capture()
	if c.call.dropped(c.ctx, err, attempted) {
		attempted = time.Now()
		data, scale, err = capture()
	}
	if c.call.dropped(c.ctx, err, attempted) {
		err = c.call.droppedError(err, "during the screenshot")
	}
	return data, scale, err
}

func (e *PlatformIncompatibleError) Error() string {
	switch {
	case e.Either && e.Minimum != "":
		return "the swiplet requires iOS " + e.Minimum + " or later, or a jailbroken device, and this device runs iOS " + e.Version
	case e.Jailbroken && e.Minimum != "":
		return "the swiplet requires a jailbroken device running iOS " + e.Minimum + " or later"
	case e.Jailbroken && e.Below != "":
		return "the swiplet requires a jailbroken device running an iOS version earlier than " + e.Below
	case e.Jailbroken:
		return "the swiplet requires a jailbroken device"
	case e.Below != "":
		return "the swiplet requires an iOS version earlier than " + e.Below + ", and this device runs iOS " + e.Version
	default:
		return "the swiplet requires iOS " + e.Minimum + " or later, and this device runs iOS " + e.Version
	}
}

func iosVersionMatches(current version.Version, condition Condition) bool {
	if condition.MinimumVersion != "" {
		if minimum, ok := version.Parse(condition.MinimumVersion); ok && !current.AtLeast(minimum) {
			return false
		}
	}
	if condition.BelowVersion != "" {
		if below, ok := version.Parse(condition.BelowVersion); ok && current.AtLeast(below) {
			return false
		}
	}
	return true
}

func (h *Host) checkOSVersion(platform Platform) error {
	if len(platform.Conditions) == 0 {
		return nil
	}
	environment := h.options.Environment()
	if environment.OSVersion == "" {
		return nil
	}
	current, ok := version.Parse(environment.OSVersion)
	if !ok {
		return nil
	}
	var (
		jailbreakWouldWork bool
		smallestUpgrade    string
		smallestUpgradeVer version.Version
		largestBelow       string
		largestBelowVer    version.Version
		jbSmallestMin      string
		jbSmallestMinVer   version.Version
		jbLargestBelow     string
		jbLargestBelowVer  version.Version
	)
	for _, condition := range platform.Conditions {
		verOK := iosVersionMatches(current, condition)
		if verOK && (!condition.Jailbroken || environment.Jailbroken) {
			return nil
		}
		if condition.Jailbroken && !environment.Jailbroken {
			if verOK {
				jailbreakWouldWork = true
				continue
			}
			if condition.BelowVersion == "" {
				if minVer, valid := version.Parse(condition.MinimumVersion); valid && (jbSmallestMin == "" || jbSmallestMinVer.AtLeast(minVer)) {
					jbSmallestMin, jbSmallestMinVer = condition.MinimumVersion, minVer
				}
			} else if belowVer, valid := version.Parse(condition.BelowVersion); valid {
				if minVer, minValid := version.Parse(condition.MinimumVersion); minValid && !current.AtLeast(minVer) {
					if jbSmallestMin == "" || jbSmallestMinVer.AtLeast(minVer) {
						jbSmallestMin, jbSmallestMinVer = condition.MinimumVersion, minVer
					}
				} else if jbLargestBelow == "" || belowVer.AtLeast(jbLargestBelowVer) {
					jbLargestBelow, jbLargestBelowVer = condition.BelowVersion, belowVer
				}
			}
			continue
		}
		if condition.BelowVersion != "" {
			if belowVer, valid := version.Parse(condition.BelowVersion); valid && current.AtLeast(belowVer) {
				if largestBelow == "" || belowVer.AtLeast(largestBelowVer) {
					largestBelow, largestBelowVer = condition.BelowVersion, belowVer
				}
				continue
			}
		}
		if minVer, valid := version.Parse(condition.MinimumVersion); valid && (smallestUpgrade == "" || smallestUpgradeVer.AtLeast(minVer)) {
			smallestUpgrade, smallestUpgradeVer = condition.MinimumVersion, minVer
		}
	}
	switch {
	case smallestUpgrade != "" && jailbreakWouldWork:
		return &PlatformIncompatibleError{Minimum: smallestUpgrade, Jailbroken: true, Either: true, Version: environment.OSVersion}
	case smallestUpgrade != "":
		return &PlatformIncompatibleError{Minimum: smallestUpgrade, Version: environment.OSVersion}
	case jailbreakWouldWork:
		return &PlatformIncompatibleError{Jailbroken: true, Version: environment.OSVersion}
	case largestBelow != "":
		return &PlatformIncompatibleError{Below: largestBelow, Version: environment.OSVersion}
	case jbSmallestMin != "":
		return &PlatformIncompatibleError{Minimum: jbSmallestMin, Jailbroken: true, Version: environment.OSVersion}
	default:
		return &PlatformIncompatibleError{Below: jbLargestBelow, Jailbroken: true, Version: environment.OSVersion}
	}
}
