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

func (b *iosLocalBackend) Locked(context.Context) (bool, error) {
	return bool(C.swipt_local_locked()), nil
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
