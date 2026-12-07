//go:build !ios || !cgo

package device

import "github.com/sagernet/sing/common/logger"

func LocalAvailable() bool {
	return false
}

func LocalDeviceName() string {
	return ""
}

func openLocalBackend(logger.ContextLogger, func() int32) backend {
	return nil
}
