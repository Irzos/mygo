package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/egoist/mygo/transfer"
)

// FileDrag starts a native drag of promised files on the main thread.
// Backends return it separately to keep it out of apps that never use it.
type FileDrag func(DragRequest, []FilePromise)

// FilePromise lets the destination request the file after the drop.
type FilePromise struct {
	Name string
	Size int64
	// Stage writes to a private file. The caller owns the returned path.
	Stage func(dir string) (string, error)
}

// FileStaging tracks writes across gestures, including late requests.
type FileStaging struct {
	mu      sync.Mutex
	stopped bool
	pending map[chan error]context.CancelFunc
	wg      sync.WaitGroup
}

// Stop rejects new writes and waits for temporary files to be removed.
// Only staging goroutines have to finish. A provider may be stuck in a read
// or waiting for the main thread.
func (s *FileStaging) Stop() {
	s.mu.Lock()
	s.stopped = true
	for _, cancel := range s.pending {
		cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// Promise binds a file to the lifetime of the transfer.
func (s *FileStaging) Promise(ctx context.Context, p transfer.FilePromise) FilePromise {
	return FilePromise{Name: p.Name, Size: p.Size, Stage: func(dir string) (string, error) {
		return s.stage(ctx, dir, p)
	}}
}

func (s *FileStaging) stage(ctx context.Context, dir string, p transfer.FilePromise) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return "", context.Canceled
	}
	if s.pending == nil {
		s.pending = make(map[chan error]context.CancelFunc)
	}
	s.pending[done] = cancel
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, done)
		s.mu.Unlock()
		s.wg.Done()
	}()

	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".mygo-file-promise-")
	if err != nil {
		return "", err
	}
	go func() { done <- writePromise(ctx, p, f) }()
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	// A writer can return success at the same time as cancellation.
	if err = errors.Join(err, f.Close(), ctx.Err()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}

func writePromise(ctx context.Context, p transfer.FilePromise, w io.Writer) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", transfer.ErrProviderPanic, v)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.Write(ctx, w)
}
