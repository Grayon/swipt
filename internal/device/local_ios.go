//go:build ios && cgo

package device

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
)

type iosLocalBackend struct {
	*localScreens
	logger logger.ContextLogger
	info   coredevice.DeviceInfo
	closed atomic.Bool

	locationAccess sync.Mutex
	location       unsafe.Pointer
}

func openLocalBackend(logger logger.ContextLogger) localBackend {
	return &iosLocalBackend{localScreens: newLocalScreens(), logger: logger, info: localDeviceInfo()}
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
	b.locationAccess.Lock()
	b.closeLocation()
	b.locationAccess.Unlock()
	return nil
}

func (b *iosLocalBackend) OpenAX(ctx context.Context, display func() int, pushed func(accessibility.Push)) (*accessibility.RemoteClient, error) {
	return accessibility.OpenLocal(ctx, display, pushed), nil
}
