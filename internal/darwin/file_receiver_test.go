//go:build darwin && !ios

package darwin

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/wait"
	"github.com/egoist/mygo/transfer"
)

// Use AppKit's receiver so the write runs under file coordination, as it
// does in Finder. Calling the provider delegate directly misses a deadlock
// if the provider takes another write claim before replying.
func TestMacFilePromiseReceiver(t *testing.T) {
	for _, mode := range []string{"single", "multiple", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.CommandContext(wait.Context(t), os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), "MYGO_TEST_RECEIVE_PROMISES="+mode, "MYGO_TEST_DROP_DIR="+dir)
			if out, err := cmd.CombinedOutput(); err != nil {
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

func macDropFiles(mode string) map[string]string {
	files := map[string]string{"文件.txt": "first file\n"}
	if mode == "multiple" {
		files["second.bin"] = "\x00\xffsecond"
	}
	return files
}

// Keep the child on the process main thread, but start AppKit only after
// package initialization. Callbacks from its worker threads wait for Go
// to finish initialization before they can enter the reader block.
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
	withPool(func() { err = receiveMacPromises(mode, os.Getenv("MYGO_TEST_DROP_DIR")) })
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func receiveMacPromises(mode, dir string) error {
	app := &Backend{app: send(class("NSApplication"), "sharedApplication")}
	pb := send(class("NSPasteboard"), "pasteboardWithUniqueName")
	defer send(pb, "releaseGlobally")
	batch := platform.NewFileStaging(context.Background())
	defer batch.Stop()
	var writes atomic.Int32
	var providers []id
	for name, content := range macDropFiles(mode) {
		p := batch.Promise(transfer.FilePromise{Name: name, Write: func(_ context.Context, w io.Writer) error {
			writes.Add(1)
			_, err := io.WriteString(w, content)
			return err
		}})
		providers = append(providers, newMacFilePromise(p))
	}
	if !sendBool(pb, "writeObjects:", uintptr(nsArray(providers...))) {
		return fmt.Errorf("could not write file promises to pasteboard")
	}
	classes := nsArray(class("NSFilePromiseReceiver"))
	receivers := arrayItems(send(pb, "readObjectsForClasses:options:", uintptr(classes), 0))
	if len(receivers) != len(providers) || writes.Load() != 0 {
		return fmt.Errorf("got %d receivers for %d promises and %d writes before drop", len(receivers), len(providers), writes.Load())
	}
	if mode == "cancel" {
		batch.Cancel()
		send(pb, "clearContents")
		if writes.Load() != 0 {
			return fmt.Errorf("canceled drag started a writer")
		}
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
	dest := fileURL(dir)
	opts := send(class("NSDictionary"), "dictionary")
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
	if int(writes.Load()) != len(providers) {
		return fmt.Errorf("got %d writes for %d promises", writes.Load(), len(providers))
	}
	return nil
}
