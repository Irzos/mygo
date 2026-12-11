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

// StartFileDrag offers one or more promised files from the current primary
// pointer gesture in a native UI window. On macOS and Windows the destination
// can request file contents after the drop. Hover and cancellation before a
// drop do not run the writers. Promised files are copied.
//
// Like StartDataDrag, this method schedules the drag and reports the end of
// the gesture through options.Done. File writes can outlive that callback;
// failures are also reported to the destination. An immediate validation
// error does not call Done. Other platforms return errors.ErrUnsupported
// (via errors.Is). It is safe to call from any goroutine.
func StartFileDrag(w *Window, files []transfer.FilePromise, options DragOptions) error {
	files = slices.Clone(files)
	if err := validateFilePromises(files); err != nil {
		return err
	}
	if options.Operations != transfer.None && options.Operations != transfer.Copy {
		return errors.New("mygo: promised file drags support only copy")
	}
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
		req := platform.DragRequest{Operations: transfer.Copy, X: -1, Y: -1,
			Preview: pix, Width: width, Height: height,
			HotX: options.Hotspot.X, HotY: options.Hotspot.Y, Done: src.finish}
		w.scheduleDataDrag(src, func() { start(req, files) })
		return nil
	})
}

func validateFilePromises(files []transfer.FilePromise) error {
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
	return nil
}
