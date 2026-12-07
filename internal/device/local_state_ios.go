//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation
#include <stdlib.h>
#include "local_state_ios.h"
*/
import "C"

import (
	"context"
	"runtime/cgo"
	"unsafe"

	E "github.com/sagernet/sing/common/exceptions"
)

//export goSwiptLocalNotify
func goSwiptLocalNotify(handle C.uintptr_t, name *C.char) {
	cgo.Handle(handle).Value().(func(string))(C.GoString(name))
}

// MKBGetDeviceLockState answers 0 unlocked, 1 locked, 2 locking, 3 disabled when no
// passcode is set, 6 extended lock, and negative error codes on failure (19A346
// MobileKeyBag 0x1978e45cc, SpringBoardFoundation).
func (b *iosLocalBackend) Locked(context.Context) (bool, error) {
	switch state := C.swipt_local_lock_state(); state {
	case 0, 3:
		return false, nil
	case 1, 2, 6:
		return true, nil
	default:
		return false, E.New("MKBGetDeviceLockState: ", state)
	}
}

func (b *iosLocalBackend) BacklightState(context.Context) (string, error) {
	return backlightName(b.backlight())
}

func (b *iosLocalBackend) ObserveNotifications(ctx context.Context, names []string, ready func(), notify func(name string)) error {
	handle := cgo.NewHandle(notify)
	defer handle.Delete()
	observer := C.swipt_local_notify_create()
	defer C.swipt_local_notify_stop(observer)
	for _, name := range names {
		cName := C.CString(name)
		status := C.swipt_local_notify_add(observer, C.uintptr_t(handle), cName)
		C.free(unsafe.Pointer(cName))
		if status != 0 {
			return E.New("observe ", name, ": notify status ", status)
		}
	}
	ready()
	<-ctx.Done()
	return context.Cause(ctx)
}
