package platform

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/egoist/mygo/transfer"
)

func TestStageFilePromise(t *testing.T) {
	dir := t.TempDir()
	failed := errors.New("download interrupted")
	for _, tc := range []struct {
		name string
		err  error
	}{{"success", nil}, {"error", failed}, {"panic", transfer.ErrProviderPanic}} {
		t.Run(tc.name, func(t *testing.T) {
			file := transfer.FilePromise{Name: "remote.txt", Write: func(w io.Writer) error {
				if _, err := io.WriteString(w, "payload"); err != nil {
					return err
				}
				if tc.err == transfer.ErrProviderPanic {
					panic("stopped")
				}
				return tc.err
			}}
			path, err := StageFilePromise(dir, file)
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
