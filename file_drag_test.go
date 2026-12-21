//go:build !js

package mygo

import (
	"errors"
	"io"
	"testing"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func TestFileDragValidation(t *testing.T) {
	w, _, _ := contentWindow(t, func() { ui.Text("files") })
	write := func(io.Writer) error { t.Error("writer ran during discovery"); return nil }
	reject := func(files []transfer.FilePromise, opts DragOptions) {
		t.Helper()
		opts.Done = func(DragResult) { t.Error("Done after immediate failure") }
		if err := StartFileDrag(w, files, opts); err == nil || errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("invalid offer %+v, operations %d/%d: %v", files, opts.Operations, opts.LocalOperations, err)
		}
	}
	reject(nil, DragOptions{})
	reject([]transfer.FilePromise{{Name: "empty.txt"}}, DragOptions{})
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "\xff"} {
		reject([]transfer.FilePromise{{Name: name, Write: write}}, DragOptions{})
	}
	files := []transfer.FilePromise{{Name: "记录.txt", Write: write}}
	reject(files, DragOptions{Operations: transfer.Move})
	reject(files, DragOptions{LocalOperations: transfer.Move})
	if err := StartFileDrag(w, files, DragOptions{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("StartFileDrag on an unsupported surface: %v", err)
	}
}

func TestFileDragLifecycle(t *testing.T) {
	w, _, surface := contentWindow(t, func() { ui.Text("files") })
	var offered []transfer.FilePromise
	original := fileDragStarter
	defer func() { fileDragStarter = original }()
	fileDragStarter = func(s platform.Surface) platform.FileDrag {
		return func(r platform.DragRequest, files []transfer.FilePromise) {
			offered = files
			s.StartDataDrag(r)
		}
	}
	files := []transfer.FilePromise{{Name: "original", Write: func(io.Writer) error {
		t.Error("writer ran without a drop")
		return nil
	}}}
	var results []DragResult
	opts := DragOptions{Done: func(r DragResult) { results = append(results, r) }}
	onMain(func() {
		if err := StartFileDrag(w, files, opts); err != nil {
			t.Error(err)
			return
		}
		w.CancelDataDrag() // before the queued start
	})
	onMain(func() {
		if offered != nil || len(results) != 1 || !results[0].Escaped {
			t.Errorf("canceled drag started or completed incorrectly: %v, %+v", offered, results)
		}
	})
	if err := StartFileDrag(w, files, opts); err != nil {
		t.Fatal(err)
	}
	files[0].Name = "changed"
	if err := w.StartDataDrag(transfer.TextData("busy"), DragOptions{}); !errors.Is(err, errDragBusy) {
		t.Fatalf("overlapping data drag: %v", err)
	}
	onMain(func() {
		r := surface.DataDrag()
		if r == nil || r.Operations != transfer.Copy || len(offered) != 1 || offered[0].Name != "original" {
			t.Errorf("request %+v, files %+v", r, offered)
			return
		}
		w.Destroy()
		r.Done(DragResult{Operation: transfer.Copy}) // late native completion
		if len(results) != 2 || !results[1].Escaped || activeDataDrag != nil {
			t.Errorf("source closed: %+v", results)
		}
	})
}
