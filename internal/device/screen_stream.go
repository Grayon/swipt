package device

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/display"
	"github.com/swipt-automation/swipt/internal/rfb/media"
	"github.com/swipt-automation/swipt/internal/screen"

	"github.com/google/uuid"
)

const (
	captureStartLimit    = 20 * time.Second
	captureStartAttempts = 3
	captureStableRun     = 10 * time.Second
	captureRetryDelay    = time.Second
	captureBatch         = 64

	defaultScreenBitrate = 10_000_000
)

const (
	ScreenModeRemoteDesktop = "remoteDesktop"
	ScreenModeCoreDevice    = "coreDevice"
)

type ScreenStream struct {
	screens  *screenStreams
	display  int
	info     screen.Info
	options  screen.Options
	consumer screen.Consumer
	release  func()
}

type screenCapture struct {
	cancel  context.CancelFunc
	stream  *deviceStream
	options screen.Options
	restart bool
}

type screenStreams struct {
	connection *Connection
	access     sync.Mutex
	open       map[*ScreenStream]struct{}
	viewer     *videoSource
	capture    *screenCapture

	orientation atomic.Int32
	oriented    atomic.Int64
	seen        atomic.Int64
}

func newScreenStreams(connection *Connection) *screenStreams {
	return &screenStreams{connection: connection, open: make(map[*ScreenStream]struct{})}
}

func (s *Connection) OpenScreenStream(ctx context.Context, options screen.Options, consumer screen.Consumer) (screen.Stream, error) {
	c, release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return c.backend.OpenScreenStream(ctx, s.screens, options, consumer)
}

func (b *remoteBackend) OpenScreenStream(ctx context.Context, streams *screenStreams, options screen.Options, consumer screen.Consumer) (screen.Stream, error) {
	active, err := streams.connection.activeDisplay(ctx, b)
	if err != nil {
		return nil, err
	}
	stream := &ScreenStream{
		screens:  streams,
		display:  active.ID,
		info:     screenInfo(active),
		options:  options,
		consumer: consumer,
		release:  streams.connection.hold(),
	}
	streams.add(stream)
	return stream, nil
}

func screenInfo(shown display.DisplayInfo) screen.Info {
	return screen.Info{
		Width:  shown.StreamWidth,
		Height: shown.StreamHeight,
		Scale:  float64(max(shown.PointScale, 1)) * float64(shown.StreamWidth) / float64(shown.Width),
	}
}

func (s *ScreenStream) Info() screen.Info {
	s.screens.access.Lock()
	defer s.screens.access.Unlock()
	return s.info
}

func (s *ScreenStream) RequestKeyFrame() {
	s.screens.requestKeyFrame()
}

func (s *ScreenStream) Close() {
	s.screens.remove(s)
	s.release()
}

func (s *screenStreams) add(stream *ScreenStream) {
	s.access.Lock()
	defer s.access.Unlock()
	s.open[stream] = struct{}{}
	switch {
	case s.viewer != nil:
		_ = s.viewer.RequestKeyFrame()
	case s.capture == nil:
		s.startCaptureLocked()
	case s.capture.stream != nil:
		_ = s.capture.stream.stream.RequestKeyFrame()
	}
	s.restartLocked()
}

func (s *screenStreams) show(shown display.DisplayInfo) {
	info := screenInfo(shown)
	s.access.Lock()
	moved := common.Filter(slices.Collect(maps.Keys(s.open)), func(stream *ScreenStream) bool {
		return stream.display != shown.ID
	})
	for _, stream := range moved {
		stream.display = shown.ID
		stream.info = info
	}
	s.access.Unlock()
	for _, stream := range moved {
		stream.consumer.ScreenMoved(info)
	}
}

func (s *screenStreams) remove(stream *ScreenStream) {
	s.access.Lock()
	defer s.access.Unlock()
	delete(s.open, stream)
	if len(s.open) == 0 && s.capture != nil {
		s.capture.cancel()
		s.capture = nil
		return
	}
	s.restartLocked()
}

func (s *screenStreams) mergedLocked() screen.Options {
	options := make([]screen.Options, 0, len(s.open))
	for stream := range s.open {
		options = append(options, stream.options)
	}
	return mergeScreenStreamOptions(options)
}

func mergeScreenStreamOptions(options []screen.Options) screen.Options {
	merged := screen.Options{Mode: ScreenModeCoreDevice}
	for _, option := range options {
		if option.Mode != ScreenModeCoreDevice {
			merged.Mode = ScreenModeRemoteDesktop
			merged.MaximumBitrate = max(merged.MaximumBitrate, option.MaximumBitrate)
		}
	}
	if merged.Mode == ScreenModeRemoteDesktop && merged.MaximumBitrate == 0 {
		merged.MaximumBitrate = defaultScreenBitrate
	}
	return merged
}

func (s *screenStreams) restartLocked() {
	capture := s.capture
	if capture == nil || capture.stream == nil || capture.restart || capture.options == s.mergedLocked() {
		return
	}
	capture.restart = true
	go s.connection.streams.retire(capture.stream)
}

func (s *screenStreams) startCaptureLocked() {
	ctx, cancel := context.WithCancel(s.connection.ctx)
	capture := &screenCapture{cancel: cancel}
	s.capture = capture
	go s.runCapture(ctx, capture)
}

func (s *screenStreams) requestKeyFrame() {
	s.access.Lock()
	defer s.access.Unlock()
	switch {
	case s.viewer != nil:
		_ = s.viewer.RequestKeyFrame()
	case s.capture != nil && s.capture.stream != nil:
		_ = s.capture.stream.stream.RequestKeyFrame()
	}
}

func (s *screenStreams) viewerStarted(v *videoSource) {
	s.access.Lock()
	defer s.access.Unlock()
	s.viewer = v
}

func (s *screenStreams) viewerStopped(v *videoSource) {
	s.access.Lock()
	defer s.access.Unlock()
	if s.viewer != v {
		return
	}
	s.viewer = nil
	if len(s.open) > 0 && s.capture == nil {
		s.startCaptureLocked()
	}
}

func (s *screenStreams) viewerTaken() bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.viewer != nil
}

func (s *screenStreams) sharesViewer(v *videoSource) bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.viewer == v && len(s.open) > 0
}

func (s *screenStreams) runCapture(ctx context.Context, capture *screenCapture) {
	defer func() {
		s.access.Lock()
		if s.capture == capture {
			s.capture = nil
			if ctx.Err() == nil && s.viewer == nil && len(s.open) > 0 {
				s.startCaptureLocked()
			}
		}
		s.access.Unlock()
		capture.cancel()
	}()
	failures := 0
	for ctx.Err() == nil {
		started := time.Now()
		s.access.Lock()
		options := s.mergedLocked()
		s.access.Unlock()
		stream, err := s.connection.startCapture(ctx, options)
		if stream == nil && err == nil {
			return
		}
		restart := false
		if err == nil {
			s.access.Lock()
			capture.stream = stream
			capture.options = options
			s.restartLocked()
			s.access.Unlock()
			err = s.read(ctx, capture, stream)
			s.access.Lock()
			capture.stream = nil
			restart = capture.restart
			capture.restart = false
			s.access.Unlock()
			if s.connection.streams.retire(stream) {
				restart = true
			}
		}
		if ctx.Err() != nil || s.viewerTaken() {
			return
		}
		if restart {
			failures = 0
			continue
		}
		if time.Since(started) >= captureStableRun {
			failures = 0
		}
		failures++
		if failures >= captureStartAttempts {
			s.fail(capture, err)
			return
		}
		s.connection.logger.Debug(E.Cause(err, "the screen capture stopped; restarting it"))
		if sleep(ctx, captureRetryDelay) != nil {
			return
		}
	}
}

func (s *screenStreams) fail(capture *screenCapture, err error) {
	s.access.Lock()
	if s.capture != capture {
		s.access.Unlock()
		return
	}
	streams := s.open
	s.open = make(map[*ScreenStream]struct{})
	s.capture = nil
	s.access.Unlock()
	for stream := range streams {
		stream.consumer.ScreenEnded(err)
		stream.release()
	}
}

func (s *screenStreams) read(ctx context.Context, capture *screenCapture, stream *deviceStream) error {
	packets := make([]display.Packet, captureBatch)
	var (
		depacketizer media.Depacketizer
		units        []*media.AccessUnit
	)
	for {
		readContext, cancel := context.WithTimeoutCause(ctx, silenceLimit, errVideoSilent)
		n, err := stream.stream.ReadPackets(readContext, packets)
		cancel()
		if err != nil {
			return err
		}
		units = units[:0]
		for _, packet := range packets[:n] {
			if !packet.RTCP {
				s.observe(packet.Buffer.Bytes(), packet.Arrival)
				units = depacketizer.Push(packet.Buffer.Bytes(), packet.Arrival, units)
			}
			packet.Buffer.Release()
		}
		s.deliver(units, func() bool { return s.capture == capture })
	}
}

func (s *screenStreams) deliver(units []*media.AccessUnit, current func() bool) {
	if len(units) == 0 {
		return
	}
	s.access.Lock()
	if !current() {
		s.access.Unlock()
		return
	}
	streams := slices.Collect(maps.Keys(s.open))
	s.access.Unlock()
	for _, stream := range streams {
		for _, unit := range units {
			stream.consumer.ScreenUnit(unit)
		}
	}
}

func (s *screenStreams) observe(packet []byte, arrival time.Time) {
	orientation, found := media.PacketOrientation(packet)
	if !found {
		return
	}
	at := arrival.UnixNano()
	if s.orientation.Swap(int32(orientation)+1) != int32(orientation)+1 {
		s.oriented.Store(at)
		s.connection.checkDisplay()
	}
	s.seen.Store(at)
}

func (s *screenStreams) steadySince(at time.Time) bool {
	return time.Since(time.Unix(0, s.seen.Load())) < phoneGeometryLife && s.oriented.Load() < at.UnixNano()
}

func (s *Connection) startCapture(ctx context.Context, options screen.Options) (*deviceStream, error) {
	ctx, cancel := context.WithTimeout(ctx, captureStartLimit)
	defer cancel()
	a, release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	release()
	m := s.streams
	if err = m.acquire(ctx); err != nil {
		return nil, err
	}
	defer m.release()
	if s.screens.viewerTaken() {
		return nil, nil
	}
	m.retireAll()
	if err = sleep(ctx, m.startDelay()); err != nil {
		return nil, err
	}
	m.access.Lock()
	m.lastStart = time.Now()
	m.access.Unlock()
	if err = a.darwin.waitReady(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.logger.Warn(E.Cause(err, "observe screen-viewing notifications"))
	}
	active, err := s.activeDisplay(ctx, a.backend)
	if err != nil {
		return nil, err
	}
	mode := display.ModeRemoteDesktop
	if options.Mode == ScreenModeCoreDevice {
		mode = display.ModeCoreDevice
	}
	video, err := a.backend.StartVideo(ctx, display.StreamOptions{
		SessionID:      uuid.New(),
		DisplayID:      active.ID,
		Mode:           mode,
		MaximumBitrate: options.MaximumBitrate,
	})
	if err != nil {
		if ctx.Err() == nil {
			m.access.Lock()
			m.failures++
			m.access.Unlock()
		}
		return nil, E.Cause(err, "start the device's video")
	}
	stream := &deviceStream{device: a.backend, stream: video, display: active.ID, owner: a}
	m.access.Lock()
	m.failures = 0
	m.open[stream] = struct{}{}
	m.remote[stream] = struct{}{}
	m.access.Unlock()
	s.screens.show(active)
	_ = video.RequestKeyFrame()
	return stream, nil
}
