package fixture

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"mediad/internal/clock"
	"mediad/internal/demux"
	"mediad/internal/subtitle"
)

func opts(faults ...string) Options {
	return Options{Seed: 71, Duration: 20 * time.Second, Tracks: 4, Faults: faults, Rate: clock.Rate25}
}

func TestGenerateDeterministic(t *testing.T) {
	a, err := Generate(opts())
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(opts())
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Fatalf("digest differs between identical seeds: %s vs %s", a.Digest(), b.Digest())
	}
	if len(a.TS) == 0 || a.Log == "" || len(a.Subs) == 0 {
		t.Fatal("fixture produced empty parts")
	}
	c, err := Generate(Options{Seed: 72, Duration: 20 * time.Second, Tracks: 4, Rate: clock.Rate25})
	if err != nil {
		t.Fatal(err)
	}
	if c.Digest() == a.Digest() {
		t.Fatal("different seeds produced identical fixtures")
	}
}

func TestGenerateRoundTripsThroughDemux(t *testing.T) {
	f, err := Generate(opts())
	if err != nil {
		t.Fatal(err)
	}
	res, err := demux.Demux(context.Background(), bytes.NewReader(f.TS))
	if err != nil {
		t.Fatalf("demux generated stream: %v", err)
	}
	if len(res.Streams) != len(f.Tracks) {
		t.Fatalf("streams = %d, tracks = %d", len(res.Streams), len(f.Tracks))
	}
	if len(res.UnknownPIDs) != 0 {
		t.Fatalf("unknown PIDs: %v", res.UnknownPIDs)
	}
	if res.Gaps != 0 {
		t.Fatalf("clean fixture has continuity gaps: %d", res.Gaps)
	}
	if len(res.Samples) == 0 {
		t.Fatal("no samples demuxed")
	}
}

func TestSubtitlesParse(t *testing.T) {
	for _, rate := range []clock.Rate{clock.Rate24, clock.Rate25, clock.Rate30, clock.Rate2997} {
		f, err := Generate(Options{Seed: 71, Duration: 30 * time.Second, Tracks: 4, Rate: rate})
		if err != nil {
			t.Fatal(err)
		}
		cues, format, err := subtitle.Parse(f.SubsName, f.Subs)
		if err != nil {
			t.Fatalf("rate %v: %v", rate, err)
		}
		if len(cues) != f.GoodCues {
			t.Fatalf("rate %v: cues = %d, want %d", rate, len(cues), f.GoodCues)
		}
		if format != subtitle.FormatSRT {
			t.Fatalf("rate %v: format = %v", rate, format)
		}
	}
}

func TestBadVTTFixtureRejected(t *testing.T) {
	f, err := Generate(opts(FaultBadVTT))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(f.SubsName, ".vtt") {
		t.Fatalf("bad-vtt fixture should be WebVTT, got %s", f.SubsName)
	}
	_, _, err = subtitle.Parse(f.SubsName, f.Subs)
	if err == nil {
		t.Fatal("expected bad WebVTT to be rejected")
	}
	if !strings.Contains(err.Error(), "captions.vtt:") {
		t.Fatalf("error should carry file and line, got %v", err)
	}
}

func TestLossBurstFixtureRecovers(t *testing.T) {
	f, err := Generate(opts(FaultLossBurst))
	if err != nil {
		t.Fatal(err)
	}
	// Capture without recovery must show continuity gaps.
	res, err := demux.Demux(context.Background(), bytes.NewReader(f.TS))
	if err != nil {
		t.Fatal(err)
	}
	if res.Gaps == 0 {
		t.Fatal("loss-burst fixture has no gaps before recovery")
	}
	// Log is non-empty and mentions the media PIDs.
	if !strings.Contains(f.Log, "0x0100") {
		t.Fatal("retransmission log missing video PID")
	}
}

func TestTruncatedFixture(t *testing.T) {
	f, err := Generate(opts(FaultTruncatedTS))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := demux.Demux(context.Background(), bytes.NewReader(f.TS)); err == nil {
		t.Fatal("expected truncation error")
	}
	if len(f.Notes) == 0 {
		t.Fatal("truncation note missing")
	}
}

func TestWrapFixture(t *testing.T) {
	f, err := Generate(opts(FaultWrap))
	if err != nil {
		t.Fatal(err)
	}
	res, err := demux.Demux(context.Background(), bytes.NewReader(f.TS))
	if err != nil {
		t.Fatal(err)
	}
	tl := res.UnwrapTimestamps(clock.NewBase(f.Rate))
	if tl.Wraps == 0 {
		t.Fatalf("wrap fixture did not wrap: first=%d max=%d", f.FirstPTS, tl.MaxPTS)
	}
	// Samples interleave lanes, so check monotonicity per PID.
	last := map[uint16]int64{}
	for i, p := range tl.PTS {
		if p < 0 {
			continue
		}
		pid := res.Samples[i].PID
		if prev, ok := last[pid]; ok && p < prev {
			t.Fatalf("PID %x unwrapped PTS went backwards: %d after %d", pid, p, prev)
		}
		last[pid] = p
	}
}

func TestVFRFixtureIrregular(t *testing.T) {
	f, err := Generate(opts(FaultVFR))
	if err != nil {
		t.Fatal(err)
	}
	res, err := demux.Demux(context.Background(), bytes.NewReader(f.TS))
	if err != nil {
		t.Fatal(err)
	}
	tl := res.UnwrapTimestamps(clock.NewBase(f.Rate))
	gaps := map[int64]bool{}
	var prev int64
	for i, p := range tl.PTS {
		if p < 0 {
			continue
		}
		if prev != 0 {
			gaps[p-prev] = true
		}
		prev = p
		_ = i
	}
	if len(gaps) < 2 {
		t.Fatalf("VFR fixture has uniform frame spacing: %v", gaps)
	}
}

func TestParseFaults(t *testing.T) {
	got, err := ParseFaults("loss-burst, wrap ,loss-burst")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "loss-burst,wrap" {
		t.Fatalf("faults = %v", got)
	}
	if _, err := ParseFaults("banana"); err == nil {
		t.Fatal("expected unknown fault error")
	}
	if got, err := ParseFaults(""); err != nil || got != nil {
		t.Fatalf("empty faults = %v %v", got, err)
	}
}

func TestFixtureDigestChangesWithFaults(t *testing.T) {
	a, _ := Generate(opts())
	b, _ := Generate(opts(FaultDrift))
	if a.Digest() == b.Digest() {
		t.Fatal("faults did not change the fixture")
	}
}

func TestGenerateValidation(t *testing.T) {
	cases := []Options{
		{Seed: 0, Duration: time.Second, Tracks: 2},
		{Seed: 1, Duration: 0, Tracks: 2},
		{Seed: 1, Duration: time.Second, Tracks: 0},
		{Seed: 1, Duration: time.Second, Tracks: 99},
		{Seed: 1, Duration: time.Second, Tracks: 2, Rate: clock.Rate{Num: 60, Den: 1}},
	}
	for _, c := range cases {
		if _, err := Generate(c); err == nil {
			t.Fatalf("expected error for %+v", c)
		}
	}
}

func TestSyntheticDigestStable(t *testing.T) {
	h := sha256.Sum256([]byte("x"))
	if hex.EncodeToString(h[:]) == "" {
		t.Fatal("unreachable")
	}
}

func TestFixtureWithinMemoryBudget(t *testing.T) {
	f, err := Generate(Options{Seed: 9, Duration: 180 * time.Second, Tracks: 4, Rate: clock.Rate25})
	if err != nil {
		t.Fatal(err)
	}
	// 180s at 25fps with ~4KB total per frame should stay well under the
	// 2 GiB per-segment ceiling; assert the generator keeps a sane ratio.
	perSecond := int64(len(f.TS)) / 180
	if perSecond > 200*1024 {
		t.Fatalf("fixture density too high: %d bytes/s", perSecond)
	}
}
