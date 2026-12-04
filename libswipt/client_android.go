//go:build android

package libSwipt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	androidpb "github.com/swipt-automation/swipt/internal/android/proto"
	"github.com/swipt-automation/swipt/internal/automation"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

const uploadChunkSize = 256 << 10

type InstalledSwipletIterator interface {
	Len() int32
	HasNext() bool
	Next() *InstalledSwiplet
}

type BoolIterator interface {
	Len() int32
	HasNext() bool
	Next() bool
}

var (
	_ InstalledSwipletIterator = (*iterator[*InstalledSwiplet])(nil)
	_ BoolIterator             = (*iterator[bool])(nil)
)

type ClientDialer interface {
	Dial() (int32, error)
	IsAlive() bool
}

type ClientHandler interface {
	OnStarting()
	OnRunning(deviceName string, settings *CoreSettings)
	OnFailed(message string)
	OnSwiplets(swiplets InstalledSwipletIterator)
	OnService(swiplet string, service *ServiceState)
	OnSettings(settings *CoreSettings)
	OnPublication(status *PublicationStatus)
	OnRecordingFailure(message string)
}

type CoreSettings struct {
	AutoUnlock             bool
	UnlockType             int32
	UnlockPasscode         string
	LocalEnabled           bool
	LocalPort              int32
	LocalAuthenticates     bool
	LocalToken             string
	CloudflareEnabled      bool
	CloudflareMode         int32
	CloudflarePath         string
	CloudflareToken        string
	HasCloudflareAccount   bool
	CloudflareCredential   string
	CloudflareAccountName  string
	CloudflareZoneName     string
	CloudflareHostname     string
	TailscaleEnabled       bool
	TailscaleAuthenticates bool
	TailscaleToken         string
}

type PublicationStatus struct {
	LocalNetwork         bool
	LocalNetworkHostname string
	LocalNetworkError    string
	CloudflareHostname   string
	CloudflareError      string
	Tailscale            *TailscaleStatus
	TailscaleError       string
}

type InstalledSwiplet struct {
	ID           string
	Title        string
	Version      string
	VersionCode  int64
	Icon         *SwipletIcon
	HasIconImage bool
	HasService   bool
	NeedsUpdate  bool
	HasInterface bool
	Installed    int64
	localized    []*LocalizedName
	actions      []*SwipletAction
}

func (s *InstalledSwiplet) LocalizedTitles() LocalizedNameIterator {
	return newIterator(s.localized)
}

func (s *InstalledSwiplet) Actions() SwipletActionIterator {
	return newIterator(s.actions)
}

type SwipletInterface struct {
	File            string
	Source          string
	DataDirectory   string
	AssetsDirectory string
	CacheDirectory  string
}

type InspectedSwiplet struct {
	ID        string
	Title     string
	Version   string
	Icon      *SwipletIcon
	IconImage []byte
	Install   *SwipletInstall
	Invalid   bool
	localized []*LocalizedName
}

func (s *InspectedSwiplet) LocalizedTitles() LocalizedNameIterator {
	return newIterator(s.localized)
}

type CoreActionResult struct {
	Output       string
	HasError     bool
	ErrorName    string
	ErrorMessage string
}

type CoreActionObserver interface {
	OnValue(value string)
}

type TailscaleURLHandler interface {
	OnURL(url string)
}

type ChunkConsumer interface {
	WriteChunk(chunk []byte) error
}

type InterfaceHandler interface {
	OnDatabaseChange(database string, path string, table string, rowID int64)
	OnService(service *ServiceState)
}

type RequirementList struct {
	items []*androidpb.Requirement
}

func NewRequirementList() *RequirementList {
	return &RequirementList{}
}

func (l *RequirementList) Add(minimumAPILevel int64, platform string) {
	l.items = append(l.items, &androidpb.Requirement{MinimumApiLevel: minimumAPILevel, Platform: platform})
}

type boundConn struct {
	net.Conn
	stop func() bool
}

func (c *boundConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

type Client struct {
	dialer     ClientDialer
	handler    ClientHandler
	access     sync.Mutex
	activeCtx  context.Context
	stopActive context.CancelFunc
	stoppedCtx context.Context
	conn       *grpc.ClientConn
	dialErr    atomic.Pointer[error]
	system     androidpb.SystemServiceClient
	settings   androidpb.SettingsServiceClient
	swiplets   androidpb.SwipletServiceClient
	interfaces androidpb.InterfaceServiceClient
}

func NewClient(dialer ClientDialer, handler ClientHandler) (*Client, error) {
	stoppedCtx, stop := context.WithCancel(context.Background())
	stop()
	client := &Client{dialer: dialer, handler: handler, activeCtx: stoppedCtx, stoppedCtx: stoppedCtx}
	conn, err := grpc.NewClient(
		"passthrough:///core",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			activeCtx := client.context()
			if activeCtx.Err() != nil {
				err := E.New("the device service isn't connected")
				client.dialErr.Store(&err)
				return nil, err
			}
			fd, err := dialer.Dial()
			if err != nil {
				client.dialErr.Store(&err)
				return nil, err
			}
			client.dialErr.Store(nil)
			file := os.NewFile(uintptr(fd), "connection")
			if file == nil {
				return nil, E.New("invalid file descriptor")
			}
			defer file.Close()
			netConn, err := net.FileConn(file)
			if err != nil {
				return nil, err
			}
			stopConn := context.AfterFunc(activeCtx, func() { _ = netConn.Close() })
			return &boundConn{Conn: netConn, stop: stopConn}, nil
		}),
	)
	if err != nil {
		return nil, err
	}
	client.conn = conn
	client.system = androidpb.NewSystemServiceClient(conn)
	client.settings = androidpb.NewSettingsServiceClient(conn)
	client.swiplets = androidpb.NewSwipletServiceClient(conn)
	client.interfaces = androidpb.NewInterfaceServiceClient(conn)
	return client, nil
}

func (c *Client) context() context.Context {
	c.access.Lock()
	defer c.access.Unlock()
	return c.activeCtx
}

func (c *Client) Connect() {
	c.access.Lock()
	if c.stopActive != nil {
		c.stopActive()
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.activeCtx = ctx
	c.stopActive = cancel
	c.access.Unlock()
	go c.run(ctx)
}

func (c *Client) Disconnect() {
	c.access.Lock()
	stop := c.stopActive
	c.activeCtx = c.stoppedCtx
	c.stopActive = nil
	c.access.Unlock()
	if stop != nil {
		stop()
	}
}

func (c *Client) rpcError(err error) error {
	if err == nil {
		return nil
	}
	if st, ok := status.FromError(err); ok {
		if st.Code() == codes.Unavailable {
			if dialErr := c.dialErr.Load(); dialErr != nil {
				return *dialErr
			}
		}
		return E.New(st.Message())
	}
	return err
}

func (c *Client) run(ctx context.Context) {
	backoff := 500 * time.Millisecond
	failed := false
	for ctx.Err() == nil && c.dialer.IsAlive() {
		c.conn.ResetConnectBackoff()
		if !failed {
			c.handler.OnStarting()
		}
		info, err := c.system.GetInfo(ctx, &emptypb.Empty{})
		var current *androidpb.Settings
		if err == nil {
			current, err = c.settings.GetSettings(ctx, &emptypb.Empty{})
		}
		if err != nil {
			if ctx.Err() != nil || !c.dialer.IsAlive() {
				return
			}
			failed = true
			c.handler.OnFailed(c.rpcError(err).Error())
		} else {
			failed = false
			backoff = 500 * time.Millisecond
			c.handler.OnRunning(info.DeviceName, settingsFromProto(current))
			c.watch(ctx)
			if ctx.Err() != nil || !c.dialer.IsAlive() {
				return
			}
			c.handler.OnStarting()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (c *Client) watch(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var group sync.WaitGroup
	run := func(work func() error) {
		group.Go(func() {
			_ = work()
			cancel()
		})
	}
	run(func() error {
		stream, err := c.swiplets.WatchSwiplets(ctx, &emptypb.Empty{})
		if err != nil {
			return err
		}
		for {
			response, err := stream.Recv()
			if err != nil {
				return err
			}
			c.handler.OnSwiplets(newIterator(common.Map(response.Swiplets, installedSwipletFromProto)))
		}
	})
	run(func() error {
		stream, err := c.swiplets.WatchServices(ctx, &androidpb.WatchServicesRequest{})
		if err != nil {
			return err
		}
		for {
			changed, err := stream.Recv()
			if err != nil {
				return err
			}
			c.handler.OnService(changed.SwipletId, serviceStateFromProto(changed.Service))
		}
	})
	run(func() error {
		stream, err := c.settings.WatchSettings(ctx, &emptypb.Empty{})
		if err != nil {
			return err
		}
		for {
			updated, err := stream.Recv()
			if err != nil {
				return err
			}
			c.handler.OnSettings(settingsFromProto(updated))
		}
	})
	run(func() error {
		stream, err := c.settings.WatchPublication(ctx, &emptypb.Empty{})
		if err != nil {
			return err
		}
		for {
			updated, err := stream.Recv()
			if err != nil {
				return err
			}
			c.handler.OnPublication(publicationFromProto(updated))
		}
	})
	run(func() error {
		stream, err := c.system.WatchAlerts(ctx, &emptypb.Empty{})
		if err != nil {
			return err
		}
		for {
			alert, err := stream.Recv()
			if err != nil {
				return err
			}
			if failure := alert.GetRecordingFailure(); failure != nil {
				c.handler.OnRecordingFailure(failure.Message)
			}
		}
	})
	group.Wait()
}

func (c *Client) CacheSize() (int64, error) {
	response, err := c.system.GetCacheSize(c.context(), &emptypb.Empty{})
	if err != nil {
		return 0, c.rpcError(err)
	}
	return response.Bytes, nil
}

func (c *Client) ClearCaches() error {
	_, err := c.system.ClearCaches(c.context(), &emptypb.Empty{})
	return c.rpcError(err)
}

func (c *Client) UpdateSettings(settings *CoreSettings) (*CoreSettings, error) {
	updated, err := c.settings.UpdateSettings(c.context(), settingsToProto(settings))
	if err != nil {
		return nil, c.rpcError(err)
	}
	return settingsFromProto(updated), nil
}

func (c *Client) ApplySetup() error {
	_, err := c.settings.ApplySetup(c.context(), &emptypb.Empty{})
	return c.rpcError(err)
}

type TailscaleLoginCall struct {
	client  *Client
	handler TailscaleURLHandler
	ctx     context.Context
	cancel  context.CancelFunc
}

func (c *Client) NewTailscaleLogin(handler TailscaleURLHandler) *TailscaleLoginCall {
	ctx, cancel := context.WithCancel(c.context())
	return &TailscaleLoginCall{client: c, handler: handler, ctx: ctx, cancel: cancel}
}

func (l *TailscaleLoginCall) Run() error {
	defer l.cancel()
	stream, err := l.client.settings.LogInTailscale(l.ctx, &emptypb.Empty{})
	if err != nil {
		return l.client.rpcError(err)
	}
	for {
		step, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return l.client.rpcError(err)
		}
		if url, ok := step.Step.(*androidpb.LogInTailscaleResponse_Url); ok {
			l.handler.OnURL(url.Url)
		}
	}
}

func (l *TailscaleLoginCall) Cancel() {
	l.cancel()
}

func (c *Client) LogOutTailscale() error {
	_, err := c.settings.LogOutTailscale(c.context(), &emptypb.Empty{})
	return c.rpcError(err)
}

func (c *Client) SetServiceEnabled(swiplet string, enabled bool) (*ServiceState, error) {
	response, err := c.swiplets.SetServiceEnabled(c.context(), &androidpb.SetServiceEnabledRequest{
		SwipletId: swiplet,
		Enabled:   enabled,
	})
	if err != nil {
		return nil, c.rpcError(err)
	}
	return serviceStateFromProto(response.Service), nil
}

type CoreActionCall struct {
	client   *Client
	swiplet  string
	action   string
	input    string
	observer CoreActionObserver
	ctx      context.Context
	cancel   context.CancelFunc
}

func (c *Client) NewActionCall(swiplet, action, input string, observer CoreActionObserver) *CoreActionCall {
	ctx, cancel := context.WithCancel(c.context())
	return &CoreActionCall{
		client: c, swiplet: swiplet, action: action, input: input, observer: observer, ctx: ctx, cancel: cancel,
	}
}

func (a *CoreActionCall) Run() (*CoreActionResult, error) {
	defer a.cancel()
	request := &androidpb.CallActionRequest{SwipletId: a.swiplet, Action: a.action}
	if a.input != "" {
		value := &structpb.Value{}
		if err := protojson.Unmarshal([]byte(a.input), value); err != nil {
			return nil, err
		}
		request.Input = value
	}
	stream, err := a.client.swiplets.CallAction(a.ctx, request)
	if err != nil {
		return nil, a.client.rpcError(err)
	}
	out := &CoreActionResult{Output: "null"}
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, a.client.rpcError(err)
		}
		switch item := part.Part.(type) {
		case *androidpb.CallActionResponse_Value:
			encoded, err := protojson.Marshal(item.Value)
			if err != nil {
				return nil, err
			}
			a.observer.OnValue(string(encoded))
		case *androidpb.CallActionResponse_Result:
			if failure := item.Result.GetError(); failure != nil {
				out.HasError = true
				out.ErrorName = failure.Name
				out.ErrorMessage = failure.Message
			} else if output := item.Result.GetOutput(); output != nil {
				encoded, err := protojson.Marshal(output)
				if err != nil {
					return nil, err
				}
				out.Output = string(encoded)
			}
		}
	}
}

func (a *CoreActionCall) Cancel() {
	a.cancel()
}

func (c *Client) SwipletIcon(swiplet string) ([]byte, error) {
	response, err := c.swiplets.GetSwipletIcon(c.context(), &androidpb.GetSwipletIconRequest{SwipletId: swiplet})
	if err != nil {
		return nil, c.rpcError(err)
	}
	return response.Image, nil
}

func (c *Client) SwipletInterface(swiplet string) (*SwipletInterface, error) {
	response, err := c.swiplets.GetSwipletInterface(c.context(), &androidpb.GetSwipletInterfaceRequest{SwipletId: swiplet})
	if err != nil {
		return nil, c.rpcError(err)
	}
	return &SwipletInterface{
		File:            response.File,
		Source:          response.Source,
		DataDirectory:   response.DataDirectory,
		AssetsDirectory: response.AssetsDirectory,
		CacheDirectory:  response.CacheDirectory,
	}, nil
}

func (c *Client) ReadSwipletFile(swiplet, root, path string, consumer ChunkConsumer) error {
	stream, err := c.swiplets.ReadSwipletFile(c.context(), &androidpb.ReadSwipletFileRequest{
		SwipletId: swiplet,
		Root:      root,
		Path:      path,
	})
	if err != nil {
		return c.rpcError(err)
	}
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return c.rpcError(err)
		}
		if err = consumer.WriteChunk(part.Chunk); err != nil {
			return err
		}
	}
}

func (c *Client) ExportSwiplet(swiplet, destination string) error {
	file, err := os.Create(destination)
	if err != nil {
		return err
	}
	stream, err := c.swiplets.ExportSwiplet(c.context(), &androidpb.ExportSwipletRequest{SwipletId: swiplet})
	if err != nil {
		_ = file.Close()
		return c.rpcError(err)
	}
	for {
		part, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			_ = file.Close()
			return c.rpcError(recvErr)
		}
		if _, writeErr := file.Write(part.Chunk); writeErr != nil {
			_ = file.Close()
			return writeErr
		}
	}
	return file.Close()
}

func (c *Client) RemoveSwiplet(swiplet string) error {
	_, err := c.swiplets.RemoveSwiplet(c.context(), &androidpb.RemoveSwipletRequest{SwipletId: swiplet})
	return c.rpcError(err)
}

func (c *Client) ClearSwipletData(swiplet string) error {
	_, err := c.swiplets.ClearSwipletData(c.context(), &androidpb.ClearSwipletDataRequest{SwipletId: swiplet})
	return c.rpcError(err)
}

func (c *Client) SwipletDataSize(swiplet string) (int64, error) {
	response, err := c.swiplets.GetSwipletDataSize(c.context(), &androidpb.GetSwipletDataSizeRequest{SwipletId: swiplet})
	if err != nil {
		return 0, c.rpcError(err)
	}
	return response.Bytes, nil
}

func (c *Client) CheckCompatibility(requirements *RequirementList) (BoolIterator, error) {
	response, err := c.swiplets.CheckCompatibility(c.context(), &androidpb.CheckCompatibilityRequest{Requirements: requirements.items})
	if err != nil {
		return nil, c.rpcError(err)
	}
	return newIterator(common.Map(response.Incompatibilities, func(item androidpb.Incompatibility) bool {
		return item == androidpb.Incompatibility_INCOMPATIBILITY_UNSPECIFIED
	})), nil
}

func sendArchive(file string, send func(*androidpb.DeploySwipletRequest) error) error {
	opened, err := os.Open(file)
	if err != nil {
		return err
	}
	defer opened.Close()
	buffer := make([]byte, uploadChunkSize)
	for {
		count, err := opened.Read(buffer)
		if count > 0 {
			if sendErr := send(&androidpb.DeploySwipletRequest{Chunk: bytes.Clone(buffer[:count])}); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (c *Client) InspectSwiplet(file string) (*InspectedSwiplet, error) {
	stream, err := c.swiplets.InspectSwiplet(c.context())
	if err != nil {
		return nil, c.rpcError(err)
	}
	sendErr := sendArchive(file, stream.Send)
	response, closeErr := stream.CloseAndRecv()
	if closeErr != nil {
		if status.Code(closeErr) == codes.InvalidArgument {
			return &InspectedSwiplet{Invalid: true}, nil
		}
		return nil, c.rpcError(closeErr)
	}
	if sendErr != nil {
		return nil, c.rpcError(sendErr)
	}
	swiplet := response.GetSwiplet()
	install := &SwipletInstall{
		ID:               swiplet.GetId(),
		ErrorMessage:     response.IncompatibilityMessage,
		MinimumOSVersion: response.MinimumOsVersion,
		BelowOSVersion:   response.BelowOsVersion,
	}
	switch response.Incompatibility {
	case androidpb.Incompatibility_INCOMPATIBILITY_UNSPECIFIED:
		install.ErrorCode = SwipletErrorNone
	case androidpb.Incompatibility_INCOMPATIBILITY_SWIPT_OUTDATED:
		install.ErrorCode = SwipletErrorOutdated
	case androidpb.Incompatibility_INCOMPATIBILITY_SWIPLET_OUTDATED:
		install.ErrorCode = SwipletErrorSwipletOutdated
	case androidpb.Incompatibility_INCOMPATIBILITY_OS_OUTDATED, androidpb.Incompatibility_INCOMPATIBILITY_OS_TOO_NEW:
		install.ErrorCode = SwipletErrorOSOutdated
	case androidpb.Incompatibility_INCOMPATIBILITY_OS_UNSUPPORTED:
		install.ErrorCode = SwipletErrorUnsupportedOS
	default:
		install.ErrorCode = SwipletErrorFailed
	}
	return &InspectedSwiplet{
		ID:        swiplet.GetId(),
		Title:     swiplet.GetTitle(),
		Version:   swiplet.GetVersion(),
		Icon:      iconFromProto(swiplet.GetIcon()),
		IconImage: response.Icon,
		Install:   install,
		localized: newLocalizedNames(swiplet.GetLocalizedTitles()),
	}, nil
}

func (c *Client) DeploySwiplet(file string) (string, error) {
	stream, err := c.swiplets.DeploySwiplet(c.context())
	if err != nil {
		return "", c.rpcError(err)
	}
	sendErr := sendArchive(file, stream.Send)
	response, closeErr := stream.CloseAndRecv()
	if closeErr != nil {
		return "", c.rpcError(closeErr)
	}
	if sendErr != nil {
		return "", c.rpcError(sendErr)
	}
	return response.GetSwiplet().GetId(), nil
}

func (c *Client) WriteLog(swiplet string, level int32, message string) error {
	protoLevel := androidpb.LogLevel_LOG_LEVEL_INFO
	switch level {
	case LogLevelError:
		protoLevel = androidpb.LogLevel_LOG_LEVEL_ERROR
	case LogLevelWarn:
		protoLevel = androidpb.LogLevel_LOG_LEVEL_WARN
	case LogLevelDebug:
		protoLevel = androidpb.LogLevel_LOG_LEVEL_DEBUG
	}
	_, err := c.interfaces.WriteLog(c.context(), &androidpb.WriteLogRequest{
		SwipletId: swiplet,
		Level:     protoLevel,
		Message:   message,
	})
	return c.rpcError(err)
}

type InterfaceSession struct {
	client  *Client
	ctx     context.Context
	cancel  context.CancelFunc
	access  sync.Mutex
	changed chan struct{}
	session string
	failure error
}

func (c *Client) OpenInterface(swiplet string, handler InterfaceHandler) *InterfaceSession {
	ctx, cancel := context.WithCancel(context.Background())
	session := &InterfaceSession{
		client:  c,
		ctx:     ctx,
		cancel:  cancel,
		changed: make(chan struct{}),
	}
	go session.run(swiplet, handler)
	return session
}

func (s *InterfaceSession) setState(session string, failure error) {
	s.access.Lock()
	s.session = session
	s.failure = failure
	close(s.changed)
	s.changed = make(chan struct{})
	s.access.Unlock()
}

func (s *InterfaceSession) awaitSession() (string, error) {
	for {
		s.access.Lock()
		session, failure, changed := s.session, s.failure, s.changed
		s.access.Unlock()
		if session != "" {
			return session, nil
		}
		if failure != nil {
			return "", failure
		}
		select {
		case <-changed:
		case <-s.ctx.Done():
			return "", s.ctx.Err()
		}
	}
}

func (s *InterfaceSession) run(swiplet string, handler InterfaceHandler) {
	backoff := 250 * time.Millisecond
	for s.ctx.Err() == nil {
		s.setState("", nil)
		stream, err := s.client.interfaces.OpenInterface(s.ctx, &androidpb.OpenInterfaceRequest{SwipletId: swiplet})
		if err == nil {
			for {
				event, recvErr := stream.Recv()
				if recvErr != nil {
					err = recvErr
					break
				}
				switch item := event.Event.(type) {
				case *androidpb.InterfaceEvent_Session:
					backoff = 250 * time.Millisecond
					s.setState(item.Session, nil)
				case *androidpb.InterfaceEvent_DatabaseChange:
					change := item.DatabaseChange
					handler.OnDatabaseChange(change.Database, change.Path, change.Table, change.RowId)
				case *androidpb.InterfaceEvent_Service:
					handler.OnService(serviceStateFromProto(item.Service))
				}
			}
		}
		if s.ctx.Err() != nil {
			return
		}
		if err != nil {
			s.setState("", s.client.rpcError(err))
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (s *InterfaceSession) Start(id, name, arguments string, completion SwipletWebCompletion) {
	go func() {
		session, err := s.awaitSession()
		if err != nil {
			completion.Done(&SwipletWebValue{Failure: automation.FailureOf(err)})
			return
		}
		response, err := s.client.interfaces.StartWeb(s.ctx, &androidpb.StartWebRequest{
			Session: session, Id: id, Name: name, Arguments: arguments,
		})
		if err != nil {
			completion.Done(&SwipletWebValue{Failure: automation.FailureOf(s.client.rpcError(err))})
			return
		}
		switch result := response.Result.(type) {
		case *androidpb.StartWebResponse_Data:
			completion.Done(&SwipletWebValue{Data: result.Data, IsData: true})
		case *androidpb.StartWebResponse_Failure:
			completion.Done(&SwipletWebValue{Failure: result.Failure})
		case *androidpb.StartWebResponse_Json:
			value := result.Json
			if value == "" {
				value = "null"
			}
			completion.Done(&SwipletWebValue{JSON: value})
		default:
			completion.Done(&SwipletWebValue{JSON: "null"})
		}
	}()
}

func (s *InterfaceSession) Cancel(id string) {
	go func() {
		session, err := s.awaitSession()
		if err != nil {
			return
		}
		_, _ = s.client.interfaces.CancelWeb(s.ctx, &androidpb.CancelWebRequest{Session: session, Id: id})
	}()
}

func (s *InterfaceSession) Put(data []byte) (string, error) {
	session, err := s.awaitSession()
	if err != nil {
		return "", err
	}
	response, err := s.client.interfaces.PutWeb(s.ctx, &androidpb.PutWebRequest{
		Session: session,
		Data:    bytes.Clone(data),
	})
	if err != nil {
		return "", s.client.rpcError(err)
	}
	return response.Id, nil
}

func (s *InterfaceSession) Release(id, reason string) {
	go func() {
		session, err := s.awaitSession()
		if err != nil {
			return
		}
		_, _ = s.client.interfaces.ReleaseWeb(s.ctx, &androidpb.ReleaseWebRequest{
			Session: session, Id: id, Reason: reason,
		})
	}()
}

func (s *InterfaceSession) OpenFile(root, path string) (string, error) {
	session, err := s.awaitSession()
	if err != nil {
		return "", err
	}
	response, err := s.client.interfaces.OpenWebFile(s.ctx, &androidpb.OpenWebFileRequest{
		Session: session, Root: root, Path: path,
	})
	if err != nil {
		return "", s.client.rpcError(err)
	}
	return response.Id, nil
}

func (s *InterfaceSession) Compression(format, mode string) (StringIterator, error) {
	session, err := s.awaitSession()
	if err != nil {
		return nil, err
	}
	response, err := s.client.interfaces.OpenWebCompression(s.ctx, &androidpb.OpenWebCompressionRequest{
		Session: session, Format: format, Mode: mode,
	})
	if err != nil {
		return nil, s.client.rpcError(err)
	}
	return newIterator(response.Ids), nil
}

func (s *InterfaceSession) Database(request string) (string, error) {
	session, err := s.awaitSession()
	if err != nil {
		return "", err
	}
	response, err := s.client.interfaces.QueryDatabase(s.ctx, &androidpb.QueryDatabaseRequest{
		Session: session, Request: request,
	})
	if err != nil {
		return "", s.client.rpcError(err)
	}
	return response.Result, nil
}

func (s *InterfaceSession) Close() {
	s.cancel()
}

func iconFromProto(icon *androidpb.SwipletIcon) *SwipletIcon {
	if icon == nil {
		return &SwipletIcon{}
	}
	return &SwipletIcon{Color: icon.Color, Symbol: icon.Symbol, SymbolColor: icon.SymbolColor}
}

func serviceStateFromProto(state *androidpb.ServiceState) *ServiceState {
	if state == nil {
		return &ServiceState{Status: "stopped"}
	}
	statusName := "stopped"
	switch state.Status {
	case androidpb.ServiceStatus_SERVICE_STATUS_STARTING:
		statusName = "starting"
	case androidpb.ServiceStatus_SERVICE_STATUS_RUNNING:
		statusName = "running"
	case androidpb.ServiceStatus_SERVICE_STATUS_FAILED:
		statusName = "failed"
	}
	var message string
	if state.Error != nil {
		message = state.Error.Name + ": " + state.Error.Message
	}
	var since int64
	if state.Since != nil {
		since = state.Since.Seconds*1000 + int64(state.Since.Nanos)/1_000_000
	}
	return &ServiceState{Enabled: state.Enabled, Status: statusName, Error: message, Since: since}
}

func installedSwipletFromProto(swiplet *androidpb.Swiplet) *InstalledSwiplet {
	var installed int64
	if swiplet.Installed != nil {
		installed = swiplet.Installed.Seconds*1000 + int64(swiplet.Installed.Nanos)/1_000_000
	}
	return &InstalledSwiplet{
		ID:           swiplet.Id,
		Title:        swiplet.Title,
		Version:      swiplet.Version,
		VersionCode:  swiplet.VersionCode,
		Icon:         iconFromProto(swiplet.Icon),
		HasIconImage: swiplet.GetIcon().GetHasImage(),
		HasService:   swiplet.HasService,
		NeedsUpdate:  swiplet.NeedsUpdate,
		HasInterface: swiplet.HasInterface,
		Installed:    installed,
		localized:    newLocalizedNames(swiplet.LocalizedTitles),
		actions: common.Map(swiplet.Actions, func(action *androidpb.SwipletAction) *SwipletAction {
			var inputSchema string
			if action.InputSchema != nil {
				if encoded, err := protojson.Marshal(action.InputSchema); err == nil {
					inputSchema = string(encoded)
				}
			}
			return &SwipletAction{
				Name:        action.Name,
				Title:       action.Title,
				Summary:     action.Description,
				Stream:      action.Stream,
				InputSchema: inputSchema,
			}
		}),
	}
}

func settingsFromProto(settings *androidpb.Settings) *CoreSettings {
	local := settings.GetLocalNetwork()
	cloudflare := settings.GetCloudflare()
	tailscale := settings.GetTailscale()
	out := &CoreSettings{
		AutoUnlock:             settings.GetAutoUnlock(),
		UnlockType:             unlockTypeFromProto(settings.GetUnlockType()),
		UnlockPasscode:         settings.GetUnlockPasscode(),
		LocalEnabled:           local.GetEnabled(),
		LocalPort:              int32(local.GetPort()),
		LocalAuthenticates:     local.GetAuthenticates(),
		LocalToken:             local.GetToken(),
		CloudflareEnabled:      cloudflare.GetEnabled(),
		CloudflareMode:         CloudflareModeQuickTunnel,
		CloudflarePath:         cloudflare.GetPath(),
		CloudflareToken:        cloudflare.GetToken(),
		CloudflareHostname:     cloudflare.GetHostname(),
		TailscaleEnabled:       tailscale.GetEnabled(),
		TailscaleAuthenticates: tailscale.GetAuthenticates(),
		TailscaleToken:         tailscale.GetToken(),
	}
	if cloudflare.GetMode() == androidpb.CloudflareMode_CLOUDFLARE_MODE_TUNNEL {
		out.CloudflareMode = CloudflareModeTunnel
	}
	if account := cloudflare.GetAccount(); account != nil {
		out.HasCloudflareAccount = true
		out.CloudflareCredential = account.Credential
		out.CloudflareAccountName = account.Name
		out.CloudflareZoneName = account.Zone
	}
	return out
}

func settingsToProto(settings *CoreSettings) *androidpb.Settings {
	mode := androidpb.CloudflareMode_CLOUDFLARE_MODE_QUICK_TUNNEL
	if settings.CloudflareMode == CloudflareModeTunnel {
		mode = androidpb.CloudflareMode_CLOUDFLARE_MODE_TUNNEL
	}
	var account *androidpb.CloudflareAccount
	if settings.HasCloudflareAccount {
		account = &androidpb.CloudflareAccount{
			Credential: settings.CloudflareCredential,
			Name:       settings.CloudflareAccountName,
			Zone:       settings.CloudflareZoneName,
		}
	}
	return &androidpb.Settings{
		AutoUnlock:     settings.AutoUnlock,
		UnlockType:     unlockTypeToProto(settings.UnlockType),
		UnlockPasscode: settings.UnlockPasscode,
		LocalNetwork: &androidpb.LocalNetworkSettings{
			Enabled:       settings.LocalEnabled,
			Port:          uint32(settings.LocalPort),
			Authenticates: settings.LocalAuthenticates,
			Token:         settings.LocalToken,
		},
		Cloudflare: &androidpb.CloudflareSettings{
			Enabled:  settings.CloudflareEnabled,
			Mode:     mode,
			Path:     settings.CloudflarePath,
			Token:    settings.CloudflareToken,
			Account:  account,
			Hostname: settings.CloudflareHostname,
		},
		Tailscale: &androidpb.TailscaleSettings{
			Enabled:       settings.TailscaleEnabled,
			Authenticates: settings.TailscaleAuthenticates,
			Token:         settings.TailscaleToken,
		},
	}
}

func unlockTypeFromProto(kind androidpb.UnlockType) int32 {
	switch kind {
	case androidpb.UnlockType_UNLOCK_TYPE_NONE:
		return UnlockNone
	case androidpb.UnlockType_UNLOCK_TYPE_PATTERN:
		return UnlockPattern
	case androidpb.UnlockType_UNLOCK_TYPE_PIN:
		return UnlockPIN
	case androidpb.UnlockType_UNLOCK_TYPE_PASSWORD:
		return UnlockPassword
	default:
		return UnlockDisabled
	}
}

func unlockTypeToProto(kind int32) androidpb.UnlockType {
	switch kind {
	case UnlockNone:
		return androidpb.UnlockType_UNLOCK_TYPE_NONE
	case UnlockPattern:
		return androidpb.UnlockType_UNLOCK_TYPE_PATTERN
	case UnlockPIN:
		return androidpb.UnlockType_UNLOCK_TYPE_PIN
	case UnlockPassword:
		return androidpb.UnlockType_UNLOCK_TYPE_PASSWORD
	default:
		return androidpb.UnlockType_UNLOCK_TYPE_UNSPECIFIED
	}
}

func publicationFromProto(status *androidpb.PublicationStatus) *PublicationStatus {
	out := &PublicationStatus{
		LocalNetwork:         status.GetLocalNetwork(),
		LocalNetworkHostname: status.GetLocalNetworkHostname(),
		LocalNetworkError:    status.GetLocalNetworkError(),
		CloudflareHostname:   status.GetCloudflareHostname(),
		CloudflareError:      status.GetCloudflareError(),
		TailscaleError:       status.GetTailscaleError(),
	}
	if node := status.GetTailscale(); node != nil {
		state := TailscaleStateStarting
		switch node.State {
		case androidpb.TailscaleState_TAILSCALE_STATE_STOPPED:
			state = TailscaleStateStopped
		case androidpb.TailscaleState_TAILSCALE_STATE_NEEDS_LOGIN:
			state = TailscaleStateNeedsLogin
		case androidpb.TailscaleState_TAILSCALE_STATE_NEEDS_MACHINE_AUTH:
			state = TailscaleStateNeedsMachineAuth
		case androidpb.TailscaleState_TAILSCALE_STATE_RUNNING:
			state = TailscaleStateRunning
		}
		out.Tailscale = &TailscaleStatus{
			State:     state,
			LoginName: node.LoginName,
			Tailnet:   node.Tailnet,
			DNSName:   node.DnsName,
			Addresses: newIterator(node.Addresses),
		}
	}
	return out
}
