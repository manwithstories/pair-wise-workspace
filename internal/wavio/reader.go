// Package wavio decodes and encodes integer PCM WAV containers for the relay
// pipeline. Container validation is done by a strict RIFF walk that reports
// byte offsets, while header and sample decoding use go-audio/wav. Unknown
// chunks are skipped using the RIFF word-alignment rule.
package wavio

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"github.com/go-audio/audio"
	"github.com/go-audio/wav"

	"relay/internal/clock"
	"relay/internal/fault"
)

const riffHeaderLen = 12

// Format describes a validated PCM container.
type Format struct {
	Channels   int
	SampleRate int
	BitDepth   int
	BlockAlign int
	ByteRate   int
	DataOffset int64
	DataSize   int64
	Frames     int64
}

// Rate returns the source rate as a shared clock rate.
func (f Format) Rate() clock.Rate { return clock.Rate(f.SampleRate) }

// BytesPerSample returns the stored width of one sample.
func (f Format) BytesPerSample() int { return f.BitDepth / 8 }

// Block is one contiguous run of decoded, interleaved frames.
type Block struct {
	StartFrame int64     // source frame index of the first frame
	RelayStart int64     // relay frame at StartFrame under the shared clock
	Frames     int       // frame count in this block
	Channels   int       // interleaved channel count
	Samples    []float64 // interleaved samples scaled to [-1, 1)
}

// Reader decodes a validated WAV file block by block.
type Reader struct {
	path string
	file *os.File
	dec  *wav.Decoder
	fs   Format
	next int64
	mono clock.Monotonic
}

// Open validates path as integer PCM WAV and prepares it for block reads.
func Open(path string) (*Reader, error) {
	fs, err := parseHeader(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.New(fault.ClassUsage, fault.CodeUnsupported, "wav.open", "open input").WithPath(path).Wrap(err)
	}
	dec := wav.NewDecoder(f)
	if err := dec.FwdToPCM(); err != nil || dec.PCMChunk == nil {
		f.Close()
		return nil, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.open", path, 0, "library decoder rejected container").Wrap(err)
	}
	if int(dec.NumChans) != fs.Channels || int(dec.BitDepth) != fs.BitDepth || int(dec.SampleRate) != fs.SampleRate {
		f.Close()
		return nil, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.open", path, 0,
			fmt.Sprintf("fmt cross-check failed: library=%dch/%dHz/%dbit strict=%dch/%dHz/%dbit",
				dec.NumChans, dec.SampleRate, dec.BitDepth, fs.Channels, fs.SampleRate, fs.BitDepth))
	}
	return &Reader{path: path, file: f, dec: dec, fs: fs}, nil
}

// Format returns the validated container format.
func (r *Reader) Format() Format { return r.fs }

// Path returns the input path.
func (r *Reader) Path() string { return r.path }

// Close releases the underlying file.
func (r *Reader) Close() error { return r.file.Close() }

// ReadBlock returns up to maxFrames frames. It returns io.EOF once the data
// chunk is exhausted; the final block may be shorter than maxFrames.
func (r *Reader) ReadBlock(maxFrames int) (Block, error) {
	if maxFrames <= 0 {
		return Block{}, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "wav.read", "maxFrames must be positive")
	}
	remaining := r.fs.Frames - r.next
	if remaining <= 0 {
		return Block{}, io.EOF
	}
	frames := int64(maxFrames)
	if frames > remaining {
		frames = remaining
	}
	relayStart := r.fs.Rate().Scale(r.next)
	if err := r.mono.Observe(clock.NewTimestamp(relayStart)); err != nil {
		return Block{}, err
	}
	chans := r.fs.Channels
	ints := make([]int, int(frames)*chans)
	buf := &audio.IntBuffer{
		Data:           ints,
		Format:         &audio.Format{NumChannels: chans, SampleRate: r.fs.SampleRate},
		SourceBitDepth: r.fs.BitDepth,
	}
	n, err := r.dec.PCMBuffer(buf)
	if err != nil {
		return Block{}, r.readError("decode", int64(n)/int64(chans), err)
	}
	if int64(n) < frames*int64(chans) {
		return Block{}, r.readError("short decode", int64(n)/int64(chans), io.ErrUnexpectedEOF)
	}
	scale := 1 / float64(int64(1)<<uint(r.fs.BitDepth-1))
	samples := make([]float64, len(ints))
	for i, v := range ints {
		samples[i] = float64(v) * scale
	}
	block := Block{StartFrame: r.next, RelayStart: relayStart, Frames: int(frames), Channels: chans, Samples: samples}
	r.next += frames
	return block, nil
}

func (r *Reader) readError(op string, frame int64, cause error) error {
	off := r.fs.DataOffset + (r.next+frame)*int64(r.fs.BlockAlign)
	return fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.read", r.path, off,
		fmt.Sprintf("%s at source frame %d", op, r.next+frame)).Wrap(cause)
}

// parseHeader performs the strict container walk.
func parseHeader(path string) (Format, error) {
	f, err := os.Open(path)
	if err != nil {
		return Format{}, fault.New(fault.ClassUsage, fault.CodeUnsupported, "wav.parse", "open input").WithPath(path).Wrap(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Format{}, fault.New(fault.ClassUsage, fault.CodeUnsupported, "wav.parse", "stat input").WithPath(path).Wrap(err)
	}
	size := st.Size()
	hdr := make([]byte, riffHeaderLen)
	n, _ := io.ReadFull(f, hdr)
	if n < riffHeaderLen {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, int64(n),
			fmt.Sprintf("short RIFF header: %d of %d bytes", n, riffHeaderLen))
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, 0,
			fmt.Sprintf("not a RIFF/WAVE container: %q/%q", hdr[0:4], hdr[8:12]))
	}
	total := int64(binary.LittleEndian.Uint32(hdr[4:8])) + 8
	if total > size {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, size,
			fmt.Sprintf("RIFF length %d exceeds file size %d", total, size))
	}
	if total != size {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFLength, "wav.parse", path, total,
			fmt.Sprintf("RIFF length %d does not match file size %d", total, size))
	}

	var fs Format
	var haveFmt, haveData bool
	for off := int64(riffHeaderLen); off < total; {
		if total-off < 8 {
			return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, off,
				"truncated chunk header")
		}
		var h [8]byte
		if _, err := f.ReadAt(h[:], off); err != nil {
			return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, off, "chunk header unreadable").Wrap(err)
		}
		id := string(h[0:4])
		declared := int64(binary.LittleEndian.Uint32(h[4:8]))
		payload := off + 8
		padded := declared + declared&1
		// The final chunk sits at EOF, so a missing pad byte there is
		// tolerated (the reference encoder omits it); padding is only
		// required to reach any chunk that follows.
		if payload+padded > total {
			if payload+declared == total {
				padded = declared
			} else {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, off,
					fmt.Sprintf("chunk %q declares %d payload bytes at offset %d, only %d remain", id, declared, payload, total-payload))
			}
		}
		switch id {
		case "fmt ":
			if haveFmt {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, off, "duplicate fmt chunk")
			}
			if declared < 16 {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, payload,
					fmt.Sprintf("fmt chunk too short: %d bytes", declared))
			}
			var fb [16]byte
			if _, err := f.ReadAt(fb[:], payload); err != nil {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeTruncated, "wav.parse", path, payload, "fmt chunk unreadable").Wrap(err)
			}
			if fs, err = applyFmt(path, payload, fb[:]); err != nil {
				return Format{}, err
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, off, "data chunk before fmt chunk")
			}
			if haveData {
				return Format{}, fault.At(fault.ClassUsage, fault.CodeUnsupported, "wav.parse", path, off, "multiple data chunks")
			}
			fs.DataOffset, fs.DataSize = payload, declared
			haveData = true
		}
		off = payload + padded
	}
	if !haveFmt {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, 0, "missing fmt chunk")
	}
	if !haveData {
		return Format{}, fault.At(fault.ClassUsage, fault.CodeRIFFHeader, "wav.parse", path, 0, "missing data chunk")
	}
	if rem := fs.DataSize % int64(fs.BlockAlign); rem != 0 {
		frames := fs.DataSize / int64(fs.BlockAlign)
		return Format{}, fault.At(fault.ClassUsage, fault.CodePartialFrame, "wav.parse", path,
			fs.DataOffset+frames*int64(fs.BlockAlign),
			fmt.Sprintf("data size %d is not a multiple of block align %d", fs.DataSize, fs.BlockAlign)).WithFrame(frames)
	}
	fs.Frames = fs.DataSize / int64(fs.BlockAlign)
	return fs, nil
}

func applyFmt(path string, off int64, b []byte) (Format, error) {
	tag := binary.LittleEndian.Uint16(b[0:2])
	chans := int(binary.LittleEndian.Uint16(b[2:4]))
	rate := int(binary.LittleEndian.Uint32(b[4:8]))
	byteRate := int(binary.LittleEndian.Uint32(b[8:12]))
	align := int(binary.LittleEndian.Uint16(b[12:14]))
	bits := int(binary.LittleEndian.Uint16(b[14:16]))
	bad := func(code fault.Code, detail string) (Format, error) {
		return Format{}, fault.At(fault.ClassUsage, code, "wav.parse", path, off, detail)
	}
	if tag != 1 {
		return bad(fault.CodeUnsupported, fmt.Sprintf("audio format %d is not integer PCM", tag))
	}
	if chans < 1 || chans > 8 {
		return bad(fault.CodeChannels, fmt.Sprintf("channel count %d outside 1..8", chans))
	}
	if bits != 16 && bits != 24 && bits != 32 {
		return bad(fault.CodeBitDepth, fmt.Sprintf("bit depth %d outside 16/24/32", bits))
	}
	if !clock.Rate(rate).Valid() {
		return bad(fault.CodeSampleRate, fmt.Sprintf("sample rate %d out of range", rate))
	}
	if want := chans * bits / 8; align != want {
		return bad(fault.CodeBlockAlign, fmt.Sprintf("block align %d != channels*bits/8 = %d", align, want))
	}
	return Format{
		Channels:   chans,
		SampleRate: rate,
		BitDepth:   bits,
		BlockAlign: align,
		ByteRate:   byteRate,
	}, nil
}
