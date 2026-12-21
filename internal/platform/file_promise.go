package platform

import (
	"errors"
	"fmt"
	"os"

	"github.com/egoist/mygo/transfer"
)

// FileDrag starts a native drag of promised files on the main thread.
// Backends return it separately to keep it out of apps that never use it.
type FileDrag func(DragRequest, []transfer.FilePromise)

// StageFilePromise writes one promise to a private file. The caller owns the
// returned path. Call only when the destination requests the file contents.
func StageFilePromise(dir string, promise transfer.FilePromise) (path string, err error) {
	f, err := os.CreateTemp(dir, ".mygo-file-promise-")
	if err != nil {
		return "", err
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: %v", transfer.ErrProviderPanic, p)
		}
		err = errors.Join(err, f.Close())
		if err != nil {
			os.Remove(f.Name())
			path = ""
		}
	}()
	err = promise.Write(f)
	return f.Name(), err
}
