//go:build !(darwin && !ios) && !(windows && (amd64 || arm64))

package mygo

import (
	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/transfer"
)

func fileDragStarter(platform.Surface) func(platform.DragRequest, []transfer.FilePromise) {
	return nil
}
