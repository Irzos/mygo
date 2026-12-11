package transfer

import "io"

// FilePromise describes a regular file whose bytes can be produced on demand
// by a native drag source. A promise does not need an existing local file.
type FilePromise struct {
	// Name is a single filename, including its extension.
	Name string
	// Size is the file size in bytes, if known. A nonpositive value omits the size hint.
	Size int64
	// Write runs on a worker goroutine when the drop target requests the
	// file. It may perform network or disk I/O. Return any error that
	// prevents writing the complete file. The writer belongs to MyGo
	// and is only valid for the duration of the call.
	Write func(io.Writer) error
}
