//go:build ios && cgo

package device

/*
#cgo CFLAGS: -fmodules -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework UIKit
#include "local_pasteboard_ios.h"
*/
import "C"

import (
	"context"
	"sync"
	"unsafe"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/pasteboard"
)

const localPasteboardChanged = "com.apple.pasteboard.notify.changed"

var (
	localPasteboardTextTypes  = cStrings(pasteboard.TypeUTF8PlainText, pasteboard.TypePlainText, pasteboard.TypeText)
	localPasteboardImageTypes = cStrings(append(clipboardImageTypes, pasteboard.TypeWebArchive)...)
)

type localPasteboard struct {
	observe func(context.Context, []string, func(), func(string)) error

	access  sync.Mutex
	written int64
}

func (b *iosLocalBackend) NewPasteboard(context.Context) pasteboardClient {
	return &localPasteboard{observe: b.ObserveNotifications, written: -1}
}

func (p *localPasteboard) Read(context.Context) (pasteboard.Snapshot, error) {
	snapshot, _ := p.read()
	if snapshot.Concealed() {
		return pasteboard.Snapshot{}, E.Extend(pasteboard.ErrRefused, "the pasteboard holds a concealed item")
	}
	return snapshot, nil
}

func (p *localPasteboard) read() (pasteboard.Snapshot, int64) {
	var out C.swipt_local_pb_snapshot
	C.swipt_local_pb_read(
		&localPasteboardTextTypes[0], C.size_t(len(localPasteboardTextTypes)),
		&localPasteboardImageTypes[0], C.size_t(len(localPasteboardImageTypes)),
		&out,
	)
	defer C.swipt_local_pb_snapshot_free(&out)
	items := common.Map(unsafe.Slice(out.items, out.count), func(entry C.swipt_local_pb_item) pasteboard.Item {
		item := pasteboard.Item{
			Types: common.Map(unsafe.Slice(entry.types, entry.type_count), func(it *C.char) string { return C.GoString(it) }),
			Data:  make(map[string][]byte, int(entry.data_count)),
		}
		dataTypes := unsafe.Slice(entry.data_types, entry.data_count)
		data := unsafe.Slice(entry.data, entry.data_count)
		lengths := unsafe.Slice(entry.data_lengths, entry.data_count)
		for i := range dataTypes {
			item.Data[C.GoString(dataTypes[i])] = C.GoBytes(data[i], C.int(lengths[i]))
		}
		return item
	})
	return pasteboard.Snapshot{Items: items}, int64(out.change_count)
}

func (p *localPasteboard) Watch(ctx context.Context, changed func(pasteboard.Snapshot)) error {
	signal := make(chan struct{}, 1)
	notify := func() {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
	observed := make(chan error, 1)
	last := int64(C.swipt_local_pb_change_count())
	go func() {
		observed <- p.observe(ctx, []string{localPasteboardChanged}, notify, func(string) { notify() })
	}()
	for {
		select {
		case <-signal:
			if int64(C.swipt_local_pb_change_count()) == last {
				continue
			}
			var snapshot pasteboard.Snapshot
			snapshot, last = p.read()
			p.access.Lock()
			own := last == p.written
			p.access.Unlock()
			if !own && !snapshot.Empty() && !snapshot.Concealed() {
				changed(snapshot)
			}
		case err := <-observed:
			return err
		}
	}
}

func (p *localPasteboard) WriteText(_ context.Context, text string, written func(error)) error {
	p.write(localPasteboardTextTypes, []byte(text))
	written(nil)
	return nil
}

func (p *localPasteboard) WriteImage(_ context.Context, imageType string, data []byte, written func(error)) error {
	types := cStrings(imageType)
	defer freeCStrings(types)
	p.write(types, data)
	written(nil)
	return nil
}

func (p *localPasteboard) Clear(_ context.Context, written func(error)) error {
	p.write(nil, nil)
	written(nil)
	return nil
}

func (p *localPasteboard) write(types []*C.char, data []byte) {
	p.access.Lock()
	defer p.access.Unlock()
	p.written = int64(C.swipt_local_pb_write(unsafe.SliceData(types), C.size_t(len(types)), unsafe.Pointer(unsafe.SliceData(data)), C.size_t(len(data))))
}
