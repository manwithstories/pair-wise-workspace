// Package fixture generates deterministic MPEG-TS captures, retransmission
// logs and subtitle files for the demo and the acceptance tests. Every byte is
// derived from the seed, so two runs with the same parameters produce
// identical inputs and identical digests.
package fixture

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/asticode/go-astits"

	"mediad/internal/clock"
	"mediad/internal/ingest"
)

// Fault names accepted by --fault.
const (
	FaultLossBurst         = "loss-burst"
	FaultWrap              = "wrap"
	FaultVFR               = "vfr"
	FaultDrift             = "drift"
	FaultTruncatedTS       = "truncated-ts"
	FaultBadVTT            = "bad-vtt"
	FaultMissingRetransmit = "missing-retransmit"
	FaultOutOfOrder        = "out-of-order"
)

// KnownFaults is the set accepted on the command line.
var KnownFaults = []string{
	FaultLossBurst, FaultWrap, FaultVFR, FaultDrift,
	FaultTruncatedTS, FaultBadVTT, FaultMissingRetransmit, FaultOutOfOrder,
}

// Options configures fixture generation.
type Options struct {
	Seed     int64
	Duration time.Duration
	Tracks   int
	Faults   []string
	Rate     clock.Rate
	// DriftPPM is the device clock deviation used when FaultDrift is set.
	DriftPPM int64
}

// TrackSpec describes one generated elementary stream.
type TrackSpec struct {
	PID        uint16
	Kind       string // video, audio, subtitle
	StreamType astits.StreamType
	Samples    int
}

// Arrival records when a sample's timestamp was observed on the wall clock.
type Arrival struct {
	PID  uint16
	PTS  int64 // raw 33-bit value as muxed
	Wall int64 // nanoseconds
}

// Fixture is the generated input set.
type Fixture struct {
	Opts     Options
	Tracks   []TrackSpec
	TS       []byte // capture sent to the pipeline
	Log      string // retransmission log
	SubsName string
	Subs     []byte
	Arrivals []Arrival
	GoodCues int
	Rate     clock.Rate
	Duration time.Duration
	// FirstPTS is the raw first anchor PTS before wrap reduction.
	FirstPTS int64
	Notes    []string
	// TruncatedBytes is set when the capture was deliberately cut short.
	TruncatedBytes int
}

// HasFault reports whether name is present.
func (f *Fixture) HasFault(name string) bool {
	for _, x := range f.Opts.Faults {
		if x == name {
			return true
		}
	}
	return false
}

// ParseFaults validates and normalises a comma-separated fault list.
func ParseFaults(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	known := map[string]bool{}
	for _, k := range KnownFaults {
		known[k] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if !known[p] {
			return nil, fmt.Errorf("unknown fault %q (want one of %s)", p, strings.Join(KnownFaults, ", "))
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Generate builds the fixture. Tracks must be at least 2 (one video anchor
// plus at least one other lane); a subtitle PID is always appended.
func Generate(o Options) (*Fixture, error) {
	if o.Seed == 0 {
		return nil, fmt.Errorf("fixture: seed must be non-zero")
	}
	if o.Duration <= 0 {
		return nil, fmt.Errorf("fixture: duration must be positive")
	}
	if o.Tracks < 1 {
		return nil, fmt.Errorf("fixture: tracks must be at least 1")
	}
	if o.Tracks > 12 {
		return nil, fmt.Errorf("fixture: tracks must be at most 12")
	}
	if o.Rate == (clock.Rate{}) {
		o.Rate = clock.Rate25
	}
	if err := o.Rate.Validate(); err != nil {
		return nil, err
	}
	if o.DriftPPM == 0 {
		o.DriftPPM = 600
	}
	f := &Fixture{Opts: o, Rate: o.Rate, Duration: o.Duration}
	specs, err := buildTracks(o)
	if err != nil {
		return nil, err
	}
	f.Tracks = specs
	rng := rand.New(rand.NewSource(o.Seed))

	base := clock.NewBase(o.Rate)
	frames := int(int64(o.Duration) * o.Rate.Num / (int64(time.Second) * o.Rate.Den))
	if frames == 0 {
		return nil, fmt.Errorf("fixture: duration %s yields no frames at %s fps", o.Duration, o.Rate)
	}
	// Anchor timeline in nominal ticks.
	nominal := make([]int64, frames)
	for i := range nominal {
		if f.HasFault(FaultVFR) {
			// Mix 1x and 0.5x frame spacing, deterministic by seed offset.
			step := base.FrameTicks().Int()
			if i%3 == 1 {
				step = step / 2
			}
			if i == 0 {
				nominal[i] = 0
			} else {
				nominal[i] = nominal[i-1] + step
			}
			continue
		}
		nominal[i] = base.TicksForFrames(int64(i))
	}
	durationTicks := nominal[len(nominal)-1] + base.FrameTicks().Int()
	startRaw := int64(0)
	if f.HasFault(FaultWrap) {
		startRaw = clock.WrapTicks - durationTicks/2
	}
	f.FirstPTS = startRaw

	// Device drift: raw ticks run fast/slow by ppm relative to nominal.
	devTick := func(n int64) int64 {
		if !f.HasFault(FaultDrift) {
			return n
		}
		return n + clock.NewRat(n*o.DriftPPM, 1_000_000).Int()
	}
	rawOf := func(idx int) int64 {
		v := startRaw + devTick(nominal[idx])
		return v % clock.WrapTicks
	}
	wallOf := func(idx int) int64 {
		ns := clock.NewRat(nominal[idx]*int64(time.Second), clock.TicksPerSecond).Int()
		if f.HasFault(FaultDrift) {
			// Arrival jitter is small enough that a least-squares fit over a
			// multi-second window recovers the device rate accurately.
			jitter := rng.Int63n(200_000) - 100_000
			ns += jitter
		}
		return ns
	}
	// Build per-track payloads and arrival records.
	payloads := map[string][][]byte{}
	perTrackFrames := map[string]int{}
	for _, sp := range specs {
		n := frames
		if sp.Kind != "video" {
			// Audio/subtitle lanes carry one sample per frame interval.
			n = frames
		}
		perTrackFrames[key(sp.PID)] = n
		var ps [][]byte
		size := 600
		switch sp.Kind {
		case "audio":
			size = 160
		case "subtitle":
			size = 96
		}
		for i := 0; i < n; i++ {
			if sp.Kind == "subtitle" && i%int(o.Rate.Num/2) != 0 {
				continue
			}
			p := make([]byte, size)
			for j := range p {
				p[j] = byte(rng.Intn(256))
			}
			ps = append(ps, p)
		}
		payloads[key(sp.PID)] = ps
	}

	// Mux in chronological order across lanes.
	var buf bytes.Buffer
	m := astits.NewMuxer(context.Background(), &buf)
	for _, sp := range specs {
		if err := m.AddElementaryStream(astits.PMTElementaryStream{ElementaryPID: sp.PID, StreamType: sp.StreamType}); err != nil {
			return nil, err
		}
	}
	m.SetPCRPID(specs[0].PID)

	type event struct {
		idx  int
		lane int
	}
	var events []event
	for lane, sp := range specs {
		for i := 0; i < len(payloads[key(sp.PID)]); i++ {
			events = append(events, event{idx: i, lane: lane})
		}
	}
	sort.SliceStable(events, func(a, b int) bool {
		if events[a].idx == events[b].idx {
			return events[a].lane < events[b].lane
		}
		return events[a].idx < events[b].idx
	})
	anchor := specs[0]
	for _, ev := range events {
		sp := specs[ev.lane]
		idx := ev.idx
		if sp.Kind == "subtitle" {
			idx = ev.idx * int(o.Rate.Num/2)
		}
		pts := rawOf(idx)
		payload := payloads[key(sp.PID)][ev.idx]
		data := &astits.MuxerData{
			PID: sp.PID,
			PES: &astits.PESData{
				Header: &astits.PESHeader{
					StreamID: streamID(sp.Kind),
					OptionalHeader: &astits.PESOptionalHeader{
						PTSDTSIndicator: astits.PTSDTSIndicatorOnlyPTS,
						PTS:             &astits.ClockReference{Base: pts},
					},
				},
				Data: payload,
			},
		}
		if sp.PID == anchor.PID && ev.idx%40 == 0 {
			data.AdaptationField = &astits.PacketAdaptationField{
				HasPCR: true,
				PCR:    &astits.ClockReference{Base: pts},
			}
		}
		if _, err := m.WriteData(data); err != nil {
			return nil, fmt.Errorf("fixture: muxing PID 0x%04x: %w", sp.PID, err)
		}
	}
	if _, err := m.WriteTables(); err != nil {
		return nil, err
	}
	full := buf.Bytes()

	// Record arrivals for each muxed sample (used by the drift estimator).
	// Re-scan the muxed stream to learn the exact PTS per packet group is not
	// necessary: arrivals are keyed by raw PTS, generated above.
	for lane, sp := range specs {
		_ = lane
		for i := 0; i < len(payloads[key(sp.PID)]); i++ {
			src := i
			if sp.Kind == "subtitle" {
				src = i * int(o.Rate.Num/2)
			}
			f.Arrivals = append(f.Arrivals, Arrival{PID: sp.PID, PTS: rawOf(src), Wall: wallOf(src)})
		}
	}

	// Apply packet faults.
	stream, err := ingest.Scan(full)
	if err != nil {
		return nil, fmt.Errorf("fixture: scanning generated TS: %w", err)
	}
	logEntries := map[uint16]map[uint32]ingest.Packet{}
	drop := map[uint16]map[uint32]bool{}
	missing := map[uint16]map[uint32]bool{}
	mediaPIDs := make([]uint16, 0, len(specs))
	for _, sp := range specs {
		mediaPIDs = append(mediaPIDs, sp.PID)
	}
	if f.HasFault(FaultLossBurst) {
		for _, pid := range mediaPIDs {
			pkts := stream.ByPID[pid]
			if len(pkts) < 40 {
				continue
			}
			drop[pid] = map[uint32]bool{}
			logEntries[pid] = map[uint32]ingest.Packet{}
			// Five bursts of four packets each, spread through the stream.
			for b := 0; b < 5; b++ {
				start := len(pkts) * (b + 1) / 7
				for i := 0; i < 4 && start+i < len(pkts); i++ {
					p := pkts[start+i]
					drop[pid][p.Seq] = true
					logEntries[pid][p.Seq] = p
				}
			}
		}
	}
	if f.HasFault(FaultMissingRetransmit) {
		for i, pid := range mediaPIDs {
			pkts := stream.ByPID[pid]
			if len(pkts) < 20 {
				continue
			}
			if missing[pid] == nil {
				missing[pid] = map[uint32]bool{}
			}
			if drop[pid] == nil {
				drop[pid] = map[uint32]bool{}
			}
			// Three additional holes per PID at unique positions; these are
			// never written to the retransmission log.
			for k := 0; k < 3; k++ {
				pos := (i*3 + k + 1) * len(pkts) / (3*len(mediaPIDs) + 2)
				if pos >= len(pkts) {
					pos = len(pkts) - 1
				}
				p := pkts[pos]
				if drop[pid][p.Seq] {
					continue
				}
				drop[pid][p.Seq] = true
				missing[pid][p.Seq] = true
				delete(logEntries[pid], p.Seq)
			}
		}
	}
	// Assemble capture and log.
	var capture bytes.Buffer
	for _, p := range stream.Control {
		capture.Write(p.Raw)
	}
	for _, p := range stream.Packets {
		if drop[p.PID] != nil && drop[p.PID][p.Seq] {
			continue
		}
		capture.Write(p.Raw)
	}
	var logBuf strings.Builder
	logBuf.WriteString("# mediad retransmission log\n")
	keys := make([]uint16, 0, len(logEntries))
	for pid := range logEntries {
		keys = append(keys, pid)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, pid := range keys {
		seqs := make([]uint32, 0, len(logEntries[pid]))
		for seq := range logEntries[pid] {
			seqs = append(seqs, seq)
		}
		sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
		for _, seq := range seqs {
			p := logEntries[pid][seq]
			logBuf.WriteString(ingest.EncodeRec(pid, seq, p.CC, p.Raw[1:]))
			logBuf.WriteString("\n")
			// Duplicate every other entry to exercise duplicate counting.
			if seq%2 == 0 {
				logBuf.WriteString(ingest.EncodeRec(pid, seq, p.CC, p.Raw[1:]))
				logBuf.WriteString("\n")
			}
		}
	}
	f.Log = logBuf.String()
	f.TS = capture.Bytes()
	if f.HasFault(FaultTruncatedTS) {
		cut := 110
		if len(f.TS) > cut {
			f.TS = f.TS[:len(f.TS)-cut]
			f.TruncatedBytes = cut
			f.Notes = append(f.Notes, fmt.Sprintf("capture.ts truncated at offset %d (%d byte(s) removed)", len(f.TS), cut))
		}
	}
	if f.HasFault(FaultOutOfOrder) {
		f.TS = reorder(f.TS, f.Opts.Seed)
		f.Notes = append(f.Notes, "swapped adjacent packets to simulate reordering")
	}
	f.buildSubtitles(rng, startRaw, devTick, nominal)
	return f, nil
}

func buildTracks(o Options) ([]TrackSpec, error) {
	specs := []TrackSpec{
		{PID: 0x100, Kind: "video", StreamType: astits.StreamTypeH264Video},
		{PID: 0x101, Kind: "audio", StreamType: astits.StreamTypeAACAudio},
	}
	pid := uint16(0x102)
	for i := 2; i < o.Tracks; i++ {
		if i%2 == 0 {
			specs = append(specs, TrackSpec{PID: pid, Kind: "video", StreamType: astits.StreamTypeH264Video})
		} else {
			specs = append(specs, TrackSpec{PID: pid, Kind: "audio", StreamType: astits.StreamTypeAACAudio})
		}
		pid++
	}
	specs = append(specs, TrackSpec{PID: pid, Kind: "subtitle", StreamType: astits.StreamTypePrivateData})
	return specs, nil
}

func key(pid uint16) string { return fmt.Sprintf("%04x", pid) }

func streamID(kind string) uint8 {
	switch kind {
	case "video":
		return 0xe0
	case "audio":
		return 0xc0
	case "subtitle":
		return 0xfc
	}
	return 0xbd
}

func reorder(ts []byte, seed int64) []byte {
	out := append([]byte(nil), ts...)
	rng := rand.New(rand.NewSource(seed ^ 0x5eed))
	np := len(out) / 188
	if np < 4 {
		return out
	}
	for i := 0; i < 10; i++ {
		j := rng.Intn(np-1) + 1
		a := (j - 1) * 188
		b := j * 188
		tmp := append([]byte(nil), out[a:a+188]...)
		copy(out[a:a+188], out[b:b+188])
		copy(out[b:b+188], tmp)
	}
	return out
}
