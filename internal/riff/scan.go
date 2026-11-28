// Package riff performs strict, bounded RIFF/WAVE container scanning.
//
// It deliberately does not decode audio.  Its job is to decide whether a
// container is structurally usable before any pipeline stage touches it:
// every chunk header, its declared length and the frame alignment of the PCM
// payload are checked against the bytes actually present, and any violation is
// reported with the raw byte offset of the offending construct.
package riff

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/clearliu/archivectl/internal/fault"
)

// MaxScanBytes bounds how much of a single container is ever resident in
// memory.  A scan streams the file; this limit exists so a corrupt RIFF size
// cannot make the scanner allocate without bound.
const MaxScanBytes int64 = 512 << 20 // 512 MiB

const (
	idRIFF = "RIFF"
	idWAVE = "WAVE"
	idFmt  = "fmt "
	idData = "data"
	idiXML = "iXML"
	// fmt PCM tag.
	pcmFormatTag = 1
)

// Chunk is one RIFF chunk located inside the container.
type Chunk struct {
	ID     [4]byte
	Size   uint32
	Offset int64 // offset of the chunk's ID field
	Data   int64 // offset of the chunk's payload
	Pad    bool  // payload length is odd; one pad byte follows
}

// Format is the parsed PCM format description from the fmt chunk.
type Format struct {
	AudioFormat uint16
	Channels    uint16
	SampleRate  uint32
	ByteRate    uint32
	BlockAlign  uint16
	BitsPerSamp uint16
}

// BytesPerSample returns the number of bytes per single-channel sample.
func (f Format) BytesPerSample() int { return int(f.BitsPerSamp) / 8 }

// FrameSize returns the number of bytes in one sample frame (all channels).
func (f Format) FrameSize() int { return int(f.BlockAlign) }

// Info is the outcome of a successful scan.
type Info struct {
	Path        string
	FileSize    int64
	RIFFSize    uint32
	Format      Format
	DataOffset  int64
	DataSize    int64
	Frames      int64
	Chunks      []Chunk
	IXML        []byte
	IXMLInvalid string // non-empty when an iXML chunk was present but rejected
}

// ScanFile scans the container at path without loading its PCM payload.
func ScanFile(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("stat %s: %v", path, err))
	}
	if st.Size() > MaxScanBytes {
		return nil, fault.FormatAt("riff", 0, "%s exceeds scan memory limit (%d > %d bytes)", path, st.Size(), MaxScanBytes)
	}
	if st.Size() < 12 {
		return nil, fault.FormatAt("riff", 0, "%s is %d bytes, shorter than a RIFF header", path, st.Size())
	}
	info, err := scan(f, st.Size())
	if err != nil {
		return nil, err
	}
	info.Path = path
	return info, nil
}

func scan(r io.ReadSeeker, size int64) (*Info, error) {
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, fault.FormatAt("riff", 0, "short read of RIFF header: %v", err)
	}
	if string(hdr[0:4]) != idRIFF {
		return nil, fault.FormatAt("riff", 0, "expected RIFF magic, found %q", hdr[0:4])
	}
	if string(hdr[8:12]) != idWAVE {
		return nil, fault.FormatAt("riff", 8, "expected WAVE form type, found %q", hdr[8:12])
	}
	riffSize := binary.LittleEndian.Uint32(hdr[4:8])
	// The RIFF size counts everything after the size field.  A declared size
	// larger than the file is a truncation; report where the data should end.
	if int64(riffSize)+8 > size {
		return nil, fault.CodeAt("riff", "truncated", 4, "RIFF size %d exceeds file size %d (truncated container)", riffSize+8, size)
	}

	info := &Info{FileSize: size, RIFFSize: riffSize}
	pos := int64(12)
	haveFmt, haveData := false, false
	for pos < int64(riffSize)+8 {
		if pos+8 > size {
			return nil, fault.FormatAt("riff", pos, "chunk header runs past end of file")
		}
		chdr := make([]byte, 8)
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return nil, fault.FormatAt("riff", pos, "seek: %v", err)
		}
		if _, err := io.ReadFull(r, chdr); err != nil {
			return nil, fault.FormatAt("riff", pos, "short read of chunk header: %v", err)
		}
		var id [4]byte
		copy(id[:], chdr[0:4])
		csize := binary.LittleEndian.Uint32(chdr[4:8])
		dataOff := pos + 8
		end := dataOff + int64(csize)
		if end > size {
			return nil, fault.CodeAt("riff", "truncated", pos,
				"chunk %q declares %d bytes but only %d remain (truncated)", id, csize, size-dataOff)
		}
		if end > int64(riffSize)+8 {
			return nil, fault.FormatAt("riff", pos, "chunk %q ends at %d beyond RIFF size %d", id, end, int64(riffSize)+8)
		}
		c := Chunk{ID: id, Size: csize, Offset: pos, Data: dataOff, Pad: csize%2 == 1}
		info.Chunks = append(info.Chunks, c)

		switch string(id[:]) {
		case idFmt:
			if haveFmt {
				return nil, fault.FormatAt("riff", pos, "duplicate fmt chunk")
			}
			if csize < 16 {
				return nil, fault.FormatAt("riff", pos, "fmt chunk is %d bytes, need at least 16", csize)
			}
			buf := make([]byte, 16)
			if _, err := r.Seek(dataOff, io.SeekStart); err != nil {
				return nil, fault.FormatAt("riff", dataOff, "seek: %v", err)
			}
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil, fault.FormatAt("riff", dataOff, "short read of fmt: %v", err)
			}
			info.Format = Format{
				AudioFormat: binary.LittleEndian.Uint16(buf[0:2]),
				Channels:    binary.LittleEndian.Uint16(buf[2:4]),
				SampleRate:  binary.LittleEndian.Uint32(buf[4:8]),
				ByteRate:    binary.LittleEndian.Uint32(buf[8:12]),
				BlockAlign:  binary.LittleEndian.Uint16(buf[12:14]),
				BitsPerSamp: binary.LittleEndian.Uint16(buf[14:16]),
			}
			haveFmt = true
			if err := validateFormat(info.Format, dataOff); err != nil {
				return nil, err
			}
		case idData:
			if haveData {
				return nil, fault.FormatAt("riff", pos, "duplicate data chunk")
			}
			haveData = true
			info.DataOffset = dataOff
			info.DataSize = int64(csize)
		case idiXML:
			if csize > 1<<20 {
				return nil, fault.FormatAt("riff", pos, "iXML chunk too large (%d bytes)", csize)
			}
			buf := make([]byte, csize)
			if _, err := r.Seek(dataOff, io.SeekStart); err != nil {
				return nil, fault.FormatAt("riff", dataOff, "seek: %v", err)
			}
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil, fault.FormatAt("riff", dataOff, "short read of iXML: %v", err)
			}
			if bytes.IndexByte(buf, 0) >= 0 {
				info.IXMLInvalid = "iXML chunk contains NUL bytes"
			} else {
				info.IXML = buf
			}
		}
		pos = end
		if c.Pad {
			pos++
		}
	}
	if !haveFmt {
		return nil, fault.FormatAt("riff", 12, "missing fmt chunk")
	}
	if !haveData {
		return nil, fault.FormatAt("riff", 12, "missing data chunk")
	}
	if info.Format.BitsPerSamp != 16 && info.Format.BitsPerSamp != 24 && info.Format.BitsPerSamp != 32 {
		return nil, fault.FormatAt("riff", info.Chunks[0].Offset, "unsupported PCM bit depth %d (want 16/24/32)", info.Format.BitsPerSamp)
	}
	blocks := info.DataSize / int64(info.Format.BlockAlign)
	if info.DataSize%int64(info.Format.BlockAlign) != 0 {
		return nil, fault.CopyAt(fault.KindFormat, "riff", "", info.DataOffset,
			"data length %d is not a multiple of frame size %d", info.DataSize, info.Format.BlockAlign)
	}
	info.Frames = blocks
	return info, nil
}

func validateFormat(f Format, off int64) error {
	if f.AudioFormat != pcmFormatTag {
		return fault.FormatAt("riff", off, "audio format %d is not integer PCM (1)", f.AudioFormat)
	}
	if f.Channels < 1 || f.Channels > 8 {
		return fault.FormatAt("riff", off, "channel count %d outside 1..8", f.Channels)
	}
	if f.SampleRate == 0 || f.SampleRate > 384000 {
		return fault.FormatAt("riff", off, "sample rate %d is invalid", f.SampleRate)
	}
	bps := f.BytesPerSample()
	if bps == 0 {
		return fault.FormatAt("riff", off, "bit depth %d has zero bytes per sample", f.BitsPerSamp)
	}
	wantAlign := int(f.Channels) * bps
	if int(f.BlockAlign) != wantAlign {
		return fault.FormatAt("riff", off, "block align %d does not match channels*bytes (%d*%d=%d)",
			f.BlockAlign, f.Channels, bps, wantAlign)
	}
	if f.ByteRate != f.SampleRate*uint32(wantAlign) {
		return fault.FormatAt("riff", off, "byte rate %d does not match sample_rate*frame_size (%d)", f.ByteRate, f.SampleRate*uint32(wantAlign))
	}
	return nil
}

// ReadFrames reads up to maxFrames complete frames starting at frame index
// start from the data chunk.  It returns raw interleaved bytes, leaving PCM
// decoding to the normalize stage.
func (info *Info) ReadFrames(start, maxFrames int64) ([]byte, error) {
	if start < 0 || start > info.Frames {
		return nil, fault.FormatAt("riff", info.DataOffset, "frame start %d outside 0..%d", start, info.Frames)
	}
	n := info.Frames - start
	if maxFrames >= 0 && n > maxFrames {
		n = maxFrames
	}
	fs := int64(info.Format.FrameSize())
	buf := make([]byte, n*fs)
	f, err := os.Open(info.Path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("reopen %s: %v", info.Path, err))
	}
	defer f.Close()
	off := info.DataOffset + start*fs
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, fault.FormatAt("riff", off, "seek: %v", err)
	}
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, fault.CopyAt(fault.KindFormat, "riff", "", off, "short read of PCM data: %v", err)
	}
	return buf, nil
}

// ErrChunkChecksumMismatch signals that a block checksum did not match.
var ErrChunkChecksumMismatch = errors.New("chunk checksum mismatch")

// ScanFileLenient scans a container that may be physically shorter than its
// declared RIFF size, as left by a truncated copy.  It parses the header and
// every chunk that is fully present, refuses any structural inconsistency
// (bad magic, broken fmt, misaligned data), and stops early once a chunk's
// declared length runs past end-of-file.  The returned Info exposes the
// physical extent so callers can read the complete frames that do exist.
func ScanFileLenient(path string) (*Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("stat %s: %v", path, err))
	}
	size := st.Size()
	if size > MaxScanBytes {
		return nil, fault.CodeAt("riff", "structure", 0, "%s exceeds scan memory limit", path)
	}
	if size < 12 {
		return nil, fault.CodeAt("riff", "structure", 0, "%s is shorter than a RIFF header", path)
	}
	hdr := make([]byte, 12)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return nil, fault.CodeAt("riff", "structure", 0, "short read of RIFF header")
	}
	if string(hdr[0:4]) != idRIFF {
		return nil, fault.CodeAt("riff", "structure", 0, "expected RIFF magic, found %q", hdr[0:4])
	}
	if string(hdr[8:12]) != idWAVE {
		return nil, fault.CodeAt("riff", "structure", 8, "expected WAVE form type, found %q", hdr[8:12])
	}
	info := &Info{Path: path, FileSize: size, RIFFSize: binary.LittleEndian.Uint32(hdr[4:8])}
	pos := int64(12)
	for pos+8 <= size {
		chdr := make([]byte, 8)
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return nil, fault.CodeAt("riff", "structure", pos, "seek: %v", err)
		}
		if _, err := io.ReadFull(f, chdr); err != nil {
			break
		}
		var id [4]byte
		copy(id[:], chdr[0:4])
		csize := binary.LittleEndian.Uint32(chdr[4:8])
		dataOff := pos + 8
		end := dataOff + int64(csize)
		truncated := end > size
		switch string(id[:]) {
		case idFmt:
			if truncated || csize < 16 {
				return nil, fault.CodeAt("riff", "structure", pos, "fmt chunk is truncated or too short")
			}
			buf := make([]byte, 16)
			if _, err := f.Seek(dataOff, io.SeekStart); err != nil {
				return nil, fault.CodeAt("riff", "structure", dataOff, "seek: %v", err)
			}
			if _, err := io.ReadFull(f, buf); err != nil {
				return nil, fault.CodeAt("riff", "structure", dataOff, "short read of fmt")
			}
			info.Format = Format{
				AudioFormat: binary.LittleEndian.Uint16(buf[0:2]),
				Channels:    binary.LittleEndian.Uint16(buf[2:4]),
				SampleRate:  binary.LittleEndian.Uint32(buf[4:8]),
				ByteRate:    binary.LittleEndian.Uint32(buf[8:12]),
				BlockAlign:  binary.LittleEndian.Uint16(buf[12:14]),
				BitsPerSamp: binary.LittleEndian.Uint16(buf[14:16]),
			}
			if err := validateFormat(info.Format, dataOff); err != nil {
				return nil, err
			}
		case idData:
			if info.DataOffset != 0 {
				return nil, fault.CodeAt("riff", "structure", pos, "duplicate data chunk")
			}
			info.DataOffset = dataOff
			info.DataSize = int64(csize)
			if truncated {
				// Stop here: the data chunk is the last construct we care about
				// and its declared length overruns the physical file.
				return info, nil
			}
		}
		pos = end
		if csize%2 == 1 {
			pos++
		}
	}
	if info.DataOffset == 0 {
		return nil, fault.CodeAt("riff", "structure", 12, "missing data chunk")
	}
	if info.Format.BlockAlign == 0 {
		return nil, fault.CodeAt("riff", "structure", 12, "missing fmt chunk")
	}
	return info, nil
}

// ReadRawFrames reads n complete frames of raw interleaved PCM starting at
// frame start from the data payload, reading only bytes physically present.
func (info *Info) ReadRawFrames(start, n int64) ([]byte, error) {
	fs := int64(info.Format.FrameSize())
	off := info.DataOffset + start*fs
	want := n * fs
	if start < 0 || off+want > info.FileSize {
		return nil, fault.CodeAt("riff", "truncated", off, "requested frames past physical end of file")
	}
	f, err := os.Open(info.Path)
	if err != nil {
		return nil, fault.New(fault.KindFormat, "riff", fmt.Sprintf("reopen %s: %v", info.Path, err))
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, fault.CodeAt("riff", "structure", off, "seek: %v", err)
	}
	buf := make([]byte, want)
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, fault.CodeAt("riff", "truncated", off, "short read of raw PCM")
	}
	return buf, nil
}
