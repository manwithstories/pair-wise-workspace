package riff

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/clearliu/archivectl/internal/fault"
)

// makeWAV assembles a RIFF/WAVE byte stream.  chunks are appended verbatim in
// order, each preceded by an ID and a little-endian length.  A nil fmt means a
// default 48 kHz / 24-bit / 4-channel fmt chunk is emitted first.  When data is
// non-nil a "data" chunk carrying it is appended last and dataSize overrides
// its declared size (pass -1 to use len(data)).
type wavSpec struct {
	channels   uint16
	sampleRate uint32
	bits       uint16
	frameSize  int
	blockAlign int
	byteRate   int
	extra      [][2]any // id, payload
	data       []byte
	dataDecl   int
}

func buildWAV(s wavSpec) []byte {
	if s.channels == 0 {
		s.channels = 4
	}
	if s.sampleRate == 0 {
		s.sampleRate = 48000
	}
	if s.bits == 0 {
		s.bits = 24
	}
	bps := int(s.bits) / 8
	if s.frameSize == 0 {
		s.frameSize = int(s.channels) * bps
	}
	ba := s.blockAlign
	if ba == 0 {
		ba = s.frameSize
	}
	br := s.byteRate
	if br == 0 {
		br = int(s.sampleRate) * ba
	}
	var body []byte
	fmtc := make([]byte, 16)
	binary.LittleEndian.PutUint16(fmtc[0:], 1)
	binary.LittleEndian.PutUint16(fmtc[2:], s.channels)
	binary.LittleEndian.PutUint32(fmtc[4:], s.sampleRate)
	binary.LittleEndian.PutUint32(fmtc[8:], uint32(br))
	binary.LittleEndian.PutUint16(fmtc[12:], uint16(ba))
	binary.LittleEndian.PutUint16(fmtc[14:], s.bits)
	body = append(body, chunkBytes("fmt ", fmtc)...)
	for _, e := range s.extra {
		id := e[0].(string)
		payload, _ := e[1].([]byte)
		body = append(body, chunkBytes(id, payload)...)
	}
	if s.data != nil {
		decl := len(s.data)
		if s.dataDecl >= 0 && s.dataDecl != 0 {
			decl = s.dataDecl
		}
		hdr := make([]byte, 8)
		copy(hdr, "data")
		binary.LittleEndian.PutUint32(hdr[4:], uint32(decl))
		body = append(body, hdr...)
		body = append(body, s.data...)
		if len(s.data)%2 == 1 {
			body = append(body, 0)
		}
	}
	out := make([]byte, 12, 12+len(body))
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(4+len(body)))
	copy(out[8:], "WAVE")
	return append(out, body...)
}

func chunkBytes(id string, payload []byte) []byte {
	h := make([]byte, 8)
	copy(h, id)
	binary.LittleEndian.PutUint32(h[4:], uint32(len(payload)))
	h = append(h, payload...)
	if len(payload)%2 == 1 {
		h = append(h, 0)
	}
	return h
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.wav")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func pcmFrames(frames, frameSize int) []byte {
	b := make([]byte, frames*frameSize)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func TestScanAcceptsPCMDepthsAndChannels(t *testing.T) {
	for _, bits := range []uint16{16, 24, 32} {
		for ch := uint16(1); ch <= 8; ch++ {
			frame := int(ch) * int(bits) / 8
			spec := wavSpec{channels: ch, bits: bits, data: pcmFrames(10, frame), dataDecl: -1}
			info, err := ScanFile(writeTemp(t, buildWAV(spec)))
			if err != nil {
				t.Fatalf("bits=%d ch=%d: %v", bits, ch, err)
			}
			if info.Frames != 10 {
				t.Fatalf("bits=%d ch=%d: frames=%d want 10", bits, ch, info.Frames)
			}
			if info.Format.FrameSize() != frame {
				t.Fatalf("bits=%d ch=%d: frame size %d want %d", bits, ch, info.Format.FrameSize(), frame)
			}
			if info.DataSize != int64(10*frame) {
				t.Fatalf("bits=%d ch=%d: data size %d", bits, ch, info.DataSize)
			}
		}
	}
}

func TestScanRejectsBitDepth(t *testing.T) {
	_, err := ScanFile(writeTemp(t, buildWAV(wavSpec{bits: 8, data: pcmFrames(4, 4), dataDecl: -1})))
	if err == nil || fault.KindOf(err) != fault.KindFormat {
		t.Fatalf("want format error, got %v", err)
	}
}

func TestScanErrorOffsets(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{"bad_magic", append([]byte("RIFX"), buildWAV(wavSpec{data: pcmFrames(2, 12), dataDecl: -1})[4:]...)},
		{"bad_wave", func() []byte {
			b := buildWAV(wavSpec{data: pcmFrames(2, 12), dataDecl: -1})
			copy(b[8:], "AVI ")
			return b
		}()},
		{"truncated", buildWAV(wavSpec{data: pcmFrames(100, 12), dataDecl: -1})[:60]},
		{"block_align", buildWAV(wavSpec{blockAlign: 7, data: pcmFrames(2, 12), dataDecl: -1})},
		{"byte_rate", buildWAV(wavSpec{byteRate: 12345, data: pcmFrames(2, 12), dataDecl: -1})},
		{"sample_rate_zero", buildWAV(wavSpec{sampleRate: 1, data: pcmFrames(2, 12), dataDecl: -1})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := c.raw
			if c.name == "sample_rate_zero" {
				// patch fmt sample rate to zero while keeping layout valid
				i := indexOf(raw, []byte("fmt "))
				binary.LittleEndian.PutUint32(raw[i+8:], 0)
			}
			_, err := ScanFile(writeTemp(t, raw))
			if err == nil {
				t.Fatal("expected failure")
			}
			if fault.KindOf(err) != fault.KindFormat {
				t.Fatalf("kind=%v want format: %v", fault.KindOf(err), err)
			}
			var fe *fault.Error
			if !errors.As(err, &fe) || !fe.HasOff {
				t.Fatalf("expected offset-bearing error, got %v", err)
			}
		})
	}
}

func TestScanRejectsUnalignedData(t *testing.T) {
	raw := buildWAV(wavSpec{data: pcmFrames(3, 12), dataDecl: -1})
	// shrink the declared data length by one byte so it no longer divides by
	// the frame size, keeping the RIFF size consistent with the file.
	i := indexOf(raw, []byte("data"))
	binary.LittleEndian.PutUint32(raw[i+4:], 35)
	_, err := ScanFile(writeTemp(t, raw))
	if err == nil {
		t.Fatal("expected failure")
	}
	var fe *fault.Error
	if !errors.As(err, &fe) || !fe.HasOff || fe.Offset != int64(i+8) {
		t.Fatalf("want offset %d, got %v", i+8, err)
	}
}

func TestScanCapturesIXML(t *testing.T) {
	xml := []byte(`<BWFXML><NOTE>take 3</NOTE></BWFXML>`)
	info, err := ScanFile(writeTemp(t, buildWAV(wavSpec{
		extra: [][2]any{{"iXML", xml}},
		data:  pcmFrames(2, 12), dataDecl: -1,
	})))
	if err != nil {
		t.Fatal(err)
	}
	if string(info.IXML) != string(xml) {
		t.Fatalf("iXML=%q", info.IXML)
	}
}

func TestScanFlagsNULIXML(t *testing.T) {
	info, err := ScanFile(writeTemp(t, buildWAV(wavSpec{
		extra: [][2]any{{"iXML", []byte{0x3c, 0x00, 0x3e}}},
		data:  pcmFrames(2, 12), dataDecl: -1,
	})))
	if err != nil {
		t.Fatal(err)
	}
	if info.IXMLInvalid == "" || info.IXML != nil {
		t.Fatalf("expected invalid iXML, got %+v", info)
	}
}

func TestReadFramesBounded(t *testing.T) {
	data := pcmFrames(50, 12)
	info, err := ScanFile(writeTemp(t, buildWAV(wavSpec{data: data, dataDecl: -1})))
	if err != nil {
		t.Fatal(err)
	}
	got, err := info.ReadFrames(10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5*12 {
		t.Fatalf("len=%d want %d", len(got), 5*12)
	}
	if string(got) != string(data[10*12:15*12]) {
		t.Fatal("frame bytes do not match the source region")
	}
	if _, err := info.ReadFrames(60, 1); err == nil {
		t.Fatal("expected out-of-range failure")
	}
}

func indexOf(haystack, needle []byte) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if string(haystack[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	return -1
}

func TestTruncatedScanCarriesCode(t *testing.T) {
	raw := buildWAV(wavSpec{data: pcmFrames(100, 12), dataDecl: -1})[:60]
	_, err := ScanFile(writeTemp(t, raw))
	if err == nil || fault.CodeOf(err) != "truncated" {
		t.Fatalf("want truncated code, got %v", err)
	}
}

func TestLenientScanReadsTruncatedTail(t *testing.T) {
	raw := buildWAV(wavSpec{data: pcmFrames(100, 12), dataDecl: -1})
	p := writeTemp(t, raw[:len(raw)-300]) // physically drop 25 frames
	info, err := ScanFileLenient(p)
	if err != nil {
		t.Fatal(err)
	}
	avail := (info.FileSize - info.DataOffset) / int64(info.Format.FrameSize())
	if avail != 75 {
		t.Fatalf("complete frames=%d want 75", avail)
	}
	got, err := info.ReadRawFrames(0, 75)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 75*12 {
		t.Fatalf("raw bytes=%d", len(got))
	}
	if _, err := info.ReadRawFrames(0, 76); err == nil {
		t.Fatal("reading past physical end must fail")
	}
}

func TestLenientScanRejectsStructuralDamage(t *testing.T) {
	raw := buildWAV(wavSpec{blockAlign: 7, data: pcmFrames(4, 12), dataDecl: -1})
	if _, err := ScanFileLenient(writeTemp(t, raw)); err == nil {
		t.Fatal("lenient scan must still reject a bad block align")
	}
}
