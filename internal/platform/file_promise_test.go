package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/egoist/mygo/transfer"
)

func TestStageFilePromise(t *testing.T) {
	var staging FileStaging
	dir := t.TempDir()
	failed := errors.New("download interrupted")
	for _, tc := range []struct {
		name string
		err  error
	}{{"success", nil}, {"error", failed}, {"panic", transfer.ErrProviderPanic}} {
		t.Run(tc.name, func(t *testing.T) {
			file := transfer.FilePromise{Name: "remote.txt", Write: func(_ context.Context, w io.Writer) error {
				if _, err := io.WriteString(w, "payload"); err != nil {
					return err
				}
				if tc.err == transfer.ErrProviderPanic {
					panic("stopped")
				}
				return tc.err
			}}
			path, err := staging.Promise(t.Context(), file).Stage(dir)
			if !errors.Is(err, tc.err) {
				t.Fatalf("got %v, want %v", err, tc.err)
			}
			if err == nil {
				b, err := os.ReadFile(path)
				if err != nil || string(b) != "payload" {
					t.Fatalf("staged %q, %v", b, err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if path != "" {
				t.Errorf("failed writer returned %q", path)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
				t.Errorf("files left: %v, %v", entries, err)
			}
		})
	}
}

func TestStageFilePromiseCancellation(t *testing.T) {
	var staging FileStaging
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	file := transfer.FilePromise{Name: "partial", Write: func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, "part")
		cancel()
		return err
	}}
	path, err := staging.Promise(ctx, file).Stage(dir)
	if path != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("writer returned success after cancellation: %q, %v", path, err)
	}
	staging.Stop()
	file.Write = func(context.Context, io.Writer) error {
		t.Error("writer ran after quit")
		return nil
	}
	if _, err := staging.Promise(t.Context(), file).Stage(dir); !errors.Is(err, context.Canceled) {
		t.Errorf("late request after quit: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Errorf("files left: %v, %v", entries, err)
	}
}
