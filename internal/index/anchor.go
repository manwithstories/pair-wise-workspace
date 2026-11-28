// Package index records the 100 ms keyframe anchors of every representation
// layer and cross-checks them against the shared clock. An anchor names the
// first relay frame of an interval and the packet that carries it, so the
// receiver can confirm that all layers agree on where an interval begins and
// ends.
package index

import (
	"fmt"
	"sort"

	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/fault"
)

// Anchor is one keyframe interval boundary in one layer.
type Anchor struct {
	Layer    fanout.Kind
	Frame    int64 // first relay frame of the interval
	EndFrame int64 // one past the last relay frame of the interval
	Seq      uint64
	Frames   int
	BitDepth int
	Hash     uint64
}

// Duration returns the interval length in frames.
func (a Anchor) Duration() int64 { return a.EndFrame - a.Frame }

// Index holds the anchors of one layer in frame order.
type Index struct {
	layer      fanout.Kind
	anchors    []Anchor
	HoleFrames map[int64]bool
	coverage   int64 // farthest frame covered by a data packet
}

// NewIndex builds an empty index for a layer.
func NewIndex(layer fanout.Kind) *Index { return &Index{layer: layer} }

// Add records the data packet that starts an anchor interval. Packets that do
// not start an interval are ignored. The recorded end is the end of the whole
// interval, which may span several packets, so EndFrame is filled by Seal or
// cross-checked against the layer's next anchor.
func (ix *Index) Add(p fanout.Packet) error {
	if p.IsParity {
		return nil
	}
	if p.Layer != ix.layer {
		return fault.New(fault.ClassInvariant, fault.CodeInvalidArgument, "index.add", "layer mismatch")
	}
	if p.RelayStart%clock.KeyframeEvery != 0 {
		return nil
	}
	if !clock.NewTimestamp(p.RelayStart).Anchor() {
		return nil
	}
	ix.anchors = append(ix.anchors, Anchor{
		Layer:    ix.layer,
		Frame:    p.RelayStart,
		EndFrame: p.RelayStart + int64(p.Frames),
		Seq:      p.Seq,
		Frames:   p.Frames,
		BitDepth: p.BitDepth,
		Hash:     p.Hash(),
	})
	return nil
}

// Extend records a packet that does not start an anchor but occupies the
// interval opened by the previous anchor. Packets outside any open interval
// are ignored.
func (ix *Index) Extend(p fanout.Packet) {
	if p.IsParity || len(ix.anchors) == 0 {
		return
	}
	if p.Layer != ix.layer {
		return
	}
	a := &ix.anchors[len(ix.anchors)-1]
	end := p.RelayStart + int64(p.Frames)
	if p.RelayStart == a.EndFrame && end > a.EndFrame {
		a.EndFrame = end
		a.Frames = int(a.EndFrame - a.Frame)
	}
	if end > ix.coverage {
		ix.coverage = end
	}
}

// Seal derives every non-final anchor's end from the next anchor's start,
// which is the clock-defined interval boundary, and closes the final anchor
// using the frame the layer actually reached. Packet coverage can be shorter
// than the interval when a hole is filled with silence; deriving ends from
// the next boundary keeps start/end validation independent of how the hole
// was repaired.
func (ix *Index) Seal(endFrame int64) {
	for i := 0; i+1 < len(ix.anchors); i++ {
		ix.anchors[i].EndFrame = ix.anchors[i+1].Frame
		ix.anchors[i].Frames = int(ix.anchors[i].EndFrame - ix.anchors[i].Frame)
	}
	if n := len(ix.anchors); n > 0 {
		ix.anchors[n-1].EndFrame = endFrame
		ix.anchors[n-1].Frames = int(endFrame - ix.anchors[n-1].Frame)
	}
}

// Anchors returns a copy of the recorded anchors.
func (ix *Index) Anchors() []Anchor { return append([]Anchor(nil), ix.anchors...) }

// Len returns the anchor count.
func (ix *Index) Len() int { return len(ix.anchors) }

// Verify checks that anchors are interval-aligned, contiguous and exactly
// 100 ms long, apart from anchors touching HoleFrames. A layer that suffered
// an unrecoverable hole still reports the true clock boundaries; the missing
// interval is reconciled against a hole-free layer during CrossCheck.
func (ix *Index) Verify() error {
	hole := ix.HoleFrames
	for i, a := range ix.anchors {
		if a.Frame%clock.KeyframeEvery != 0 {
			return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.verify",
				fmt.Sprintf("layer %s anchor %d starts at unaligned frame %d", ix.layer, i, a.Frame)).
				WithFrame(a.Frame)
		}
		if i > 0 && a.Frame != ix.anchors[i-1].EndFrame {
			return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.verify",
				fmt.Sprintf("layer %s anchor %d starts at %d but previous ended at %d",
					ix.layer, i, a.Frame, ix.anchors[i-1].EndFrame)).WithFrame(a.Frame)
		}
	}
	for i := range ix.anchors {
		a := ix.anchors[i]
		if a.Duration() == clock.KeyframeEvery {
			continue
		}
		// An interval that contains any missing frame, or is cut short by
		// the end of the stream, is not required to be exactly 100 ms.
		touchesHole := a.EndFrame >= ix.coverage && ix.coverage > 0
		for f := a.Frame; f < a.EndFrame; f += clock.KeyframeEvery {
			if hole[f] {
				touchesHole = true
			}
		}
		if !touchesHole {
			return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.verify",
				fmt.Sprintf("layer %s anchor %d spans %d frames, want %d (holes %v)",
					ix.layer, i, ix.anchors[i].Duration(), clock.KeyframeEvery, hole)).
				WithFrame(ix.anchors[i].Frame)
		}
	}
	return nil
}

// MarkHole records that the interval starting at frame was filled with
// silence because parity could not recover it.
func (ix *Index) MarkHole(frame int64) {
	if ix.HoleFrames == nil {
		ix.HoleFrames = map[int64]bool{}
	}
	ix.HoleFrames[frame] = true
}

// CrossCheck compares this layer's anchors with a reference layer. A
// boundary_mismatch fault names the first interval where start or end frames
// disagree. Layers are allowed to differ in packet count, so only frame
// boundaries are compared.
func (ix *Index) CrossCheck(ref *Index) error {
	a, b := ix.anchors, ref.anchors
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return nil
	}
	for i := 0; i < n; i++ {
		if a[i].Frame != b[i].Frame {
			return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.crosscheck",
				fmt.Sprintf("layer %s anchor %d starts at %d, layer %s at %d",
					ix.layer, i, a[i].Frame, ref.layer, b[i].Frame)).WithFrame(a[i].Frame)
		}
		if a[i].EndFrame != b[i].EndFrame {
			return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.crosscheck",
				fmt.Sprintf("layer %s anchor %d ends at %d, layer %s at %d",
					ix.layer, i, a[i].EndFrame, ref.layer, b[i].EndFrame)).WithFrame(a[i].EndFrame)
		}
	}
	if len(a) != len(b) {
		return fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "index.crosscheck",
			fmt.Sprintf("layer %s has %d anchors, layer %s has %d", ix.layer, len(a), ref.layer, len(b)))
	}
	return nil
}

// HitRate reports the fraction of reference anchors found in both indexes at
// the same frame. It is 1 when every anchor matches and 0 for an empty
// reference.
func (ix *Index) HitRate(ref *Index) float64 {
	if ref.Len() == 0 {
		return 0
	}
	set := make(map[int64]bool, ix.Len())
	for _, a := range ix.anchors {
		set[a.Frame] = true
	}
	var hit int
	for _, a := range ref.anchors {
		if set[a.Frame] {
			hit++
		}
	}
	return float64(hit) / float64(ref.Len())
}

// FrameOf returns the anchor covering frame, if any.
func (ix *Index) FrameOf(frame int64) (Anchor, bool) {
	i := sort.Search(len(ix.anchors), func(i int) bool { return ix.anchors[i].Frame > frame })
	if i == 0 {
		return Anchor{}, false
	}
	a := ix.anchors[i-1]
	if frame >= a.Frame && frame < a.EndFrame {
		return a, true
	}
	return Anchor{}, false
}
