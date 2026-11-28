package wavio

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-audio/audio"
	gwav "github.com/go-audio/wav"

	"relay/internal/fault"
)

// encodeFixture writes an integer PCM WAV using go-audio/wav and returns its
// bytes. samples are interleaved and already quantised for the bit depth.
func encodeFixture(t *testing.T, rate, bits, chans int, samples []int) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.wav")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := gwav.NewEncoder(f, rate, bits, chans, 1)
	buf := &audio.IntBuffer{
		Data:           samples,
		Format:         &audio.Format{NumChannels: chans, SampleRate: rate},
		SourceBitDepth: bits,
	}
	if err := enc.Write(buf); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func dataChunkOffset(t *testing.T, b []byte) int {
	t.Helper()
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		if id == "data" {
			return off
		}
		off += 8 + size + size&1
	}
	t.Fatal("data chunk not found")
	return 0
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "input.wav")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRoundTripBitDepths(t *testing.T) {
	cases := []struct{ bits, shift int }{{16, 8}, {24, 8}, {32, 8}}
	for _, tc := range cases {
		full := int64(1)<<(tc.bits-1) - 1
		src := []int{0, 1, -1, int(full / 2), -int(full / 2), int(full), -int(full)}
		b := encodeFixture(t, 44100, tc.bits, 1, src)
		r, err := Open(writeTemp(t, b))
		if err != nil {
			t.Fatalf("bits=%d open: %v", tc.bits, err)
		}
		fs := r.Format()
		if fs.Channels != 1 || fs.SampleRate != 44100 || fs.BitDepth != tc.bits || fs.Frames != int64(len(src)) {
			t.Fatalf("bits=%d unexpected format %+v", tc.bits, fs)
		}
		blk, err := r.ReadBlock(100)
		if err != nil {
			t.Fatalf("bits=%d read: %v", tc.bits, err)
		}
		if blk.Frames != len(src) || blk.StartFrame != 0 || blk.RelayStart != 0 {
			t.Fatalf("bits=%d block %+v", tc.bits, blk)
		}
		scale := math.Pow(2, float64(tc.bits-1))
		for i, want := range src {
			got := blk.Samples[i] * scale
			if math.Abs(got-float64(want)) > 1 {
				t.Fatalf("bits=%d sample %d got %.3f want %d", tc.bits, i, got, want)
			}
		}
		if _, err := r.ReadBlock(100); !errors.Is(err, io.EOF) {
			t.Fatalf("bits=%d expected EOF, got %v", tc.bits, err)
		}
		r.Close()
	}
}

func TestBlockBoundariesFollowSharedClock(t *testing.T) {
	src := make([]int, 2000) // 1000 stereo frames
	b := encodeFixture(t, 44100, 16, 2, src)
	r, err := Open(writeTemp(t, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var frame int64
	for {
		blk, err := r.ReadBlock(64)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if blk.RelayStart != blk.StartFrame*48000/44100 {
			t.Fatalf("frame %d relay start %d", blk.StartFrame, blk.RelayStart)
		}
		if blk.StartFrame != frame {
			t.Fatalf("start %d want %d", blk.StartFrame, frame)
		}
		if blk.Channels != 2 {
			t.Fatalf("channels %d", blk.Channels)
		}
		frame += int64(blk.Frames)
	}
	if frame != 1000 {
		t.Fatalf("read %d frames, want 1000", frame)
	}
}

func TestUnknownAndOddChunksSkipped(t *testing.T) {
	src := []int{100, -100, 200, -200}
	b := encodeFixture(t, 48000, 16, 2, src)
	dataOff := dataChunkOffset(t, b)
	// Insert a 5 byte JUNK chunk (padded to 6) before the data chunk.
	junk := append([]byte("JUNK"), 5, 0, 0, 0)
	junk = append(junk, []byte("abcde")...)
	junk = append(junk, 0)
	mod := append([]byte{}, b[:dataOff]...)
	mod = append(mod, junk...)
	mod = append(mod, b[dataOff:]...)
	binary.LittleEndian.PutUint32(mod[4:8], uint32(len(mod)-8))
	p := writeTemp(t, mod)
	r, err := Open(p)
	if err != nil {
		t.Fatalf("open with junk chunk: %v", err)
	}
	defer r.Close()
	blk, err := r.ReadBlock(10)
	if err != nil {
		t.Fatal(err)
	}
	if blk.Frames != 2 {
		t.Fatalf("frames %d", blk.Frames)
	}
	want := float64(100) / 32768
	if math.Abs(blk.Samples[0]-want) > 1e-9 {
		t.Fatalf("sample %v want %v", blk.Samples[0], want)
	}
}

func TestMalformedContainers(t *testing.T) {
	base := encodeFixture(t, 48000, 16, 2, []int{1, 2, 3, 4})
	cases := []struct {
		name  string
		code  fault.Code
		build func() []byte
	}{
		{"riff length mismatch", fault.CodeRIFFLength, func() []byte {
			b := append([]byte{}, base...)
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-9))
			return b
		}},
		{"riff length too large", fault.CodeTruncated, func() []byte {
			b := append([]byte{}, base...)
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b))+100)
			return b
		}},
		{"truncated header", fault.CodeTruncated, func() []byte { return []byte("RIFF\x04") }},
		{"bad magic", fault.CodeRIFFHeader, func() []byte {
			b := append([]byte{}, base...)
			copy(b[0:4], "RIFX")
			return b
		}},
		{"partial frame", fault.CodePartialFrame, func() []byte {
			b := append([]byte{}, base...)
			off := dataChunkOffset(t, b)
			size := binary.LittleEndian.Uint32(b[off+4 : off+8])
			b[off+4] = byte(size - 1)
			b[off+5], b[off+6], b[off+7] = 0, 0, 0
			b = b[:len(b)-1]
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
			return b
		}},
		{"bad block align", fault.CodeBlockAlign, func() []byte {
			b := append([]byte{}, base...)
			// fmt payload starts 20 bytes in; block align at +12.
			binary.LittleEndian.PutUint16(b[32:34], 6)
			return b
		}},
		{"too many channels", fault.CodeChannels, func() []byte {
			b := append([]byte{}, base...)
			binary.LittleEndian.PutUint16(b[22:24], 9)
			return b
		}},
		{"float audio format", fault.CodeUnsupported, func() []byte {
			b := append([]byte{}, base...)
			binary.LittleEndian.PutUint16(b[20:22], 3)
			return b
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Open(writeTemp(t, tc.build()))
			if err == nil {
				t.Fatal("expected an error")
			}
			if got := fault.CodeOf(err); got != string(tc.code) {
				t.Fatalf("code %q want %q (%v)", got, tc.code, err)
			}
			if fault.ExitCode(err) != 2 && fault.ExitCode(err) != 3 {
				t.Fatalf("unexpected exit class %d for %v", fault.ExitCode(err), err)
			}
			var fe *fault.Error
			// bad magic is detected from the fixed header, so it names no
			// dynamic offset; every other failure must be locatable.
			if missing := tc.name == "bad magic"; !errors.As(err, &fe) || (fe.Offset == 0 && !missing) {
				t.Fatalf("error lacks a byte offset: %v", err)
			}
		})
	}
}

func TestOpenMissingFile(t *testing.T) {
	_, err := Open(filepath.Join(t.TempDir(), "nope.wav"))
	if err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
}

func TestLocatedOffsetsAreExact(t *testing.T) {
	base := encodeFixture(t, 48000, 16, 2, []int{1, 2, 3, 4})
	// Partial final frame: reported offset must be exactly the last whole
	// frame boundary in the data payload.
	b := append([]byte{}, base...)
	off := dataChunkOffset(t, b)
	size := int(binaryLE32(b[off+4 : off+8]))
	b[off+4], b[off+5], b[off+6], b[off+7] = byte(size-1), 0, 0, 0
	b = b[:len(b)-1]
	binaryLE32put(b[4:8], uint32(len(b)-8))
	_, err := Open(writeTemp(t, b))
	var fe *fault.Error
	if !asFault(err, &fe) || fe.Code != fault.CodePartialFrame {
		t.Fatalf("want partial_frame, got %v", err)
	}
	dataOff := int64(off + 8)
	wantOffset := dataOff + 4 // one whole 2ch*16bit frame = 4 bytes
	if fe.Offset != wantOffset {
		t.Fatalf("offset %d want %d", fe.Offset, wantOffset)
	}
}

func binaryLE32(b []byte) int                      { return int(binary.LittleEndian.Uint32(b)) }
func binaryLE32put(b []byte, v uint32)             { binary.LittleEndian.PutUint32(b, v) }
func asFault(err error, target **fault.Error) bool { return errors.As(err, target) }

func Test24BitFullScale(t *testing.T) {
	// Max, min, and near-zero values at the 24-bit rails must survive the
	// reader's decode path (go-audio decodes 24-bit into int32).
	src := []int{8388607, -8388608, 1, -1, 0, 4194304, -4194304}
	b := encodeFixture(t, 48000, 24, 1, src)
	r, err := Open(writeTemp(t, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	blk, err := r.ReadBlock(100)
	if err != nil {
		t.Fatal(err)
	}
	scale := math.Pow(2, 23)
	for i, want := range src {
		got := int(math.Round(blk.Samples[i] * scale))
		// -8388608 maps to -1.0 exactly; others to within 1 LSB.
		if got != want && math.Abs(float64(got-want)) > 1 {
			t.Fatalf("sample %d got %d want %d", i, got, want)
		}
	}
}
