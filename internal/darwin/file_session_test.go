//go:build darwin && !ios

package darwin

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/wait"
	"github.com/egoist/mygo/transfer"
)

// As with a drop in Finder, AppKit transfers the promises between two
// processes. Calling the provider delegate directly misses a deadlock if
// the provider takes another write claim before replying.
func TestMacFilePromiseReceiver(t *testing.T) {
	if os.Getenv("MYGO_E2E") != "1" {
		t.Skip("needs a desktop for the AppKit drag session")
	}
	for _, mode := range []string{"single", "multiple", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctx := wait.Context(t)
			child := func() *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
				cmd.Env = append(os.Environ(), "MYGO_TEST_RECEIVE_PROMISES="+mode, "MYGO_TEST_DROP_DIR="+dir)
				return cmd
			}
			source := child()
			var log bytes.Buffer
			source.Stderr = &log
			ready, err := source.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stop, err := source.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := source.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stop.Close()
				if err := source.Wait(); err != nil {
					t.Errorf("AppKit source: %v\n%s", err, &log)
				}
			}()
			board, err := bufio.NewReader(ready).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			receiver := child()
			receiver.Env = append(receiver.Env, "MYGO_TEST_PROMISE_BOARD="+strings.TrimSpace(board))
			if out, err := receiver.CombinedOutput(); err != nil {
				t.Fatalf("AppKit receiver: %v\n%s", err, out)
			}
			want := macDropFiles(mode)
			if mode == "cancel" {
				want = nil
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != len(want) {
				t.Fatalf("destination contains %v, %v; want %d files", entries, err, len(want))
			}
			for name, content := range want {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(got) != content {
					t.Errorf("%s = %q, %v; want %q", name, got, err, content)
				}
			}
		})
	}
}

// Keep each child on the process main thread. Native worker threads can
// call back into Go once package initialization has finished.
func init() {
	if os.Getenv("MYGO_TEST_RECEIVE_PROMISES") != "" {
		runtime.LockOSThread()
	}
}

func TestMain(m *testing.M) {
	mode := os.Getenv("MYGO_TEST_RECEIVE_PROMISES")
	if mode == "" {
		os.Exit(m.Run())
	}
	load()
	var err error
	withPool(func() {
		app := &Backend{app: send(class("NSApplication"), "sharedApplication")}
		send(app.app, "setActivationPolicy:", nsApplicationActivationPolicyAccessory)
		send(app.app, "finishLaunching")
		if name := os.Getenv("MYGO_TEST_PROMISE_BOARD"); name != "" {
			pb := send(class("NSPasteboard"), "pasteboardWithName:", uintptr(nsString(name)))
			err = receiveMacPromises(app, pb, mode)
		} else {
			err = offerMacPromises(app, mode)
		}
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func offerMacPromises(app *Backend, mode string) error {
	registerDataDragClasses()
	frame := NSRect{Origin: NSPoint{80, 80}, Size: NSSize{160, 100}}
	win := msgInitWindow(send(class("NSWindow"), "alloc"), sel("initWithContentRect:styleMask:backing:defer:"),
		frame, 0, nsBackingStoreBuffered, false)
	defer release(win)
	send(win, "orderFrontRegardless")
	defer send(win, "orderOut:", 0)
	number := sendInt(win, "windowNumber")
	down := msgMouseEvent(class("NSEvent"), sel("mouseEventWithType:location:modifierFlags:timestamp:windowNumber:context:eventNumber:clickCount:pressure:"),
		1, NSPoint{40, 40}, 0, 0, number, 0, 1, 1, 1)
	s := &surface{w: &window{b: app, win: win, lastMouseDown: down}, view: send(win, "contentView")}
	batch := platform.NewFileStaging(context.Background())
	defer batch.Stop()
	var writes atomic.Int32
	var providers []id
	for name, content := range macDropFiles(mode) {
		p := batch.Promise(transfer.FilePromise{Name: name, Write: func(_ context.Context, w io.Writer) error {
			writes.Add(1)
			fmt.Fprintln(os.Stderr, "writing", name)
			_, err := io.WriteString(w, content)
			return err
		}})
		providers = append(providers, newMacFilePromise(p))
	}
	s.startDraggingItems(&platform.DragRequest{Operations: transfer.Copy, X: 40, Y: 40, Done: func(result transfer.Result) {
		fmt.Fprintln(os.Stderr, "drag ended", result)
	}}, providers)
	if s.dataDrag == nil {
		return fmt.Errorf("could not start an AppKit drag")
	}
	pb := send(s.dataDrag.session, "draggingPasteboard")
	if pb == 0 {
		return fmt.Errorf("drag session has no pasteboard")
	}
	if writes.Load() != 0 {
		return fmt.Errorf("writing the pasteboard started a writer")
	}
	fmt.Println(goString(send(pb, "name")))
	var finished atomic.Bool
	go func() {
		io.Copy(io.Discard, os.Stdin)
		withPool(func() {
			esc := nsString("\x1b")
			ev := msgDragKeyEvent(class("NSEvent"), sel("keyEventWithType:location:modifierFlags:timestamp:windowNumber:context:characters:charactersIgnoringModifiers:isARepeat:keyCode:"),
				10, NSPoint{}, 0, 0, number, 0, esc, esc, false, 53)
			finished.Store(true)
			send(app.app, "postEvent:atStart:", uintptr(ev), 1)
		})
	}()
	for !finished.Load() {
		app.Step()
	}
	want := len(providers)
	if mode == "cancel" {
		batch.Cancel()
		want = 0
	}
	if int(writes.Load()) != want {
		return fmt.Errorf("got %d writes, want %d", writes.Load(), want)
	}
	return nil
}

func receiveMacPromises(app *Backend, pb id, mode string) error {
	classes := nsArray(class("NSFilePromiseReceiver"))
	receivers := arrayItems(send(pb, "readObjectsForClasses:options:", uintptr(classes), 0))
	if n := len(macDropFiles(mode)); len(receivers) != n {
		return fmt.Errorf("got %d receivers for %d promises", len(receivers), n)
	}
	if mode == "cancel" {
		return nil
	}
	queue := alloc("NSOperationQueue")
	defer release(queue)
	done := make(chan error, len(receivers))
	reader := newBlock(func(_ objc.Block, url, err id) {
		done <- nsError(err)
		app.Wake()
	})
	defer reader.Release()
	dest := fileURL(os.Getenv("MYGO_TEST_DROP_DIR"))
	opts := send(class("NSDictionary"), "dictionary")
	fmt.Fprintln(os.Stderr, "receiving", len(receivers), "promises", goString(send(send(pb, "types"), "description")))
	for _, receiver := range receivers {
		send(receiver, "receivePromisedFilesAtDestination:options:operationQueue:reader:",
			uintptr(dest), uintptr(opts), uintptr(queue), uintptr(reader))
	}
	for range receivers {
		for len(done) == 0 {
			app.Step()
		}
		if err := <-done; err != nil {
			return err
		}
	}
	return nil
}
