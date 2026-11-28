// Package probe demuxes MXF/MP4 assets through FFmpeg, collecting track
// records, raw metadata observations and packet records with byte
// offsets. Structural MP4 violations and demux failures are reported
// with the first error position through the shared error model.
package probe

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/asticode/go-astiav"

	"archive/internal/model"
)

// Result is the outcome of probing one asset.
type Result struct {
	Errors []model.ErrorRecord
}

// Handler receives track records once (before any packet) and then
// every packet in demux (decode) order, keeping per-asset memory
// bounded regardless of duration.
type Handler interface {
	Tracks([]model.TrackRecord)
	Packet(model.PacketRecord)
}

func init() {
	// Keep the terminal output machine-readable: FFmpeg diagnostics are
	// surfaced through the shared error model instead of stderr.
	astiav.SetLogLevel(astiav.LogLevelQuiet)
}

// Probe opens the asset at path, streams tracks and packets to h and
// returns any errors. A non-nil Go error is only returned for
// unrecoverable open failures.
func Probe(assetID, path string, h Handler) (*Result, error) {
	res := &Result{}
	// Structural pass for ISO-BMFF containers: first bad box position.
	if isBMFF(path) {
		if be := ValidateStructure(path); be != nil {
			ev := model.NewError(model.ErrBoxSize, assetID, true, be.Detail)
			ev.ByteOffset = be.Offset
			res.Errors = append(res.Errors, ev)
		}
	}
	fc := astiav.AllocFormatContext()
	defer fc.Free()
	if err := fc.OpenInput(path, nil, nil); err != nil {
		ev := model.NewError(model.ErrDemux, assetID, false, fmt.Sprintf("open: %v", err))
		res.Errors = append(res.Errors, ev)
		return res, nil
	}
	defer fc.CloseInput()
	if err := fc.FindStreamInfo(nil); err != nil {
		ev := model.NewError(model.ErrDemux, assetID, false, fmt.Sprintf("stream info: %v", err))
		res.Errors = append(res.Errors, ev)
		return res, nil
	}
	infos := containerTracks(path)
	tracks := make([]model.TrackRecord, 0, len(fc.Streams()))
	for i, s := range fc.Streams() {
		tracks = append(tracks, trackRecord(assetID, i, s, fc, infos))
	}
	h.Tracks(tracks)
	pkt := astiav.AllocPacket()
	defer pkt.Free()
	var idx int64
	for {
		err := fc.ReadFrame(pkt)
		if errors.Is(err, astiav.ErrEof) {
			break
		}
		if err != nil {
			ev := model.NewError(model.ErrDemux, assetID, true, fmt.Sprintf("read frame: %v", err))
			ev.PacketIndex = idx
			ev.ByteOffset = pkt.Pos()
			res.Errors = append(res.Errors, ev)
			break
		}
		h.Packet(model.PacketRecord{
			AssetID:     assetID,
			StreamIndex: pkt.StreamIndex(),
			PacketIndex: idx,
			PTS:         pkt.Pts(),
			DTS:         pkt.Dts(),
			Duration:    pkt.Duration(),
			Keyframe:    pkt.Flags().Has(astiav.PacketFlagKey),
			Offset:      pkt.Pos(),
			Size:        pkt.Size(),
		})
		idx++
		pkt.Unref()
	}
	return res, nil
}

func isBMFF(path string) bool {
	l := strings.ToLower(path)
	return strings.HasSuffix(l, ".mp4") || strings.HasSuffix(l, ".mov") || strings.HasSuffix(l, ".m4v")
}

// ValidateStructure walks the top-level boxes of an ISO-BMFF file and
// returns the first out-of-bounds box, or nil.
func ValidateStructure(path string) *BoxError {
	f, err := os.Open(path)
	if err != nil {
		return &BoxError{Detail: err.Error()}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return &BoxError{Detail: err.Error()}
	}
	size := st.Size()
	var off int64
	hdr := make([]byte, 16)
	for off < size {
		n, _ := f.ReadAt(hdr, off)
		if n < 8 {
			return &BoxError{Offset: off, Detail: "truncated box header"}
		}
		boxSize := int64(be32(hdr[0:4]))
		header := int64(8)
		if boxSize == 1 {
			if n < 16 {
				return &BoxError{Offset: off, Detail: "truncated 64-bit box header"}
			}
			boxSize = int64(be64(hdr[8:16]))
			header = 16
		} else if boxSize == 0 {
			boxSize = size - off
		}
		if boxSize < header || off+boxSize > size {
			return &BoxError{Offset: off, Detail: fmt.Sprintf("top-level box size %d exceeds file bounds at %d", boxSize, off)}
		}
		off += boxSize
	}
	return nil
}

// containerTracks loads the moov box of a BMFF file and extracts
// per-track container metadata. Returns nil for non-BMFF assets.
func containerTracks(path string) []TrackInfo {
	if !isBMFF(path) {
		return nil
	}
	moov, err := readBox(path, "moov")
	if err != nil {
		return nil
	}
	infos, err := Tracks(moov)
	if err != nil {
		return nil
	}
	return infos
}

// readBox concatenates the payloads of all top-level boxes of typ.
func readBox(path, typ string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, _ := f.Stat()
	size := st.Size()
	var out []byte
	var off int64
	hdr := make([]byte, 16)
	for off+8 <= size {
		if _, err := f.ReadAt(hdr, off); err != nil {
			return nil, err
		}
		boxSize := int64(be32(hdr[0:4]))
		header := int64(8)
		if boxSize == 1 {
			boxSize = int64(be64(hdr[8:16]))
			header = 16
		} else if boxSize == 0 {
			boxSize = size - off
		}
		if boxSize < header || off+boxSize > size {
			return nil, fmt.Errorf("box out of bounds at %d", off)
		}
		if string(hdr[4:8]) == typ {
			buf := make([]byte, boxSize)
			if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
				return nil, err
			}
			out = append(out, buf...)
		}
		off += boxSize
	}
	if out == nil {
		return nil, fmt.Errorf("no %s box", typ)
	}
	return out, nil
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}
func be64(b []byte) uint64 { return uint64(be32(b))<<32 | uint64(be32(b[4:])) }
