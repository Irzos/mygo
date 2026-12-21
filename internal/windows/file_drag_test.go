//go:build windows && (amd64 || arm64)

package windows

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

func TestFilePromiseDescriptors(t *testing.T) {
	const size = int64(1<<35 + 3)
	b, err := filePromiseDescriptors([]platform.FilePromise{
		{Name: "文.txt", Size: size}, {Name: "unknown.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 4+2*592 || binary.LittleEndian.Uint32(b) != 2 {
		t.Fatalf("invalid descriptor group: %d bytes", len(b))
	}
	first, second := b[4:], b[4+592:]
	if flags := binary.LittleEndian.Uint32(first); flags != 0x80000044 {
		t.Errorf("first descriptor flags = %#x", flags)
	}
	if flags := binary.LittleEndian.Uint32(second); flags != 0x80000004 {
		t.Errorf("second descriptor flags = %#x", flags)
	}
	high, low := binary.LittleEndian.Uint32(first[64:]), binary.LittleEndian.Uint32(first[68:])
	if got := int64(high)<<32 | int64(low); got != size {
		t.Errorf("size = %d, want %d", got, size)
	}
	if name := binary.LittleEndian.Uint16(first[72:]); name != '文' {
		t.Errorf("filename starts with %q", rune(name))
	}
	for _, name := range []string{"../escape", "a:b", "NUL.txt", "trailing. ", "invalid\x01"} {
		if _, err := filePromiseDescriptors([]platform.FilePromise{{Name: name}}); err == nil {
			t.Errorf("accepted Windows filename %q", name)
		}
	}
}

func TestFilePromiseRendersOnlyAfterRelease(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	thread, _, _ := procGetCurrentThreadId.Call()
	// Establish this thread's message queue so the worker can wake it.
	var m msg
	procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmNoRemove)
	post := user32.NewProc("PostThreadMessageW")
	source := &oleDragSource{}
	var writes atomic.Int32
	var staged string
	var staging platform.FileStaging
	file := staging.Promise(t.Context(), transfer.FilePromise{
		Name: "test.txt", Write: func(_ context.Context, w io.Writer) error {
			writes.Add(1)
			staged = w.(*os.File).Name()
			_, err := io.WriteString(w, "payload")
			return err
		},
	})
	data, err := newFileDragData(platform.DragRequest{}, source, []platform.FilePromise{file}, func() { post.Call(thread, wmAppWake, 0, 0) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		release(data)
		if staged != "" {
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Errorf("staged file after release: %v", err)
			}
		}
	}()

	query := func(f *formatEtc, medium *stgMedium) uintptr {
		return comCall(data, dataGetData, uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(medium)))
	}
	f := nativeFormat(uint16(registerClipboardFormat("FileGroupDescriptorW")))
	var enum uintptr
	if hr := comCall(data, dataEnumFormatEtc, 1, uintptr(unsafe.Pointer(&enum))); hr != sOK {
		t.Fatal(hresultError("EnumFormatEtc", hr))
	}
	defer release(enum)
	var offered formatEtc
	if comCall(enum, 3, 1, uintptr(unsafe.Pointer(&offered)), 0) != sOK || offered != f {
		t.Fatalf("first format = %+v, want %+v", offered, f)
	}
	var medium stgMedium
	if hr := query(&f, &medium); hr != sOK {
		t.Fatal(hresultError("GetData(FileGroupDescriptorW)", hr))
	}
	procReleaseStgMedium.Call(uintptr(unsafe.Pointer(&medium)))

	f = formatEtc{Format: uint16(registerClipboardFormat("FileContents")), Aspect: dvaspectContent, Index: -1, Tymed: tymedStream}
	if comCall(enum, 3, 1, uintptr(unsafe.Pointer(&offered)), 0) != sOK || offered != f {
		t.Fatalf("stream format = %+v, want %+v", offered, f)
	}
	for _, index := range []int32{-2, -1, 0, 1, 100} {
		f.Index = index
		hr := comCall(data, dataQueryGetData, uintptr(unsafe.Pointer(&f)))
		if (hr == sOK) != (index == -1 || index == 0) {
			t.Errorf("QueryGetData(FileContents, %d) = %#x", index, hr)
		}
	}
	f.Index = 0
	if hr := query(&f, &medium); hr != dvFormatEtc || writes.Load() != 0 {
		t.Fatalf("hover rendered contents: HRESULT %#x, writes %d", hr, writes.Load())
	}
	source.dropped = true
	for _, index := range []int32{-1, 1} {
		f.Index = index
		if hr := query(&f, &medium); hr != dvFormatEtc || writes.Load() != 0 {
			t.Fatalf("GetData(FileContents, %d) = %#x, writes %d", index, hr, writes.Load())
		}
	}
	f.Index = 0
	for i := range 2 {
		if hr := query(&f, &medium); hr != sOK {
			t.Fatal(hresultError("GetData(FileContents)", hr))
		}
		if i == 1 {
			// Drop the source's reference while the destination still owns a stream.
			release(data)
			data = 0
			if _, err := os.Stat(staged); err != nil {
				t.Errorf("backing file while the stream is live: %v", err)
			}
		}
		got, err := readDragStream(medium.Handle)
		procReleaseStgMedium.Call(uintptr(unsafe.Pointer(&medium)))
		if err != nil || string(got) != "payload" {
			t.Fatalf("contents = %q, %v", got, err)
		}
	}
	if writes.Load() != 1 {
		t.Fatalf("rendered %d times", writes.Load())
	}
}
