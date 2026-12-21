package transfer

import "io"

// FilePromise describes a regular file that mygo.StartFileDrag can offer
// before the file exists on disk.
type FilePromise struct {
	// Name is a file name without a directory.
	Name string
	// Size is the file size in bytes, if known. A nonpositive value omits the size hint.
	Size int64
	// Write runs on a goroutine when the destination requests the file
	// after the drop. It can outlive DragOptions.Done and run alongside
	// other files' writers. Write the whole file or return an error.
	// The writer is valid only during the call.
	Write func(io.Writer) error
}
