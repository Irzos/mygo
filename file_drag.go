package mygo

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

// StartFileDrag offers regular files to Finder or Explorer from the current
// pointer gesture in a native UI window. It supports copying to other apps.
// Leave LocalOperations unset. On other platforms the error matches
// [errors.ErrUnsupported].
//
// Like [Window.StartDataDrag], it is safe from any goroutine. An immediate
// error starts no drag and skips options.Done. Done reports the end of the
// gesture on the main thread. The destination can request files afterwards.
func StartFileDrag(w *Window, files []transfer.FilePromise, options DragOptions) error {
	if len(files) == 0 {
		return errors.New("mygo: a file drag needs at least one file")
	}
	for _, file := range files {
		name := file.Name
		if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00") {
			return fmt.Errorf("mygo: invalid promised filename %q", name)
		}
		if file.Write == nil {
			return fmt.Errorf("mygo: promised file %q needs a writer", name)
		}
	}
	if options.Operations != transfer.None && options.Operations != transfer.Copy {
		return errors.New("mygo: promised file drags support only copy")
	}
	if options.LocalOperations != transfer.None {
		return errors.New("mygo: promised file drags do not support local operations")
	}
	offer := slices.Clone(files)
	pix, width, height := dragImage(options.Preview)
	return onMainValue(func() error {
		if err := w.checkDataDrag(); err != nil {
			return err
		}
		start := fileDragStarter(w.conn.Surface)
		if start == nil {
			return platform.ErrUnsupported
		}
		src := &dataSource{w: w, done: options.Done, operations: transfer.Copy}
		req := platform.DragRequest{
			Operations: transfer.Copy, X: -1, Y: -1,
			Preview: pix, Width: width, Height: height,
			HotX: options.Hotspot.X, HotY: options.Hotspot.Y, Done: src.finish,
		}
		activeDataDrag = src
		postMain(func() {
			if src.ready() {
				start(req, offer)
			}
		})
		return nil
	})
}
