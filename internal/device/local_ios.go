//go:build ios && cgo

package device

import (
	"context"
	"net"
	"sync/atomic"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
	"github.com/swipt-automation/swipt/internal/coredevice/diagnostics"
	"github.com/swipt-automation/swipt/internal/fault"
)

type iosLocalBackend struct {
	*localScreens
	localLocation
	logger    logger.ContextLogger
	info      coredevice.DeviceInfo
	backlight func() int32
	closed    atomic.Bool
}

func openLocalBackend(logger logger.ContextLogger, backlight func() int32) backend {
	return &iosLocalBackend{localScreens: newLocalScreens(), logger: logger, info: localDeviceInfo(), backlight: backlight}
}

func (b *iosLocalBackend) Info() coredevice.DeviceInfo {
	return b.info
}

func (b *iosLocalBackend) Closed() bool {
	return b.closed.Load()
}

func (b *iosLocalBackend) Err() error {
	return nil
}

func (b *iosLocalBackend) Close() error {
	b.closed.Store(true)
	b.end(nil, net.ErrClosed)
	b.closeLocation()
	return nil
}

func (b *iosLocalBackend) OpenAX(ctx context.Context, display func() int, pushed func(accessibility.Push)) (*accessibility.Client, error) {
	return accessibility.OpenLocal(ctx, display, pushed), nil
}

func (b *iosLocalBackend) AttachJIT(context.Context, uint64) (*debugserver.JIT, error) {
	return nil, E.Extend(fault.ErrUnsupported, "JIT cannot be enabled by Swipt running on the device itself")
}

func (b *iosLocalBackend) Battery(context.Context) (diagnostics.BatteryInfo, error) {
	return diagnostics.BatteryInfo{}, E.Extend(fault.ErrUnsupported, "battery telemetry is not implemented on the local backend")
}
