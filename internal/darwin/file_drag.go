//go:build darwin && !ios

package darwin

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

const filePromiseDelegateClass = "MyGoFilePromiseDelegate"

var (
	filePromiseOnce  sync.Once
	filePromiseClass id
	macFilePromises  sync.Map // delegate id -> transfer.FilePromise
	associatePromise func(id, uintptr, id, uintptr)
	renameExclusive  func(string, string, uint32) int32
	fileErrno        func() *int32
)

func macFilePromiseClass() id {
	filePromiseOnce.Do(registerFilePromiseClass)
	return filePromiseClass
}

func registerFilePromiseClass() {
	purego.RegisterLibFunc(&associatePromise, libObjC, "objc_setAssociatedObject")
	purego.RegisterLibFunc(&renameExclusive, purego.RTLD_DEFAULT, "renamex_np")
	purego.RegisterLibFunc(&fileErrno, purego.RTLD_DEFAULT, "__error")
	filePromiseClass = classDef(filePromiseDelegateClass, "NSObject", []string{"NSFilePromiseProviderDelegate"}, []objc.MethodDef{
		method("filePromiseProvider:fileNameForType:", func(self id, _ objc.SEL, _, _ id) id {
			if value, ok := macFilePromises.Load(self); ok {
				return nsString(value.(transfer.FilePromise).Name)
			}
			return 0
		}),
		method("filePromiseProvider:writePromiseToURL:completionHandler:", writeMacFilePromise),
		method("dealloc", func(self id, _ objc.SEL) {
			macFilePromises.Delete(self)
			sendSuper(self, filePromiseDelegateClass, sel("dealloc"))
		}),
	})
}

// FileDragStarter returns the optional native entry point for this surface.
func FileDragStarter(target platform.Surface) func(platform.DragRequest, []transfer.FilePromise) {
	if s, ok := target.(*surface); ok {
		return s.startFileDrag
	}
	return nil
}

func (s *surface) startFileDrag(r platform.DragRequest, files []transfer.FilePromise) {
	if send(class("NSEvent"), "pressedMouseButtons")&1 == 0 {
		r.Done(transfer.Result{Canceled: true})
		return
	}
	s.startDraggingItems(r, true, func(_ *macDataSource) []id {
		items := make([]id, 0, len(files))
		for _, file := range files {
			provider := newMacFilePromise(file)
			if provider == 0 {
				return nil
			}
			items = append(items, provider)
		}
		return items
	})
}

func newMacFilePromise(file transfer.FilePromise) id {
	delegate := autorelease(send(macFilePromiseClass(), "new"))
	macFilePromises.Store(delegate, file)
	provider := autorelease(send(send(class("NSFilePromiseProvider"), "alloc"),
		"initWithFileType:delegate:", uintptr(nsString("public.data")), uintptr(delegate)))
	// The provider's delegate property is weak. Finder can request
	// a write after the drag source has finished its gesture.
	if provider != 0 {
		associatePromise(provider, uintptr(sel("mygoFilePromiseDelegate")), delegate, 1)
	}
	return provider
}

func writeMacFilePromise(self id, _ objc.SEL, _ id, url id, handler uintptr) {
	value, ok := macFilePromises.Load(self)
	if !ok {
		replyFilePromise(handler, os.ErrClosed)
		return
	}
	file := value.(transfer.FilePromise)
	reply := blockCopy(handler)
	retain(url)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		withPool(func() {
			defer release(url)
			defer blockRelease(reply)
			replyFilePromise(reply, fulfillMacFilePromise(url, file))
		})
	}()
}

func replyFilePromise(handler uintptr, err error) {
	var nativeErr id
	if err != nil {
		info := send(class("NSDictionary"), "dictionaryWithObject:forKey:",
			uintptr(nsString(err.Error())), uintptr(nsString("NSLocalizedDescription")))
		nativeErr = send(class("NSError"), "errorWithDomain:code:userInfo:",
			uintptr(nsString("dev.mygo.file-promise")), 1, uintptr(info))
	}
	callBlock(handler, uintptr(nativeErr))
}

func fulfillMacFilePromise(url id, file transfer.FilePromise) error {
	coordinator := send(send(class("NSFileCoordinator"), "alloc"), "initWithFilePresenter:", 0)
	defer release(coordinator)
	var writeErr error
	var nativeErr id
	accessor := newBlock(func(_ objc.Block, coordinatedURL id) {
		path := objc.Send[string](objc.ID(coordinatedURL), sel("fileSystemRepresentation"))
		writeErr = installMacFilePromise(path, file)
	})
	defer accessor.Release()
	send(coordinator, "coordinateWritingItemAtURL:options:error:byAccessor:",
		uintptr(url), 0, uintptr(unsafe.Pointer(&nativeErr)), uintptr(accessor))
	if nativeErr != 0 {
		return nsError(nativeErr)
	}
	return writeErr
}

func installMacFilePromise(path string, file transfer.FilePromise) error {
	if !filepath.IsAbs(path) {
		return os.ErrInvalid
	}
	staged, err := platform.StageFilePromise(filepath.Dir(path), file)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	// Publish only complete files, without overwriting an existing item.
	const renameExcl = 0x4 // RENAME_EXCL
	if renameExclusive(staged, path, renameExcl) != 0 {
		return &os.LinkError{Op: "rename", Old: staged, New: path, Err: syscall.Errno(*fileErrno())}
	}
	return nil
}
