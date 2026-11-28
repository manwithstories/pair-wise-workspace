// Package pipeline wires the relay stages together for the command line
// adapter: decode a WAV, normalize it, fan out to each representation layer,
// simulate the link, recover each layer independently and verify the
// keyframe anchors and per-segment hashes.
package pipeline

import (
	"fmt"

	"relay/internal/clock"
	"relay/internal/fanin"
	"relay/internal/fanout"
	"relay/internal/fault"
	"relay/internal/index"
	"relay/internal/link"
	"relay/internal/normalize"
	"relay/internal/proof"
	"relay/internal/wavio"
)

// Config is one end-to-end relay run.
type Config struct {
	Seed         int64
	FaultProfile string
	Manifest     string
	Layout       []string
	SilenceFill  float64
}

// DefaultLayout returns the output layout used when the caller does not
// specify one. It always covers every source channel so a mapping never has
// to widen the input.
func DefaultLayout(channels int) []string {
	canonical := []string{"L", "R", "C", "LFE", "Ls", "Rs", "Lrs", "Rrs"}
	if channels < 1 {
		channels = 1
	}
	if channels == 1 {
		return []string{"M"}
	}
	if channels <= len(canonical) {
		return append([]string(nil), canonical[:channels]...)
	}
	out := make([]string, channels)
	for i := range out {
		out[i] = canonical[i%len(canonical)] + fmt.Sprintf("_%d", i/len(canonical))
	}
	return out
}

// LayerBitDepth is the representation bit depth for each layer.
func LayerBitDepth(k fanout.Kind) int {
	switch k {
	case fanout.KindHigh:
		return 24
	case fanout.KindMid, fanout.KindLow:
		return 16
	}
	return 16
}

// Result reports the measured acceptance metrics.
type Result struct {
	Segments      int
	RoundtripRate float64
	KeyframeHit   float64
	HashMatch     float64
	FECRecovered  int
	BoundaryMiss  int
	Anchors       int
	LayerStats    []fanin.LayerStats
	RecvSegments  []proof.Segment
	SentSegments  []proof.Segment
	ManifestRows  int
}

// Run executes one relay run from a source WAV path.
func Run(cfg Config, sourcePath string) (Result, error) {
	r, err := wavio.Open(sourcePath)
	if err != nil {
		return Result{}, err
	}
	defer r.Close()
	return RunReader(cfg, r)
}

type layerState struct {
	enc  *fanout.Encoder
	pkts []fanout.Packet
}

// RunReader executes one relay run from an opened WAV reader.
func RunReader(cfg Config, r *wavio.Reader) (Result, error) {
	fs := r.Format()
	layout := cfg.Layout
	if len(layout) == 0 {
		layout = DefaultLayout(fs.Channels)
	}
	norm, err := normalize.New(normalize.Config{Layout: layout, SilenceFill: cfg.SilenceFill}, fs.Rate(), fs.Channels)
	if err != nil {
		return Result{}, err
	}
	outCh := norm.OutputChannels()
	states := map[fanout.Kind]*layerState{}
	for _, k := range fanout.Kinds() {
		e, err := fanout.NewEncoder(k, LayerBitDepth(k))
		if err != nil {
			return Result{}, err
		}
		states[k] = &layerState{enc: e}
	}

	var relayFrames int64
	pushBlocks := func(bs []wavio.Block) error {
		for _, ob := range bs {
			for _, k := range fanout.Kinds() {
				ps, err := states[k].enc.Encode(ob)
				if err != nil {
					return err
				}
				states[k].pkts = append(states[k].pkts, ps...)
			}
			relayFrames += int64(ob.Frames)
		}
		return nil
	}
	for {
		blk, err := r.ReadBlock(1024)
		if err != nil {
			if fault.CodeOf(err) == string(fault.CodeTruncated) || err.Error() == "EOF" {
				break
			}
			return Result{}, err
		}
		outs, err := norm.Push(blk)
		if err != nil {
			return Result{}, err
		}
		if err := pushBlocks(outs); err != nil {
			return Result{}, err
		}
	}
	tail, err := norm.Flush()
	if err != nil {
		return Result{}, err
	}
	if err := pushBlocks(tail); err != nil {
		return Result{}, err
	}
	if relayFrames == 0 {
		return Result{}, fault.New(fault.ClassUsage, fault.CodeUnsupported, "pipeline.run", "source contains no frames")
	}

	profile := Profile(cfg.FaultProfile, cfg.Seed)
	if err := profile.Validate(); err != nil {
		return Result{}, err
	}

	var res Result
	var ref *index.Index
	for _, k := range fanout.Kinds() {
		st := states[k]
		all := append(append([]fanout.Packet(nil), st.pkts...), st.enc.Close()...)

		deliveries, _, err := link.Simulate(all, profile)
		if err != nil {
			return Result{}, err
		}
		j, err := fanin.NewJoiner(fanin.Config{
			Kind: k, BitDepth: LayerBitDepth(k), Channels: outCh,
			FramesBefore: 0, ExpectedEnd: relayFrames, Policy: fanin.PolicySilence,
		})
		if err != nil {
			return Result{}, err
		}
		for _, d := range deliveries {
			if err := j.Add(d.Packet); err != nil {
				return Result{}, err
			}
		}
		jr, err := j.Finish()
		if err != nil {
			return Result{}, err
		}
		res.LayerStats = append(res.LayerStats, jr.Stats)
		res.FECRecovered += jr.Stats.Recovered
		if ref == nil {
			ref = jr.Stats.AnchorIndex
		} else if err := jr.Stats.AnchorIndex.CrossCheck(ref); err != nil {
			res.BoundaryMiss++
		}

		// Segments are 100 ms intervals, independent of how many packets a
		// layer used to carry an interval.
		res.SentSegments = append(res.SentSegments, segmentize(k, all, relayFrames, outCh, proof.Hash64)...)
		res.RecvSegments = append(res.RecvSegments, segmentizeBlocks(k, jr.Blocks, relayFrames, outCh)...)
	}
	if ref == nil || len(ref.Anchors()) == 0 {
		return Result{}, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "pipeline.run", "no keyframe anchors were recovered")
	}
	res.Anchors = len(ref.Anchors())
	res.Segments = res.Anchors
	res.HashMatch = proof.MatchRate(res.SentSegments, res.RecvSegments)
	// The roundtrip rate is the fraction of relay frames the receiver
	// reconstructed as non-silent media, i.e. the segments that carry audio
	// the sender produced rather than a hole filled with silence.
	res.RoundtripRate = reconstructedRate(res.LayerStats, relayFrames, len(fanout.Kinds()))
	var hitSum float64
	for _, ls := range res.LayerStats {
		hitSum += ls.AnchorIndex.HitRate(ref)
	}
	res.KeyframeHit = hitSum / float64(len(res.LayerStats))

	if cfg.Manifest != "" {
		// All layers share the same keyframe boundaries, so the canonical
		// segment list is the high layer's: one line per segment number.
		var rows []proof.Segment
		for _, sg := range res.SentSegments {
			if sg.Layer == fanout.KindHigh {
				rows = append(rows, sg)
			}
		}
		res.ManifestRows = len(rows)
		if err := proof.NewManifest(rows).Write(cfg.Manifest); err != nil {
			return Result{}, err
		}
	}
	return res, nil
}

// Profile builds the deterministic link profile for a named fault set. An
// unknown name is a usage error.
func Profile(name string, seed int64) link.Profile {
	base := link.Profile{Seed: seed, DuplicatePct: 6, ReorderPct: 10, ReorderWindow: 32, BurstEvery: 53, BurstLen: 1,
		Bandwidth: []link.BandwidthSegment{
			{FromFrame: 0, PacketsPerSecond: 1_000_000},
			{FromFrame: 20 * clock.KeyframeEvery, PacketsPerSecond: 2_500_000},
		}}
	switch name {
	case "", "all":
		return base
	case "none", "clean":
		return link.Profile{Seed: seed}
	case "dup":
		return link.Profile{Seed: seed, DuplicatePct: 6}
	case "reorder":
		return link.Profile{Seed: seed, ReorderPct: 10, ReorderWindow: 32}
	case "burst":
		return link.Profile{Seed: seed, BurstEvery: 53, BurstLen: 1}
	case "bandwidth":
		return link.Profile{Seed: seed, Bandwidth: base.Bandwidth}
	}
	return link.Profile{Seed: seed, DuplicatePct: 101} // invalid -> usage error
	// invalid -> usage error
}

// ValidProfiles lists the accepted fault names for help output.
func ValidProfiles() []string {
	return []string{"all", "none", "dup", "reorder", "burst", "bandwidth"}
}

// reconstructedRate is the fraction of expected relay frames that each layer
// delivered without a silence hole, averaged over layers.
func reconstructedRate(stats []fanin.LayerStats, relayFrames int64, layers int) float64 {
	if relayFrames <= 0 || layers == 0 {
		return 0
	}
	var sum float64
	for _, ls := range stats {
		delivered := relayFrames - ls.GapFrames
		if delivered < 0 {
			delivered = 0
		}
		sum += float64(delivered) / float64(relayFrames)
	}
	return sum / float64(layers)
}
