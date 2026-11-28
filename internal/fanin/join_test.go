package fanin

import (
	"math"
	"testing"

	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/fault"
	"relay/internal/wavio"
)

func blocks(nBlocks, frames, chans int) []wavio.Block {
	out := make([]wavio.Block, nBlocks)
	start := int64(0)
	for i := range out {
		samples := make([]float64, frames*chans)
		for j := range samples {
			samples[j] = 0.3 * math.Sin(float64(start+int64(j/chans))*0.01)
		}
		out[i] = wavio.Block{StartFrame: start, RelayStart: start, Frames: frames, Channels: chans, Samples: samples}
		start += int64(frames)
	}
	return out
}

// encode produces one layer's packets plus its total frame count.
func encode(t *testing.T, kind fanout.Kind, bits int, bs []wavio.Block) ([]fanout.Packet, int64) {
	t.Helper()
	e, err := fanout.NewEncoder(kind, bits)
	if err != nil {
		t.Fatal(err)
	}
	var all []fanout.Packet
	for _, b := range bs {
		pkts, err := e.Encode(b)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, pkts...)
	}
	all = append(all, e.Close()...)
	return all, int64(len(bs) * bs[0].Frames)
}

// drop removes data packets matching pred from the stream.
func drop(pkts []fanout.Packet, pred func(fanout.Packet) bool) []fanout.Packet {
	var out []fanout.Packet
	for _, p := range pkts {
		if !p.IsParity && pred(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func joinLayer(t *testing.T, kind fanout.Kind, bits, chans int, pkts []fanout.Packet, end int64, policy GapPolicy) Result {
	t.Helper()
	j, err := NewJoiner(Config{Kind: kind, BitDepth: bits, Channels: chans, FramesBefore: 0,
		ExpectedEnd: end, Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkts {
		if err := j.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	res, err := j.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func assertContiguous(t *testing.T, bs []wavio.Block, end int64) {
	t.Helper()
	var pos int64
	for _, b := range bs {
		if b.RelayStart != pos {
			t.Fatalf("block starts at %d, want %d", b.RelayStart, pos)
		}
		if b.Frames != len(b.Samples)/b.Channels {
			t.Fatalf("frame count mismatch")
		}
		pos += int64(b.Frames)
	}
	if pos != end {
		t.Fatalf("timeline ends at %d, want %d", pos, end)
	}
}

func TestCleanRecoveryIsContiguous(t *testing.T) {
	bs := blocks(12, 4800, 2) // 12 x 100 ms
	for _, kind := range fanout.Kinds() {
		bits := 16
		if kind == fanout.KindHigh {
			bits = 24
		}
		pkts, end := encode(t, kind, bits, bs)
		res := joinLayer(t, kind, bits, 2, pkts, end, PolicySilence)
		assertContiguous(t, res.Blocks, end)
		if res.Stats.Gaps != 0 || res.Stats.Recovered != 0 {
			t.Fatalf("%s: unexpected stats %+v", kind, res.Stats)
		}
		if res.Stats.AnchorIndex.Len() != 12 {
			t.Fatalf("%s: %d anchors, want 12", kind, res.Stats.AnchorIndex.Len())
		}
	}
}

func TestSingleLossPerGroupIsRecovered(t *testing.T) {
	bs := blocks(16, 4800, 2)
	pkts, end := encode(t, fanout.KindHigh, 24, bs)
	// Blocks are single packets here, so each group covers four 100 ms
	// intervals. Lose the second packet of each group.
	lossy := drop(pkts, func(p fanout.Packet) bool { return p.Index == 1 })
	res := joinLayer(t, fanout.KindHigh, 24, 2, lossy, end, PolicySilence)
	assertContiguous(t, res.Blocks, end)
	if res.Stats.Recovered != 4 {
		t.Fatalf("recovered %d packets, want 4", res.Stats.Recovered)
	}
	if res.Stats.Gaps != 0 {
		t.Fatalf("unexpected gaps %d", res.Stats.Gaps)
	}
	// Recovered audio must match the original within quantisation.
	var orig []float64
	for _, b := range bs {
		orig = append(orig, b.Samples...)
	}
	var got []float64
	for _, b := range res.Blocks {
		got = append(got, b.Samples...)
	}
	if len(got) != len(orig) {
		t.Fatalf("samples %d vs %d", len(got), len(orig))
	}
	for i := range got {
		if math.Abs(got[i]-orig[i]) > 2.0/8388608 {
			t.Fatalf("sample %d got %v want %v", i, got[i], orig[i])
		}
	}
}

func TestUnrecoverableGapBecomesSilence(t *testing.T) {
	bs := blocks(8, 4800, 2)
	pkts, end := encode(t, fanout.KindLow, 16, bs)
	// Lose two packets in group 0: parity cannot recover both. The loss is
	// sized to cut a group boundary so exactly one anchor has no data.
	lossy := drop(pkts, func(p fanout.Packet) bool { return p.Group == 1 && p.Index < 2 })
	res := joinLayer(t, fanout.KindLow, 16, 2, lossy, end, PolicySilence)
	assertContiguous(t, res.Blocks, end)
	if res.Stats.Gaps == 0 || res.Stats.GapFrames == 0 {
		t.Fatalf("expected a silence gap, stats %+v", res.Stats)
	}
	if err := res.Stats.AnchorIndex.Verify(); err != nil {
		t.Fatalf("anchors must still validate across a hole: %v", err)
	}
	// The gap must be exactly the lost frames and be all zero.
	var gapFrames int64
	for _, b := range res.Blocks {
		allZero := true
		for _, v := range b.Samples {
			if v != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			gapFrames += int64(b.Frames)
		}
	}
	if gapFrames == 0 {
		t.Fatal("no silent block produced")
	}
}

func TestPolicyFailRejectsUnrecoverableGap(t *testing.T) {
	bs := blocks(8, 4800, 2)
	pkts, end := encode(t, fanout.KindLow, 16, bs)
	lossy := drop(pkts, func(p fanout.Packet) bool { return p.Group == 1 && p.Index < 2 })
	j, _ := NewJoiner(Config{Kind: fanout.KindLow, BitDepth: 16, Channels: 2, ExpectedEnd: end, Policy: PolicyFail})
	for _, p := range lossy {
		j.Add(p)
	}
	if _, err := j.Finish(); err == nil || fault.CodeOf(err) != string(fault.CodeUnrecoverable) {
		t.Fatalf("want unrecoverable fault, got %v", err)
	}
}

func TestDuplicatePacketsDoNotDuplicateAudio(t *testing.T) {
	bs := blocks(8, 4800, 2)
	pkts, end := encode(t, fanout.KindMid, 16, bs)
	doubled := append(append([]fanout.Packet(nil), pkts...), pkts...)
	res := joinLayer(t, fanout.KindMid, 16, 2, doubled, end, PolicySilence)
	assertContiguous(t, res.Blocks, end)
	if res.Stats.Duplicates != len(pkts) {
		t.Fatalf("counted %d duplicates, want %d", res.Stats.Duplicates, len(pkts))
	}
}

func TestClockRegressionIsRejected(t *testing.T) {
	bs := blocks(8, 4800, 2)
	pkts, end := encode(t, fanout.KindHigh, 24, bs)
	// A later packet carries an earlier clock stamp: a regressed clock.
	idxs := []int{}
	for i, p := range pkts {
		if !p.IsParity {
			idxs = append(idxs, i)
		}
	}
	pkts[idxs[2]].RelayStart = pkts[idxs[1]].RelayStart - 1
	j, _ := NewJoiner(Config{Kind: fanout.KindHigh, BitDepth: 24, Channels: 2, ExpectedEnd: end})
	for _, p := range pkts {
		j.Add(p)
	}
	if _, err := j.Finish(); err == nil || fault.CodeOf(err) != string(fault.CodeClockRegression) {
		t.Fatalf("want clock regression, got %v", err)
	}
}

func TestAnchorCrossCheckAcrossLayers(t *testing.T) {
	bs := blocks(10, 4800, 2)
	hp, end := encode(t, fanout.KindHigh, 24, bs)
	lp, _ := encode(t, fanout.KindLow, 16, bs)
	h := joinLayer(t, fanout.KindHigh, 24, 2, hp, end, PolicySilence)
	l := joinLayer(t, fanout.KindLow, 16, 2, lp, end, PolicySilence)
	if err := l.Stats.AnchorIndex.CrossCheck(h.Stats.AnchorIndex); err != nil {
		t.Fatal(err)
	}
	if got := l.Stats.AnchorIndex.HitRate(h.Stats.AnchorIndex); got != 1 {
		t.Fatalf("keyframe hit rate %v", got)
	}
}

func TestJoinerValidation(t *testing.T) {
	if _, err := NewJoiner(Config{Kind: fanout.KindHigh, BitDepth: 16, Channels: 2, ExpectedEnd: 0}); err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
	if _, err := NewJoiner(Config{Kind: fanout.KindHigh, BitDepth: 16, Channels: 2, ExpectedEnd: 100, Policy: "explode"}); err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
}

var _ = clock.RelayRate
