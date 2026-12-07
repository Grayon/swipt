//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation -framework UIKit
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
	"sync"
	"time"
	"unsafe"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/fault"
)

// RBSTaskState 2, 3 and 4 are running, running-suspended and running-active,
// and DTServiceHub's DeviceInfo reports foregroundRunning for running-active
// with the com.apple.frontboard.visibility endowment. runningboardd logs the
// role UserInteractiveFocal as it sets the Darwin role 1 with setpriority
// PRIO_DARWIN_ROLE (6), which getpriority reads back (iOS 17.3.1 21D61
// RunningBoardServices, DVTInstrumentsFoundation, runningboardd, xnu).
const (
	rbsTaskRunning       = 2
	rbsTaskSuspended     = 3
	rbsTaskRunningActive = 4
	prioDarwinRole       = 6
	darwinRoleFocal      = 1
)

func localAppsError(status C.swipt_local_apps_status, failure *C.char) error {
	if status == C.SWIPT_LOCAL_APPS_OK {
		return nil
	}
	err := E.New(takeCString(failure))
	switch status {
	case C.SWIPT_LOCAL_APPS_INVALID:
		return E.Cause1(fault.ErrInvalid, err)
	case C.SWIPT_LOCAL_APPS_NOT_FOUND:
		return E.Cause1(fault.ErrNotFound, err)
	case C.SWIPT_LOCAL_APPS_UNTRUSTED:
		return E.Cause1(apps.ErrUntrusted, err)
	case C.SWIPT_LOCAL_APPS_TIMEOUT:
		return E.Cause1(fault.ErrTimeout, err)
	}
	return err
}

func (b *iosLocalBackend) ListApps(context.Context) ([]apps.App, error) {
	var list *C.swipt_local_app
	var count C.size_t
	var failure *C.char
	if err := localAppsError(C.swipt_local_list_apps(&list, &count, &failure), failure); err != nil {
		return nil, err
	}
	defer C.swipt_local_apps_free(list, count)
	result := make([]apps.App, 0, int(count))
	for _, app := range unsafe.Slice(list, int(count)) {
		result = append(result, apps.App{
			BundleID:      C.GoString(app.bundle_id),
			Name:          C.GoString(app.name),
			Path:          C.GoString(app.path),
			Version:       C.GoString(app.version),
			BundleVersion: C.GoString(app.bundle_version),
		})
	}
	common.SortBy(result, func(app apps.App) string { return strings.ToLower(app.Name) + "\x00" + app.BundleID })
	return result, nil
}

func (b *iosLocalBackend) AppIcon(_ context.Context, bundleID string) ([]byte, error) {
	name := C.CString(bundleID)
	defer C.free(unsafe.Pointer(name))
	var data unsafe.Pointer
	var length C.size_t
	var failure *C.char
	if err := localAppsError(C.swipt_local_app_icon(name, &data, &length, &failure), failure); err != nil {
		return nil, err
	}
	defer C.free(data)
	return C.GoBytes(data, C.int(length)), nil
}

func (b *iosLocalBackend) LaunchApp(ctx context.Context, bundleID, payloadURL string, restart, animated bool) error {
	deadline, _ := ctx.Deadline()
	name := C.CString(bundleID)
	defer C.free(unsafe.Pointer(name))
	var target *C.char
	if payloadURL != "" {
		target = C.CString(payloadURL)
		defer C.free(unsafe.Pointer(target))
	}
	var failure *C.char
	status := C.swipt_local_launch_app(name, target, C.bool(restart), C.bool(animated), C.double(time.Until(deadline).Seconds()), &failure)
	return localAppsError(status, failure)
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
	var list *C.swipt_local_rbs_process
	var count C.size_t
	var failure *C.char
	if err := localAppsError(C.swipt_local_rbs_snapshot(C.int32_t(pid), &list, &count, &failure), failure); err != nil {
		return nil, err
	}
	defer C.swipt_local_rbs_snapshot_free(list, count)
	processes := make(map[uint64]localProcess)
	for _, process := range unsafe.Slice(list, int(count)) {
		if process.task_state < rbsTaskRunning {
			continue
		}
		processes[uint64(process.pid)] = localProcess{
			bundleID:   C.GoString(process.bundle_id),
			foreground: process.task_state == rbsTaskRunningActive && bool(process.visible),
		}
	}
	return processes, nil
}

type localForeground struct {
	*foreground
	wake chan struct{}

	state     sync.Mutex
	processes map[uint64]localProcess
	seeded    bool
	sequence  uint64
	launches  []localLaunch
	listed    map[string]bool
	unlisted  map[string]bool
}

func (b *iosLocalBackend) NewForeground(f *foreground) foregroundDriver {
	return &localForeground{foreground: f, wake: make(chan struct{}, 1), processes: make(map[uint64]localProcess), unlisted: make(map[string]bool)}
}

//export goSwiptLocalRBSUpdate
func goSwiptLocalRBSUpdate(handle C.uintptr_t, pid C.int32_t, bundleID *C.char, taskState C.uint8_t, visible C.bool) {
	cgo.Handle(handle).Value().(*localForeground).update(uint64(pid), C.GoString(bundleID), uint8(taskState), bool(visible))
}

func (f *localForeground) update(pid uint64, bundleID string, taskState uint8, visible bool) {
	at := time.Now()
	f.state.Lock()
	previous, known := f.processes[pid]
	if taskState < rbsTaskRunning {
		delete(f.processes, pid)
	} else {
		process := localProcess{bundleID: bundleID, foreground: taskState == rbsTaskRunningActive && visible, since: previous.since}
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
	f.state.Unlock()
	if !seeded || !known && taskState < rbsTaskRunning {
		return
	}
	name := "Running"
	switch {
	case taskState < rbsTaskRunning:
		name = "Terminated"
	case taskState == rbsTaskSuspended:
		name = "Suspended"
	}
	f.conn.events.publish(Event{Kind: EventAppState, PID: pid, Name: name})
	f.conn.connection.trace(at, "appState", "pid "+strconv.FormatUint(pid, 10)+" "+name+" "+bundleID, time.Since(at))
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
	if err := f.listApps(ctx, nil); err != nil && ctx.Err() == nil {
		f.conn.logger.Debug(E.Cause(err, "list apps"))
	}
	handle := cgo.NewHandle(f)
	defer handle.Delete()
	var failure *C.char
	monitor := C.swipt_local_rbs_watch_start(C.uintptr_t(handle), &failure)
	if monitor == nil {
		f.conn.logger.Debug(E.New(takeCString(failure)))
		return
	}
	defer C.swipt_local_rbs_watch_stop(monitor)
	if err := f.seed(); err != nil {
		f.conn.logger.Debug(E.Cause(err, "read the process states"))
	}
	for {
		if err := f.settle(ctx); err == nil {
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
	processes, err := localProcessStates(0)
	f.state.Lock()
	for pid, process := range processes {
		if _, known := f.processes[pid]; !known {
			f.processes[pid] = process
		}
	}
	f.seeded = true
	f.state.Unlock()
	return err
}

func (f *localForeground) settle(ctx context.Context) error {
	at := time.Now()
	f.state.Lock()
	launches := f.launches
	f.launches = nil
	bundleIDs := common.Map(launches, func(launch localLaunch) string { return launch.bundleID })
	for _, process := range f.processes {
		if process.foreground {
			bundleIDs = append(bundleIDs, process.bundleID)
		}
	}
	f.state.Unlock()
	if err := f.relist(ctx, bundleIDs...); err != nil && ctx.Err() == nil {
		f.conn.logger.Debug(E.Cause(err, "list the apps"))
	}
	f.state.Lock()
	launches = common.Filter(launches, func(launch localLaunch) bool { return f.listed[launch.bundleID] })
	processes := maps.Clone(f.processes)
	f.state.Unlock()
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

func (f *localForeground) choose(ctx context.Context, processes map[uint64]localProcess, at time.Time, via string) (frontApplication, error) {
	f.access.Lock()
	current := f.current.pid
	f.access.Unlock()
	f.state.Lock()
	var shown []uint64
	for pid, process := range processes {
		if process.foreground && f.listed[process.bundleID] {
			shown = append(shown, pid)
		}
	}
	f.state.Unlock()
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
	var bundleIDs []string
	for _, process := range processes {
		if process.foreground {
			bundleIDs = append(bundleIDs, process.bundleID)
		}
	}
	if err = f.relist(ctx, bundleIDs...); err != nil {
		return frontApplication{}, E.Cause(err, "list the apps")
	}
	f.state.Lock()
	for pid, process := range processes {
		process.since = f.processes[pid].since
		processes[pid] = process
	}
	f.state.Unlock()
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
	f.state.Lock()
	defer f.state.Unlock()
	bundleID := f.processes[pid].bundleID
	if !f.listed[bundleID] {
		return ""
	}
	return bundleID
}

func (f *localForeground) close() {}

func (f *localForeground) relist(ctx context.Context, bundleIDs ...string) error {
	f.state.Lock()
	loaded := f.listed != nil
	unknown := common.Filter(bundleIDs, func(it string) bool { return !f.listed[it] && !f.unlisted[it] })
	f.state.Unlock()
	if loaded && len(unknown) == 0 {
		return nil
	}
	return f.listApps(ctx, unknown)
}

func (f *localForeground) listApps(ctx context.Context, unknown []string) error {
	installed, err := f.conn.backend.ListApps(ctx)
	if err != nil {
		return err
	}
	listed := make(map[string]bool)
	for _, app := range installed {
		listed[app.BundleID] = true
	}
	f.state.Lock()
	defer f.state.Unlock()
	f.listed = listed
	for _, bundleID := range unknown {
		if !listed[bundleID] {
			f.unlisted[bundleID] = true
		}
	}
	return nil
}
