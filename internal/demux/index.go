package demux

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"archivist/internal/model"
)

// BuildIndex attaches metadata to every payload record, using the manifest
// when present and rebuilding from sidecar records when the index is missing
// or unreadable. Duplicate coordinates with identical hashes are deduplicated;
// the same coordinates with differing hashes are a hard conflict.
func BuildIndex(b *Bundle) error {
	man := tryParseManifest(b)
	if man == nil {
		var err error
		man, err = rebuildFromSidecars(b)
		if err != nil {
			return err
		}
		b.Manifest = man
	} else {
		b.Manifest = man
	}
	if err := attachFrameMeta(b, man); err != nil {
		return err
	}
	if err := attachAudioMeta(b, man); err != nil {
		return err
	}
	if err := attachParityMeta(b, man); err != nil {
		return err
	}
	sort.SliceStable(b.Records, func(i, j int) bool {
		return recordKey(b.Records[i]) < recordKey(b.Records[j])
	})
	return nil
}

func tryParseManifest(b *Bundle) *Manifest {
	for _, r := range b.Records {
		if r.Kind != KindManifest {
			continue
		}
		var man Manifest
		if err := json.Unmarshal(r.Payload, &man); err != nil {
			return nil // missing-index path: fall back to sidecars
		}
		return &man
	}
	return nil
}

func hashHex(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

func recordKey(r *Record) string {
	return fmt.Sprintf("%d/%s/%s/%012d/%012d", r.Kind, r.TrackID, r.Rendition, r.Seq, r.Window)
}

// attachFrameMeta merges frame payloads with metadata and detects conflicts.
func attachFrameMeta(b *Bundle, man *Manifest) error {
	meta := make(map[string]FrameMeta, len(man.Frames))
	for _, m := range man.Frames {
		meta[frameCoord(m.TrackID, m.Rendition, m.Seq)] = m
	}
	seen := map[string]*Record{}
	var kept []*Record
	for _, r := range b.Records {
		if r.Kind != KindFrame {
			continue
		}
		key := frameCoord(r.TrackID, r.Rendition, r.Seq)
		m, ok := meta[key]
		if !ok {
			return model.WithField(model.New(model.CodeIllegalRecord, "frame without index metadata"), "coord", key)
		}
		r.Window, r.PTS, r.Duration = m.Window, m.PTS, m.Duration
		r.Hash = m.Hash
		if prev, dup := seen[key]; dup {
			if !sameHash(prev, r) {
				return model.WithField(model.New(model.CodeIndexConflict, "duplicate seq with different hash"), "coord", key)
			}
			continue // same-hash duplicate: discard
		}
		seen[key] = r
		kept = append(kept, r)
	}
	return replaceKind(b, KindFrame, kept)
}

// attachAudioMeta merges audio payloads; blocks are remuxed byte-for-byte.
func attachAudioMeta(b *Bundle, man *Manifest) error {
	meta := make(map[string]AudioMeta, len(man.Audio))
	for _, m := range man.Audio {
		meta[audioCoord(m.TrackID, m.Seq)] = m
	}
	seen := map[string]*Record{}
	var kept []*Record
	for _, r := range b.Records {
		if r.Kind != KindAudio {
			continue
		}
		key := audioCoord(r.TrackID, r.Seq)
		m, ok := meta[key]
		if !ok {
			return model.WithField(model.New(model.CodeIllegalRecord, "audio block without index metadata"), "coord", key)
		}
		r.Window, r.SampleStart, r.SampleCount, r.PTS = m.Window, m.SampleStart, m.SampleCount, m.PTS
		r.Hash = m.Hash
		if prev, dup := seen[key]; dup {
			if !sameHash(prev, r) {
				return model.WithField(model.New(model.CodeIndexConflict, "duplicate audio seq with different hash"), "coord", key)
			}
			continue
		}
		seen[key] = r
		kept = append(kept, r)
	}
	return replaceKind(b, KindAudio, kept)
}

// attachParityMeta merges XOR blocks, applying the same dedup/conflict rules.
func attachParityMeta(b *Bundle, man *Manifest) error {
	meta := make(map[string]ParityMeta, len(man.Parity))
	for _, m := range man.Parity {
		meta[parityCoord(m.TrackID, m.Rendition, m.Window)] = m
	}
	seen := map[string]*Record{}
	var kept []*Record
	for _, r := range b.Records {
		if r.Kind != KindParity {
			continue
		}
		key := parityCoord(r.TrackID, r.Rendition, r.Window)
		m, ok := meta[key]
		if !ok {
			// Index rebuild path: parity survives without hashed metadata.
			r.Hash = ""
			seen[key] = r
			kept = append(kept, r)
			continue
		}
		r.Window, r.Hash = m.Window, m.Hash
		if prev, dup := seen[key]; dup {
			if !sameHash(prev, r) {
				return model.WithField(model.New(model.CodeIndexConflict, "duplicate parity with different hash"), "coord", key)
			}
			continue
		}
		seen[key] = r
		kept = append(kept, r)
	}
	return replaceKind(b, KindParity, kept)
}

func sameHash(a, b *Record) bool {
	// Duplicate coordinates: compare actual payload hashes so a corrupted
	// second copy is a conflict even when the index promised one hash.
	return hashHex(a.Payload) == hashHex(b.Payload)
}

func replaceKind(b *Bundle, kind Kind, kept []*Record) error {
	var out []*Record
	for _, r := range b.Records {
		if r.Kind == kind {
			continue
		}
		out = append(out, r)
	}
	b.Records = append(out, kept...)
	return nil
}

func frameCoord(track, rend string, seq int64) string {
	return fmt.Sprintf("f:%s:%s:%d", track, rend, seq)
}

func audioCoord(track string, seq int64) string {
	return fmt.Sprintf("a:%s:%d", track, seq)
}

func parityCoord(track, rend string, win int64) string {
	return fmt.Sprintf("p:%s:%s:%d", track, rend, win)
}
