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
)

func (b *iosLocalBackend) SetLocation(_ context.Context, latitude, longitude float64) error {
	b.locationAccess.Lock()
	defer b.locationAccess.Unlock()
	if b.Closed() {
		return net.ErrClosed
	}
	if b.location == nil {
		b.location = C.swipt_local_location_create()
	}
	C.swipt_local_location_set(b.location, C.double(latitude), C.double(longitude))
	return nil
}

func (b *iosLocalBackend) ClearLocation(context.Context) error {
	b.locationAccess.Lock()
	defer b.locationAccess.Unlock()
	b.closeLocation()
	return nil
}

func (b *iosLocalBackend) closeLocation() {
	if b.location != nil {
		C.swipt_local_location_destroy(b.location)
		b.location = nil
	}
}
