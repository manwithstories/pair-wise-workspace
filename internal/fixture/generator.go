// Package fixture generates self-contained HLS (and DASH) sample trees used by
// the demo commands and the end-to-end tests. No external files are referenced;
// every TS byte is synthesized in-process.
package fixture

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"pairflow/internal/clock"
)

// Case names accepted by the generate command.
const (
	CaseClean     = "clean"
	CaseWrapDrift = "wrap-drift"
	CaseVFR       = "vfr"
	CaseTruncated = "truncated"
	CaseMissing   = "missing"
)

// AllCases lists every generator in demo order.
var AllCases = []string{CaseClean, CaseWrapDrift, CaseVFR, CaseTruncated, CaseMissing}

// SegmentFrames is the number of frames per generated segment.
const SegmentFrames = 12

// SegmentDurationSeconds is the declared EXTINF duration.
const SegmentDurationSeconds = 4.0

// SegmentCount is the number of segments per generated case.
const SegmentCount = 4

// KeyEvery marks an IDR every N frames (a conservative GOP for clear p95 stats).
const KeyEvery = 3

// Spec describes one generated fixture tree.
type Spec struct {
	// Name is the case directory name.
	Name string
	// Wrap makes the PTS counter cross the 33-bit boundary mid-stream.
	Wrap bool
	// DriftPPM adds a linear encoder drift to every frame delta.
	DriftPPM int64
	// VariableFrameRate uses uneven frame deltas instead of a constant fps.
	VariableFrameRate bool
	// TruncateSegment is the segment index whose tail is cut, -1 to disable.
	TruncateSegment int
	// MissingSegment is the segment index omitted from disk, -1 to disable.
	MissingSegment int
}

// SpecFor maps a case name to its Spec.
func SpecFor(name string) (Spec, error) {
	switch name {
	case CaseClean:
		return Spec{Name: name, TruncateSegment: -1, MissingSegment: -1}, nil
	case CaseWrapDrift:
		return Spec{Name: name, Wrap: true, DriftPPM: 800,
			TruncateSegment: -1, MissingSegment: -1}, nil
	case CaseVFR:
		return Spec{Name: name, VariableFrameRate: true,
			TruncateSegment: -1, MissingSegment: -1}, nil
	case CaseTruncated:
		return Spec{Name: name, TruncateSegment: 2, MissingSegment: -1}, nil
	case CaseMissing:
		return Spec{Name: name, TruncateSegment: -1, MissingSegment: 1}, nil
	default:
		return Spec{}, fmt.Errorf("unknown fixture case %q", name)
	}
}

// Generate writes the fixture tree for spec under root/<name> and returns the
// path of its HLS media playlist.
func Generate(root string, spec Spec) (string, error) {
	dir := filepath.Join(root, spec.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var playlist bytes.Buffer
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n")
	playlist.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")

	basePTS := int64(0)
	if spec.Wrap {
		// Start close enough to the 33-bit ceiling that segment 2 wraps.
		basePTS = clock.WrapModulus - int64(SegmentFrames)*nominalStep()*2
	}
	for seg := 0; seg < SegmentCount; seg++ {
		name := fmt.Sprintf("seg-%d.ts", seg)
		frames := buildSegment(spec, seg, basePTS)
		basePTS = frames.nextPTS
		if seg == spec.TruncateSegment {
			frames.data = frames.data[:len(frames.data)-40] // cut mid-packet
		}
		path := filepath.Join(dir, name)
		if seg != spec.MissingSegment {
			if err := os.WriteFile(path, frames.data, 0o644); err != nil {
				return "", err
			}
		}
		playlist.WriteString(fmt.Sprintf("#EXTINF:%.1f,\n%s\n", SegmentDurationSeconds, name))
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	playlistPath := filepath.Join(dir, "index.m3u8")
	if err := os.WriteFile(playlistPath, playlist.Bytes(), 0o644); err != nil {
		return "", err
	}
	return playlistPath, nil
}

// nominalStep is the 90 kHz delta of a constant ~29.97 fps frame.
func nominalStep() int64 { return 3003 }

type builtSegment struct {
	data    []byte
	nextPTS int64
}

// buildSegment synthesizes one TS segment, returning its bytes and the PTS of
// the first frame of the following segment.
func buildSegment(spec Spec, segIndex int, startPTS int64) builtSegment {
	var buf bytes.Buffer
	var cc byte
	pts := startPTS
	for f := 0; f < SegmentFrames; f++ {
		step := frameStep(spec, f)
		if f > 0 {
			pts += step
		}
		keyframe := f%KeyEvery == 0
		pkt := makePacket(cc, pts, keyframe)
		cc++
		buf.Write(pkt)
	}
	return builtSegment{data: buf.Bytes(), nextPTS: pts + frameStep(spec, 0)}
}

// frameStep returns the per-frame 90 kHz delta, applying VFR jitter and drift.
func frameStep(spec Spec, frame int) int64 {
	step := nominalStep()
	if spec.VariableFrameRate {
		// Alternate short/long holds while preserving average cadence.
		if frame%2 == 0 {
			step = 2500
		} else {
			step = 3506
		}
	}
	if spec.DriftPPM != 0 {
		step += step * spec.DriftPPM / 1_000_000
	}
	return step
}
