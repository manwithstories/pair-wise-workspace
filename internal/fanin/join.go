// Package fanin recovers the representation layers independently and joins
// them back into relay blocks. Each layer is reassembled on its own using its
// own parity groups; an unrecoverable gap becomes an explicit silence block of
// exactly the frames the shared clock says are missing, so downstream hash and
// boundary checks see a complete, contiguous timeline.
package fanin

import (
	"fmt"

	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/fault"
	"relay/internal/index"
	"relay/internal/wavio"
)

// GapPolicy selects what happens to a hole that parity cannot recover.
type GapPolicy string

const (
	// PolicySilence inserts a zero block for the missing interval.
	PolicySilence GapPolicy = "silence"
	// PolicyFail rejects the stream on the first unrecoverable hole.
	PolicyFail GapPolicy = "fail"
)

// LayerStats summarises one layer's recovery.
type LayerStats struct {
	Layer         fanout.Kind
	Received      int
	Unique        int
	Duplicates    int
	Recovered     int
	RecoverFailed int
	GapFrames     int64
	Gaps          int
	LateDropped   int
	AnchorIndex   *index.Index
	BoundaryOK    bool
}

// Result is the outcome of a full fan-in run for one layer.
type Result struct {
	Stats  LayerStats
	Blocks []wavio.Block
	// Packets is the recovered, sequence-sorted data packet set. Recovered
	// packets carry reconstructed payloads; unrecoverable holes are absent.
	Packets []fanout.Packet
}

// Join reassembles one layer from delivered packets. It assumes packets are
// in arrival order and may be duplicated or missing. FramesBefore is the
// relay frame where the stream starts (normally 0); ExpectedEnd is the relay
// frame one past the last expected frame and lets a trailing hole be sized
// exactly. Channels is the negotiated output channel count.
type Config struct {
	Kind         fanout.Kind
	BitDepth     int
	Channels     int
	FramesBefore int64
	ExpectedEnd  int64
	Policy       GapPolicy
}

// Join recovers and decodes one layer, returning contiguous blocks and the
// layer's keyframe anchors. Delivered packets whose timestamps are not
// strictly increasing are a clock regression.
type Joiner struct {
	cfg     Config
	dec     *fanout.Decoder
	stats   LayerStats
	mono    clock.Monotonic
	nextDec uint64
	groups  []uint64 // group ids in arrival order
	seenG   map[uint64]bool
}

// NewJoiner prepares a layer joiner.
func NewJoiner(cfg Config) (*Joiner, error) {
	if cfg.Policy == "" {
		cfg.Policy = PolicySilence
	}
	if cfg.Policy != PolicySilence && cfg.Policy != PolicyFail {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fanin.new",
			"unknown gap policy "+string(cfg.Policy))
	}
	if cfg.ExpectedEnd <= cfg.FramesBefore {
		return nil, fault.New(fault.ClassUsage, fault.CodeInvalidArgument, "fanin.new",
			"non-positive expected frame count")
	}
	dec, err := fanout.NewDecoder(cfg.Kind, cfg.BitDepth, cfg.Channels)
	if err != nil {
		return nil, err
	}
	return &Joiner{
		cfg:   cfg,
		dec:   dec,
		stats: LayerStats{Layer: cfg.Kind, AnchorIndex: index.NewIndex(cfg.Kind)},
		seenG: map[uint64]bool{},
	}, nil
}

// Add feeds one received packet. Duplicates are counted and ignored.
func (j *Joiner) Add(p fanout.Packet) error {
	j.stats.Received++
	added, err := j.dec.Add(p)
	if err != nil {
		return err
	}
	if !added {
		j.stats.Duplicates++
		return nil
	}
	j.stats.Unique++
	if _, ok := j.seenG[p.Group]; !ok {
		j.seenG[p.Group] = true
		j.groups = append(j.groups, p.Group)
	}
	return nil
}

// Finish runs recovery over every group in group order, decodes the packets,
// records anchors and fills unrecoverable holes. It returns a contiguous
// block timeline from FramesBefore to ExpectedEnd.
func (j *Joiner) Finish() (Result, error) {
	sortGroups(j.groups)
	var pkts []fanout.Packet
	for _, g := range j.groups {
		decoded, rec, err := j.dec.Recover(g)
		if err != nil {
			return Result{}, err
		}
		if rec != nil {
			j.stats.Recovered++
		}
		for _, p := range decoded {
			if !p.IsParity {
				pkts = append(pkts, p)
			}
		}
	}
	// Materialisation follows sequence order, so a late arrival is still
	// positioned by its sequence and a swapped pair is detected as a clock
	// regression.
	sortPackets(pkts)
	out, err := j.materialize(pkts)
	if err != nil {
		return Result{}, err
	}
	j.stats.BoundaryOK = true
	return Result{Stats: j.stats, Blocks: out, Packets: pkts}, nil
}

// materialize decodes packets into blocks, inserting silence for holes and
// verifying increasing timestamps and exact end coverage. Blocks that begin
// before the stream start are trimmed to it. Packets with no channel
// information are ghosts that recovery could not fill and are skipped.
func (j *Joiner) materialize(pkts []fanout.Packet) ([]wavio.Block, error) {
	var out []wavio.Block
	pos := j.cfg.FramesBefore
	for _, p := range pkts {
		if p.IsParity {
			continue
		}
		// Ghosts are placeholders for packets that never arrived; only a
		// rebuilt packet carries channel information and a real stamp.
		if p.Channels == 0 {
			continue
		}
		// Packets are in sequence order, so a timestamp below the last
		// accepted one is a clock regression, not a reorder. This is checked
		// before overlap handling so a regressed stamp cannot hide inside a
		// span that was already emitted.
		if err := j.mono.Observe(clock.NewTimestamp(p.RelayStart)); err != nil {
			return nil, err
		}
		if p.RelayStart+int64(p.Frames) <= pos {
			continue
		}
		if p.RelayStart > pos {
			if err := j.insertGap(&out, pos, p.RelayStart); err != nil {
				return nil, err
			}
			pos = p.RelayStart
		}
		// Ghost entries for packets that never arrived are filled in by
		// recovery only when they can be rebuilt; without them the anchor
		// is derived from the surviving packet and the hole is silent.
		if p.Channels > 0 {
			if err := j.stats.AnchorIndex.Add(p); err != nil {
				return nil, err
			}
			j.stats.AnchorIndex.Extend(p)
		}
		blocks, err := j.dec.Decode([]fanout.Packet{p})
		if err != nil {
			return nil, err
		}
		for _, b := range blocks {
			if b.RelayStart < pos {
				trim := int(pos - b.RelayStart)
				b.Samples = b.Samples[trim*b.Channels:]
				b.Frames -= trim
				b.RelayStart = pos
				b.StartFrame = pos
			}
			end := b.RelayStart + int64(b.Frames)
			if end > j.cfg.ExpectedEnd {
				end = j.cfg.ExpectedEnd
				keep := int(end - b.RelayStart)
				if keep <= 0 {
					continue
				}
				b.Frames = keep
				b.Samples = b.Samples[:keep*b.Channels]
			}
			out = append(out, b)
			pos = end
		}
	}
	if pos < j.cfg.ExpectedEnd {
		if err := j.insertGap(&out, pos, j.cfg.ExpectedEnd); err != nil {
			return nil, err
		}
		pos = j.cfg.ExpectedEnd
	}
	if pos != j.cfg.ExpectedEnd {
		return nil, fault.New(fault.ClassInvariant, fault.CodeBoundaryMismatch, "fanin.finish",
			fmt.Sprintf("layer %s ended at %d, clock expects %d", j.cfg.Kind, pos, j.cfg.ExpectedEnd))
	}
	j.stats.AnchorIndex.Seal(j.cfg.ExpectedEnd)
	if err := j.stats.AnchorIndex.Verify(); err != nil {
		return nil, err
	}
	return out, nil
}

func (j *Joiner) insertGap(out *[]wavio.Block, from, to int64) error {
	frames := to - from
	if frames <= 0 {
		return nil
	}
	j.stats.Gaps++
	j.stats.GapFrames += frames
	// The silence covers whole intervals; mark each one so the index
	// tolerates a span that crosses it.
	for f := from - from%clock.KeyframeEvery; f < to; f += clock.KeyframeEvery {
		j.stats.AnchorIndex.MarkHole(f)
	}
	if j.cfg.Policy == PolicyFail {
		return fault.New(fault.ClassInvariant, fault.CodeUnrecoverable, "fanin.gap",
			fmt.Sprintf("layer %s unrecoverable hole of %d frames at %d", j.cfg.Kind, frames, from)).
			WithFrame(from)
	}
	samples := make([]float64, int(frames)*j.cfg.Channels)
	*out = append(*out, wavio.Block{
		StartFrame: from, RelayStart: from, Frames: int(frames), Channels: j.cfg.Channels, Samples: samples,
	})
	return nil
}

func sortPackets(p []fanout.Packet) {
	for i := 1; i < len(p); i++ {
		for k := i; k > 0 && p[k].Seq < p[k-1].Seq; k-- {
			p[k], p[k-1] = p[k-1], p[k]
		}
	}
}

func sortGroups(g []uint64) {
	for i := 1; i < len(g); i++ {
		for k := i; k > 0 && g[k] < g[k-1]; k-- {
			g[k], g[k-1] = g[k-1], g[k]
		}
	}
}
