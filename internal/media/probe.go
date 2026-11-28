package media

import (
	"errors"
	"io"
	"os"
	"strings"

	"github.com/asticode/go-astiav"
)

// Packet is one demuxed coded unit with the exact byte position at which its
// container payload begins, enabling single-byte corruption localization.
type Packet struct {
	StreamIndex int
	Pts         int64
	Dts         int64
	Duration    int64
	Pos         int64
	Data        []byte
	KeyFrame    bool
}

// ProbeResult is the full demux output for one input file.
type ProbeResult struct {
	Path    string
	Format  string // "mp4" | "mxf"
	Size    int64
	Tracks  []TrackMeta
	Packets []Packet
	// FailOff is set when demuxing stopped on a truncated/corrupt box; it
	// holds the exact byte position of the first unreadable byte.
	FailOff int64
	FailErr *Error
}

// trackedReader wraps an in-memory input and remembers the highest offset
// handed to the demuxer. On truncation, the first failed read position is
// the corruption offset with zero bytes of uncertainty.
type trackedReader struct {
	data   []byte
	pos    int64
	maxPos int64
}

func (r *trackedReader) read(b []byte) (int, error) {
	if r.pos >= int64(len(r.data)) {
		// No bytes remain: report clean EOF.
		return 0, io.EOF
	}
	n := copy(b, r.data[r.pos:])
	r.pos += int64(n)
	if r.pos > r.maxPos {
		r.maxPos = r.pos
	}
	// A short read is itself the EOF signal for an AVIO read_packet
	// callback; returning io.EOF together with the partial bytes makes the
	// mov parser lose the final atom. Return the count and nil instead.
	return n, nil
}

// avSeekSize is libavformat's AVSEEK_SIZE (not exported by go-astiav): the
// seek callback returns the total stream size when asked with this whence.
const avSeekSize = 0x10000

func (r *trackedReader) seek(offset int64, whence int) (int64, error) {
	// AVSEEK_SIZE: libavformat queries the total size of the custom IO
	// stream; it must be answered with the byte length, not a position.
	if whence == avSeekSize {
		return int64(len(r.data)), nil
	}
	var p int64
	switch whence {
	case io.SeekStart:
		p = offset
	case io.SeekCurrent:
		p = r.pos + offset
	case io.SeekEnd:
		p = int64(len(r.data)) + offset
	}
	if p < 0 {
		return 0, errors.New("negative seek")
	}
	r.pos = p
	if p > r.maxPos {
		r.maxPos = p
	}
	return p, nil
}

// ProbeBytes demuxes a complete MXF/MP4 image from memory. declared carries
// the explicitly declared per-track metadata (track-level origin, e.g. an
// EDL); container-level declarations are read from the container itself.
// The input format is auto-detected by libavformat, so data may be MP4 or
// MXF without an explicit hint.
func ProbeBytes(name string, data []byte, declared TrackDeclSet) (*ProbeResult, error) {
	format := "mp4"
	if strings.HasSuffix(strings.ToLower(name), ".mxf") {
		format = "mxf"
	}
	res := &ProbeResult{Path: name, Format: format, Size: int64(len(data)), FailOff: -1}
	tr := &trackedReader{data: data}

	fc := astiav.AllocFormatContext()
	if fc == nil {
		return nil, NewError(StageDemux, KindCorrupt, "alloc format context failed").WithSource(name)
	}
	defer fc.Free()

	ioCtx, err := astiav.AllocIOContext(4096, false, tr.read, tr.seek, nil)
	if err != nil {
		return nil, WrapError(StageDemux, KindCorrupt, "alloc io context", err).WithSource(name)
	}
	defer ioCtx.Free()
	fc.SetPb(ioCtx)

	// With custom in-memory IO there is no filename for content probing, so
	// pin the demuxer explicitly based on the declared container format.
	inputFmt := astiav.FindInputFormat(format)
	if inputFmt == nil {
		return nil, NewError(StageDemux, KindArgument, "unknown container format: "+format).WithSource(name)
	}
	if err := fc.OpenInput("", inputFmt, nil); err != nil {
		res.FailOff = tr.maxPos
		res.FailErr = WrapError(StageDemux, KindCorrupt, "open input failed", err).
			WithSource(name).WithOffset(res.FailOff)
		return res, res.FailErr
	}
	defer fc.CloseInput()

	if err := fc.FindStreamInfo(nil); err != nil {
		res.FailOff = tr.maxPos
		res.FailErr = WrapError(StageDemux, KindCorrupt, "find stream info failed", err).
			WithSource(name).WithOffset(res.FailOff)
		return res, res.FailErr
	}

	for _, st := range fc.Streams() {
		res.Tracks = append(res.Tracks, buildTrackMeta(st, declared[st.Index()]))
	}

	pkt := astiav.AllocPacket()
	defer pkt.Free()
	for {
		if err := fc.ReadFrame(pkt); err != nil {
			if errors.Is(err, astiav.ErrEof) {
				break
			}
			res.FailOff = tr.maxPos
			res.FailErr = WrapError(StageDemux, KindCorrupt, "read frame failed", err).
				WithSource(name).WithOffset(res.FailOff)
			return res, res.FailErr
		}
		p := Packet{
			StreamIndex: pkt.StreamIndex(),
			Pts:         pkt.Pts(),
			Dts:         pkt.Dts(),
			Duration:    pkt.Duration(),
			Pos:         pkt.Pos(),
			KeyFrame:    pkt.Flags().Has(astiav.PacketFlagKey),
		}
		p.Data = append(p.Data, pkt.Data()...)
		res.Packets = append(res.Packets, p)
		pkt.Unref()
	}
	return res, nil
}

// ProbeFile loads a local MXF/MP4 file into memory and demuxes it. Loading
// whole files is bounded by the configured 256 MiB per-source cap enforced
// by the caller.
func ProbeFile(path string, declared TrackDeclSet) (*ProbeResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, WrapError(StageDemux, KindCorrupt, "read input file", err).WithSource(path)
	}
	return ProbeBytes(path, data, declared)
}

func buildTrackMeta(st *astiav.Stream, decl TrackDecl) TrackMeta {
	cp := st.CodecParameters()
	tb, _ := NewRational(st.TimeBase().Num(), st.TimeBase().Den())
	tm := TrackMeta{
		Index:     st.Index(),
		TimeBase:  tb,
		MediaType: mediaTypeName(cp.MediaType()),
		Codec:     cp.CodecID().String(),
		Width:     cp.Width(),
		Height:    cp.Height(),
	}
	if cp.MediaType() == astiav.MediaTypeAudio {
		tm.SampleRate = cp.SampleRate()
		tm.Channels = cp.ChannelLayout().Channels()
	}
	if d := st.Duration(); d > 0 {
		if us, ok := tb.ToUs(d); ok {
			tm.DurationUs = us
		}
	}
	attachContainerDecls(&tm, cp)
	attachTrackDecl(&tm, decl)
	return tm
}

func mediaTypeName(m astiav.MediaType) string {
	switch m {
	case astiav.MediaTypeVideo:
		return "video"
	case astiav.MediaTypeAudio:
		return "audio"
	default:
		return "other"
	}
}

// WithSource sets the source path on an Error (builder used across stages).
func (e *Error) WithSource(s string) *Error {
	cp := *e
	cp.Source = s
	return &cp
}
