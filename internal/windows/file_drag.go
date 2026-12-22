//go:build windows && (amd64 || arm64)

package windows

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

type stagedFilePromise struct {
	ready chan struct{}
	path  string
	err   error
}

// FileDragStarter returns the optional native entry point for this surface.
func FileDragStarter(target platform.Surface) platform.FileDrag {
	if s, ok := target.(*surface); ok {
		return s.startFileDrag
	}
	return nil
}

func (s *surface) startFileDrag(r platform.DragRequest, files []platform.FilePromise) {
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
	s.runDataDrag(&r, data, source)
}

func newFileDragData(r platform.DragRequest, source *oleDragSource, files []platform.FilePromise, wake func()) (uintptr, error) {
	descriptors, err := filePromiseDescriptors(files)
	if err != nil {
		return 0, err
	}
	openStream := shlwapi.NewProc("SHCreateStreamOnFileEx")
	if err := openStream.Find(); err != nil {
		return 0, err
	}
	groupFormat := uint16(registerClipboardFormat("FileGroupDescriptorW"))
	contentsFormat := uint16(registerClipboardFormat("FileContents"))
	loopFormat := uint16(registerClipboardFormat("InShellDragLoop"))
	if groupFormat == 0 || contentsFormat == 0 || loopFormat == 0 {
		return 0, fmt.Errorf("mygo: cannot register Windows file drag formats")
	}
	dropOnce.Do(initDropTarget)
	data := newDragData(r)
	d := dragObjects[data]
	d.fileFormats = []formatEtc{
		nativeFormat(groupFormat),
		{Format: contentsFormat, Aspect: dvaspectContent, Index: -1, Tymed: tymedStream},
		nativeFormat(loopFormat),
	}

	staged := make([]stagedFilePromise, len(files))
	d.onRelease = func() {
		for _, file := range files {
			file.Release()
		}
	}
	// QueryGetData passes a nil medium. It can ask about FileContents
	// as a whole (-1) or a particular file, without running its writer.
	d.fileData = func(f formatEtc, m *stgMedium) (uintptr, bool) {
		switch f.Format {
		case contentsFormat:
			if f.Tymed&tymedStream == 0 || f.Index < -1 || int(f.Index) >= len(files) {
				return dvFormatEtc, true
			}
		case groupFormat, loopFormat:
			if f.Tymed&tymedHGlobal == 0 || f.Index != -1 {
				return dvFormatEtc, true
			}
		default:
			return 0, false
		}
		if f.Device != 0 || f.Aspect != dvaspectContent {
			return dvFormatEtc, true
		}
		if m == nil {
			return sOK, true
		}
		if f.Format == contentsFormat {
			// Some targets try to read the stream while hovering.
			if !source.dropped || source.canceled || f.Index == -1 {
				return dvFormatEtc, true
			}
			file := &staged[f.Index]
			if !file.stage(files[f.Index], source, wake) || files[f.Index].Canceled() {
				return eFail, true
			}
			if file.err != nil {
				d.err = file.err
				return eFail, true
			}
			if err := openFilePromiseStream(openStream, data, file.path, m); err != nil {
				d.err = err
				return eFail, true
			}
			return sOK, true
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
			return eFail, true
		}
		*m = stgMedium{Tymed: tymedHGlobal, Handle: h}
		return sOK, true
	}
	return data, nil
}

// Explorer can ask for the same file again, even from the nested message
// loop. Share one write and open an independent stream for each request.
func (file *stagedFilePromise) stage(p platform.FilePromise, source *oleDragSource, wake func()) bool {
	if file.ready == nil {
		file.ready = make(chan struct{})
		if err := p.StageForStream(func(path string, err error) {
			file.path, file.err = path, err
			close(file.ready)
			wake()
		}); err != nil {
			file.err = err
			close(file.ready)
		}
	}
	for !source.canceled {
		select {
		case <-file.ready:
			return true
		default:
		}
		// OLE calls GetData on the UI thread. Keep dispatching messages
		// so the application can report progress and process cancellation.
		if !step(infinite) {
			return false
		}
	}
	return false
}

func openFilePromiseStream(openStream *syscall.LazyProc, data uintptr, path string, medium *stgMedium) error {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var stream uintptr
	hr, _, _ := openStream.Call(uintptr(unsafe.Pointer(name)), 0x40, 0, 0, 0,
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

func filePromiseDescriptors(files []platform.FilePromise) ([]byte, error) {
	const descriptorSize = 592 // FILEDESCRIPTORW
	b := make([]byte, 4+len(files)*descriptorSize)
	binary.LittleEndian.PutUint32(b, uint32(len(files)))
	for i, file := range files {
		name := utf16.Encode([]rune(file.Name))
		// IsLocal follows the host's rules for names like NUL.txt. Check
		// the stem too so a drag offers the same names on every Windows version.
		stem, _, _ := strings.Cut(file.Name, ".")
		stem = strings.TrimRight(stem, " ")
		if !filepath.IsLocal(file.Name) || (stem != "" && !filepath.IsLocal(stem)) ||
			len(name) >= 260 || strings.ContainsAny(file.Name, "/\\:*?\"<>|") ||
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
