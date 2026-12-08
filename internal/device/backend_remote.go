package device

import (
	"context"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/coredevice/diagnostics"
	"github.com/swipt-automation/swipt/internal/coredevice/display"
	"github.com/swipt-automation/swipt/internal/coredevice/hid"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
	"github.com/swipt-automation/swipt/internal/coredevice/pasteboard"
	"github.com/swipt-automation/swipt/internal/coredevice/springboard"
)

// The remote notification proxy relays any Darwin notification it is asked to
// observe, such as com.apple.system.config.network_change (iOS 27.2 24B115).
const notificationProxyService = "com.apple.mobile.notification_proxy.shim.remote"

type remoteBackend struct {
	*coredevice.Device
	owner       context.Context
	cancelOwner context.CancelCauseFunc
	logger      logger.ContextLogger
	display     *display.Client
	backlight   func() int32

	captureAccess sync.Mutex

	lockAccess sync.Mutex
	lockState  *coredevice.LockStateConn

	locationAccess sync.Mutex
	location       *instruments.Location
}

func newRemoteBackend(device *coredevice.Device, logger logger.ContextLogger, backlight func() int32) *remoteBackend {
	owner, cancelOwner := context.WithCancelCause(context.Background())
	go func() {
		select {
		case <-device.Done():
			cancelOwner(device.Err())
		case <-owner.Done():
		}
	}()
	return &remoteBackend{
		Device: device, owner: owner, cancelOwner: cancelOwner, logger: logger,
		display: display.New(owner, device, logger), backlight: backlight,
	}
}

func (b *remoteBackend) Close() error {
	b.cancelOwner(context.Canceled)
	b.locationAccess.Lock()
	b.closeLocation()
	b.locationAccess.Unlock()
	b.lockAccess.Lock()
	if b.lockState != nil {
		b.lockState.Close()
		b.lockState = nil
	}
	b.lockAccess.Unlock()
	return b.Device.Close()
}

func (b *remoteBackend) Displays(ctx context.Context) ([]display.DisplayInfo, error) {
	return b.display.Displays(ctx)
}

func (b *remoteBackend) StartVideo(ctx context.Context, options display.StreamOptions) (*display.Stream, error) {
	return b.display.StartVideo(ctx, options)
}

func (b *remoteBackend) StartAudio(ctx context.Context, options display.StreamOptions) (*display.Stream, error) {
	return b.display.StartAudio(ctx, options)
}

func (b *remoteBackend) BacklightState(ctx context.Context) (string, error) {
	if b.backlight != nil {
		return backlightName(b.backlight())
	}
	return b.display.BacklightState(ctx)
}

func (b *remoteBackend) Locked(ctx context.Context) (bool, error) {
	b.lockAccess.Lock()
	defer b.lockAccess.Unlock()
	for {
		reused := b.lockState != nil
		if !reused {
			conn, err := b.DialLockState(ctx)
			if err != nil {
				return false, err
			}
			b.lockState = conn
		}
		state, err := b.lockState.LockState(ctx)
		if err == nil {
			return state.PasscodeRequired, nil
		}
		b.lockState.Close()
		b.lockState = nil
		if !reused || ctx.Err() != nil {
			return false, err
		}
	}
}

func (b *remoteBackend) ObserveNotifications(ctx context.Context, names []string, ready func(), notify func(name string)) error {
	conn, err := b.DialShim(ctx, notificationProxyService)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer conn.Close()
	for _, name := range names {
		if err = conn.Send(map[string]any{"Command": "ObserveNotification", "Name": name}); err != nil {
			return E.Cause(err, "observe ", name)
		}
	}
	ready()
	for {
		message, err := conn.Receive()
		if err != nil {
			return err
		}
		switch message["Command"] {
		case "RelayNotification":
			name, _ := message["Name"].(string)
			notify(name)
		case "ProxyDeath":
			return E.New("the notification proxy stopped")
		}
	}
}

func (b *remoteBackend) NewHID(display func() int, mode hid.KeyboardMode) hidInput {
	return hid.New(b.owner, b.Device, b.logger, display, mode)
}

func (b *remoteBackend) NewPasteboard(ctx context.Context) pasteboardClient {
	return pasteboard.New(ctx, b.Device, b.logger)
}

func (b *remoteBackend) OpenAX(ctx context.Context, display func() int, pushed func(accessibility.Push)) (*accessibility.Client, error) {
	return accessibility.DialRemote(ctx, b.owner, b.Device, display, pushed)
}

func (b *remoteBackend) AXDaemon(ctx context.Context) (uint64, error) {
	processes, err := apps.Processes(ctx, b.Device)
	if err != nil {
		return 0, err
	}
	return common.Find(processes, func(it apps.Process) bool {
		return strings.HasSuffix(it.Executable, "/AccessibilityAudit.framework/Support/axauditd")
	}).PID, nil
}

func (b *remoteBackend) ListApps(ctx context.Context) ([]apps.App, error) {
	return apps.List(ctx, b.Device)
}

func (b *remoteBackend) AppIcon(ctx context.Context, bundleID string) ([]byte, error) {
	return springboard.IconPNG(ctx, b.Device, bundleID)
}

func (b *remoteBackend) LaunchApp(ctx context.Context, bundleID, payloadURL string, restart, animated bool) error {
	return apps.Launch(ctx, b.Device, bundleID, payloadURL, nil, restart, animated)
}

func (b *remoteBackend) NewForeground(f *foreground) foregroundDriver {
	return &remoteForeground{
		foreground: f, device: b.Device, paths: make(map[uint64]string), focal: make(map[uint64]focalApp),
		roles: make(map[uint64]uint64), wake: make(chan struct{}, 1),
	}
}

func (b *remoteBackend) ListProcesses(ctx context.Context) ([]apps.Process, error) {
	return apps.Processes(ctx, b.Device)
}

func (b *remoteBackend) SignalProcess(ctx context.Context, pid uint64, signal syscall.Signal) (bool, error) {
	return apps.Signal(ctx, b.Device, pid, signal)
}

func (b *remoteBackend) OpenSysmon(ctx context.Context, interval time.Duration, processAttributes, systemAttributes []string) (sysmonStream, error) {
	tap, err := instruments.DialSysmon(ctx, ctx, b.Device, interval, processAttributes, systemAttributes)
	if err != nil {
		return nil, err
	}
	return tap, nil
}

func (b *remoteBackend) AttachJIT(ctx context.Context, pid uint64) (*debugserver.JIT, error) {
	return debugserver.AttachJIT(ctx, b.Device, pid)
}

func (b *remoteBackend) Battery(ctx context.Context) (diagnostics.BatteryInfo, error) {
	return diagnostics.Battery(ctx, b.Device)
}

func (b *remoteBackend) SetLocation(ctx context.Context, latitude, longitude float64) error {
	b.locationAccess.Lock()
	defer b.locationAccess.Unlock()
	if b.location != nil && b.location.Err() != nil {
		b.closeLocation()
	}
	if b.location == nil {
		location, err := instruments.DialLocation(ctx, b.owner, b.Device)
		if err != nil {
			return err
		}
		b.location = location
	}
	if err := b.location.Set(ctx, latitude, longitude); err != nil {
		b.closeLocation()
		return err
	}
	return nil
}

// DTLocationSimulationService stops the simulation when its channel disconnects
// (DVTInstrumentsFoundation 24B5110a, -[DTLocationSimulationService initWithChannel:]).
func (b *remoteBackend) ClearLocation(ctx context.Context) error {
	b.locationAccess.Lock()
	defer b.locationAccess.Unlock()
	if b.location == nil || b.location.Err() != nil {
		b.closeLocation()
		return nil
	}
	err := b.location.Clear(ctx)
	b.closeLocation()
	return err
}

func (b *remoteBackend) closeLocation() {
	if b.location == nil {
		return
	}
	if err := b.location.Close(); err != nil {
		b.logger.Debug(E.Cause(err, "close the location simulation"))
	}
	b.location = nil
}
