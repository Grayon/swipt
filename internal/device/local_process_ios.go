//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#include "local_process_ios.h"
*/
import "C"

import (
	"context"
	"errors"
	"math"
	"runtime/cgo"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/coredevice/instruments"
	"github.com/swipt-automation/swipt/internal/fault"
)

func (b *iosLocalBackend) ListProcesses(context.Context) ([]apps.Process, error) {
	var list *C.swipt_local_process
	var count C.size_t
	if code := C.swipt_local_list_processes(&list, &count); code != 0 {
		return nil, E.Cause(syscall.Errno(code), "list processes")
	}
	defer C.swipt_local_processes_free(list, count)
	return common.Map(unsafe.Slice(list, int(count)), func(it C.swipt_local_process) apps.Process {
		return apps.Process{PID: uint64(it.pid), Executable: C.GoString(it.executable)}
	}), nil
}

func (b *iosLocalBackend) SignalProcess(_ context.Context, pid uint64, signal syscall.Signal) (bool, error) {
	if pid == kernelPID {
		return false, E.Cause1(fault.ErrNotAllowed, E.New("signal the kernel process ", pid))
	}
	if pid > math.MaxInt32 {
		return false, nil
	}
	err := syscall.Kill(int(pid), signal)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	case errors.Is(err, syscall.EPERM):
		return false, E.Cause1(fault.ErrNotAllowed, E.Cause(err, "signal process ", pid))
	}
	return false, E.Cause(err, "signal process ", pid)
}

type localSysmon struct {
	handle    cgo.Handle
	tap       unsafe.Pointer
	samples   chan instruments.UsageSample
	started   chan struct{}
	done      chan struct{}
	stop      chan struct{}
	startOnce sync.Once
	doneOnce  sync.Once
	stopOnce  sync.Once
	access    sync.Mutex
	err       error

	measured     instruments.UsageSample
	hasSystem    bool
	hasProcesses bool
}

func (b *iosLocalBackend) OpenSysmon(ctx context.Context, interval time.Duration, processAttributes, systemAttributes []string) (sysmonStream, error) {
	s := &localSysmon{
		samples: make(chan instruments.UsageSample, 4), started: make(chan struct{}),
		done: make(chan struct{}), stop: make(chan struct{}),
	}
	s.handle = cgo.NewHandle(s)
	processNames := cStrings(processAttributes...)
	defer freeCStrings(processNames)
	systemNames := cStrings(systemAttributes...)
	defer freeCStrings(systemNames)
	var cError *C.char
	s.tap = C.swipt_local_sysmon_start(
		C.uintptr_t(s.handle), C.uint64_t(interval.Milliseconds()),
		unsafe.SliceData(processNames), C.size_t(len(processNames)), unsafe.SliceData(systemNames), C.size_t(len(systemNames)), &cError,
	)
	if s.tap == nil {
		s.handle.Delete()
		return nil, E.New("libsysmon: ", takeCString(cError))
	}
	select {
	case <-s.started:
	case <-ctx.Done():
		s.Close()
		return nil, ctx.Err()
	}
	if err := s.Err(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func sysmonValue(value C.swipt_sysmon_value) any {
	switch value.kind {
	case C.SWIPT_SYSMON_INT64:
		return int64(value.bits)
	case C.SWIPT_SYSMON_UINT64:
		return uint64(value.bits)
	case C.SWIPT_SYSMON_DOUBLE:
		return math.Float64frombits(uint64(value.bits))
	case C.SWIPT_SYSMON_BOOL:
		return value.bits != 0
	case C.SWIPT_SYSMON_STRING:
		return C.GoString(value.string)
	}
	return nil
}

//export goSwiptLocalSysmonSample
func goSwiptLocalSysmonSample(
	handle C.uintptr_t, scope C.uint8_t, timestamp C.int64_t, values *C.swipt_sysmon_value, rows, columns C.size_t,
	coreLoads *C.double, coreCount C.size_t,
) {
	s := cgo.Handle(handle).Value().(*localSysmon)
	width := int(columns)
	cells := unsafe.Slice(values, int(rows)*width)
	switch scope {
	case C.SWIPT_SYSMON_SYSTEM:
		s.measured.System = make([]any, width)
		if rows > 0 {
			s.measured.System = common.Map(cells[:width], sysmonValue)
		}
		s.measured.CoreLoads = common.Map(unsafe.Slice(coreLoads, int(coreCount)), func(it C.double) float64 { return float64(it) })
		s.hasSystem = true
	case C.SWIPT_SYSMON_PROCESSES:
		s.measured.Processes = make([]instruments.ProcessUsage, 0, int(rows))
		for row := range int(rows) {
			entry := cells[row*width : (row+1)*width]
			if entry[0].kind != C.SWIPT_SYSMON_UINT64 && entry[0].kind != C.SWIPT_SYSMON_INT64 {
				continue
			}
			s.measured.Processes = append(s.measured.Processes, instruments.ProcessUsage{
				PID: uint64(entry[0].bits), Values: common.Map(entry[1:], sysmonValue),
			})
		}
		s.hasProcesses = true
	}
	if stamp := time.Unix(0, int64(timestamp)); stamp.After(s.measured.Time) {
		s.measured.Time = stamp
	}
	s.startOnce.Do(func() { close(s.started) })
	if !s.hasSystem || !s.hasProcesses {
		return
	}
	sample := s.measured
	s.measured, s.hasSystem, s.hasProcesses = instruments.UsageSample{}, false, false
	select {
	case s.samples <- sample:
	case <-s.stop:
	}
}

//export goSwiptLocalSysmonFailed
func goSwiptLocalSysmonFailed(handle C.uintptr_t, message *C.char) {
	s := cgo.Handle(handle).Value().(*localSysmon)
	s.access.Lock()
	if s.err == nil {
		s.err = E.New("libsysmon: ", C.GoString(message))
	}
	s.access.Unlock()
	s.startOnce.Do(func() { close(s.started) })
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *localSysmon) Samples() <-chan instruments.UsageSample {
	return s.samples
}

func (s *localSysmon) Done() <-chan struct{} {
	return s.done
}

func (s *localSysmon) Err() error {
	s.access.Lock()
	defer s.access.Unlock()
	return s.err
}

func (s *localSysmon) Close() error {
	s.stopOnce.Do(func() {
		close(s.stop)
		C.swipt_local_sysmon_stop(s.tap)
		s.handle.Delete()
		s.doneOnce.Do(func() { close(s.done) })
	})
	return nil
}
