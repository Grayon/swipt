package device

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice/accessibility"
	"github.com/swipt-automation/swipt/internal/coredevice/apps"
)

const keptModels = 16

type conn struct {
	connection  *Connection
	logger      logger.ContextLogger
	backend     backend
	pasteboard  pasteboardClient
	ctx         context.Context
	cancel      context.CancelFunc
	events      *events
	ax          *axWorker
	front       *foreground
	darwin      *darwinNotifications
	nodes       nodeIndex
	lockState   lockStateReader
	viewingWake chan struct{}

	geometryAccess sync.Mutex
	geometry       phoneGeometry
	geometryAt     time.Time
	springboard    atomic.Uint64

	software hidInput
}

func newConn(s *Connection, session context.Context, b backend) *conn {
	ctx, cancel := context.WithCancel(session)
	c := &conn{
		connection: s, logger: s.logger, backend: b, ctx: ctx, cancel: cancel,
		events: newEvents(), viewingWake: make(chan struct{}, 1),
	}
	c.pasteboard = b.NewPasteboard(ctx)
	c.lockState.owner = c
	c.ax = newAXWorker(c)
	c.front = newForeground(c)
	c.darwin = newDarwinNotifications(c)
	if !s.options.Local {
		received, unsubscribe := c.events.subscribe(func(event Event) bool {
			return event.Kind == EventDevice && event.Name == keybagLockStatus
		})
		_, _, unwatch := c.darwin.watch()
		go c.watchScreenViewing(received, func() { unsubscribe(); unwatch() })
	}
	go c.ax.run()
	c.front.start()
	go func() { _, _ = c.lockState.recent(ctx) }()
	return c
}

func (c *conn) operation(ctx context.Context) (context.Context, context.CancelFunc) {
	operation, cancel := context.WithCancel(c.ctx)
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}
	return operation, func() {
		stop()
		cancel()
	}
}

func (c *conn) close() {
	<-c.ax.done
	c.front.close()
	c.darwin.close()
	c.lockState.close()
}

func (c *conn) pushed(push accessibility.Push) {
	event := Event{Kind: EventAccessibility, PID: push.PID, Notification: push.Notification}
	if push.Notification == 0 {
		event = Event{Kind: EventTree}
		if push.Frontmost != nil {
			event.PID = push.Frontmost.Ref.PID
		}
	}
	c.events.publish(event)
}

func (c *conn) springboardPID(ctx context.Context) (uint64, error) {
	if pid := c.springboard.Load(); pid != 0 {
		return pid, nil
	}
	processes, err := c.backend.ListProcesses(ctx)
	if err != nil {
		return 0, err
	}
	springboard := common.Find(processes, func(it apps.Process) bool { return strings.HasSuffix(it.Executable, "/SpringBoard.app/SpringBoard") })
	if springboard.PID == 0 {
		return 0, E.New("SpringBoard is not running")
	}
	c.springboard.Store(springboard.PID)
	return springboard.PID, nil
}

type nodeIndex struct {
	access sync.Mutex
	models []*PhoneModel
}

func (n *nodeIndex) add(model *PhoneModel) {
	n.access.Lock()
	defer n.access.Unlock()
	if slices.Contains(n.models, model) {
		return
	}
	n.models = append(n.models, model)
	if len(n.models) > keptModels {
		n.models = slices.Delete(n.models, 0, len(n.models)-keptModels)
	}
}

func (n *nodeIndex) find(ref accessibility.ElementRef, generation uint64) *PhoneNode {
	n.access.Lock()
	defer n.access.Unlock()
	for _, model := range slices.Backward(n.models) {
		if node := model.Node(ref); node != nil && model.generation == generation {
			return node
		}
	}
	return nil
}

func (n *nodeIndex) clear() {
	n.access.Lock()
	n.models = nil
	n.access.Unlock()
}
