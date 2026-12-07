//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation
#include "local_state_ios.h"
*/
import "C"

import (
	"context"
	"runtime/cgo"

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
	switch state := int(C.swipt_local_lock_state()); state {
	case 0, 3:
		return false, nil
	case 1, 2, 6:
		return true, nil
	default:
		if state < 0 {
			return false, E.New("MKBGetDeviceLockState error ", state)
		}
		return false, E.New("unknown lock state ", state)
	}
}

func (b *iosLocalBackend) BacklightState(context.Context) (string, error) {
	return "", E.New("the backlight state is unavailable")
}

func (b *iosLocalBackend) ObserveNotifications(ctx context.Context, names []string, ready func(), notify func(name string)) error {
	cNames := cStrings(names...)
	handle := cgo.NewHandle(notify)
	defer handle.Delete()
	var cErr *C.char
	observer := C.swipt_local_notify_start(C.uintptr_t(handle), &cNames[0], C.size_t(len(cNames)), &cErr)
	freeCStrings(cNames)
	if observer == nil {
		return E.New(takeCString(cErr))
	}
	ready()
	<-ctx.Done()
	C.swipt_local_notify_stop(observer)
	return context.Cause(ctx)
}
