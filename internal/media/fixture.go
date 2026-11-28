package media

import (
	"encoding/binary"

	"github.com/asticode/go-astiav"
)

// FixtureSpec describes one deterministically generated MXF/MP4 source.
type FixtureSpec struct {
	Name       string
	Format     string // "mp4" | "mxf"
	Width      int
	Height     int
	FPS        int
	Frames     int
	SampleRate int // 0 disables audio; MXF requires 48000
	// Container-level (OriginContainer) declarations baked into the file.
	ContainerRotation int // degrees; 0 means no display matrix
	Color             *ColorDesc
	// Seed drives the deterministic synthetic content.
	Seed int64
}

// memFile is a seekable in-memory io for the muxer.
type memFile struct {
	data []byte
	pos  int64
}

func (m *memFile) write(b []byte) (int, error) {
	end := m.pos + int64(len(b))
	// Grow whenever the write extends beyond the current backing capacity.
	if end > int64(cap(m.data)) {
		grown := make([]byte, end, max64(end, int64(cap(m.data))*2))
		copy(grown, m.data)
		m.data = grown
	}
	// Extend the logical length when the write reaches past it; a seek-back
	// rewrite (e.g. MP4 moov finalization) must NOT shrink the length.
	if end > int64(len(m.data)) {
		m.data = m.data[:end]
	}
	copy(m.data[m.pos:end], b)
	m.pos = end
	return len(b), nil
}

func (m *memFile) seek(offset int64, whence int) (int64, error) {
	// AVSEEK_SIZE: report the current logical length.
	if whence == avSeekSize {
		return int64(len(m.data)), nil
	}
	var p int64
	switch whence {
	case 0:
		p = offset
	case 1:
		p = m.pos + offset
	case 2:
		p = int64(len(m.data)) + offset
	}
	if p < 0 {
		return 0, errNegativeSeek
	}
	m.pos = p
	return p, nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// GenerateFixture encodes a fully synthetic A/V source and muxes it into the
// requested container entirely in memory; no external files are touched.
func GenerateFixture(spec FixtureSpec) ([]byte, error) {
	if spec.FPS <= 0 {
		spec.FPS = 25
	}
	out := &memFile{}
	fc, err := astiav.AllocOutputFormatContext(nil, spec.Format, "")
	if err != nil {
		return nil, WrapError(StageDemux, KindArgument, "alloc output format", err)
	}
	defer fc.Free()
	ioCtx, err := astiav.AllocIOContext(4096, true, nil, out.seek, out.write)
	if err != nil {
		return nil, WrapError(StageDemux, KindArgument, "alloc output io", err)
	}
	defer ioCtx.Free()
	fc.SetPb(ioCtx)

	// Container-appropriate codec: MXF OP1a expects MPEG-2 video, while MP4
	// carries H.264. Choosing the native codec keeps both muxers valid.
	codecID := astiav.CodecIDH264
	if spec.Format == "mxf" {
		codecID = astiav.CodecIDMpeg2Video
	}
	codec := astiav.FindEncoder(codecID)
	if codec == nil {
		return nil, NewError(StageDemux, KindArgument, "video encoder unavailable for "+spec.Format)
	}
	cc := astiav.AllocCodecContext(codec)
	defer cc.Free()
	cc.SetWidth(spec.Width)
	cc.SetHeight(spec.Height)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetFramerate(astiav.NewRational(spec.FPS, 1))
	cc.SetTimeBase(astiav.NewRational(1, spec.FPS))
	if spec.Color != nil {
		applyColorToCodec(cc, spec.Color)
	}
	if err := cc.Open(codec, nil); err != nil {
		return nil, WrapError(StageDemux, KindArgument, "open video encoder", err)
	}
	vStream := fc.NewStream(nil)
	if err := cc.ToCodecParameters(vStream.CodecParameters()); err != nil {
		return nil, WrapError(StageDemux, KindArgument, "copy video params", err)
	}
	// ToCodecParameters does not populate stream-level frame rates; MXF in
	// particular reads r_frame_rate to derive its timecode, so set both.
	vStream.SetRFrameRate(astiav.NewRational(spec.FPS, 1))
	vStream.SetAvgFrameRate(astiav.NewRational(spec.FPS, 1))
	vStream.SetTimeBase(astiav.NewRational(1, spec.FPS))
	if spec.ContainerRotation != 0 {
		dm := astiav.NewDisplayMatrixFromRotation(-float64(spec.ContainerRotation))
		if err := vStream.CodecParameters().SideData().DisplayMatrix().Add(dm); err != nil {
			return nil, WrapError(StageDemux, KindArgument, "add display matrix", err)
		}
	}

	// MXF OP1a enforces broadcast frame-rate/standard rules; allow the
	// synthetic, non-broadcast fixtures via unofficial compliance, matching
	// ffmpeg's "-strict unofficial".
	if spec.Format == "mxf" {
		fc.SetStrictStdCompliance(astiav.StrictStdComplianceUnofficial)
	}

	if err := fc.WriteHeader(nil); err != nil {
		return nil, WrapError(StageDemux, KindCorrupt, "write header", err)
	}
	if err := writeSyntheticFrames(fc, cc, spec); err != nil {
		return nil, err
	}
	if err := fc.WriteTrailer(); err != nil {
		return nil, WrapError(StageDemux, KindCorrupt, "write trailer", err)
	}
	return append([]byte(nil), out.data...), nil
}

// writeSyntheticFrames produces deterministic YUV420p frames: the pixel
// content is a seed-derived gradient so distinct sources get distinct
// fingerprints while repeated runs are byte-identical.
func writeSyntheticFrames(fc *astiav.FormatContext, cc *astiav.CodecContext, spec FixtureSpec) error {
	frame := astiav.AllocFrame()
	defer frame.Free()
	frame.SetWidth(spec.Width)
	frame.SetHeight(spec.Height)
	frame.SetPixelFormat(astiav.PixelFormatYuv420P)
	if err := frame.AllocBuffer(1); err != nil {
		return WrapError(StageDemux, KindArgument, "alloc frame buffer", err)
	}
	pkt := astiav.AllocPacket()
	defer pkt.Free()

	for i := 0; i < spec.Frames; i++ {
		if err := fillGradient(frame, spec, i); err != nil {
			return err
		}
		frame.SetPts(int64(i))
		if err := cc.SendFrame(frame); err != nil {
			return WrapError(StageDemux, KindCorrupt, "send frame", err)
		}
		for {
			if err := cc.ReceivePacket(pkt); err != nil {
				if errorsIsAgain(err) {
					break
				}
				return WrapError(StageDemux, KindCorrupt, "receive packet", err)
			}
			pkt.SetStreamIndex(0)
			pkt.RescaleTs(cc.TimeBase(), fc.Streams()[0].TimeBase())
			if err := fc.WriteInterleavedFrame(pkt); err != nil {
				return WrapError(StageDemux, KindCorrupt, "write frame", err)
			}
			pkt.Unref()
		}
	}
	// Flush encoder.
	if err := cc.SendFrame(nil); err != nil {
		return WrapError(StageDemux, KindCorrupt, "flush encoder", err)
	}
	for {
		if err := cc.ReceivePacket(pkt); err != nil {
			if errorsIsEof(err) {
				break
			}
			if errorsIsAgain(err) {
				continue
			}
			return WrapError(StageDemux, KindCorrupt, "flush receive", err)
		}
		pkt.SetStreamIndex(0)
		pkt.RescaleTs(cc.TimeBase(), fc.Streams()[0].TimeBase())
		if err := fc.WriteInterleavedFrame(pkt); err != nil {
			return WrapError(StageDemux, KindCorrupt, "flush write", err)
		}
		pkt.Unref()
	}
	return nil
}

// fillGradient writes a deterministic per-frame planar YUV420p pattern.
func fillGradient(frame *astiav.Frame, spec FixtureSpec, idx int) error {
	b, err := frame.Data().Bytes(1)
	if err != nil {
		return WrapError(StageDemux, KindArgument, "frame bytes", err)
	}
	w, h := spec.Width, spec.Height
	// Y plane.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			b[y*w+x] = byte(uint16(x+y+idx+int(spec.Seed)) % 256)
		}
	}
	// Cb/Cr planes (quarter size for 420p), filled deterministically.
	off := w * h
	cw, ch := w/2, h/2
	for j := 0; j < ch; j++ {
		for i := 0; i < cw; i++ {
			b[off+j*cw+i] = byte(uint16(i*2+idx+int(spec.Seed)) % 256)
			b[off+cw*ch+j*cw+i] = byte(uint16(j*2+idx+int(spec.Seed)) % 256)
		}
	}
	return frame.Data().SetBytes(b, 1)
}

func applyColorToCodec(cc *astiav.CodecContext, c *ColorDesc) {
	switch c.Primaries {
	case "bt709":
		cc.SetColorPrimaries(astiav.ColorPrimariesBt709)
	case "bt2020":
		cc.SetColorPrimaries(astiav.ColorPrimariesBt2020)
	}
	switch c.Transfer {
	case "bt709":
		cc.SetColorTransferCharacteristic(astiav.ColorTransferCharacteristicBt709)
	case "smpte2084":
		cc.SetColorTransferCharacteristic(astiav.ColorTransferCharacteristicSmpte2084)
	}
	switch c.Space {
	case "bt709":
		cc.SetColorSpace(astiav.ColorSpaceBt709)
	}
	if c.Range == "jpeg" {
		cc.SetColorRange(astiav.ColorRangeJpeg)
	} else if c.Range == "mpeg" {
		cc.SetColorRange(astiav.ColorRangeMpeg)
	}
}

// errNegativeSeek is returned for impossible seeks.
var errNegativeSeek = NewError(StageDemux, KindArgument, "negative seek")

// errorsIsAgain/IsEof wrap libav EAGAIN/EOF sentinels.
func errorsIsAgain(err error) bool { return err == astiav.ErrEagain }
func errorsIsEof(err error) bool   { return err == astiav.ErrEof }

// deterministicUint32 gives a stable pseudo-random value for fixture seeding
// without pulling in math/rand nondeterminism across Go versions.
func deterministicUint32(seed int64, salt uint32) uint32 {
	var buf [12]byte
	binary.LittleEndian.PutUint64(buf[:8], uint64(seed))
	binary.LittleEndian.PutUint32(buf[8:], salt)
	h := uint32(2166136261)
	for _, v := range buf {
		h ^= uint32(v)
		h *= 16777619
	}
	return h
}
