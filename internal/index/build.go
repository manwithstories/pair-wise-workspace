// Package index builds and queries the random-access keyframe index.
// Only keyframe packets are registered; queries return the nearest
// keyframe at or before the target timestamp with its byte offset.
package index

import (
	"encoding/binary"
	"fmt"
	"sort"

	"archive/internal/store"
)

// Magic identifies the chunk payload format version.
const Magic = "ARCK0001"

// Entry is one random-access point registered in the index.
type Entry struct {
	StreamIndex int
	Keyframe    bool
	PTS         int64
	DTS         int64
	Offset      int64
	Size        int64
	PacketIndex int64
}

const entrySize = 2 + 2 + 8*5

// EncodeChunk serialises entries of one asset into a chunk payload,
// sorted by (stream, PTS, packet index) for binary-searchable queries.
func EncodeChunk(assetID string, no int, entries []Entry) []byte {
	sorted := append([]Entry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.StreamIndex != b.StreamIndex {
			return a.StreamIndex < b.StreamIndex
		}
		if a.PTS != b.PTS {
			return a.PTS < b.PTS
		}
		return a.PacketIndex < b.PacketIndex
	})
	out := make([]byte, 0, 8+4+2+len(assetID)+4+len(sorted)*entrySize)
	out = append(out, Magic...)
	out = binary.BigEndian.AppendUint32(out, uint32(no))
	out = binary.BigEndian.AppendUint16(out, uint16(len(assetID)))
	out = append(out, assetID...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(sorted)))
	for _, e := range sorted {
		out = binary.BigEndian.AppendUint16(out, uint16(e.StreamIndex))
		var flags uint16
		if e.Keyframe {
			flags = 1
		}
		out = binary.BigEndian.AppendUint16(out, flags)
		out = binary.BigEndian.AppendUint64(out, uint64(e.PTS))
		out = binary.BigEndian.AppendUint64(out, uint64(e.DTS))
		out = binary.BigEndian.AppendUint64(out, uint64(e.Offset))
		out = binary.BigEndian.AppendUint64(out, uint64(e.Size))
		out = binary.BigEndian.AppendUint64(out, uint64(e.PacketIndex))
	}
	return out
}

// DecodeChunk parses a chunk payload (checksum trailer already stripped
// and verified by the store layer).
func DecodeChunk(payload []byte) (assetID string, no int, entries []Entry, err error) {
	if len(payload) < 18 || string(payload[:8]) != Magic {
		return "", 0, nil, fmt.Errorf("bad chunk magic")
	}
	no = int(binary.BigEndian.Uint32(payload[8:12]))
	al := int(binary.BigEndian.Uint16(payload[12:14]))
	if len(payload) < 14+al+4 {
		return "", 0, nil, fmt.Errorf("truncated chunk header")
	}
	assetID = string(payload[14 : 14+al])
	count := int(binary.BigEndian.Uint32(payload[14+al : 18+al]))
	off := 18 + al
	if len(payload) != off+count*entrySize {
		return "", 0, nil, fmt.Errorf("chunk payload size mismatch: want %d entries", count)
	}
	for i := 0; i < count; i++ {
		p := payload[off+i*entrySize:]
		entries = append(entries, Entry{
			StreamIndex: int(binary.BigEndian.Uint16(p[0:2])),
			Keyframe:    binary.BigEndian.Uint16(p[2:4])&1 != 0,
			PTS:         int64(binary.BigEndian.Uint64(p[4:12])),
			DTS:         int64(binary.BigEndian.Uint64(p[12:20])),
			Offset:      int64(binary.BigEndian.Uint64(p[20:28])),
			Size:        int64(binary.BigEndian.Uint64(p[28:36])),
			PacketIndex: int64(binary.BigEndian.Uint64(p[36:44])),
		})
	}
	return assetID, no, entries, nil
}

// Builder feeds keyframe entries into fixed-size chunks and commits
// them through the chunk store, advancing the checkpoint only after
// each chunk is fully on disk. Chunks already committed in a previous
// run are recomputed and verified, never rewritten.
type Builder struct {
	store *store.ChunkStore
	ckpt  *store.Checkpoint
	size  int
	next  int
	buf   []Entry
	asset string
	// OnCommit fires after each newly committed chunk (not for chunks
	// verified from a previous run). Returning false aborts the build.
	OnCommit func(no int) bool
}

// NewBuilder creates a builder. The chunk cursor starts at zero so that
// a resumed run re-derives the already-committed prefix and verifies it
// against the checkpoint (never rewriting it); only chunks beyond the
// committed prefix are written.
func NewBuilder(cs *store.ChunkStore, ckpt *store.Checkpoint, chunkSize int) *Builder {
	return &Builder{store: cs, ckpt: ckpt, size: chunkSize}
}

// NextChunkNo returns the number of chunks already finalised (committed
// or verified) in this run plus previous runs.
func (b *Builder) NextChunkNo() int { return b.next }

// ErrCommitAborted is returned when OnCommit requests a stop.
var ErrCommitAborted = fmt.Errorf("commit aborted by callback")

// Add buffers one entry for asset. Assets must be fed strictly
// sequentially; call Finish before switching to the next asset.
func (b *Builder) Add(asset string, e Entry) error {
	if b.asset == "" {
		b.asset = asset
	}
	if b.asset != asset {
		return fmt.Errorf("index builder: asset switch %q -> %q without Finish", b.asset, asset)
	}
	b.buf = append(b.buf, e)
	if len(b.buf) >= b.size {
		return b.flush()
	}
	return nil
}

// Finish flushes the trailing partial chunk of the current asset.
func (b *Builder) Finish() error {
	if len(b.buf) > 0 {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.asset = ""
	return nil
}

func (b *Builder) flush() error {
	payload := EncodeChunk(b.asset, b.next, b.buf)
	b.buf = nil
	if b.next < b.ckpt.Committed() {
		// Already committed in a previous run: verify, never rewrite.
		want := b.ckpt.Chunks[b.next]
		got := store.DigestOf(payload)
		if got != want {
			return fmt.Errorf("committed chunk %d recomputed digest %s != checkpoint %s", b.next, got, want)
		}
		b.next++
		return nil
	}
	sum, err := b.store.WriteChunk(b.next, payload)
	if err != nil {
		return err
	}
	b.ckpt.Chunks = append(b.ckpt.Chunks, sum)
	if err := b.ckpt.Save(b.store.Dir); err != nil {
		return err
	}
	b.next++
	if b.OnCommit != nil && !b.OnCommit(b.next-1) {
		return ErrCommitAborted
	}
	return nil
}
