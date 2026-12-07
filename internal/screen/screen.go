package screen

import (
	"context"
	"time"
	"unsafe"

	"github.com/swipt-automation/swipt/internal/rfb/media"
)

type Info struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	Scale  float64 `json:"scale"`
}

type Options struct {
	Mode           string
	MaximumBitrate uint64
	Display        int
}

type Consumer interface {
	ScreenUnit(unit *media.AccessUnit)
	ScreenMoved(info Info)
	ScreenEnded(err error)
}

type Stream interface {
	Info() Info
	RequestKeyFrame()
	Close()
}

type EncodedStream interface {
	Stream
	Encode(enabled bool)
	EncodedInfo() Info
}

type LocalStream interface {
	EncodedStream
	Draw(window uintptr, drawn func(nanoseconds int64, turns int), failed func(error))
	StopDrawing(window uintptr)
}

type SurfaceStream interface {
	EncodedStream
	WatchFrames(frame func(pixelBuffer unsafe.Pointer, arrival time.Time, turns int), failed func(error)) (stop func())
}

type Source interface {
	OpenScreenStream(ctx context.Context, options Options, consumer Consumer) (Stream, error)
}
