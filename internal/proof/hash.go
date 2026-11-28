// Package proof produces per-segment evidence for a relay run. Every
// representation layer's payload is hashed alongside its clock position, and
// the receiver's reconstructed segments are hashed the same way. Ops can then
// locate a bad block by segment number and compare a 64-bit SHA-256 prefix
// across runs.
package proof

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"relay/internal/fanout"
	"relay/internal/fault"
)

// Segment is one hashed slice of one layer.
type Segment struct {
	Layer      fanout.Kind
	Seq        uint64
	RelayStart int64
	Frames     int
	BitDepth   int
	Hash       uint64
}

// Hash64 hashes a layer payload together with its clock position. The
// position is folded in so two identical payloads at different times do not
// collide and a moved timestamp is visible as a hash mismatch.
func Hash64(layer fanout.Kind, start int64, bits int, payload []byte) uint64 {
	h := sha256.New()
	var hdr [24]byte
	binary.BigEndian.PutUint64(hdr[0:8], uint64(start))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(bits))
	copy(hdr[12:16], string(layer))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(len(payload)))
	h.Write(hdr[:])
	h.Write(payload)
	sum := h.Sum(nil)
	return binary.BigEndian.Uint64(sum[:8])
}

// FromPackets builds the sender-side evidence for one layer, in sequence
// order, skipping parity packets. Parity packets share the sequence number of
// the last data packet they protect, so the first data copy of each sequence
// is the one kept.
func FromPackets(pkts []fanout.Packet) []Segment {
	sorted := append([]fanout.Packet(nil), pkts...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Seq != sorted[j].Seq {
			return sorted[i].Seq < sorted[j].Seq
		}
		return !sorted[i].IsParity && sorted[j].IsParity
	})
	out := make([]Segment, 0, len(sorted))
	seen := map[uint64]bool{}
	for _, p := range sorted {
		if p.IsParity || seen[p.Seq] {
			continue
		}
		seen[p.Seq] = true
		out = append(out, Segment{
			Layer:      p.Layer,
			Seq:        p.Seq,
			RelayStart: p.RelayStart,
			Frames:     p.Frames,
			BitDepth:   p.BitDepth,
			Hash:       Hash64(p.Layer, p.RelayStart, p.BitDepth, p.Payload),
		})
	}
	return out
}

// Compare returns the number of segments whose hashes match position by
// position. Length mismatches count as mismatches for the longer side.
func Compare(a, b []Segment) (match, total int) {
	total = len(a)
	if len(b) > total {
		total = len(b)
	}
	for i := 0; i < total; i++ {
		if i < len(a) && i < len(b) && a[i].Hash == b[i].Hash && a[i].Layer == b[i].Layer &&
			a[i].RelayStart == b[i].RelayStart {
			match++
		}
	}
	return match, total
}

// MatchRate is the fraction of segments that matched, 1 for two empty sets
// and 0 when only one side is populated.
func MatchRate(a, b []Segment) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	match, total := Compare(a, b)
	return float64(match) / float64(total)
}

// FirstMismatch returns the index of the first disagreeing segment, or -1.
func FirstMismatch(a, b []Segment) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if i >= len(a) || i >= len(b) || a[i].Hash != b[i].Hash || a[i].RelayStart != b[i].RelayStart {
			return i
		}
	}
	return -1
}

// Manifest writes one line per segment: layer, sequence number, frame start,
// frame count, bit depth and the 16 hex digit SHA-256 prefix.
type Manifest struct {
	segments []Segment
	rows     int
}

// NewManifest collects segment evidence for writing.
func NewManifest(segments []Segment) *Manifest {
	return &Manifest{segments: append([]Segment(nil), segments...), rows: len(segments)}
}

// Write atomically writes the manifest to path. The parent directory must
// already exist and the path must not be a directory.
func (m *Manifest) Write(path string) error {
	if path == "" {
		return fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "proof.write", "empty manifest path")
	}
	clean := filepath.Clean(path)
	if st, err := os.Stat(clean); err == nil && st.IsDir() {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "proof.write", "manifest path is a directory").WithPath(clean)
	}
	dir := filepath.Dir(clean)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "proof.write", "manifest directory does not exist").WithPath(clean)
	}
	tmp, err := os.CreateTemp(dir, ".relay-manifest-*")
	if err != nil {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "proof.write", "cannot create temporary manifest").WithPath(clean).Wrap(err)
	}
	defer os.Remove(tmp.Name())
	if err := m.encode(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return fault.New(fault.ClassInvariant, fault.CodeManifest, "proof.write", "close temporary manifest").Wrap(err)
	}
	if err := os.Rename(tmp.Name(), clean); err != nil {
		return fault.New(fault.ClassUsage, fault.CodeUnsafePath, "proof.write", "cannot move manifest into place").WithPath(clean).Wrap(err)
	}
	return nil
}

// Rows returns the number of data lines encoded.
func (m *Manifest) Rows() int { return m.rows }

func (m *Manifest) encode(f *os.File) error {
	w := bufio.NewWriter(f)
	for _, s := range m.segments {
		line := fmt.Sprintf("%s\t%d\t%d\t%d\t%d\t%016x\n",
			s.Layer, s.Seq, s.RelayStart, s.Frames, s.BitDepth, s.Hash)
		if _, err := w.WriteString(line); err != nil {
			return fault.New(fault.ClassInvariant, fault.CodeManifest, "proof.encode", "write manifest row").Wrap(err)
		}
	}
	if err := w.Flush(); err != nil {
		return fault.New(fault.ClassInvariant, fault.CodeManifest, "proof.encode", "flush manifest").Wrap(err)
	}
	return nil
}
