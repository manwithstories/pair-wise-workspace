package demux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/asticode/go-astits"

	"mediad/internal/clock"
)

// buildTS creates a transport stream with one video and one audio PID.
func buildTS(t *testing.T, samples []Sample, extraPIDs []uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	ctx := context.Background()
	m := astits.NewMuxer(ctx, &buf)
	vpid, apid := uint16(0x100), uint16(0x101)
	addStream(t, m, astits.PMTElementaryStream{ElementaryPID: vpid, StreamType: astits.StreamTypeH264Video})
	addStream(t, m, astits.PMTElementaryStream{ElementaryPID: apid, StreamType: astits.StreamTypeAACAudio})
	m.SetPCRPID(vpid)
	for i, s := range samples {
		af := &astits.PacketAdaptationField{}
		if i == 0 {
			af.HasPCR = true
			af.PCR = &astits.ClockReference{Base: s.PTS}
		}
		writeData(t, m, (&astits.MuxerData{
			PID:             vpid,
			AdaptationField: af,
			PES: &astits.PESData{
				Header: &astits.PESHeader{StreamID: 0xe0, OptionalHeader: &astits.PESOptionalHeader{
					PTSDTSIndicator: astits.PTSDTSIndicatorOnlyPTS,
					PTS:             &astits.ClockReference{Base: s.PTS},
				}},
				Data: s.Data,
			},
		}))
		writeData(t, m, (&astits.MuxerData{
			PID: apid,
			PES: &astits.PESData{
				Header: &astits.PESHeader{StreamID: 0xc0, OptionalHeader: &astits.PESOptionalHeader{
					PTSDTSIndicator: astits.PTSDTSIndicatorOnlyPTS,
					PTS:             &astits.ClockReference{Base: s.PTS},
				}},
				Data: bytes.Repeat([]byte{0x33}, 60),
			},
		}))
	}
	// Append packets for extra PIDs after the PMT is established.
	for _, pid := range extraPIDs {
		writePacket(t, m, (&astits.Packet{
			Header:  astits.PacketHeader{PID: pid, HasPayload: true, ContinuityCounter: 0},
			Payload: bytes.Repeat([]byte{0x55}, 184),
		}))
	}
	return buf.Bytes()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func addStream(t *testing.T, m *astits.Muxer, es astits.PMTElementaryStream) {
	t.Helper()
	must(t, m.AddElementaryStream(es))
}

func writeData(t *testing.T, m *astits.Muxer, d *astits.MuxerData) {
	t.Helper()
	_, err := m.WriteData(d)
	must(t, err)
}

func writePacket(t *testing.T, m *astits.Muxer, p *astits.Packet) {
	t.Helper()
	_, err := m.WritePacket(p)
	must(t, err)
}

func sampleSet(n int) []Sample {
	out := make([]Sample, n)
	for i := range out {
		out[i] = Sample{PTS: int64(90000 + i*3000), Data: bytes.Repeat([]byte{byte(i)}, 200)}
	}
	return out
}

func TestDemuxRoundTrip(t *testing.T) {
	in := sampleSet(5)
	ts := buildTS(t, in, nil)
	res, err := Demux(context.Background(), bytes.NewReader(ts))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Streams) != 2 {
		t.Fatalf("streams = %d", len(res.Streams))
	}
	var video []Sample
	for _, s := range res.Samples {
		if s.Kind == KindVideo {
			video = append(video, s)
		}
	}
	if len(video) != len(in) {
		t.Fatalf("video samples = %d, want %d", len(video), len(in))
	}
	for i := range in {
		want := string(bytes.Repeat([]byte{byte(i)}, 200))
		if string(video[i].Data) != want {
			t.Fatalf("sample %d payload altered", i)
		}
		if video[i].PTS != in[i].PTS {
			t.Fatalf("sample %d pts %d != %d", i, video[i].PTS, in[i].PTS)
		}
	}
	if !res.HasPCR {
		t.Fatal("expected PCR")
	}
	if res.PacketCount == 0 || res.PacketCount%1 != 0 {
		t.Fatalf("packets %d", res.PacketCount)
	}
}

func TestUnknownPIDReported(t *testing.T) {
	ts := buildTS(t, sampleSet(2), []uint16{0x2f0})
	res, err := Demux(context.Background(), bytes.NewReader(ts))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.UnknownPIDs) != 1 || res.UnknownPIDs[0] != 0x2f0 {
		t.Fatalf("unknown pids = %v", res.UnknownPIDs)
	}
	if len(res.UnknownErrs) == 0 {
		t.Fatal("expected unknown pid errors")
	}
	var ue *UnknownPIDError
	if !errors.As(res.UnknownErrs[0], &ue) || ue.PID != 0x2f0 {
		t.Fatalf("error = %v", res.UnknownErrs[0])
	}
	if got := ue.Error(); got == "" {
		t.Fatal("empty error text")
	}
}

func TestTruncatedTSDetected(t *testing.T) {
	ts := buildTS(t, sampleSet(5), nil)
	cut := ts[:len(ts)-188*2+100] // cut inside the final packets
	res, err := Demux(context.Background(), bytes.NewReader(cut))
	if err == nil {
		t.Fatalf("expected truncation error, res=%+v", res)
	}
	var te *TruncationError
	if !errors.As(err, &te) {
		t.Fatalf("want TruncationError, got %v", err)
	}
}

func TestContinuityGap(t *testing.T) {
	ts := buildTS(t, sampleSet(6), nil)
	// Remove one video packet in the middle: find packets for PID 0x100 and
	// drop the third one, then renumber later continuity counters.
	patched := dropPacket(ts, 0x100, 2)
	res, err := Demux(context.Background(), bytes.NewReader(patched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Gaps == 0 {
		t.Fatalf("expected continuity gap, res=%+v", res)
	}
	var ce ContinuityError
	found := false
	for _, c := range res.Continuity {
		if c.PID == 0x100 {
			ce = c
			found = true
		}
	}
	if !found {
		t.Fatalf("no video continuity error in %+v", res.Continuity)
	}
	if ce.Missing < 1 {
		t.Fatalf("missing = %d", ce.Missing)
	}
}

// dropPacket removes the nth packet with the given PID.
func dropPacket(ts []byte, pid uint16, nth int) []byte {
	var out []byte
	seen := 0
	for off := 0; off+188 <= len(ts); off += 188 {
		p := ts[off : off+188]
		ppid := uint16(p[1]&0x1f)<<8 | uint16(p[2])
		if ppid == pid {
			seen++
			if seen == nth {
				continue
			}
		}
		out = append(out, p...)
	}
	return out
}

func TestUnwrapTimeline(t *testing.T) {
	// Directly craft a Result with wrapped timestamps via the muxer.
	var buf bytes.Buffer
	ctx := context.Background()
	m := astits.NewMuxer(ctx, &buf)
	pid := uint16(0x120)
	addStream(t, m, astits.PMTElementaryStream{ElementaryPID: pid, StreamType: astits.StreamTypeH264Video})
	m.SetPCRPID(pid)
	wrap := int64(1) << 33
	base := wrap - 9000
	for i := 0; i < 5; i++ {
		pts := (base + int64(i)*3000) % wrap
		writeData(t, m, (&astits.MuxerData{
			PID: pid,
			PES: &astits.PESData{
				Header: &astits.PESHeader{StreamID: 0xe0, OptionalHeader: &astits.PESOptionalHeader{
					PTSDTSIndicator: astits.PTSDTSIndicatorOnlyPTS,
					PTS:             &astits.ClockReference{Base: pts},
				}},
				Data: bytes.Repeat([]byte{0x01}, 100),
			},
		}))
	}
	res, err := Demux(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	tl := res.UnwrapTimestamps(newTestBase())
	if tl.Wraps != 1 {
		t.Fatalf("wraps = %d", tl.Wraps)
	}
	if len(tl.PTS) < 5 {
		t.Fatalf("pts entries = %d", len(tl.PTS))
	}
	for i := 1; i < len(tl.PTS); i++ {
		if tl.PTS[i] <= tl.PTS[i-1] {
			t.Fatalf("non-monotonic unwrapped pts at %d: %d <= %d", i, tl.PTS[i], tl.PTS[i-1])
		}
	}
}

func TestDemuxRequiresSeekable(t *testing.T) {
	ts := buildTS(t, sampleSet(1), nil)
	_, err := Demux(context.Background(), io.NopCloser(bytes.NewReader(ts)))
	if err == nil {
		t.Fatal("expected seekability error")
	}
}

func newTestBase() clock.Base { return clock.NewBase(clock.Rate25) }
