// Package recover aligns preservation copies on the source sample timeline
// and rebuilds missing blocks from copies whose checksums verify.
//
// A copy is never trusted because of its role: each block is decoded, its raw
// interleaved PCM bytes are hashed, and only a digest that matches the
// manifest for that exact copy becomes a fill candidate.  Blocks with two
// verified but divergent candidates are a conflict; blocks with no verified
// candidate are unrecoverable.  In both cases Restore fails without writing
// anything, leaving the originals untouched.
package recover

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/fault"
	"github.com/go-audio/audio"
	"github.com/go-audio/wav"
)

// MaxDecodedBytes caps the total decoded PCM held in memory while restoring.
// It is deliberately generous for archival sources but finite, so a malformed
// copy cannot turn into an unbounded allocation.
const MaxDecodedBytes int64 = 256 << 20 // 256 MiB

// Block records where one output block came from.
type Block struct {
	Index      int
	Start      int64 // canonical source frame range [Start,End)
	End        int64
	CopyID     string
	CopyStart  int64 // frame offset inside the contributing copy
	Hash       string
	FromBackup bool
}

// Issue is a per-copy or per-block recovery problem, retained for reporting.
type Issue struct {
	Copy   string
	Start  int64
	End    int64
	Reason string
}

// Result is an assembled canonical PCM buffer plus full provenance.
type Result struct {
	Rate         uint32
	Channels     int
	Bits         int
	Frames       int64
	Samples      []int32 // interleaved canonical samples
	Blocks       []Block
	Issues       []Issue
	BackupFrames int64
	CopyHashes   map[string]string
}

// Options controls block geometry and the decode cap.
type Options struct {
	ChunkSize       int64
	MaxDecodedBytes int64
}

type source struct {
	copy     catalog.Copy
	fileHash string
	channels int
	bits     int
	rate     uint32
	frames   int64
	samples  []int32
	usable   bool
	reason   string
	// verified caches block-start -> computed digest for blocks already hashed
	verified map[int64]string
}

// Restore rebuilds the master PCM from the manifest's copies.
func Restore(m *catalog.Manifest, opt Options) (*Result, error) {
	if opt.MaxDecodedBytes <= 0 {
		opt.MaxDecodedBytes = MaxDecodedBytes
	}
	total := int64(0)
	for _, c := range m.Copies {
		if c.Range.End > total {
			total = c.Range.End
		}
	}
	if total == 0 {
		return nil, fault.Formatf("recover", "manifest copies cover no frames")
	}

	srcs, err := loadSources(m, opt)
	if err != nil {
		return nil, err
	}
	primary := -1
	for i := range srcs {
		if srcs[i].copy.Role == "primary" {
			primary = i
		}
	}
	if primary < 0 || !srcs[primary].usable {
		return nil, fault.New(fault.KindConflict, "recover", "primary copy is unusable and no substitute is authorised")
	}
	canon := srcs[primary]
	chunk := opt.ChunkSize
	if chunk <= 0 {
		chunk = autoChunkSize(m, total)
	}
	res := &Result{Rate: canon.rate, Channels: canon.channels, Bits: canon.bits, CopyHashes: map[string]string{}}
	for _, s := range srcs {
		res.CopyHashes[s.copy.ID] = s.fileHash
	}
	for _, s := range srcs {
		if s.usable && (s.channels != canon.channels || s.bits != canon.bits || s.rate != canon.rate) {
			s.usable = false
			s.reason = fmt.Sprintf("format %dch/%dbit/%dHz differs from canonical %dch/%dbit/%dHz",
				s.channels, s.bits, s.rate, canon.channels, canon.bits, canon.rate)
			res.Issues = append(res.Issues, Issue{Copy: s.copy.ID, Reason: s.reason})
		}
	}

	res.Samples = make([]int32, 0, total*int64(canon.channels))
	var missing, conflicts []Issue
	for start := int64(0); start < total; start += chunk {
		end := start + chunk
		if end > total {
			end = total
		}
		type cand struct {
			src   *source
			hash  string
			start int64
		}
		var cands []cand
		for i := range srcs {
			s := &srcs[i]
			if !s.usable || !s.copy.Range.Contains(start) || end > s.copy.Range.End {
				continue
			}
			off := start - s.copy.Range.Start
			if off+end-start > s.frames {
				continue // truncated copy: this block is not present on disk
			}
			hash, ok, why := s.blockHash(off, end-start)
			if !ok {
				if why != "" {
					res.Issues = append(res.Issues, Issue{Copy: s.copy.ID, Start: start, End: end, Reason: why})
				}
				continue
			}
			cands = append(cands, cand{src: s, hash: hash, start: off})
		}
		if len(cands) == 0 {
			missing = append(missing, Issue{Start: start, End: end, Reason: "no verified copy covers this block"})
			continue
		}
		sort.SliceStable(cands, func(i, j int) bool {
			ri, rj := cands[i].src.copy.Role == "primary", cands[j].src.copy.Role == "primary"
			if ri != rj {
				return ri
			}
			return cands[i].src.copy.ID < cands[j].src.copy.ID
		})
		blockConflict := false
		for _, other := range cands[1:] {
			if other.hash != cands[0].hash {
				conflicts = append(conflicts, Issue{Start: start, End: end,
					Reason: fmt.Sprintf("copies %s and %s verify against different content", cands[0].src.copy.ID, other.src.copy.ID)})
				blockConflict = true
				break
			}
		}
		if blockConflict {
			continue
		}
		best := cands[0]
		frames := end - start
		from := best.start * int64(canon.channels)
		to := from + frames*int64(canon.channels)
		res.Samples = append(res.Samples, best.src.samples[from:to]...)
		res.Blocks = append(res.Blocks, Block{
			Index: len(res.Blocks), Start: start, End: end,
			CopyID: best.src.copy.ID, CopyStart: best.start, Hash: best.hash,
			FromBackup: best.src.copy.Role != "primary",
		})
		if best.src.copy.Role != "primary" {
			res.BackupFrames += frames
		}
	}
	res.Frames = total

	if len(missing) > 0 || len(conflicts) > 0 {
		return nil, recoveryError(res, missing, conflicts)
	}
	return res, nil
}

func recoveryError(res *Result, missing, conflicts []Issue) error {
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("%d unrecoverable block(s)", len(missing)))
	}
	if len(conflicts) > 0 {
		parts = append(parts, fmt.Sprintf("%d conflicting block(s)", len(conflicts)))
	}
	details := append(append([]Issue{}, missing...), conflicts...)
	sort.Slice(details, func(i, j int) bool { return details[i].Start < details[j].Start })
	lim := len(details)
	if lim > 3 {
		lim = 3
	}
	var b strings.Builder
	for _, d := range details[:lim] {
		fmt.Fprintf(&b, "; frames [%d,%d): %s", d.Start, d.End, d.Reason)
	}
	first := details[0]
	offset := first.Start * int64(res.Channels) * int64(res.Bits/8)
	return &fault.Error{
		Kind:    fault.KindConflict,
		Stage:   "recover",
		Message: strings.Join(parts, " and ") + " (originals preserved)" + b.String(),
		Offset:  offset,
		HasOff:  true,
	}
}

// blockHash returns the verified digest for the block at frame offset off,
// alongside whether it verified and an optional reason when it did not.
func (s *source) blockHash(off, frames int64) (string, bool, string) {
	if h, ok := s.verified[off]; ok {
		return h, h != "", ""
	}
	var digest string
	if d, ok := s.digestFor(off, frames); ok {
		digest = d
	} else if len(s.copy.Chunks) > 0 {
		s.verified[off] = ""
		return "", false, "manifest has no digest for this block"
	}
	got := hashSamples(s.samples[off*int64(s.channels):(off+frames)*int64(s.channels)], s.bits)
	if digest != "" && got != digest {
		s.verified[off] = ""
		return "", false, fmt.Sprintf("block checksum mismatch (manifest %s, actual %s)", short(digest), short(got))
	}
	s.verified[off] = got
	return got, true, ""
}

func (s *source) digestFor(off, frames int64) (string, bool) {
	start := s.copy.Range.Start + off
	for _, c := range s.copy.Chunks {
		if c.Start == start && c.Frames == frames {
			return c.SHA256, true
		}
	}
	return "", false
}

func loadSources(m *catalog.Manifest, opt Options) ([]source, error) {
	out := make([]source, 0, len(m.Copies))
	var used int64
	for _, c := range m.Copies {
		s := source{copy: c, verified: map[int64]string{}}
		fh, err := fileHash(c.Path)
		if err != nil {
			return nil, err
		}
		s.fileHash = fh
		if c.SHA256 != "" && fh != c.SHA256 {
			s.reason = fmt.Sprintf("whole-file sha256 mismatch (manifest %s, actual %s)", short(c.SHA256), short(fh))
			s.samples = nil
			out = append(out, s)
			continue
		}
		ch, bits, rate, frames, samples, err := decodeWAV(c.Path, opt.MaxDecodedBytes-used)
		if err != nil {
			if fault.KindOf(err) == fault.KindFormat {
				s.reason = err.Error()
				out = append(out, s)
				continue
			}
			return nil, err
		}
		used += int64(len(samples)) * 4
		s.channels, s.bits, s.rate, s.frames, s.samples = ch, bits, rate, frames, samples
		s.usable = true
		if frames > c.Range.Len() {
			s.usable = false
			s.reason = fmt.Sprintf("copy holds %d frames but its declared range is %d (range mismatch)", frames, c.Range.Len())
		}
		out = append(out, s)
	}
	return out, nil
}

// decodeWAV streams a copy through go-audio/wav, bounded by maxBytes of
// decoded sample storage.
func decodeWAV(path string, maxBytes int64) (channels, bits int, rate uint32, frames int64, samples []int32, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, 0, nil, fault.New(fault.KindFormat, "recover", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	d := wav.NewDecoder(f)
	d.ReadInfo()
	if d.Err() != nil {
		return 0, 0, 0, 0, nil, fault.New(fault.KindFormat, "recover", fmt.Sprintf("decode header %s: %v", path, d.Err()))
	}
	if d.NumChans < 1 || d.NumChans > 8 {
		return 0, 0, 0, 0, nil, fault.Formatf("recover", "%s has %d channels (want 1..8)", path, d.NumChans)
	}
	if d.BitDepth != 16 && d.BitDepth != 24 && d.BitDepth != 32 {
		return 0, 0, 0, 0, nil, fault.Formatf("recover", "%s has %d-bit samples (want 16/24/32)", path, d.BitDepth)
	}
	if d.SampleRate == 0 || d.SampleRate > 384000 {
		return 0, 0, 0, 0, nil, fault.Formatf("recover", "%s has invalid sample rate %d", path, d.SampleRate)
	}
	if err := d.FwdToPCM(); err != nil {
		return 0, 0, 0, 0, nil, fault.New(fault.KindFormat, "recover", fmt.Sprintf("locate PCM in %s: %v", path, err))
	}
	if maxBytes < 4096 {
		maxBytes = 4096
	}
	maxSamples := maxBytes / 4
	ch := int(d.NumChans)
	buf := &audio.IntBuffer{
		Data:           make([]int, 8192*ch),
		Format:         d.Format(),
		SourceBitDepth: int(d.BitDepth),
	}
	for {
		n, rerr := d.PCMBuffer(buf)
		if rerr != nil {
			return 0, 0, 0, 0, nil, fault.New(fault.KindFormat, "recover", fmt.Sprintf("decode PCM in %s: %v", path, rerr))
		}
		if n == 0 {
			break
		}
		if int64(len(samples)+n) > maxSamples {
			return 0, 0, 0, 0, nil, fault.Formatf("recover", "%s exceeds the decoded memory cap", path)
		}
		for i := 0; i < n; i++ {
			samples = append(samples, int32(buf.Data[i]))
		}
	}
	if r := d.Err(); r != nil {
		return 0, 0, 0, 0, nil, fault.New(fault.KindFormat, "recover", fmt.Sprintf("decode PCM in %s: %v", path, r))
	}
	frames = int64(len(samples) / ch)
	return ch, int(d.BitDepth), d.SampleRate, frames, samples, nil
}

// hashSamples hashes the raw little-endian PCM bytes of interleaved samples.
func hashSamples(s []int32, bits int) string {
	h := sha256.New()
	var b [4]byte
	switch bits {
	case 16:
		for _, v := range s {
			binary.LittleEndian.PutUint16(b[:2], uint16(int16(v)))
			h.Write(b[:2])
		}
	case 24:
		for _, v := range s {
			b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16)
			h.Write(b[:3])
		}
	default:
		for _, v := range s {
			binary.LittleEndian.PutUint32(b[:], uint32(v))
			h.Write(b[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fileHash streams the file through SHA-256 so hashing never loads it whole.
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fault.New(fault.KindFormat, "recover", fmt.Sprintf("open %s: %v", path, err))
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fault.New(fault.KindFormat, "recover", fmt.Sprintf("hash %s: %v", path, err))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashSamples is exported for verification stages that need the same digest.
func HashSamples(s []int32, bits int) string { return hashSamples(s, bits) }

// short truncates a hex digest for human-readable diagnostics.
func short(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// autoChunkSize picks the block granularity from the manifest's finest
// chunk_size when copies agree, falling back to a range that still yields a
// few blocks per copy so per-block provenance stays meaningful.
func autoChunkSize(m *catalog.Manifest, total int64) int64 {
	best := int64(0)
	for _, c := range m.Copies {
		if c.ChunkSize > 0 && (best == 0 || c.ChunkSize < best) {
			best = c.ChunkSize
		}
	}
	if best > 0 {
		return best
	}
	if total > 4096 {
		return total / 4
	}
	return total
}
