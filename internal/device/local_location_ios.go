//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreLocation -framework Foundation
#include "local_location_ios.h"
*/
import "C"

import (
	"context"
	"net"
	"sync"
	"unsafe"
)

type localLocation struct {
	access  sync.Mutex
	closed  bool
	manager unsafe.Pointer
}

func (l *localLocation) SetLocation(_ context.Context, latitude, longitude float64) error {
	l.access.Lock()
	defer l.access.Unlock()
	if l.closed {
		return net.ErrClosed
	}
	if l.manager == nil {
		l.manager = C.swipt_local_location_create()
	}
	C.swipt_local_location_set(l.manager, C.double(latitude), C.double(longitude))
	return nil
}

func (l *localLocation) ClearLocation(context.Context) error {
	l.access.Lock()
	defer l.access.Unlock()
	l.release()
	return nil
}

func (l *localLocation) closeLocation() {
	l.access.Lock()
	defer l.access.Unlock()
	l.closed = true
	l.release()
}

func (l *localLocation) release() {
	if l.manager != nil {
		C.swipt_local_location_destroy(l.manager)
		l.manager = nil
	}
}
