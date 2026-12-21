package mygo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

var fileStaging *platform.FileStaging

// StartFileDrag offers regular files to Finder or Explorer from the current
// pointer gesture in a native UI window. It supports copying to other apps.
// Leave LocalOperations unset. On other platforms the error matches
// [errors.ErrUnsupported].
//
// Like [Window.StartDataDrag], it is safe from any goroutine. An immediate
// error starts no drag and skips options.Done. Done reports the end of the
// gesture on the main thread. The destination can request files afterwards.
// Cancel ctx to stop this drag and its downloads, even after Done. A
// canceled or failed drag and application shutdown also cancel the writes.
func StartFileDrag(ctx context.Context, w *Window, files []transfer.FilePromise, options DragOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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
	pix, width, height := dragImage(options.Preview)
	return onMainValue(func() error {
		if err := w.checkDataDrag(); err != nil {
			return err
		}
		start := fileDragStarter(w.conn.Surface)
		if start == nil {
			return platform.ErrUnsupported
		}
		if fileStaging == nil {
			fileStaging = &platform.FileStaging{}
			App.OnQuit(fileStaging.Stop)
		}
		ctx, cancel := context.WithCancel(ctx)
		offer := make([]platform.FilePromise, len(files))
		for i, file := range files {
			offer[i] = fileStaging.Promise(ctx, file)
		}
		src := &dataSource{w: w, operations: transfer.Copy}
		stop := context.AfterFunc(ctx, func() {
			postMain(func() {
				if activeDataDrag == src {
					w.cancelDataDrag()
				}
			})
		})
		src.done = func(r transfer.Result) {
			stop()
			if r.Operation == transfer.None {
				cancel()
			}
			if options.Done != nil {
				options.Done(r)
			}
		}
		req := platform.DragRequest{
			Operations: transfer.Copy, X: -1, Y: -1,
			Preview: pix, Width: width, Height: height,
			HotX: options.Hotspot.X, HotY: options.Hotspot.Y, Done: src.finish,
		}
		activeDataDrag = src
		postMain(func() {
			if !src.ready() {
				return
			}
			if ctx.Err() != nil {
				w.cancelDataDrag()
				return
			}
			start(req, offer)
		})
		return nil
	})
}
