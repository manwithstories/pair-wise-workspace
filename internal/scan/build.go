package scan

import (
	"fmt"
	"io"
	"sort"

	"mediascan/internal/fault"
)

// BuildOptions tunes a full scan.
type BuildOptions struct {
	// InputName labels the input in faults; it never affects the digest.
	InputName string
	// MaxBoxSize overrides Scanner.MaxBoxSize when non-zero.
	MaxBoxSize uint64
}

// Result is the complete output of one scan pass.
type Result struct {
	Index     Index
	Tracks    []Track
	Keyframes []KeyframeReport
	Faults    *fault.List
	Scan      *ScanResult
}

// Build hashes the input, scans its boxes, resolves tracks and keyframes,
// and returns an index bound to the digest. The reader must be seekable;
// hashing rewinds to the start and leaves the position where scanning
// ended. The same input always yields the same index bytes.
func Build(r io.ReadSeeker, size int64, opts BuildOptions) (*Result, error) {
	if size < 0 {
		return nil, fmt.Errorf("scan: negative input size %d", size)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	digest, n, err := DigestInput(r)
	if err != nil {
		return nil, err
	}
	if n != size {
		return nil, fmt.Errorf("scan: hashed %d bytes, expected %d", n, size)
	}

	sc := NewScanner()
	if opts.MaxBoxSize != 0 {
		sc.MaxBoxSize = opts.MaxBoxSize
	}
	sr := sc.Scan(r, uint64(size))

	faults := &fault.List{}
	faults.Extend(sr.Faults.Items())

	tracks, tf := parseTracks(r, sr.Boxes)
	faults.Extend(tf)

	var kfs []KeyframeReport
	for _, tr := range tracks {
		rep, kf := analyzeKeyframes(tr)
		kfs = append(kfs, rep)
		faults.Extend(kf)
	}

	faults.Sort()

	ix := Index{
		Version:    IndexVersion,
		Input:      digest.String(),
		InputBytes: n,
		Tracks:     tracks,
		Keyframes:  kfs,
		Complete:   !sr.Truncated && !faults.HasErrors(),
	}
	for _, f := range faults.Items() {
		ix.Faults = append(ix.Faults, serialize(f))
	}
	if rs := faults.CorruptRanges(); len(rs) > 0 {
		ix.Damaged = make([]Range, len(rs))
		for i, r := range rs {
			ix.Damaged[i] = Range{Start: r.Start, End: r.End}
		}
	}

	return &Result{Index: ix, Tracks: tracks, Keyframes: kfs, Faults: faults, Scan: sr}, nil
}

func serialize(f fault.Fault) SerializedFault {
	return SerializedFault{
		Kind:      string(f.Kind),
		TrackID:   f.TrackID,
		Handler:   f.Handler,
		ByteStart: f.Bytes.Start,
		ByteEnd:   f.Bytes.End,
		Micros:    f.Time.Micros,
		TimeValid: f.Time.Valid,
		Severity:  f.Severity.String(),
		Message:   f.Message,
	}
}

// SortedTrackIDs returns the track ids in ascending order for reporting.
func SortedTrackIDs(tracks []Track) []uint32 {
	ids := make([]uint32, 0, len(tracks))
	for _, t := range tracks {
		ids = append(ids, t.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
