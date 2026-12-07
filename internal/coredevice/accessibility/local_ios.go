//go:build ios && cgo

package accessibility

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework CoreFoundation -framework Foundation -framework UIKit
#include <stdlib.h>
#include "local_ios.h"
*/
import "C"

import (
	"context"
	"sync/atomic"
	"time"
	"unsafe"

	E "github.com/sagernet/sing/common/exceptions"
	F "github.com/sagernet/sing/common/format"
	"github.com/swipt-automation/swipt/internal/coredevice/dtx"
	"github.com/swipt-automation/swipt/internal/fault"
)

const (
	localWait      = 2500 * time.Millisecond
	localHeavyWait = 6 * time.Second
)

// AXRuntime folds Mach send and receive timeouts into -25216, which AXPTranslator
// reports as error 10 where it keeps the AX error (24A446 AXRuntime
// 0x18f82e160..0x18f82e1a4; 24A446 AccessibilityPlatformTranslation
// 0x24fe47d48, 0x24fe47dc8).
const errorTimedOut = 10

// AXPTranslator is a process-wide singleton. On iOS 17.3.1 a press on a
// stopped Calculator waited past 23 s with a 6 s AX messaging timeout, then
// pressed the button when Calculator resumed. AXElement.press can perform
// several synchronous AX operations (21H16 AXRuntime 0x1b9defcd8..0x1b9defd3c).
var localTranslator = make(chan struct{}, 1)

type iosLocalTransport struct {
	pushed func(Push)
}

var activeLocalTransport atomic.Pointer[iosLocalTransport]

//export goSwiptAXNotification
func goSwiptAXNotification(notification C.uint64_t, pid C.int32_t) {
	transport := activeLocalTransport.Load()
	if transport == nil {
		return
	}
	transport.pushed(Push{Notification: uint64(notification), PID: uint64(pid)})
}

func OpenLocal(ctx context.Context, display func() int, pushed func(Push)) *RemoteClient {
	operation, cancel := context.WithCancelCause(ctx)
	transport := &iosLocalTransport{pushed: pushed}
	activeLocalTransport.Store(transport)
	c := &RemoteClient{
		local:                transport,
		ctx:                  operation,
		cancel:               cancel,
		screenViewingPending: make(chan struct{}, 1),
		display:              display,
		pushed:               pushed,
	}
	c.mu.Lock()
	c.stopContext = context.AfterFunc(operation, func() { c.Close() })
	c.mu.Unlock()
	return c
}

func (t *iosLocalTransport) exchange(ctx context.Context, requests []remoteRequest) ([]remoteResponse, error) {
	responses := make([]remoteResponse, len(requests))
	for i, request := range requests {
		wait := localWait
		if request.heavy() {
			wait = localHeavyWait
		}
		response, err := t.await(ctx, request, wait)
		if err != nil {
			return nil, err
		}
		if response.code == errorTimedOut {
			detail := F.ToString("no answer within ", wait, " to ", request.describe())
			if request.kind == requestAction || request.kind == requestSet {
				detail += "; the action may have been performed"
			}
			return nil, E.Extend(fault.ErrNotAnswering, detail)
		}
		responses[i] = response
	}
	return responses, nil
}

func (t *iosLocalTransport) await(ctx context.Context, request remoteRequest, wait time.Duration) (remoteResponse, error) {
	limit, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	deadline, _ := limit.Deadline()
	select {
	case localTranslator <- struct{}{}:
	case <-limit.Done():
		if err := context.Cause(ctx); err != nil {
			return remoteResponse{}, err
		}
		return remoteResponse{}, E.Extend(fault.ErrNotAnswering, "the previous accessibility request is still running; ", request.describe(), " was not sent")
	}

	type reply struct {
		response remoteResponse
		err      error
	}
	done := make(chan reply, 1)
	go func() {
		defer func() { <-localTranslator }()
		response, err := t.process(request, time.Until(deadline))
		done <- reply{response, err}
	}()
	select {
	case result := <-done:
		return result.response, result.err
	case <-limit.Done():
		if err := context.Cause(ctx); err != nil {
			return remoteResponse{}, err
		}
		return remoteResponse{code: errorTimedOut}, nil
	}
}

func (t *iosLocalTransport) process(request remoteRequest, wait time.Duration) (remoteResponse, error) {
	// For request type 2, objectWithAXAttribute: drops the AX error, so a messaging
	// timeout answers error 0. Type 5 maps attribute 6 to 3003 for the batch read and
	// converts its AX error, -25216 to 10 (21H16 AccessibilityPlatformTranslation
	// 0x214cae658..0x214cae6bc, 0x214cad114..0x214cad148, 0x214cba218).
	bundleID := request.kind == requestAttribute && request.attribute == attributeBundleIdentifier
	if bundleID {
		request = remoteRequest{kind: requestAttributes, object: request.object, params: map[string]any{
			"attributes": []any{int64(attributeBundleIdentifier)},
		}}
	}
	data, err := marshalRequest(request)
	if err != nil {
		return remoteResponse{}, err
	}
	var outBytes unsafe.Pointer
	var outLength C.size_t
	var outError *C.char
	if !C.swipt_ax_process_request(unsafe.Pointer(unsafe.SliceData(data)), C.size_t(len(data)), C.double(wait.Seconds()), &outBytes, &outLength, &outError) {
		defer C.free(unsafe.Pointer(outError))
		return remoteResponse{}, E.New(C.GoString(outError))
	}
	defer C.free(outBytes)
	decoded, err := dtx.UnmarshalArchive(C.GoBytes(outBytes, C.int(outLength)))
	if err != nil {
		return remoteResponse{}, err
	}
	response := decoded.(map[string]any)
	code, _ := unsigned(response["error"])
	value := response["resultData"]
	if bundleID {
		values, _ := value.(map[any]any)
		value = values[uint64(attributeBundleIdentifier)]
	}
	return remoteResponse{value: value, code: code}, nil
}

func (t *iosLocalTransport) close() {
	activeLocalTransport.CompareAndSwap(t, nil)
}
