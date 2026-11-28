package source

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"

	"relay/internal/clock"
)

// pngSig is the 8-byte PNG magic every payload must start with.
var pngSig = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

const (
	ihdrLen = 13
	iendLen = 0
)

// FrameEvent is the validated frame handed to the timeline subsystem.
// Data holds the raw PNG bytes; Pixels is lazily decoded by the renderer.
type FrameEvent struct {
	Rec  FrameRecord
	Data []byte
}

// VerifyFile reads one PNG payload and enforces, in order:
//  1. digest equality against the manifest (whole-frame error),
//  2. chunk-level structure (truncation located at EOF offset),
//  3. per-chunk CRC (located at the CRC field),
//  4. IHDR dimensions matching the manifest.
//
// A nil bad case means the frame is usable; callers may still have a
// non-nil FrameEvent alongside a bad case so quarantine lists stay complete.
func VerifyFile(rec FrameRecord, absPath string) (*FrameEvent, *clock.BadCase) {
	ref := rec.Ref()
	data, err := os.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, bad(clock.NewError(ref, clock.PhaseDecode, -1, clock.KindMissing,
				"frame file missing: %s", absPath), "", false)
		}
		return nil, bad(clock.NewError(ref, clock.PhaseDecode, -1, clock.KindMissing,
			"read failed: %v", err), "", false)
	}

	// 1. Whole-frame digest check.
	gotSum := sha256.Sum256(data)
	gotHex := hex.EncodeToString(gotSum[:])
	if gotHex != rec.SHA256 {
		return &FrameEvent{Rec: rec, Data: data}, bad(
			clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindDigest,
				"manifest digest %s != file digest %s", rec.SHA256, gotHex), gotHex, true)
	}

	// 2-4. Structural checks located at chunk/field granularity. Every
	// fault here carries the node/track/seq triple plus a byte offset, so
	// all of them are frame-located; the offset distinguishes EOF vs field.
	if cerr := verifyPNGBytes(rec, data); cerr != nil {
		return &FrameEvent{Rec: rec, Data: data}, bad(cerr, gotHex, true)
	}
	return &FrameEvent{Rec: rec, Data: data}, nil
}

func bad(ce *clock.Error, digest string, frameLoc bool) *clock.BadCase {
	return clock.NewBadCase(ce, digest, frameLoc)
}

// verifyPNGBytes walks the chunk stream without decoding pixel data.
func verifyPNGBytes(rec FrameRecord, data []byte) *clock.Error {
	ref := rec.Ref()
	if len(data) < len(pngSig) || !bytes.Equal(data[:len(pngSig)], pngSig) {
		return clock.NewError(ref, clock.PhaseDecode, 0, clock.KindTruncation,
			"missing or damaged PNG signature")
	}
	pos := len(pngSig)
	sawIHDR, sawIEND := false, false
	for pos < len(data) {
		chunkStart := int64(pos)
		// Length field: 4 bytes; running past EOF is truncation at EOF.
		if pos+4 > len(data) {
			return clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindTruncation,
				"chunk length truncated at EOF (chunk starts %d)", chunkStart)
		}
		length := binary.BigEndian.Uint32(data[pos : pos+4])
		pos += 4
		if pos+4 > len(data) {
			return clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindTruncation,
				"chunk type truncated at EOF (chunk starts %d)", chunkStart)
		}
		chunkType := string(data[pos : pos+4])
		pos += 4
		// Body + 4-byte CRC must be fully present.
		if uint64(pos)+uint64(length)+4 > uint64(len(data)) {
			return clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindTruncation,
				"chunk %s body/crc truncated at EOF (declared %d bytes)", chunkType, length)
		}
		body := data[pos : pos+int(length)]
		crcFieldAt := int64(pos + int(length))
		wantCRC := binary.BigEndian.Uint32(data[crcFieldAt : crcFieldAt+4])
		gotCRC := crc32.ChecksumIEEE(append(append([]byte{}, data[chunkStart+4:chunkStart+8]...), body...))
		if wantCRC != gotCRC {
			return clock.NewError(ref, clock.PhaseDecode, crcFieldAt, clock.KindCRC,
				"chunk %s CRC field at offset %d: stored %08x != computed %08x",
				chunkType, crcFieldAt, wantCRC, gotCRC)
		}
		pos += int(length) + 4

		switch chunkType {
		case "IHDR":
			if length != ihdrLen {
				return clock.NewError(ref, clock.PhaseDecode, chunkStart, clock.KindCRC,
					"IHDR must be 13 bytes, got %d", length)
			}
			w := binary.BigEndian.Uint32(body[0:4])
			h := binary.BigEndian.Uint32(body[4:8])
			if int(w) != rec.Width || int(h) != rec.Height {
				return clock.NewError(ref, clock.PhaseDecode, chunkStart, clock.KindSize,
					"IHDR %dx%d != manifest %dx%d", w, h, rec.Width, rec.Height)
			}
			sawIHDR = true
		case "IEND":
			if length != iendLen {
				return clock.NewError(ref, clock.PhaseDecode, chunkStart, clock.KindCRC,
					"IEND must be empty, got %d bytes", length)
			}
			sawIEND = true
		}
	}
	if !sawIHDR {
		return clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindTruncation,
			"stream ended without IHDR")
	}
	if !sawIEND {
		return clock.NewError(ref, clock.PhaseDecode, int64(len(data)), clock.KindTruncation,
			"stream ended without IEND")
	}
	return nil
}

// VerifyStream is the io.Reader variant used by tests and generated
// fixtures; it hashes the stream and then runs the same structural checks.
func VerifyStream(rec FrameRecord, r io.Reader) (*FrameEvent, *clock.BadCase) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, bad(clock.NewError(rec.Ref(), clock.PhaseDecode, -1, clock.KindMissing,
			"stream read failed: %v", err), "", false)
	}
	gotSum := sha256.Sum256(data)
	gotHex := hex.EncodeToString(gotSum[:])
	if gotHex != rec.SHA256 {
		return &FrameEvent{Rec: rec, Data: data}, bad(
			clock.NewError(rec.Ref(), clock.PhaseDecode, int64(len(data)), clock.KindDigest,
				"manifest digest %s != stream digest %s", rec.SHA256, gotHex), gotHex, true)
	}
	if cerr := verifyPNGBytes(rec, data); cerr != nil {
		return &FrameEvent{Rec: rec, Data: data}, bad(cerr, gotHex, cerr.Kind == clock.KindDigest)
	}
	return &FrameEvent{Rec: rec, Data: data}, nil
}
