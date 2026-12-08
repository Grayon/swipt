package device

import (
	"context"
	"syscall"
	"time"

	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/coredevice/diagnostics"
	"github.com/swipt-automation/swipt/internal/coredevice/display"
	"github.com/swipt-automation/swipt/internal/coredevice/hid"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
	"github.com/swipt-automation/swipt/internal/coredevice/pasteboard"
	"github.com/swipt-automation/swipt/internal/screen"
)

type hidInput interface {
	PrepareTouches(ctx context.Context) error
	PrepareKeyboard(ctx context.Context) error
	SetTouches(ctx context.Context, touches []hid.Touch, edge hid.Edge) error
	LiftTouches(ctx context.Context, touches []hid.Touch) error
	KeyDown(ctx context.Context, usage uint8) error
	KeyUp(ctx context.Context, usage uint8) error
	PressButton(ctx context.Context, button hid.Button) error
	ReleaseAll(ctx context.Context) error
	Close() error
}

type pasteboardClient interface {
	Read(ctx context.Context) (pasteboard.Snapshot, error)
	Watch(ctx context.Context, changed func(pasteboard.Snapshot)) error
	WriteText(ctx context.Context, text string, written func(error)) error
	WriteImage(ctx context.Context, imageType string, data []byte, written func(error)) error
	Clear(ctx context.Context, written func(error)) error
}

type sysmonStream interface {
	Samples() <-chan instruments.UsageSample
	Done() <-chan struct{}
	Err() error
	Close() error
}

type foregroundDriver interface {
	track(ctx context.Context)
	readFrontmost(ctx context.Context) (frontApplication, error)
	isForeground(ctx context.Context, pid uint64) (bool, error)
	bundleOf(pid uint64) string
	close()
}

type axDaemon interface {
	AXDaemon(ctx context.Context) (uint64, error)
}

type backend interface {
	Info() coredevice.DeviceInfo
	Battery(ctx context.Context) (diagnostics.BatteryInfo, error)
	Language(ctx context.Context) (string, error)
	TimeZone(ctx context.Context) (string, error)
	Closed() bool
	Err() error
	Close() error

	Displays(ctx context.Context) ([]display.DisplayInfo, error)
	BacklightState(ctx context.Context) (string, error)
	Locked(ctx context.Context) (bool, error)
	ObserveNotifications(ctx context.Context, names []string, ready func(), notify func(name string)) error

	NewHID(display func() int, mode hid.KeyboardMode) hidInput
	NewPasteboard(ctx context.Context) pasteboardClient
	OpenAX(ctx context.Context, display func() int, pushed func(accessibility.Push)) (*accessibility.Client, error)
	CaptureScreenshot(ctx context.Context, shown display.DisplayInfo) ([]byte, error)
	OpenScreenStream(ctx context.Context, streams *screenStreams, options screen.Options, consumer screen.Consumer) (screen.Stream, error)
	StartVideo(ctx context.Context, options display.StreamOptions) (*display.Stream, error)
	StartAudio(ctx context.Context, options display.StreamOptions) (*display.Stream, error)

	ListApps(ctx context.Context) ([]apps.App, error)
	AppIcon(ctx context.Context, bundleID string) ([]byte, error)
	LaunchApp(ctx context.Context, bundleID, payloadURL string, restart, animated bool) error
	NewForeground(f *foreground) foregroundDriver

	ListProcesses(ctx context.Context) ([]apps.Process, error)
	SignalProcess(ctx context.Context, pid uint64, signal syscall.Signal) (running bool, err error)
	OpenSysmon(ctx context.Context, interval time.Duration, processAttributes, systemAttributes []string) (sysmonStream, error)
	AttachJIT(ctx context.Context, pid uint64) (*debugserver.JIT, error)

	SetLocation(ctx context.Context, latitude, longitude float64) error
	ClearLocation(ctx context.Context) error
}
