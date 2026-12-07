//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation
#include <stdlib.h>
#include "local_hid_ios.h"
*/
import "C"

import (
	"context"
	"runtime/cgo"
	"strconv"
	"unsafe"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/hid"
	"github.com/swipt-automation/swipt/internal/fault"
)

const localTouchDisplay = 1

type localHID struct {
	display  func() int
	mode     hid.KeyboardMode
	touches  []hid.Touch
	edge     hid.Edge
	keyboard unsafe.Pointer
	pressed  [C.SWIPT_LOCAL_KEYBOARD_REPORT_SIZE]byte
}

func (b *iosLocalBackend) NewHID(display func() int, mode hid.KeyboardMode) hidInput {
	return &localHID{display: display, mode: mode}
}

//export goSwiptLocalKeyboardAttached
func goSwiptLocalKeyboardAttached(handle C.uintptr_t) {
	close(cgo.Handle(handle).Value().(chan struct{}))
}

func (h *localHID) PrepareTouches(context.Context) error {
	return nil
}

// Keyboard events dispatched through IOHIDEventSystemClientDispatchEvent did
// not wake the display or bring up the passcode entry on the Lock Screen, and
// a burst of them lost keys, while a keyboard attached as an IOHIDUserDevice
// did all of that like an external keyboard once the HID event system listed
// its service. The HID event system listed the service with the usage of the
// application collection of its report descriptor whatever its
// PrimaryUsagePage and PrimaryUsage properties; a Keyboard collection hid the
// software keyboard, while a Consumer Control collection holding the same keys
// left it on the screen (iOS 17.3.1 21D61).
func (h *localHID) PrepareKeyboard(ctx context.Context) error {
	if h.keyboard != nil {
		return nil
	}
	attached := make(chan struct{})
	handle := cgo.NewHandle(attached)
	defer handle.Delete()
	product, manufacturer := C.CString(hid.KeyboardProduct), C.CString(hid.KeyboardManufacturer)
	defer C.free(unsafe.Pointer(product))
	defer C.free(unsafe.Pointer(manufacturer))
	var cErr *C.char
	keyboard := C.swipt_local_keyboard_create(C.uintptr_t(handle), C.bool(h.mode == hid.HardwareKeyboard), hid.KeyboardVendorID, hid.KeyboardProductID, product, manufacturer, &cErr)
	if keyboard == nil {
		return E.New(takeCString(cErr))
	}
	select {
	case <-attached:
	case <-ctx.Done():
		C.swipt_local_keyboard_close(keyboard)
		return ctx.Err()
	}
	h.keyboard = keyboard
	return nil
}

func (h *localHID) SetTouches(_ context.Context, touches []hid.Touch, edge hid.Edge) error {
	if len(h.touches) == 0 {
		if display := h.display(); display != localTouchDisplay {
			return E.Extend(fault.ErrUnsupported, "hid: display ", display, " has no touchscreen")
		}
		h.edge = edge
	}
	h.sendTouches(touches, false)
	h.touches = append(h.touches[:0], touches...)
	return nil
}

func (h *localHID) LiftTouches(_ context.Context, touches []hid.Touch) error {
	h.lift(touches)
	return nil
}

func (h *localHID) lift(touches []hid.Touch) {
	if len(h.touches) == 0 {
		return
	}
	if len(touches) == 0 {
		touches = h.touches
	}
	h.sendTouches(touches, true)
	h.touches = nil
	h.edge = hid.EdgeNone
}

func (h *localHID) sendTouches(touches []hid.Touch, lift bool) {
	points := make([]C.swipt_local_touch_point, 0, max(len(touches), len(h.touches)))
	for index, touch := range touches {
		phase := C.uint32_t(C.SWIPT_LOCAL_TOUCH_MOVED)
		if lift {
			phase = C.SWIPT_LOCAL_TOUCH_ENDED
		} else if index >= len(h.touches) {
			phase = C.SWIPT_LOCAL_TOUCH_BEGAN
		}
		points = append(points, localTouchPoint(touch, phase))
	}
	if len(h.touches) > len(touches) {
		for _, touch := range h.touches[len(touches):] {
			points = append(points, localTouchPoint(touch, C.SWIPT_LOCAL_TOUCH_ENDED))
		}
	}
	C.swipt_local_hid_send_touches(&points[0], C.size_t(len(points)), C.uint32_t(h.edge))
}

func localTouchPoint(touch hid.Touch, phase C.uint32_t) C.swipt_local_touch_point {
	return C.swipt_local_touch_point{x: C.double(touch.X), y: C.double(touch.Y), phase: phase}
}

func (h *localHID) KeyDown(ctx context.Context, usage uint8) error {
	return h.changeKey(ctx, usage, true)
}

func (h *localHID) KeyUp(ctx context.Context, usage uint8) error {
	return h.changeKey(ctx, usage, false)
}

func (h *localHID) changeKey(ctx context.Context, usage uint8, down bool) error {
	pressed := h.pressed
	if down {
		pressed[usage/8] |= 1 << (usage % 8)
	} else {
		pressed[usage/8] &^= 1 << (usage % 8)
	}
	return h.sendKeys(ctx, pressed)
}

func (h *localHID) sendKeys(ctx context.Context, pressed [C.SWIPT_LOCAL_KEYBOARD_REPORT_SIZE]byte) error {
	if err := h.PrepareKeyboard(ctx); err != nil {
		return err
	}
	if status := C.swipt_local_keyboard_send(h.keyboard, (*C.uint8_t)(unsafe.Pointer(&pressed[0]))); status != 0 {
		return E.New("hid: send a keyboard report: 0x", strconv.FormatUint(uint64(uint32(status)), 16))
	}
	h.pressed = pressed
	return nil
}

func (h *localHID) PressButton(ctx context.Context, button hid.Button) error {
	C.swipt_local_hid_send_key(C.uint16_t(button.UsagePage), C.uint16_t(button.Usage), true)
	err := sleep(ctx, button.Hold)
	C.swipt_local_hid_send_key(C.uint16_t(button.UsagePage), C.uint16_t(button.Usage), false)
	return err
}

func (h *localHID) ReleaseAll(ctx context.Context) error {
	h.lift(nil)
	if h.pressed == [C.SWIPT_LOCAL_KEYBOARD_REPORT_SIZE]byte{} {
		return nil
	}
	return h.sendKeys(ctx, [C.SWIPT_LOCAL_KEYBOARD_REPORT_SIZE]byte{})
}

func (h *localHID) Close() error {
	err := h.ReleaseAll(context.Background())
	if h.keyboard != nil {
		C.swipt_local_keyboard_close(h.keyboard)
		h.keyboard = nil
	}
	return err
}
