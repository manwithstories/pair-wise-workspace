// Package fixture generates fully deterministic sample source material in
// the wire formats understood by internal/parse. No external media files
// are used; every byte derives from a numeric seed.
package fixture

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"

	"mediasync/internal/model"
	"mediasync/internal/parse"
	"mediasync/internal/timebase"
)

// Spec configures one generated fixture tree.
type Spec struct {
	Seed       int64
	Renditions int
	Segments   int
	Events     int
	// Case selects a fault scenario; empty means a healthy fixture.
	Case        string
	FaultOffset int
}

// TrackFile pairs a logical track kind with its generated file name.
type TrackFile struct {
	Kind string
	Name string
	Data []byte
}

// rng is a tiny deterministic LCG so output depends only on the seed.
type rng struct{ state uint64 }

func newRNG(seed int64) *rng { return &rng{state: uint64(seed)*2862933555777941757 + 3037000493} }

func (r *rng) next() uint64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state
}

func (r *rng) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

func encHeader(magic string, timescale uint32) []byte {
	b := []byte(magic)
	b = append(b, 1)
	var t [4]byte
	binary.BigEndian.PutUint32(t[:], timescale)
	return append(b, t[:]...)
}

func encUvar(v uint64) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], v)
	return append([]byte(nil), buf[:n]...)
}

func encU32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

// Build generates the five track files for one rendition. The total
// timeline is Segments seconds so each segment is roughly one second.
func Build(spec Spec, rendition int) ([]TrackFile, error) {
	if spec.Renditions <= 0 || spec.Segments <= 0 || spec.Events <= 0 {
		return nil, fmt.Errorf("fixture: renditions, segments and events must be positive")
	}
	r := newRNG(spec.Seed + int64(rendition)*1_000_003)
	totalTicks := int64(spec.Segments) * timebase.TicksPerSecond
	// Allocate the event budget exactly once so the five tracks together
	// contain precisely spec.Events events.
	counts := distribute(r, spec.Events)

	files := make([]TrackFile, 0, 5)
	files = append(files, TrackFile{
		Kind: model.KindSubtitle,
		Name: fmt.Sprintf("r%d/subtitle.bin", rendition),
		Data: buildSubtitle(r, counts[model.KindSubtitle], totalTicks, spec.Seed),
	})
	files = append(files, TrackFile{
		Kind: model.KindChapter,
		Name: fmt.Sprintf("r%d/chapter.bin", rendition),
		Data: buildChapter(r, counts[model.KindChapter], totalTicks),
	})
	files = append(files, TrackFile{
		Kind: model.KindID3,
		Name: fmt.Sprintf("r%d/id3.bin", rendition),
		Data: buildID3(r, counts[model.KindID3], totalTicks),
	})
	files = append(files, TrackFile{
		Kind: model.KindEMSG,
		Name: fmt.Sprintf("r%d/emsg.bin", rendition),
		Data: buildEMSG(r, counts[model.KindEMSG], totalTicks),
	})
	files = append(files, TrackFile{
		Kind: model.KindSEI,
		Name: fmt.Sprintf("r%d/sei.bin", rendition),
		Data: buildSEI(r, counts[model.KindSEI]),
	})

	if spec.Case != "" {
		if err := applyFault(spec, files); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// distribute spreads exactly eventCount events across the five kinds,
// guaranteeing every kind gets at least one and the counts sum to
// eventCount. Assignment is deterministic via the supplied RNG.
func distribute(r *rng, eventCount int) map[string]int {
	kinds := []string{model.KindSubtitle, model.KindChapter, model.KindID3,
		model.KindEMSG, model.KindSEI}
	out := map[string]int{}
	if eventCount < len(kinds) {
		eventCount = len(kinds)
	}
	// Reserve one event per kind, then assign the remainder one at a time.
	for _, k := range kinds {
		out[k] = 1
	}
	remaining := eventCount - len(kinds)
	for i := 0; i < remaining; i++ {
		out[kinds[r.intn(len(kinds))]]++
	}
	return out
}

func tickAt(r *rng, total int64) int64 { return int64(r.next() % uint64(total)) }

func buildSubtitle(r *rng, n int, total int64, seed int64) []byte {
	out := encHeader("MSUB", uint32(timebase.TicksPerSecond))
	for i := 0; i < n; i++ {
		dur := int64(1 + r.intn(9000)) // always strictly positive
		start := tickAt(r, total-dur-1)
		text := fmt.Sprintf("sub-%d-%d", seed, i)
		out = append(out, encUvar(uint64(start))...)
		out = append(out, encUvar(uint64(dur))...)
		out = append(out, encU32(uint32(len(text)))...)
		out = append(out, text...)
	}
	return out
}

func buildChapter(r *rng, n int, total int64) []byte {
	out := encHeader("MCHP", uint32(timebase.TicksPerSecond))
	for i := 0; i < n; i++ {
		start := tickAt(r, total)
		title := fmt.Sprintf("chapter-%d", i)
		out = append(out, encUvar(uint64(start))...)
		out = append(out, encU32(uint32(len(title)))...)
		out = append(out, title...)
	}
	return out
}

func buildID3(r *rng, n int, total int64) []byte {
	out := encHeader("MID3", uint32(timebase.TicksPerSecond))
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("T%03d", i%1000)
		pts := tickAt(r, total)
		payload := []byte{byte(i), byte(i >> 8), 0xab}
		out = append(out, byte(len(id)))
		out = append(out, id...)
		out = append(out, encUvar(uint64(pts))...)
		out = append(out, encU32(uint32(len(payload)))...)
		out = append(out, payload...)
	}
	return out
}

func buildEMSG(r *rng, n int, total int64) []byte {
	var out []byte
	for i := 0; i < n; i++ {
		dur := uint32(1 + r.intn(9000))
		// Reserve room for the duration so pts+dur stays on the timeline.
		pts := tickAt(r, total-int64(dur)-1)
		id := uint32(i)
		payload := []byte(fmt.Sprintf("cue-%d", i))
		out = append(out, emsgBox(90000, uint32(pts), dur, id, payload)...)
	}
	return out
}

// safeU32 builds a uint32 whose four bytes all lie in [0x10,0x4f], so the
// value can never contain 0x00 or 0x03 and needs no escape handling.
func safeU32(r *rng) uint32 {
	var v uint32
	for i := 0; i < 4; i++ {
		v = v<<8 | uint32(0x10+r.intn(0x40))
	}
	return v
}

func buildSEI(r *rng, n int) []byte {
	var out []byte
	for i := 0; i < n; i++ {
		// All fixed-field bytes live in [0x10,0x4f], so no 0x00/0x03 byte
		// ever appears and the NAL stays legal without emulation bytes.
		timescale := safeU32(r)
		pts := safeU32(r)
		dur := safeU32(r)
		payload := []byte{byte(0x10 + i%0x40), 0x11, 0x12}
		out = append(out, seiNAL(byte(4+i%8), timescale, pts, dur, payload)...)
	}
	return out
}

// applyFault mutates the selected track according to the named fault case.
func applyFault(spec Spec, files []TrackFile) error {
	for i := range files {
		f := &files[i]
		switch spec.Case {
		case "emsg-truncated":
			if f.Kind != model.KindEMSG {
				continue
			}
			return truncate(f, spec.FaultOffset)
		case "id3-truncated":
			if f.Kind != model.KindID3 {
				continue
			}
			return truncate(f, spec.FaultOffset)
		case "sei-bad-escape":
			if f.Kind != model.KindSEI {
				continue
			}
			return plantBadEscape(f, spec.FaultOffset)
		case "subtitle-zero-duration":
			if f.Kind != model.KindSubtitle {
				continue
			}
			return zeroFirstDuration(f)
		case "zero-timescale":
			// Applied once to the first track only; other tracks stay valid.
			if i != 0 {
				continue
			}
			return zeroTimescale(f)
		}
	}
	return fmt.Errorf("fixture: unknown fault case %q", spec.Case)
}

func truncate(f *TrackFile, offset int) error {
	if offset < 0 || offset > len(f.Data) {
		return fmt.Errorf("fixture: fault-offset %d out of range [0,%d]", offset, len(f.Data))
	}
	f.Data = append([]byte(nil), f.Data[:offset]...)
	return nil
}

func plantBadEscape(f *TrackFile, offset int) error {
	if offset <= 0 || offset >= len(f.Data) {
		return fmt.Errorf("fixture: fault-offset %d out of range", offset)
	}
	// Force a bare 0x03: pick the target byte and ensure its predecessors
	// are not 00 00.
	f.Data[offset] = 0x03
	if offset >= 2 && f.Data[offset-1] == 0 && f.Data[offset-2] == 0 {
		f.Data[offset-1] = 0x11
	}
	return nil
}

func zeroFirstDuration(f *TrackFile) error {
	// Layout: 9-byte header, then start:uvarint, duration:uvarint, ...
	pos := 9
	start := pos
	for pos < len(f.Data) && f.Data[pos]&0x80 != 0 {
		pos++
	}
	if pos >= len(f.Data) {
		return fmt.Errorf("fixture: cannot locate start varint")
	}
	pos++ // start varint terminator
	durStart := pos
	durEnd := pos
	for durEnd < len(f.Data) && f.Data[durEnd]&0x80 != 0 {
		durEnd++
	}
	if durEnd >= len(f.Data) {
		return fmt.Errorf("fixture: cannot locate duration varint")
	}
	durEnd++ // duration terminator
	// Replace the whole duration varint (which may span several bytes) with
	// the single-byte encoding of 0, keeping all later offsets consistent.
	head := append([]byte(nil), f.Data[:durStart]...)
	head = append(head, 0)
	tail := append([]byte(nil), f.Data[durEnd:]...)
	f.Data = append(head, tail...)
	_ = start
	return nil
}

func zeroTimescale(f *TrackFile) error {
	if len(f.Data) < 9 {
		return fmt.Errorf("fixture: header too short")
	}
	for i := 5; i < 9; i++ {
		f.Data[i] = 0
	}
	return nil
}

// ManifestName is the conventional source manifest file name.
func ManifestName() string { return "source.json" }

// SafeName guards generated file names against path escape.
func SafeName(name string) error {
	if filepath.IsAbs(name) || strings.Contains(name, "..") {
		return fmt.Errorf("fixture: unsafe path %q", name)
	}
	return nil
}

// Re-export the internal wire builders so the fixture stays in one package
// without importing test-only helpers.
func emsgBox(timescale, pts, duration, id uint32, payload []byte) []byte {
	return parse.EMSGBoxForFixture(timescale, pts, duration, id, payload)
}

func seiNAL(payloadType byte, timescale, pts, duration uint32, payload []byte) []byte {
	return parse.SEINALForFixture(payloadType, timescale, pts, duration, payload)
}
