// Package packager re-multiplexes H.264/AAC elementary streams into
// MPEG-TS. Outputs are written to a temporary file and renamed into place
// only after the trailer is written, so a failed run never leaves a file
// that looks complete.
package packager

import (
	"os"
	"path/filepath"
	"strings"

	"bcast/internal/fault"

	"github.com/asticode/go-astiav"
)

// ValidatePath resolves name inside base and rejects path traversal.
func ValidatePath(base, name string) (string, error) {
	clean := filepath.Clean(name)
	if filepath.IsAbs(clean) {
		return "", fault.New(fault.KindIO, "mux", -1, -1, "absolute output path rejected: "+name)
	}
	full := filepath.Join(base, clean)
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return "", fault.Wrap(fault.KindIO, "mux", err, "resolve base")
	}
	fullAbs, err := filepath.Abs(full)
	if err != nil {
		return "", fault.Wrap(fault.KindIO, "mux", err, "resolve output")
	}
	if fullAbs != baseAbs && !strings.HasPrefix(fullAbs, baseAbs+string(os.PathSeparator)) {
		return "", fault.New(fault.KindIO, "mux", -1, -1, "output path escapes base dir: "+name)
	}
	return fullAbs, nil
}

// Muxer writes one MPEG-TS output.
type Muxer struct {
	fc     *astiav.FormatContext
	io     *astiav.IOContext
	tmp    string
	final  string
	header bool
}

// New creates a muxer for finalPath. Nothing is visible at finalPath until
// Close succeeds.
func New(finalPath string) (*Muxer, error) {
	fc, err := astiav.AllocOutputFormatContext(nil, "mpegts", finalPath)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "mux", err, "alloc output format")
	}
	tmp := finalPath + ".part"
	ioCtx, err := astiav.OpenIOContext(tmp, astiav.NewIOContextFlags(astiav.IOContextFlagWrite), nil, nil)
	if err != nil {
		fc.Free()
		return nil, fault.Wrap(fault.KindIO, "mux", err, "open output")
	}
	fc.SetPb(ioCtx)
	return &Muxer{fc: fc, io: ioCtx, tmp: tmp, final: finalPath}, nil
}

// AddStream adds one stream copied from an encoder context.
func (m *Muxer) AddStream(cc *astiav.CodecContext, tb astiav.Rational) (*astiav.Stream, error) {
	st := m.fc.NewStream(nil)
	if st == nil {
		return nil, fault.New(fault.KindIO, "mux", -1, -1, "alloc stream")
	}
	if err := st.CodecParameters().FromCodecContext(cc); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "mux", err, "codec parameters")
	}
	st.SetTimeBase(tb)
	return st, nil
}

// AddStreamFromParameters adds one stream copied from demuxed parameters
// (stream copy of the video track).
func (m *Muxer) AddStreamFromParameters(cp *astiav.CodecParameters, tb astiav.Rational) (*astiav.Stream, error) {
	st := m.fc.NewStream(nil)
	if st == nil {
		return nil, fault.New(fault.KindIO, "mux", -1, -1, "alloc stream")
	}
	if err := cp.Copy(st.CodecParameters()); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "mux", err, "copy codec parameters")
	}
	st.SetTimeBase(tb)
	return st, nil
}

func (m *Muxer) WriteHeader() error {
	if err := m.fc.WriteHeader(nil); err != nil {
		m.Abort()
		return fault.Wrap(fault.KindIO, "mux", err, "write header")
	}
	m.header = true
	return nil
}

// WritePacket writes one interleaved packet.
func (m *Muxer) WritePacket(p *astiav.Packet) error {
	if err := m.fc.WriteInterleavedFrame(p); err != nil {
		return fault.Wrap(fault.KindIO, "mux", err, "write packet")
	}
	return nil
}

// Close writes the trailer and atomically renames the output into place.
func (m *Muxer) Close() error {
	var retErr error
	if m.header {
		if err := m.fc.WriteTrailer(); err != nil {
			retErr = fault.Wrap(fault.KindIO, "mux", err, "write trailer")
		}
	}
	if err := m.io.Close(); err != nil && retErr == nil {
		retErr = fault.Wrap(fault.KindIO, "mux", err, "close output")
	}
	m.io.Free()
	m.fc.Free()
	if retErr != nil {
		os.Remove(m.tmp)
		return retErr
	}
	if err := os.Rename(m.tmp, m.final); err != nil {
		os.Remove(m.tmp)
		return fault.Wrap(fault.KindIO, "mux", err, "rename output")
	}
	return nil
}

// Abort tears down the muxer and removes the partial file.
func (m *Muxer) Abort() {
	m.io.Close()
	m.io.Free()
	m.fc.Free()
	os.Remove(m.tmp)
}
