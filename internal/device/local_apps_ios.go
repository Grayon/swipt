//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation
#include <stdlib.h>
#include <sys/resource.h>
#include "local_apps_ios.h"
*/
import "C"

import (
	"context"
	"maps"
	"runtime/cgo"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/fault"
)

// runningboardd logs the role UserInteractiveFocal as it sets the Darwin role
// 1 with setpriority PRIO_DARWIN_ROLE (6), which getpriority reads back (iOS
// 17.3.1 21D61 runningboardd, xnu).
const (
	prioDarwinRole  = 6
	darwinRoleFocal = 1
)

func localAppsError(status C.swipt_local_apps_status, failure *C.char) error {
	if status == C.SWIPT_LOCAL_APPS_OK {
		return nil
	}
	err := E.New(takeCString(failure))
	switch status {
	case C.SWIPT_LOCAL_APPS_INVALID:
		return E.Cause1(fault.ErrInvalid, err)
	case C.SWIPT_LOCAL_APPS_UNTRUSTED:
		return E.Cause1(apps.ErrUntrusted, err)
	}
	return err
}

func (b *iosLocalBackend) ListApps(context.Context) ([]apps.App, error) {
	var list *C.swipt_local_app
	var count C.size_t
	C.swipt_local_list_apps(&list, &count)
	defer C.swipt_local_apps_free(list, count)
	return common.Map(unsafe.Slice(list, int(count)), func(app C.swipt_local_app) apps.App {
		return apps.App{
			BundleID:      C.GoString(app.bundle_id),
			Name:          C.GoString(app.name),
			Path:          C.GoString(app.path),
			Version:       C.GoString(app.version),
			BundleVersion: C.GoString(app.bundle_version),
		}
	}), nil
}

func (b *iosLocalBackend) AppIcon(_ context.Context, bundleID string) ([]byte, error) {
	name := C.CString(bundleID)
	defer C.free(unsafe.Pointer(name))
	var length C.size_t
	data := C.swipt_local_app_icon(name, &length)
	if data == nil {
		return nil, E.New("apps: no icon for ", bundleID)
	}
	defer C.free(data)
	return C.GoBytes(data, C.int(length)), nil
}

//export goSwiptLocalLaunched
func goSwiptLocalLaunched(handle C.uintptr_t, status C.swipt_local_apps_status, failure *C.char) {
	done := cgo.Handle(handle)
	done.Value().(chan error) <- localAppsError(status, failure)
	done.Delete()
}

func (b *iosLocalBackend) LaunchApp(ctx context.Context, bundleID, payloadURL string, restart, animated bool) error {
	name := C.CString(bundleID)
	defer C.free(unsafe.Pointer(name))
	var target *C.char
	if payloadURL != "" {
		target = C.CString(payloadURL)
		defer C.free(unsafe.Pointer(target))
	}
	done := make(chan error, 1)
	C.swipt_local_launch_app(name, target, C.bool(restart), C.bool(animated), C.uintptr_t(cgo.NewHandle(done)))
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return E.Cause(ctx.Err(), "apps: launch ", bundleID)
	}
}

type localProcess struct {
	bundleID   string
	foreground bool
	since      uint64
}

type localLaunch struct {
	pid      uint64
	bundleID string
}

func localProcessStates(pid uint64) (map[uint64]localProcess, error) {
	var list *C.swipt_local_process
	var count C.size_t
	var failure *C.char
	if err := localAppsError(C.swipt_local_process_snapshot(C.int32_t(pid), &list, &count, &failure), failure); err != nil {
		return nil, err
	}
	defer C.swipt_local_process_snapshot_free(list, count)
	processes := make(map[uint64]localProcess)
	for _, process := range unsafe.Slice(list, int(count)) {
		processes[uint64(process.pid)] = localProcess{
			bundleID:   C.GoString(process.bundle_id),
			foreground: process.state == C.SWIPT_LOCAL_PROCESS_FOREGROUND,
		}
	}
	return processes, nil
}

type localForeground struct {
	*foreground
	wake chan struct{}

	processes map[uint64]localProcess
	exited    map[uint64]bool
	seeded    bool
	sequence  uint64
	launches  []localLaunch
}

func (b *iosLocalBackend) NewForeground(f *foreground) foregroundDriver {
	return &localForeground{
		foreground: f, wake: make(chan struct{}, 1), processes: make(map[uint64]localProcess), exited: make(map[uint64]bool),
	}
}

//export goSwiptLocalProcessUpdate
func goSwiptLocalProcessUpdate(handle C.uintptr_t, pid C.int32_t, bundleID *C.char, state C.swipt_local_process_state) {
	cgo.Handle(handle).Value().(*localForeground).update(uint64(pid), C.GoString(bundleID), state)
}

func (f *localForeground) update(pid uint64, bundleID string, state C.swipt_local_process_state) {
	at := time.Now()
	f.access.Lock()
	previous, known := f.processes[pid]
	if state == C.SWIPT_LOCAL_PROCESS_EXITED {
		delete(f.processes, pid)
		if !f.seeded {
			f.exited[pid] = true
		}
	} else {
		process := localProcess{bundleID: bundleID, foreground: state == C.SWIPT_LOCAL_PROCESS_FOREGROUND, since: previous.since}
		if process.foreground && !previous.foreground {
			f.sequence++
			process.since = f.sequence
		}
		f.processes[pid] = process
		if f.seeded && !known && bundleID != "" {
			f.launches = append(f.launches, localLaunch{pid: pid, bundleID: bundleID})
		}
	}
	seeded := f.seeded
	f.access.Unlock()
	if seeded && (known || state != C.SWIPT_LOCAL_PROCESS_EXITED) {
		name := "Running"
		switch state {
		case C.SWIPT_LOCAL_PROCESS_EXITED:
			name = "Terminated"
		case C.SWIPT_LOCAL_PROCESS_SUSPENDED:
			name = "Suspended"
		}
		f.conn.events.publish(Event{Kind: EventAppState, PID: pid, Name: name})
		f.conn.connection.trace(at, "appState", "pid "+strconv.FormatUint(pid, 10)+" "+name+" "+bundleID, time.Since(at))
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *localForeground) track(ctx context.Context) {
	_, _, unwatch := f.conn.darwin.watch()
	defer unwatch()
	notified, unsubscribe := f.conn.events.subscribe(func(event Event) bool {
		return event.Kind == EventDevice && slices.Contains(frontNotifications, event.Name)
	})
	defer unsubscribe()
	if err := f.relist(ctx); err != nil && ctx.Err() == nil {
		f.conn.logger.Debug(E.Cause(err, "list apps"))
	}
	handle := cgo.NewHandle(f)
	defer handle.Delete()
	monitor := C.swipt_local_process_watch_start(C.uintptr_t(handle))
	defer C.swipt_local_process_watch_stop(monitor)
	for {
		err := f.seed()
		if err == nil {
			err = f.settle(ctx)
		}
		if err == nil {
			f.confirmed()
		} else if ctx.Err() == nil {
			f.conn.logger.Debug(E.Cause(err, "read the frontmost application"))
		}
		select {
		case <-f.wake:
		case <-notified:
		case <-ctx.Done():
			return
		}
	}
}

func (f *localForeground) seed() error {
	if f.seeded {
		return nil
	}
	processes, err := localProcessStates(0)
	if err != nil {
		return E.Cause(err, "read the process states")
	}
	f.access.Lock()
	defer f.access.Unlock()
	for pid, process := range processes {
		if _, known := f.processes[pid]; !known && !f.exited[pid] {
			f.processes[pid] = process
		}
	}
	f.seeded, f.exited = true, nil
	return nil
}

func (f *localForeground) settle(ctx context.Context) error {
	at := time.Now()
	f.access.Lock()
	launches := f.launches
	f.launches = nil
	processes := maps.Clone(f.processes)
	f.access.Unlock()
	bundleIDs := append(common.Map(launches, func(launch localLaunch) string { return launch.bundleID }), shownBundles(processes)...)
	if err := f.relist(ctx, bundleIDs...); err != nil && ctx.Err() == nil {
		f.conn.logger.Debug(E.Cause(err, "list the apps"))
	}
	f.access.Lock()
	launches = common.Filter(launches, func(launch localLaunch) bool { return f.listed[launch.bundleID] })
	f.access.Unlock()
	for _, launch := range launches {
		f.launched(launch.bundleID, launch.pid)
	}
	front, err := f.choose(ctx, processes, at, "rbs")
	if err != nil {
		return err
	}
	f.saw(front)
	return nil
}

func shownBundles(processes map[uint64]localProcess) []string {
	var bundleIDs []string
	for _, process := range processes {
		if process.foreground {
			bundleIDs = append(bundleIDs, process.bundleID)
		}
	}
	return bundleIDs
}

func (f *localForeground) choose(ctx context.Context, processes map[uint64]localProcess, at time.Time, via string) (frontApplication, error) {
	f.access.Lock()
	current := f.current.pid
	var shown []uint64
	for pid, process := range processes {
		if process.foreground && f.listed[process.bundleID] {
			shown = append(shown, pid)
		}
	}
	f.access.Unlock()
	focal := common.Filter(shown, func(pid uint64) bool {
		role, _ := C.getpriority(prioDarwinRole, C.id_t(pid))
		return role == darwinRoleFocal
	})
	if len(focal) > 0 {
		shown = focal
	}
	front := frontApplication{at: at, via: via}
	for _, pid := range shown {
		process, chosen := processes[pid], processes[front.pid]
		if front.pid == 0 || process.since > chosen.since || process.since == chosen.since && (pid == current || front.pid != current && pid < front.pid) {
			front.pid, front.bundleID = pid, process.bundleID
		}
	}
	if front.pid == 0 {
		pid, err := f.conn.springboardPID(ctx)
		if err != nil {
			return frontApplication{}, E.Cause(err, "find SpringBoard")
		}
		front.pid, front.bundleID = pid, springboardBundleID
	}
	names := common.Map(shown, func(pid uint64) string { return processes[pid].bundleID })
	slices.Sort(names)
	f.conn.connection.trace(at, "frontmost", front.bundleID+" pid "+strconv.FormatUint(front.pid, 10)+" of "+strings.Join(names, ", "), time.Since(at))
	return front, nil
}

func (f *localForeground) readFrontmost(ctx context.Context) (frontApplication, error) {
	at := time.Now()
	processes, err := localProcessStates(0)
	if err != nil {
		return frontApplication{}, err
	}
	if err = f.relist(ctx, shownBundles(processes)...); err != nil {
		return frontApplication{}, E.Cause(err, "list the apps")
	}
	f.access.Lock()
	for pid, process := range processes {
		process.since = f.processes[pid].since
		processes[pid] = process
	}
	f.access.Unlock()
	return f.choose(ctx, processes, at, "processes")
}

func (f *localForeground) isForeground(_ context.Context, pid uint64) (bool, error) {
	processes, err := localProcessStates(pid)
	if err != nil {
		return false, err
	}
	return processes[pid].foreground, nil
}

func (f *localForeground) bundleOf(pid uint64) string {
	f.access.Lock()
	defer f.access.Unlock()
	bundleID := f.processes[pid].bundleID
	if !f.listed[bundleID] {
		return ""
	}
	return bundleID
}

func (f *localForeground) close() {}
