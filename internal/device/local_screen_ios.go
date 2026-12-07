//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework Accelerate -framework CoreFoundation -framework CoreGraphics -framework CoreMedia -framework CoreVideo -framework Foundation -framework ImageIO -framework IOSurface -framework QuartzCore -framework UniformTypeIdentifiers -framework VideoToolbox
#include <stdlib.h>
#include "local_screen_ios.h"
*/
import "C"

import (
	"context"
	"encoding/binary"
	"maps"
	"math"
	"runtime/cgo"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/display"
	"github.com/swipt-automation/swipt/internal/fault"
	"github.com/swipt-automation/swipt/internal/rfb/media"
	"github.com/swipt-automation/swipt/internal/screen"
)

const localScreenFrameRate = 30

var _ screen.SurfaceStream = (*localScreenStream)(nil)

type localScreenEncoding struct {
	enabled bool
	bitrate uint64
}

type localScreens struct {
	access   sync.Mutex
	streams  map[*localScreenStream]struct{}
	watchers map[*localScreenWatcher]struct{}
	shown    display.DisplayInfo
	info     screen.Info
	turns    int
	watch    *localDisplayWatch
	capture  *localScreenCapture
	frames   bool
	encoding localScreenEncoding
}

type localDisplayWatch struct {
	native unsafe.Pointer
	handle cgo.Handle
}

type localScreenCapture struct {
	screens *localScreens
	native  unsafe.Pointer
	handle  cgo.Handle
}

type localScreenStream struct {
	screens  *localScreens
	bitrate  uint64
	consumer screen.Consumer
	encoding bool
}

type localScreenWatcher struct {
	stream  *localScreenStream
	onFrame func(pixelBuffer unsafe.Pointer, arrival time.Time, turns int)
	failed  func(error)

	access  sync.Mutex
	fresh   bool
	stopped bool
}

func newLocalScreens() *localScreens {
	return &localScreens{
		streams:  make(map[*localScreenStream]struct{}),
		watchers: make(map[*localScreenWatcher]struct{}),
	}
}

func encodedScreenInfo(info screen.Info) screen.Info {
	return screen.Info{Width: info.Width &^ 1, Height: info.Height &^ 1, Scale: info.Scale}
}

func (m *localScreens) CaptureScreenshot(_ context.Context, shown display.DisplayInfo) ([]byte, error) {
	var (
		data    unsafe.Pointer
		length  C.size_t
		message *C.char
	)
	if !C.swipt_local_screenshot(C.uint32_t(shown.ID), C.int32_t(shown.Width), C.int32_t(shown.Height), C.int32_t(orientationTurns(shown.CurrentOrientation)), &data, &length, &message) {
		return nil, E.New(takeCString(message))
	}
	defer C.free(data)
	return C.GoBytes(data, C.int(length)), nil
}

func (m *localScreens) OpenScreenStream(_ context.Context, _ *screenStreams, options screen.Options, consumer screen.Consumer) (screen.Stream, error) {
	active, found := display.Active(localDisplays())
	if !found {
		return nil, E.New("the device lists no usable screen")
	}
	stream := &localScreenStream{screens: m, bitrate: options.MaximumBitrate, consumer: consumer}
	m.access.Lock()
	defer m.access.Unlock()
	if len(m.streams) == 0 {
		m.showLocked(active)
		watch := &localDisplayWatch{handle: cgo.NewHandle(m)}
		var message *C.char
		watch.native = C.swipt_local_display_watch(C.uintptr_t(watch.handle), C.uint32_t(active.ID), &message)
		if watch.native == nil {
			watch.handle.Delete()
			return nil, E.New(takeCString(message))
		}
		m.watch = watch
	}
	m.streams[stream] = struct{}{}
	return stream, nil
}

func (m *localScreens) StartVideo(context.Context, display.StreamOptions) (*display.Stream, error) {
	return nil, E.Extend(fault.ErrUnsupported, "the device's video stream is not available to Swipt running on the device itself")
}

func (m *localScreens) StartAudio(context.Context, display.StreamOptions) (*display.Stream, error) {
	return nil, E.Extend(fault.ErrUnsupported, "the device's sound stream is not available to Swipt running on the device itself")
}

func (m *localScreens) showLocked(active display.DisplayInfo) {
	m.shown = active
	m.info = screenInfo(active)
	m.turns = orientationTurns(active.CurrentOrientation)
}

func (m *localScreens) update(active display.DisplayInfo) {
	m.access.Lock()
	if active.ID == m.shown.ID && screenInfo(active) == m.info {
		turns := orientationTurns(active.CurrentOrientation)
		if turns != m.turns {
			m.turns = turns
			if m.capture != nil {
				C.swipt_local_screen_set_turns(m.capture.native, C.int32_t(turns))
			}
		}
		m.access.Unlock()
		return
	}
	m.showLocked(active)
	if m.capture != nil {
		go m.capture.stop()
		m.capture = nil
	}
	m.syncLocked(false, false)
	info := m.info
	streams := slices.Collect(maps.Keys(m.streams))
	m.access.Unlock()
	for _, stream := range streams {
		stream.consumer.ScreenMoved(info)
	}
}

func (m *localScreens) syncLocked(refreshFrames, refreshEncoding bool) {
	var encoding localScreenEncoding
	for stream := range m.streams {
		if stream.encoding {
			encoding.enabled = true
			encoding.bitrate = max(encoding.bitrate, stream.bitrate)
		}
	}
	if encoding.enabled && encoding.bitrate == 0 {
		encoding.bitrate = defaultScreenBitrate
	}
	frames := len(m.watchers) > 0
	if !frames && !encoding.enabled {
		if m.capture != nil {
			go m.capture.stop()
			m.capture = nil
		}
		return
	}
	if m.capture == nil {
		capture, err := m.startLocked()
		if err != nil {
			go m.end(nil, err)
			return
		}
		m.capture = capture
		m.frames, m.encoding = false, localScreenEncoding{}
	}
	if frames != m.frames || (frames && refreshFrames) {
		m.frames = frames
		C.swipt_local_screen_set_frames(m.capture.native, C.bool(frames))
	}
	if encoding != m.encoding || (encoding.enabled && refreshEncoding) {
		m.encoding = encoding
		encoded := encodedScreenInfo(m.info)
		C.swipt_local_screen_set_encoding(m.capture.native, C.bool(encoding.enabled), C.int32_t(encoded.Width), C.int32_t(encoded.Height), C.uint64_t(encoding.bitrate))
	}
}

func (m *localScreens) startLocked() (*localScreenCapture, error) {
	capture := &localScreenCapture{screens: m}
	capture.handle = cgo.NewHandle(capture)
	var message *C.char
	capture.native = C.swipt_local_screen_start(C.uintptr_t(capture.handle), C.uint32_t(m.shown.ID), C.int32_t(m.shown.Width), C.int32_t(m.shown.Height), C.int32_t(m.turns), localScreenFrameRate, &message)
	if capture.native == nil {
		capture.handle.Delete()
		return nil, E.New(takeCString(message))
	}
	return capture, nil
}

func (m *localScreens) end(failed *localScreenCapture, err error) {
	m.access.Lock()
	if failed != nil && m.capture != failed {
		m.access.Unlock()
		return
	}
	capture := m.capture
	m.capture = nil
	m.frames, m.encoding = false, localScreenEncoding{}
	streams, watchers := m.streams, m.watchers
	m.streams, m.watchers = make(map[*localScreenStream]struct{}), make(map[*localScreenWatcher]struct{})
	watch := m.watch
	m.watch = nil
	m.access.Unlock()
	if watch != nil {
		watch.stop()
	}
	if capture != nil {
		capture.stop()
	}
	for watcher := range watchers {
		watcher.fail(err)
	}
	for stream := range streams {
		stream.consumer.ScreenEnded(err)
	}
}

func (m *localScreens) frame(capture *localScreenCapture, buffer unsafe.Pointer, arrival time.Time, turns int, changed bool) {
	m.access.Lock()
	if m.capture != capture {
		m.access.Unlock()
		return
	}
	watchers := slices.Collect(maps.Keys(m.watchers))
	m.access.Unlock()
	for _, watcher := range watchers {
		watcher.deliver(buffer, arrival, turns, changed)
	}
}

func (m *localScreens) unit(capture *localScreenCapture, unit *media.AccessUnit) {
	m.access.Lock()
	if m.capture != capture {
		m.access.Unlock()
		return
	}
	streams := common.Filter(slices.Collect(maps.Keys(m.streams)), func(stream *localScreenStream) bool {
		return stream.encoding
	})
	m.access.Unlock()
	for _, stream := range streams {
		stream.consumer.ScreenUnit(unit)
	}
}

func (w *localDisplayWatch) stop() {
	C.swipt_local_display_unwatch(w.native)
	w.handle.Delete()
}

func (c *localScreenCapture) stop() {
	C.swipt_local_screen_stop(c.native)
	c.handle.Delete()
}

func (s *localScreenStream) Info() screen.Info {
	s.screens.access.Lock()
	defer s.screens.access.Unlock()
	return s.screens.info
}

func (s *localScreenStream) EncodedInfo() screen.Info {
	s.screens.access.Lock()
	defer s.screens.access.Unlock()
	return encodedScreenInfo(s.screens.info)
}

func (s *localScreenStream) Encode(enabled bool) {
	m := s.screens
	m.access.Lock()
	defer m.access.Unlock()
	if _, open := m.streams[s]; !open || (!enabled && !s.encoding) {
		return
	}
	s.encoding = enabled
	m.syncLocked(false, enabled)
}

func (s *localScreenStream) RequestKeyFrame() {
	m := s.screens
	m.access.Lock()
	defer m.access.Unlock()
	if m.capture != nil && m.encoding.enabled {
		C.swipt_local_screen_request_keyframe(m.capture.native)
	}
}

func (s *localScreenStream) WatchFrames(onFrame func(pixelBuffer unsafe.Pointer, arrival time.Time, turns int), failed func(error)) (stop func()) {
	watcher := &localScreenWatcher{stream: s, onFrame: onFrame, failed: failed, fresh: true}
	m := s.screens
	m.access.Lock()
	if _, open := m.streams[s]; !open {
		m.access.Unlock()
		return func() {}
	}
	m.watchers[watcher] = struct{}{}
	m.syncLocked(true, false)
	m.access.Unlock()
	return func() {
		m.access.Lock()
		if _, watching := m.watchers[watcher]; watching {
			delete(m.watchers, watcher)
			m.syncLocked(false, false)
		}
		m.access.Unlock()
		watcher.stop()
	}
}

func (s *localScreenStream) Close() {
	m := s.screens
	m.access.Lock()
	var watchers []*localScreenWatcher
	if _, open := m.streams[s]; open {
		delete(m.streams, s)
		for watcher := range m.watchers {
			if watcher.stream == s {
				delete(m.watchers, watcher)
				watchers = append(watchers, watcher)
			}
		}
		if len(m.streams) == 0 {
			go m.watch.stop()
			m.watch = nil
		}
		m.syncLocked(false, false)
	}
	m.access.Unlock()
	for _, watcher := range watchers {
		watcher.stop()
	}
}

func (w *localScreenWatcher) deliver(buffer unsafe.Pointer, arrival time.Time, turns int, changed bool) {
	w.access.Lock()
	defer w.access.Unlock()
	if w.stopped || !(changed || w.fresh) {
		return
	}
	w.fresh = false
	C.swipt_local_screen_retain(buffer)
	w.onFrame(buffer, arrival, turns)
}

func (w *localScreenWatcher) stop() {
	w.access.Lock()
	defer w.access.Unlock()
	w.stopped = true
}

func (w *localScreenWatcher) fail(err error) {
	w.access.Lock()
	stopped := w.stopped
	w.stopped = true
	w.access.Unlock()
	if !stopped {
		w.failed(err)
	}
}

//export goSwiptLocalScreenDisplayChanged
func goSwiptLocalScreenDisplayChanged(handle C.uintptr_t) {
	active, found := display.Active(localDisplays())
	if found {
		cgo.Handle(handle).Value().(*localScreens).update(active)
	}
}

//export goSwiptLocalScreenFrame
func goSwiptLocalScreenFrame(handle C.uintptr_t, buffer unsafe.Pointer, arrival C.int64_t, turns C.int32_t, changed C.bool) {
	capture := cgo.Handle(handle).Value().(*localScreenCapture)
	capture.screens.frame(capture, buffer, time.Unix(0, int64(arrival)), int(turns), bool(changed))
}

//export goSwiptLocalScreenHEVC
func goSwiptLocalScreenHEVC(handle C.uintptr_t, packed unsafe.Pointer, length C.size_t, presented C.int64_t, arrival C.int64_t, turns C.int32_t) {
	capture := cgo.Handle(handle).Value().(*localScreenCapture)
	data := C.GoBytes(packed, C.int(length))
	var nals [][]byte
	for len(data) > 0 {
		size := int(binary.BigEndian.Uint32(data))
		nals = append(nals, data[4:4+size:4+size])
		data = data[4+size:]
	}
	capture.screens.unit(capture, &media.AccessUnit{
		NALs:    nals,
		Time:    int64(math.Round(float64(presented) * media.VideoClockRate / float64(time.Second))),
		Arrival: time.Unix(0, int64(arrival)),
		Turns:   int(turns),
	})
}

//export goSwiptLocalScreenError
func goSwiptLocalScreenError(handle C.uintptr_t, message *C.char) {
	capture := cgo.Handle(handle).Value().(*localScreenCapture)
	go capture.screens.end(capture, E.New(C.GoString(message)))
}
