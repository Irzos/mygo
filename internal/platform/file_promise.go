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
type FileDrag func(DragRequest, []FilePromise)

// FilePromise is one native provider. Release it when the destination can
// no longer request it, even if it never requested the contents.
type FilePromise struct {
	Name    string
	Size    int64
	Release func()
	batch   *FileStaging
	write   func(context.Context, io.Writer) error
}

// FileStaging owns one drag. The native providers can outlive the gesture,
// and a canceled Write can outlive its temporary file.
type FileStaging struct {
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	providers int
	stages    int
	writers   int
	drained   chan struct{} // allocated only when quitting during staging
	notify    func()
	streams   []string // backing files owned by this batch until COM release or quit
}

func NewFileStaging(parent context.Context) *FileStaging {
	ctx, cancel := context.WithCancel(parent)
	return &FileStaging{ctx: ctx, cancel: cancel}
}

// Promise is called for the whole offer before handing it to the backend.
func (s *FileStaging) Promise(p transfer.FilePromise) FilePromise {
	s.providers++
	var once sync.Once
	return FilePromise{
		Name: p.Name, Size: p.Size, batch: s, write: p.Write,
		Release: func() { once.Do(s.releaseProvider) },
	}
}

func (s *FileStaging) releaseProvider() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers--
	if s.providers == 0 {
		s.cancel()
		s.removeStreams()
	}
}

// Canceled also covers cached streams that no longer need to start a write.
func (p FilePromise) Canceled() bool { return p.batch.ctx.Err() != nil }

// Cancel stops writes when the gesture fails or is canceled.
func (s *FileStaging) Cancel() { s.cancel() }

// Finish arms the release notification after the gesture callback returns.
// The notification only enqueues work and must not call back into s.
func (s *FileStaging) Finish(notify func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notify = notify
	if s.ctx.Err() == nil {
		context.AfterFunc(s.ctx, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.checkRelease()
		})
	}
	s.checkRelease()
}

func (s *FileStaging) checkRelease() {
	if s.notify != nil && s.ctx.Err() != nil && s.stages == 0 && s.writers == 0 {
		// Cancellation can precede the final native release.
		if s.providers > 0 {
			s.removeStreams()
		}
		s.notify()
		s.notify = nil
	}
}

// Stop waits for partial file cleanup and native wakeups, never for a
// provider stuck in a read or waiting for the main thread.
func (s *FileStaging) Stop() {
	s.mu.Lock()
	s.cancel()
	if s.stages != 0 {
		if s.drained == nil {
			s.drained = make(chan struct{})
		}
		s.mu.Unlock()
		<-s.drained
		s.mu.Lock()
	}
	s.removeStreams()
	s.checkRelease()
	s.notify = nil // the main loop is closing
	s.mu.Unlock()
}

// The destination may still hold the data object at application shutdown.
// Keep paths that are still open so a later COM release can retry removal.
func (s *FileStaging) removeStreams() {
	remaining := s.streams[:0]
	for _, path := range s.streams {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			remaining = append(remaining, path)
		}
	}
	s.streams = remaining
}

func (p FilePromise) begin() error {
	s := p.batch
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.stages++
	return nil
}

func (s *FileStaging) endStage() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages--
	if s.stages == 0 {
		if s.drained != nil {
			close(s.drained)
		}
		s.checkRelease()
	}
}

// Stage writes to a private file. The caller owns the returned path.
func (p FilePromise) Stage(dir string) (string, error) {
	if err := p.begin(); err != nil {
		return "", err
	}
	defer p.batch.endStage()
	return p.stage(dir, false)
}

// StageForStream keeps the backing file until Windows releases the offer.
// Shutdown joins the wakeup too. It must not wait for the main thread.
func (p FilePromise) StageForStream(complete func(string, error)) error {
	if err := p.begin(); err != nil {
		return err
	}
	go func() {
		defer p.batch.endStage()
		complete(p.stage("", true))
	}()
	return nil
}

func (p FilePromise) stage(dir string, stream bool) (string, error) {
	ctx, cancel := context.WithCancel(p.batch.ctx)
	defer cancel()
	f, err := os.CreateTemp(dir, ".mygo-file-promise-")
	if err != nil {
		return "", err
	}
	s := p.batch
	s.mu.Lock()
	s.writers++
	s.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		err := writePromise(ctx, p.write, f)
		s.mu.Lock()
		s.writers--
		s.checkRelease()
		s.mu.Unlock()
		done <- err
	}()
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	err = errors.Join(err, f.Close())
	if stream {
		// Closing the offer must see this path or cancel it before handoff.
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	if stream {
		s.streams = append(s.streams, f.Name())
	}
	return f.Name(), nil
}

func writePromise(ctx context.Context, write func(context.Context, io.Writer) error, w io.Writer) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", transfer.ErrProviderPanic, v)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	return write(ctx, w)
}
