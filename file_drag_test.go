//go:build !js

package mygo

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/wait"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func TestFileDragValidation(t *testing.T) {
	w, _, _ := contentWindow(t, func() { ui.Text("files") })
	write := func(context.Context, io.Writer) error { t.Error("writer ran during discovery"); return nil }
	reject := func(files []transfer.FilePromise, opts DragOptions) {
		t.Helper()
		opts.Done = func(DragResult) { t.Error("Done after immediate failure") }
		if err := StartFileDrag(t.Context(), w, files, opts); err == nil || errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("invalid offer %+v, operations %d/%d: %v", files, opts.Operations, opts.LocalOperations, err)
		}
	}
	reject(nil, DragOptions{})
	reject([]transfer.FilePromise{{Name: "empty.txt"}}, DragOptions{})
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "\xff"} {
		reject([]transfer.FilePromise{{Name: name, Write: write}}, DragOptions{})
	}
	files := []transfer.FilePromise{{Name: "记录.txt", Write: write}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := StartFileDrag(ctx, w, files, DragOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("already canceled: %v", err)
	}
	reject(files, DragOptions{Operations: transfer.Move})
	reject(files, DragOptions{LocalOperations: transfer.Move})
	if err := StartFileDrag(t.Context(), w, files, DragOptions{}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("StartFileDrag on an unsupported surface: %v", err)
	}
}

func captureFileDrag(t *testing.T) func() []platform.FilePromise {
	t.Helper()
	var offered []platform.FilePromise
	original := fileDragStarter
	t.Cleanup(func() { fileDragStarter = original })
	fileDragStarter = func(s platform.Surface) platform.FileDrag {
		return func(r platform.DragRequest, files []platform.FilePromise) {
			offered = files
			s.StartDataDrag(r)
		}
	}
	return func() []platform.FilePromise {
		return onMainValue(func() []platform.FilePromise { return offered })
	}
}

func TestFileDragLifecycle(t *testing.T) {
	w, _, surface := contentWindow(t, func() { ui.Text("files") })
	offered := captureFileDrag(t)
	files := []transfer.FilePromise{{Name: "original", Write: func(context.Context, io.Writer) error {
		t.Error("writer ran without a drop")
		return nil
	}}}
	var results []DragResult
	opts := DragOptions{Done: func(r DragResult) { results = append(results, r) }}
	onMain(func() {
		if err := StartFileDrag(t.Context(), w, files, opts); err != nil {
			t.Error(err)
			return
		}
		w.CancelDataDrag() // before the queued start
	})
	onMain(func() {
		if files := offered(); files != nil || len(results) != 1 || !results[0].Escaped {
			t.Errorf("canceled drag started or completed incorrectly: %v, %+v", files, results)
		}
	})
	if err := StartFileDrag(t.Context(), w, files, opts); err != nil {
		t.Fatal(err)
	}
	files[0].Name = "changed"
	if err := w.StartDataDrag(transfer.TextData("busy"), DragOptions{}); !errors.Is(err, errDragBusy) {
		t.Fatalf("overlapping data drag: %v", err)
	}
	onMain(func() {
		r := surface.DataDrag()
		files := offered()
		if r == nil || r.Operations != transfer.Copy || len(files) != 1 || files[0].Name != "original" {
			t.Errorf("request %+v, files %+v", r, files)
			return
		}
		w.Destroy()
		r.Done(DragResult{Operation: transfer.Copy}) // late native completion
		if len(results) != 2 || !results[1].Escaped || activeDataDrag != nil {
			t.Errorf("source closed: %+v", results)
		}
	})
}

func TestFileDragContext(t *testing.T) {
	w, _, _ := contentWindow(t, func() { ui.Text("files") })
	offered := captureFileDrag(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan DragResult, 1)
	file := transfer.FilePromise{Name: "test", Write: func(context.Context, io.Writer) error {
		t.Error("a canceled drag requested a file")
		return nil
	}}
	opts := DragOptions{Done: func(r DragResult) { done <- r }}
	if err := StartFileDrag(ctx, w, []transfer.FilePromise{file}, opts); err != nil {
		t.Fatal(err)
	}
	if len(offered()) == 0 {
		t.Fatal("the native drag never started")
	}
	cancel()
	if r := wait.For(t, "the native drag to stop", done); !r.Canceled || !r.Escaped {
		t.Fatalf("context canceled: %+v", r)
	}
}

func TestFileDragLateRequest(t *testing.T) {
	w, _, surface := contentWindow(t, func() { ui.Text("files") })
	offered := captureFileDrag(t)
	file := transfer.FilePromise{Name: "late", Write: func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, "complete")
		return err
	}}
	if err := StartFileDrag(t.Context(), w, []transfer.FilePromise{file}, DragOptions{}); err != nil {
		t.Fatal(err)
	}
	onMain(func() { surface.FinishDataDrag(DragResult{Operation: transfer.Copy}) })
	w.CancelDataDrag()
	path, err := offered()[0].Stage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "complete" {
		t.Fatalf("late request = %q, %v", b, err)
	}
}

func TestFileDragCancelDuringWrite(t *testing.T) {
	for _, how := range []string{"drag", "after drop"} {
		t.Run(how, func(t *testing.T) {
			w, _, surface := contentWindow(t, func() { ui.Text("files") })
			offered := captureFileDrag(t)
			started := make(chan context.Context, 1)
			file := transfer.FilePromise{Name: "slow", Write: func(ctx context.Context, w io.Writer) error {
				if _, err := io.WriteString(w, "part"); err != nil {
					return err
				}
				started <- ctx
				<-ctx.Done()
				return ctx.Err()
			}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := StartFileDrag(ctx, w, []transfer.FilePromise{file}, DragOptions{}); err != nil {
				t.Fatal(err)
			}
			if how == "after drop" {
				onMain(func() { surface.FinishDataDrag(DragResult{Operation: transfer.Copy}) })
			}
			dir := t.TempDir()
			p := offered()[0]
			done := make(chan error, 1)
			go func() {
				_, err := p.Stage(dir)
				done <- err
			}()
			writer := wait.For(t, "the first bytes", started)
			if how == "drag" {
				w.CancelDataDrag()
			} else {
				off := App.OnWillQuit(func(e *QuitEvent) { e.PreventDefault() })
				prevented := !onMainValue(fb.QuitRequested)
				off()
				if !prevented || writer.Err() != nil {
					t.Fatal("a prevented quit stopped the write")
				}
				cancel()
			}
			if err := wait.For(t, "canceled write", done); !errors.Is(err, context.Canceled) || writer.Err() != context.Canceled {
				t.Fatalf("staging error %v, writer context %v", err, writer.Err())
			}
			if _, err := p.Stage(dir); !errors.Is(err, context.Canceled) {
				t.Fatalf("late request after cancellation: %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("canceled write left %v, %v", entries, err)
			}
		})
	}
}

func TestFileDragQuit(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.CommandContext(wait.Context(t), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "MYGO_TEST_FILE_DRAG_QUIT="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("quit left %v, %v", entries, err)
	}
}

// Run the test app in a subprocess. Its provider stays blocked until
// App.Run returns, like a read that doesn't respond to cancellation.
func quitDuringFileDrag(dir string) {
	fileDragStarter = func(platform.Surface) platform.FileDrag {
		return func(r platform.DragRequest, files []platform.FilePromise) {
			r.Done(DragResult{Operation: transfer.Copy})
			go func() {
				if _, err := files[0].Stage(dir); !errors.Is(err, context.Canceled) {
					panic("expected a canceled write")
				}
			}()
		}
	}
	started := make(chan context.Context, 1)
	resume := make(chan struct{})
	defer close(resume)
	App.WhenReady(func() {
		w := NewWindow(WindowOptions{Content: ui.View(func() { ui.Text("files") })})
		file := transfer.FilePromise{Name: "slow", Write: func(ctx context.Context, w io.Writer) error {
			if _, err := io.WriteString(w, "part"); err != nil {
				panic(err)
			}
			started <- ctx
			App.Quit()
			<-resume
			return nil
		}}
		if err := StartFileDrag(context.Background(), w, []transfer.FilePromise{file}, DragOptions{}); err != nil {
			panic(err)
		}
	})
	if err := App.Run(); err != nil {
		panic(err)
	}
	if ctx := <-started; ctx.Err() != context.Canceled {
		panic("quit left the writer running")
	}
}
