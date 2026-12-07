package device

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
	"github.com/swipt-automation/swipt/internal/fault"
)

const (
	stallWindow  = 2 * time.Minute
	stallLimit   = 3
	restartLimit = 10 * time.Second
	silentLimit  = 10 * time.Second
	axIdle       = time.Second
)

type axRun func(ctx context.Context, client *accessibility.RemoteClient) (any, error)

type axJob struct {
	ctx      context.Context
	key      string
	action   bool
	gen      uint64
	run      axRun
	started  bool
	retried  bool
	interest int
	value    any
	err      error
	done     chan struct{}
}

type axWorker struct {
	conn   *conn
	logger logger.ContextLogger
	done   chan struct{}
	wake   chan struct{}

	access  sync.Mutex
	queue   []*axJob
	silence silence
	holds   int
	used    time.Time

	generation atomic.Uint64
	client     *accessibility.RemoteClient
	daemon     uint64
	blamed     uint64
}

type silence struct {
	pid       uint64
	since     time.Time
	restarted bool
}

func newAXWorker(c *conn) *axWorker {
	return &axWorker{conn: c, logger: c.logger, done: make(chan struct{}), wake: make(chan struct{}, 1)}
}

func (w *axWorker) current() uint64 {
	return w.generation.Load()
}

func (w *axWorker) do(ctx context.Context, action bool, gen uint64, run func(ctx context.Context, client *accessibility.RemoteClient) error) error {
	job := &axJob{ctx: ctx, action: action, gen: gen, interest: 1, done: make(chan struct{}), run: func(ctx context.Context, client *accessibility.RemoteClient) (any, error) {
		return nil, run(ctx, client)
	}}
	_, err := w.await(ctx, w.enqueue(job))
	return err
}

func (w *axWorker) read(ctx context.Context, key string, run axRun) (any, error) {
	return w.await(ctx, w.enqueue(&axJob{ctx: w.conn.ctx, key: key, interest: 1, run: run, done: make(chan struct{})}))
}

func (w *axWorker) enqueue(job *axJob) *axJob {
	w.access.Lock()
	if job.key != "" {
		if index := slices.IndexFunc(w.queue, func(it *axJob) bool { return it.key == job.key && !it.started }); index >= 0 {
			queued := w.queue[index]
			queued.interest++
			w.access.Unlock()
			return queued
		}
	}
	w.queue = append(w.queue, job)
	w.access.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return job
}

func (w *axWorker) await(ctx context.Context, job *axJob) (any, error) {
	select {
	case <-job.done:
		return job.value, job.err
	case <-ctx.Done():
	}
	w.access.Lock()
	job.interest--
	started := job.started
	if !started && job.interest == 0 {
		w.queue = slices.DeleteFunc(w.queue, func(it *axJob) bool { return it == job })
	}
	w.access.Unlock()
	if started && job.key == "" {
		<-job.done
	}
	return nil, E.Cause(ctx.Err(), "wait for the accessibility service")
}

// While a remoteAXService client is connected, axauditd generates the
// frontmost application's tree at each change of the screen, which nothing but
// clientNeedsAccessibility: false stops (24B5110a
// AccessibilityPlatformTranslation -[AXPRemoteCacheManager
// handleNotification:data:associatedObject:] 0x253fe623c), and the elements
// read before closing answered through the next connection (iOS 27.3
// 24C5037i).
func (w *axWorker) next() *axJob {
	for {
		w.access.Lock()
		if len(w.queue) > 0 {
			job := w.queue[0]
			w.queue = w.queue[1:]
			job.started = true
			w.access.Unlock()
			return job
		}
		held, used := w.holds > 0, w.used
		w.access.Unlock()
		if w.client != nil && w.client.Err() != nil && w.conn.ctx.Err() == nil {
			w.ended()
		}
		var idle <-chan time.Time
		if w.client != nil && !held {
			idle = time.After(time.Until(used.Add(axIdle)))
		}
		select {
		case <-w.conn.ctx.Done():
			return nil
		case <-w.wake:
		case <-idle:
			w.access.Lock()
			held = w.holds > 0 || len(w.queue) > 0 || time.Since(w.used) < axIdle
			w.access.Unlock()
			if !held {
				w.logger.Debug("closing the accessibility connection, idle for ", axIdle)
				w.closeClient()
			}
		}
	}
}

func (w *axWorker) hold() (release func()) {
	w.access.Lock()
	w.holds++
	w.access.Unlock()
	return func() {
		w.access.Lock()
		w.holds--
		w.used = time.Now()
		w.access.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

func (w *axWorker) run() {
	defer close(w.done)
	if !w.conn.connection.options.Local && !w.conn.connection.options.DeferAccessibilityRestart && !w.conn.connection.axClean() {
		if err := w.restart("its state from before is not known to be clean"); err != nil {
			w.logger.Debug(E.Cause(err, "restart axauditd"))
		}
	}
	for {
		job := w.next()
		if job == nil {
			break
		}
		if job.ctx.Err() == nil {
			job.value, job.err = w.execute(job)
		} else {
			job.err = job.ctx.Err()
		}
		close(job.done)
		w.access.Lock()
		w.used = time.Now()
		w.access.Unlock()
	}
	w.access.Lock()
	queued := w.queue
	w.queue = nil
	w.access.Unlock()
	for _, job := range queued {
		job.err = E.New("the device is not connected")
		close(job.done)
	}
	w.closeClient()
}

func (w *axWorker) execute(job *axJob) (any, error) {
	if job.gen != 0 && job.gen != w.current() {
		return nil, E.Extend(ErrStalled, "it was restarted since these elements were read, and they are gone; read the screen again")
	}
	client, err := w.open(job.ctx)
	if err != nil {
		return nil, err
	}
	value, err := job.run(job.ctx, client)
	silent, isSilent := errors.AsType[*accessibility.SilentFrontmostError](err)
	switch {
	case err == nil:
		w.blamed = 0
	case errors.Is(err, accessibility.ErrStalled):
		return nil, w.stalled(job, err)
	case client.Err() != nil && w.conn.ctx.Err() == nil:
		w.ended()
		// The device reset this connection, with axauditd still running, right
		// after the application in front was relaunched (iOS 27.3 24C5037i).
		if !job.action && !job.retried {
			job.retried = true
			return w.execute(job)
		}
	case isSilent && !w.conn.connection.options.Local:
		w.silent(silent.PID)
	}
	return value, err
}

// After the device's accessibility had failed, each application launched
// later answered nothing, for more than ten minutes and across connections,
// while those launched before answered; restarting axauditd ended it (iOS
// 27.2 24B115).
func (w *axWorker) silent(pid uint64) {
	w.access.Lock()
	if w.silence.pid != pid {
		w.silence = silence{pid: pid, since: time.Now()}
	}
	due := !w.silence.restarted && time.Since(w.silence.since) >= silentLimit
	if due {
		w.silence.restarted = true
	}
	w.access.Unlock()
	if !due {
		return
	}
	w.logger.Warn("the application in front, process ", pid, ", has answered nothing for ", silentLimit)
	w.dropClient()
	if err := w.restart("the application in front does not answer it"); err != nil {
		w.logger.Debug(E.Cause(err, "restart axauditd"))
	}
}

func (w *axWorker) answered(pid uint64) {
	w.access.Lock()
	if w.silence.pid == pid {
		w.silence = silence{}
	}
	w.access.Unlock()
}

func (w *axWorker) open(ctx context.Context) (*accessibility.RemoteClient, error) {
	if w.client != nil {
		if w.client.Err() == nil {
			return w.client, nil
		}
		w.ended()
	}
	s := w.conn.connection
	if !s.options.Local {
		if err := s.stallsAllowed(); err != nil {
			return nil, err
		}
		if !s.axClean() {
			if err := w.restart("its state from before is not known to be clean"); err != nil {
				w.logger.Debug(E.Cause(err, "restart axauditd"))
			}
		}
	}
	client, err := w.conn.backend.OpenAX(w.conn.ctx, s.displayID, w.conn.pushed)
	if err != nil {
		if errors.Is(err, accessibility.ErrStalled) {
			return nil, w.stalled(&axJob{ctx: ctx}, err)
		}
		return nil, err
	}
	w.client = client
	if !s.options.Local {
		listed, cancel := context.WithTimeout(w.conn.ctx, restartLimit)
		w.daemon, err = w.daemonPID(listed)
		cancel()
		if err != nil {
			w.logger.Debug(E.Cause(err, "find axauditd"))
		}
	}
	go w.watch(client)
	return client, nil
}

// A remoteAXService connection that ended while its axauditd kept running
// left that daemon generating the frontmost application's tree at each change
// of the screen, for no client, until the daemon was killed (iOS 27.3
// 24C5037i).
func (w *axWorker) ended() {
	if w.conn.connection.options.Local {
		w.dropClient()
		return
	}
	served := w.daemon
	w.logger.Debug("the connection to the device's accessibility service ended: ", w.client.Err())
	w.dropClient()
	ctx, cancel := context.WithTimeout(w.conn.ctx, restartLimit)
	defer cancel()
	pid, err := w.daemonPID(ctx)
	if err != nil {
		w.logger.Debug(E.Cause(err, "find axauditd"))
		return
	}
	if served != 0 && pid != served {
		pid = 0
	}
	if err = w.kill(ctx, pid, "its connection ended while it kept running"); err != nil {
		w.logger.Debug(E.Cause(err, "restart axauditd"))
	}
}

func (w *axWorker) dropClient() {
	if w.client == nil {
		return
	}
	if err := w.client.Close(); err != nil {
		w.logger.Debug(E.Cause(err, "close remote AX"))
	}
	w.conn.connection.setAXClean(false)
	w.client = nil
}

func (w *axWorker) closeClient() {
	if w.client == nil {
		return
	}
	err := w.client.Close()
	if err != nil {
		w.logger.Debug(E.Cause(err, "close remote AX"))
	}
	w.conn.connection.setAXClean(err == nil)
	w.client = nil
}

// axauditd accepts remoteAXService connections on its main queue and gives
// the accessibility messages it sends a timeout of 10000 s (24B5110a axauditd
// 0x10000cc78, 0x10000cbc0). It read the frontmost application's tree for
// every client on that queue, so a new connection only added another reader
// waiting on an application that did not answer, while killing the daemon
// ended the wait and dropped every object ID it had handed out (iOS 27.2
// 24B115).
func (w *axWorker) stalled(job *axJob, stall error) error {
	var named uint64
	reason := stall.Error()
	if stalled, isNamed := errors.AsType[*accessibility.StallError](stall); isNamed {
		named, reason = stalled.PID, stalled.Reason
	}
	pid, subject, basis, shown := w.shown(named)
	if shown {
		w.blamed = pid
		detail := subject + " has not answered the accessibility service yet: " + reason + "; " + basis + ", so the service is left running"
		w.logger.Warn(detail)
		return E.Extend(fault.ErrNotAnswering, detail)
	}
	w.blamed = 0
	waited := "it waited on " + subject + "; " + basis
	w.logger.Warn("the device's accessibility service stopped answering: ", reason, "; ", waited, ", so it is restarted")
	if w.client != nil {
		_ = w.client.CloseCause(stall)
		w.client = nil
	}
	w.conn.connection.recordStall()
	w.conn.connection.setAXClean(false)
	performed := ""
	if job.action {
		performed = "; the action may have been performed"
	}
	if err := w.restart("it stopped answering"); err != nil {
		return E.Extend(ErrStalled, reason, "; ", waited, performed, "; restarting it failed: ", err)
	}
	return E.Extend(ErrStalled, reason, "; ", waited, performed, "; it was restarted, and the elements read before are gone; read the screen again")
}

func (w *axWorker) shown(named uint64) (pid uint64, subject, basis string, shown bool) {
	front := w.conn.front
	front.access.Lock()
	current := front.current
	front.access.Unlock()
	ctx, cancel := context.WithTimeout(w.conn.ctx, restartLimit)
	defer cancel()
	executables := make(map[uint64]string)
	processes, err := w.conn.backend.ListProcesses(ctx)
	if err != nil {
		w.logger.Debug(E.Cause(err, "list the processes to name a stalled one"))
	}
	for _, process := range processes {
		executables[process.PID] = process.Executable
	}
	describe := func(pid uint64) string {
		text := "process " + strconv.FormatUint(pid, 10)
		if executable := executables[pid]; executable != "" {
			text += " " + executable
		}
		bundleID := front.driver.bundleOf(pid)
		if bundleID == "" && pid == current.pid {
			bundleID = current.bundleID
		}
		if bundleID != "" {
			return bundleID + " (" + text + ")"
		}
		return text
	}
	pid = named
	via := ""
	switch {
	case named != 0:
	case w.blamed != 0:
		pid, via = w.blamed, "the request names no process, and "+describe(w.blamed)+" was in front when the service first stopped answering; "
	case current.pid != 0:
		pid, via = current.pid, "the request names no process, so it waits on the application in front; "
	default:
		return 0, "the application in front (not known yet)", "the request names no process, so it waits on the application in front, which is on the screen", true
	}
	subject = describe(pid)
	switch {
	case pid == current.pid:
		return pid, subject, via + "it is the application in front", true
	case pid == w.conn.springboard.Load(), strings.HasSuffix(executables[pid], "/SpringBoard.app/SpringBoard"):
		return pid, subject, via + "it is SpringBoard, which is on the screen", true
	}
	running, err := front.driver.isForeground(ctx, pid)
	switch {
	case err != nil:
		return pid, subject, via + "its foreground state could not be read: " + err.Error(), true
	case running:
		return pid, subject, via + "the device runs it in the foreground", true
	}
	return pid, subject, via + "the device does not run it in the foreground", false
}

func (w *axWorker) restart(reason string) error {
	ctx, cancel := context.WithTimeout(w.conn.ctx, restartLimit)
	defer cancel()
	pid, err := w.daemonPID(ctx)
	if err != nil {
		return err
	}
	return w.kill(ctx, pid, reason)
}

func (w *axWorker) kill(ctx context.Context, pid uint64, reason string) error {
	if pid != 0 {
		w.logger.Debug("restarting axauditd, as ", reason)
		if _, err := w.conn.backend.SignalProcess(ctx, pid, syscall.SIGKILL); err != nil {
			return err
		}
	}
	w.generation.Add(1)
	w.conn.nodes.clear()
	w.conn.connection.setAXClean(true)
	return nil
}

func (w *axWorker) daemonPID(ctx context.Context) (uint64, error) {
	processes, err := w.conn.backend.ListProcesses(ctx)
	if err != nil {
		return 0, err
	}
	return common.Find(processes, func(it apps.Process) bool {
		return strings.HasSuffix(it.Executable, "/AccessibilityAudit.framework/Support/axauditd")
	}).PID, nil
}

func (w *axWorker) watch(client *accessibility.RemoteClient) {
	for {
		select {
		case <-client.Done():
			select {
			case w.wake <- struct{}{}:
			default:
			}
			return
		case <-client.ScreenViewingNotifications():
		}
		go func() {
			var count int
			err := w.do(w.conn.ctx, true, 0, func(ctx context.Context, client *accessibility.RemoteClient) (err error) {
				count, err = client.DismissScreenViewingNotifications(ctx)
				return
			})
			if count != 0 {
				w.logger.Debug("cleared ", count, " screen-viewing notifications")
			}
			if err != nil && w.conn.ctx.Err() == nil {
				w.logger.Warn(E.Cause(err, "clear screen-viewing notifications"))
			}
		}()
	}
}

func (s *Connection) axClean() bool {
	s.access.Lock()
	defer s.access.Unlock()
	return s.daemonClean
}

func (s *Connection) setAXClean(clean bool) {
	s.access.Lock()
	s.daemonClean = clean
	s.access.Unlock()
}

func (s *Connection) recordStall() {
	s.access.Lock()
	defer s.access.Unlock()
	s.stalls = append(common.Filter(s.stalls, func(at time.Time) bool { return time.Since(at) < stallWindow }), time.Now())
}

func (s *Connection) stallsAllowed() error {
	s.access.Lock()
	defer s.access.Unlock()
	s.stalls = common.Filter(s.stalls, func(at time.Time) bool { return time.Since(at) < stallWindow })
	if len(s.stalls) < stallLimit {
		return nil
	}
	return E.Cause1(fault.ErrUnavailable, E.New("the device's accessibility service stopped answering ", len(s.stalls), " times in ", stallWindow,
		" and was restarted each time; it is tried again ", time.Until(s.stalls[0].Add(stallWindow)).Round(time.Second), " from now"))
}
