//go:build windows && (amd64 || arm64)

package windows

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

var procSHCreateStreamOnFileEx = shlwapi.NewProc("SHCreateStreamOnFileEx")

type stagedFilePromise struct {
	ready chan struct{}
	path  string
	err   error
}

func (file *stagedFilePromise) remove() {
	if file.path != "" {
		os.Remove(file.path)
	}
}

// FileDragStarter returns the optional native entry point for this surface.
func FileDragStarter(target platform.Surface) func(platform.DragRequest, []transfer.FilePromise) {
	if s, ok := target.(*surface); ok {
		return s.startFileDrag
	}
	return nil
}

func (s *surface) startFileDrag(r platform.DragRequest, files []transfer.FilePromise) {
	if keys, _, _ := procGetAsyncKeyState.Call(1); keys&0x8000 == 0 { // VK_LBUTTON
		r.Done(transfer.Result{Canceled: true})
		return
	}
	source := &oleDragSource{}
	data, err := newFileDragData(r, source, files, s.w.b.Wake)
	if err != nil {
		r.Done(transfer.Result{Err: err})
		return
	}
	s.runDataDrag(r, data, source)
}

func newFileDragData(r platform.DragRequest, source *oleDragSource, files []transfer.FilePromise, wake func()) (uintptr, error) {
	descriptors, err := filePromiseDescriptors(files)
	if err != nil {
		return 0, err
	}
	if err := procSHCreateStreamOnFileEx.Find(); err != nil {
		return 0, err
	}
	dropOnce.Do(initDropTarget)
	data := newDragData(r)
	d := dragObjects[data]
	groupFormat := uint16(registerClipboardFormat("FileGroupDescriptorW"))
	contentsFormat := uint16(registerClipboardFormat("FileContents"))
	loopFormat := uint16(registerClipboardFormat("InShellDragLoop"))
	if groupFormat == 0 || contentsFormat == 0 || loopFormat == 0 {
		release(data)
		return 0, fmt.Errorf("mygo: cannot register Windows file drag formats")
	}
	d.fileFormats = []formatEtc{nativeFormat(groupFormat),
		{Format: contentsFormat, Aspect: dvaspectContent, Index: -1, Tymed: tymedStream}, nativeFormat(loopFormat)}

	staged := make([]stagedFilePromise, len(files))
	d.onRelease = func() {
		for i := range staged {
			file := &staged[i]
			if file.ready == nil {
				continue
			}
			select {
			case <-file.ready:
				file.remove()
			default:
				// The app can quit while a writer is still running.
				go func() {
					<-file.ready
					file.remove()
				}()
			}
		}
	}
	d.getFileData = func(this uintptr, f formatEtc, m *stgMedium) uintptr {
		if f.Device != 0 || f.Aspect != dvaspectContent {
			return dvFormatEtc
		}
		if f.Format == contentsFormat {
			// A target may try to fetch a stream while hovering. Only
			// allow it once OLE has received DRAGDROP_S_DROP from us.
			if !source.dropped || source.canceled || f.Tymed&tymedStream == 0 || f.Index < 0 || int(f.Index) >= len(files) {
				return dvFormatEtc
			}
			file := &staged[f.Index]
			if file.ready == nil {
				file.ready = make(chan struct{})
				go func() {
					file.path, file.err = platform.StageFilePromise("", files[f.Index])
					close(file.ready)
					wake()
				}()
			}
			if !waitForFilePromise(file.ready, source) {
				return eFail
			}
			if file.err != nil {
				d.err = file.err
				return eFail
			}
			if err := openFilePromiseStream(this, file.path, m); err != nil {
				d.err = err
				return eFail
			}
			return sOK
		}
		if f.Index != -1 || f.Tymed&tymedHGlobal == 0 {
			return dvFormatEtc
		}
		b := descriptors
		if f.Format == loopFormat {
			b = make([]byte, 4)
			if !source.dropped {
				b[0] = 1
			}
		}
		h := dataGlobal(b)
		if h == 0 {
			return eFail
		}
		*m = stgMedium{Tymed: tymedHGlobal, Handle: h}
		return sOK
	}
	return data, nil
}

func waitForFilePromise(ready <-chan struct{}, source *oleDragSource) bool {
	for !source.canceled {
		select {
		case <-ready:
			return true
		default:
		}
		// OLE calls GetData on the UI thread. Keep dispatching messages
		// so the application can report progress and process cancellation.
		procMsgWaitForMultipleObjectsEx.Call(0, 0, 0xffffffff, qsAllInput, mwmoInputAvailable)
		if !dispatchPendingMessages() {
			return false
		}
	}
	return false
}

func openFilePromiseStream(data uintptr, path string, medium *stgMedium) error {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var stream uintptr
	hr, _, _ := procSHCreateStreamOnFileEx.Call(uintptr(unsafe.Pointer(name)), 0x40, 0, 0, 0,
		uintptr(unsafe.Pointer(&stream))) // STGM_READ | STGM_SHARE_DENY_NONE
	if failed(hr) {
		return hresultError("SHCreateStreamOnFileEx", hr)
	}
	if hr := comCall(stream, 5, 0, 2, 0); failed(hr) { // IStream::Seek(0, STREAM_SEEK_END)
		release(stream)
		return hresultError("IStream::Seek", hr)
	}
	// ReleaseStgMedium releases the stream before this reference to the
	// data object, which keeps the backing file alive.
	addRef(data)
	*medium = stgMedium{Tymed: tymedStream, Handle: stream, UnkForRelease: data}
	return nil
}

func filePromiseDescriptors(files []transfer.FilePromise) ([]byte, error) {
	const descriptorSize = 592 // FILEDESCRIPTORW
	b := make([]byte, 4+len(files)*descriptorSize)
	binary.LittleEndian.PutUint32(b, uint32(len(files)))
	for i, file := range files {
		name := utf16.Encode([]rune(file.Name))
		if !filepath.IsLocal(file.Name) || len(name) >= 260 || strings.ContainsAny(file.Name, "/\\:*?\"<>|") ||
			strings.ContainsFunc(file.Name, func(r rune) bool { return r < 32 }) ||
			strings.TrimRight(file.Name, ". ") != file.Name {
			return nil, fmt.Errorf("mygo: invalid Windows promised filename %q", file.Name)
		}
		record := b[4+i*descriptorSize:]
		flags := uint32(0x80000004) // FD_UNICODE | FD_ATTRIBUTES
		if file.Size > 0 {
			flags |= 0x40 // FD_FILESIZE
			binary.LittleEndian.PutUint32(record[64:], uint32(file.Size>>32))
			binary.LittleEndian.PutUint32(record[68:], uint32(file.Size))
		}
		binary.LittleEndian.PutUint32(record, flags)
		binary.LittleEndian.PutUint32(record[36:], 0x80) // FILE_ATTRIBUTE_NORMAL
		for n, c := range name {
			binary.LittleEndian.PutUint16(record[72+2*n:], c)
		}
	}
	return b, nil
}
