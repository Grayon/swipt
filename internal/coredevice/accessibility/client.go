package accessibility

import (
	"context"
	"net"
	"sync"

	F "github.com/sagernet/sing/common/format"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
)

// AXPTranslatorRequest request types, which the response carries back as
// associatedRequestType (24A446 AccessibilityPlatformTranslation
// -[AXPTranslator processTranslatorRequest:] 0x24fe57a4c, 0x24fe57bec).
const (
	requestApplication = 1
	requestAttribute   = 2
	requestFrontmost   = 4
	requestAttributes  = 5
	requestHitTest     = 6
	requestAction      = 7
	requestTree        = 11
)

// AXPAttribute numbers (24A446 AccessibilityPlatformTranslation
// __AXPAttributeToString 0x24fe585dc). In a requestAttribute request,
// attributeNative reads the native UIAccessibility attribute given as
// "parameter" (-[AXPTranslator_iOS processAttributeRequest:] 0x24fe4e4c8).
const (
	attributeBundleIdentifier = 6
	attributeCustomActions    = 13
	attributeFocusedElement   = 19
	attributeFrame            = 21
	attributeIdentifier       = 25
	attributeIsEnabled        = 27
	attributeIsValid          = 31
	attributeLabel            = 33
	attributeRawElementData   = 60
	attributeNative           = 63
	attributeTraits           = 77
)

// UIAccessibility native attributes (24A446 UIAccessibility
// -[NSObject(AXPrivCategory) _iosAccessibilityAttributeValue:] 0x1bb739f00).
const (
	nativeClassName = 5003
)

// AX trait bits (24A446 AXRuntime _kAXSelectedTrait 0x18f8773f0,
// _kAXNotEnabledTrait 0x18f877418, _kAXTextEntryTrait 0x18f877460,
// _kAXSecureTextFieldTrait 0x18f877498).
const (
	traitSelected        = 0x8
	traitNotEnabled      = 0x100
	traitTextEntry       = 0x40000
	traitSecureTextField = 0x01000000
)

type transport interface {
	exchange(ctx context.Context, requests []remoteRequest) ([]remoteResponse, error)
	close() error
}

type Client struct {
	transport            transport
	ctx                  context.Context
	cancel               context.CancelCauseFunc
	closeOnce            sync.Once
	closeErr             error
	mu                   sync.Mutex
	stateMu              sync.Mutex
	screenViewing        []translationObject
	screenViewingPending chan struct{}
	display              func() int
	pushed               func(Push)
}

func newClient(ctx context.Context, transport transport, display func() int, pushed func(Push)) *Client {
	operation, cancel := context.WithCancelCause(ctx)
	c := &Client{
		transport:            transport,
		ctx:                  operation,
		cancel:               cancel,
		screenViewingPending: make(chan struct{}, 1),
		display:              display,
		pushed:               pushed,
	}
	context.AfterFunc(operation, func() { c.Close() })
	return c
}

func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.cancel(net.ErrClosed)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.closeErr = c.transport.close()
	})
	return c.closeErr
}

func (c *Client) CloseCause(cause error) error {
	c.cancel(cause)
	return c.Close()
}

func (c *Client) exchange(ctx context.Context, requests []remoteRequest) ([]remoteResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := context.Cause(c.ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(c.ctx, func() { cancel(context.Cause(c.ctx)) })
	defer stop()
	return c.transport.exchange(ctx, requests)
}

func (c *Client) query(ctx context.Context, kind uint64, obj *translationObject, attribute, action uint64, params any) (remoteResponse, error) {
	responses, err := c.exchange(ctx, []remoteRequest{{kind: kind, object: obj, attribute: attribute, action: action, params: params}})
	if err != nil {
		return remoteResponse{}, err
	}
	return responses[0], nil
}

type translationObject struct {
	pid         uint64
	objectID    uint64
	application bool
	fields      map[string]any
}

func parseTranslation(value any) (translationObject, bool) {
	fields, ok := value.(map[string]any)
	if !ok || fields["$class"] != "AXPTranslationObject" {
		return translationObject{}, false
	}
	pid, pidOK := unsigned(fields["pid"])
	id, idOK := unsigned(fields["objectID"])
	application, appOK := fields["isApplicationElement"].(bool)
	return translationObject{pid: pid, objectID: id, application: application, fields: fields}, pidOK && idOK && appOK && pid != 0 && id != 0
}

func (t translationObject) same(other translationObject) bool {
	return t.pid == other.pid && t.objectID == other.objectID && t.application == other.application
}

// AXPTranslationObject spells the key didPopuldateAppInfo (24A446
// AccessibilityPlatformTranslation -[AXPTranslationObject encodeWithCoder:]
// 0x24fe58b20).
func (t translationObject) archiveObject() dtx.Object {
	fields := make(map[string]any)
	for _, key := range []string{"pid", "objectID", "isApplicationElement", "didPopuldateAppInfo", "bridgeDelegateToken", "rawElementData"} {
		if value, ok := t.fields[key]; ok {
			fields[key] = value
		}
	}
	return dtx.Object{ClassName: "AXPTranslationObject", Fields: fields, PrimitiveFields: []string{"pid", "isApplicationElement", "didPopuldateAppInfo"}}
}

type remoteResponse struct {
	value any
	code  uint64
}

type remoteRequest struct {
	kind      uint64
	object    *translationObject
	attribute uint64
	action    uint64
	params    any
}

func (r remoteRequest) marshal() ([]byte, error) {
	var translation any
	if r.object != nil {
		translation = r.object.archiveObject()
	} else if r.kind == requestFrontmost || r.kind == requestHitTest {
		translation = dtx.Object{ClassName: "AXPTranslationObject", Fields: map[string]any{
			"pid": int64(0), "objectID": int64(0), "isApplicationElement": false, "didPopuldateAppInfo": false,
		}, PrimitiveFields: []string{"pid", "isApplicationElement", "didPopuldateAppInfo"}}
	}
	return dtx.MarshalArchive(dtx.Object{ClassName: "AXPTranslatorRequest", Fields: map[string]any{
		"requestType": r.kind, "attributeType": r.attribute, "actionType": r.action, "clientType": int64(2),
		"translation": translation, "parameters": r.params,
	}, PrimitiveFields: []string{"requestType", "attributeType", "actionType", "clientType"}})
}

func (r remoteRequest) heavy() bool {
	switch r.kind {
	case requestAction, requestSet:
		return true
	case requestAttribute:
		return r.attribute == attributeUserTestingSnapshot || r.attribute == attributeSearch
	}
	return false
}

func (r remoteRequest) pid() uint64 {
	if r.object == nil {
		return 0
	}
	return r.object.pid
}

func (r remoteRequest) describe() string {
	text := F.ToString("request type ", r.kind)
	if r.kind == requestAttribute {
		text += F.ToString(" for attribute ", r.attribute)
	}
	if params, isMap := r.params.(map[string]any); isMap && r.attribute == attributeNative {
		if native, _ := unsigned(params["parameter"]); native != 0 {
			text += F.ToString(" of native attribute ", native)
		}
	}
	if pid := r.pid(); pid != 0 {
		text += F.ToString(" to process ", pid)
	}
	return text
}

func unsigned(value any) (uint64, bool) {
	switch number := value.(type) {
	case uint64:
		return number, true
	case int64:
		return uint64(number), number >= 0
	case uint32:
		return uint64(number), true
	case int:
		return uint64(number), number >= 0
	default:
		return 0, false
	}
}
