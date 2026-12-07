//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation -framework Security
#include <stdlib.h>
#include "local_info_ios.h"
*/
import "C"

import (
	"context"
	"unsafe"

	"github.com/sagernet/sing/common"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/coredevice/display"
)

func LocalAvailable() bool {
	return bool(C.swipt_local_available())
}

func localDeviceInfo() coredevice.DeviceInfo {
	var info C.swipt_local_device_info
	C.swipt_local_device_info_read(&info)
	defer C.swipt_local_device_info_free(&info)
	return coredevice.DeviceInfo{
		UDID:         C.GoString(info.udid),
		ProductType:  C.GoString(info.product_type),
		OSVersion:    C.GoString(info.os_version),
		BuildVersion: C.GoString(info.build_version),
		DeviceClass:  C.GoString(info.device_class),
		ECID:         uint64(info.ecid),
	}
}

func LocalDeviceName() string {
	return takeCString(C.swipt_local_device_name())
}

func (b *iosLocalBackend) Language(context.Context) (string, error) {
	return takeCString(C.swipt_local_language()), nil
}

func (b *iosLocalBackend) TimeZone(context.Context) (string, error) {
	return takeCString(C.swipt_local_timezone()), nil
}

func (b *iosLocalBackend) Displays(context.Context) ([]display.DisplayInfo, error) {
	return localDisplays(), nil
}

func localDisplays() []display.DisplayInfo {
	var list *C.swipt_local_display_info
	var count C.size_t
	C.swipt_local_displays(&list, &count)
	defer C.swipt_local_displays_free(list, count)
	return common.Map(unsafe.Slice(list, int(count)), func(info C.swipt_local_display_info) display.DisplayInfo {
		return display.DisplayInfo{
			ID:                 int(info.id),
			UniqueID:           C.GoString(info.unique_id),
			Primary:            bool(info.primary),
			Integrated:         bool(info.integrated),
			Width:              int(info.width),
			Height:             int(info.height),
			NativeWidth:        int(info.native_width),
			NativeHeight:       int(info.native_height),
			StreamWidth:        int(info.width),
			StreamHeight:       int(info.height),
			CurrentOrientation: C.GoString(info.orientation),
			PointScale:         int(info.point_scale),
		}
	})
}

func takeCString(value *C.char) string {
	defer C.free(unsafe.Pointer(value))
	return C.GoString(value)
}

func cStrings(values ...string) []*C.char {
	return common.Map(values, func(it string) *C.char { return C.CString(it) })
}

func freeCStrings(values []*C.char) {
	for _, value := range values {
		C.free(unsafe.Pointer(value))
	}
}
