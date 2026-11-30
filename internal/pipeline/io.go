package pipeline

import (
	"bytes"
	"io"
)

// bytesReader wraps a byte slice in a seekable reader; Demux needs seekability
// to read the program map before walking packets.
func bytesReader(b []byte) io.ReadSeeker { return bytes.NewReader(b) }

// writeBuffer is an in-memory writer for the remuxed stream. The demo keeps
// the output resident because acceptance fixtures stay far below the 2 GiB
// segment ceiling.
type writeBuffer struct {
	bytes.Buffer
}

// Close is a no-op so writeBuffer satisfies io.WriteCloser if needed.
func (w *writeBuffer) Close() error { return nil }
