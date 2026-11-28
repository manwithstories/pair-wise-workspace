package pipeline

import (
	"pairflow/internal/render"
)

// Record is one in-flight rendered frame between producer and consumer.
// PNG carries the encoded bytes that are written to disk; the byte cap of
// the queue counts exactly these bytes.
type Record struct {
	Index         int
	FrameNumber   int64
	PTS           int64
	PNG           []byte
	SHA256        string
	ActiveCues    int
	Empty         bool
	ClipPixels    int
	ChangedPixels int
}

// ToRecord converts a rendered frame into an in-flight record.
func ToRecord(f render.Frame, data []byte) Record {
	return Record{
		Index:         f.Index,
		FrameNumber:   f.FrameNumber,
		PTS:           f.PTS,
		PNG:           data,
		SHA256:        f.SHA256,
		ActiveCues:    f.ActiveCues,
		Empty:         f.Empty,
		ClipPixels:    f.ClipPixels,
		ChangedPixels: f.ChangedPixels,
	}
}

// Digest freezes a consumed record into its checkpoint identity.
func (r Record) Digest() FrameDigest {
	return FrameDigest{
		Index:       r.Index,
		FrameNumber: r.FrameNumber,
		PTS:         r.PTS,
		SHA256:      r.SHA256,
		Bytes:       len(r.PNG),
		ActiveCues:  r.ActiveCues,
		Empty:       r.Empty,
		ClipPixels:  r.ClipPixels,
		Changed:     r.ChangedPixels,
	}
}

// IndexOf returns the output frame ordinal for a PTS at a given rate.
func IndexOf(pts, frameTicks int64) int { return int(pts / frameTicks) }
