package main

import (
	"encoding/json"
	"fmt"
	"io"

	"archivecheck/internal/adapter"
	"archivecheck/internal/adapter/sequence"
	"archivecheck/internal/media"
	"archivecheck/internal/timeline"
)

// probeResult records faults proven to propagate from the adapter into the
// timeline or archive layers during the run.
type probeResult struct {
	codes map[string]bool
	notes []string
}

func (p *probeResult) add(name string, err error, want media.FaultCode, wantStage string) bool {
	f, ok := media.AsFault(err)
	if !ok || f.Code != want {
		p.notes = append(p.notes, fmt.Sprintf("%s: got %v, want %s", name, err, want))
		return false
	}
	if wantStage != "" && f.Stage != wantStage {
		p.notes = append(p.notes, fmt.Sprintf("%s: stage %s, want %s", name, f.Stage, wantStage))
		return false
	}
	p.codes[string(f.Code)] = true
	p.notes = append(p.notes, fmt.Sprintf("%s: %s propagated with track=%q frame=%d span=%s",
		name, f.Code, f.Track, f.Frame, f.Span))
	return true
}

// runFaultProbes exercises the two manifest-fatal classes the streaming run
// deliberately avoids: a duplicate timestamp caught by the timeline, and a
// timebase overflow caught by the adapter. Both must reach the caller intact.
func runFaultProbes(out io.Writer, sampleRate int64) (*probeResult, error) {
	res := &probeResult{codes: map[string]bool{}}

	// (a) Adapter: one frame's tick count overflows the nanosecond range.
	tb := media.Timebase{TicksPerSecond: sampleRate}
	frames := []media.FrameRef{
		{Track: "probe", Sequence: 0, TimestampNs: 0, Width: 8, Height: 8,
			SHA256: emptyHash, Source: "probe/0.png"},
	}
	overflowRaw := manifestWithTicks("probe", sampleRate, []int64{0, 1 << 62})
	reg := adapter.NewRegistry()
	if err := sequence.Register(reg); err != nil {
		return nil, err
	}
	_, aerr := reg.DecodeRoute(overflowRaw, "probe/overflow.jsonl")
	if !res.add("adapter/timebase_overflow", aerr, media.FaultTimebaseOverflow, media.StageAdapter) {
		return res, fmt.Errorf("probe failed: %s", res.notes[len(res.notes)-1])
	}

	// (b) Timeline: a valid duplicate timestamp is decoded, then rejected
	// when the manifest becomes a clip, with frame and interval context.
	dup := []media.FrameRef{
		frames[0],
		{Track: "probe", Sequence: 1, TimestampNs: 0, Width: 8, Height: 8,
			SHA256: emptyHash, Source: "probe/1.png"},
	}
	ms := []adapter.Manifest{{
		Version: sequence.Version, Track: "probe", Width: 8, Height: 8,
		Timebase: tb, Manifest: "probe/manifest.jsonl", Frames: dup,
	}}
	_, terr := timeline.Build([]timeline.LayerSpec{{Name: "probe", Layer: 0, Opacity: 1}}, ms, sampleRate)
	if !res.add("timeline/duplicate_timestamp", terr, media.FaultDuplicateTimestamp, media.StageTimeline) {
		return res, fmt.Errorf("probe failed: %s", res.notes[len(res.notes)-1])
	}

	for _, n := range res.notes {
		fmt.Fprintf(out, "probe %s\n", n)
	}
	return res, nil
}

const emptyHash = "0000000000000000000000000000000000000000000000000000000000000000"

// manifestWithTicks builds a v1 JSONL document with explicit tick timestamps.
func manifestWithTicks(track string, tps int64, ticks []int64) []byte {
	type h struct {
		Version        string `json:"version"`
		Track          string `json:"track"`
		TicksPerSecond int64  `json:"ticks_per_second"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
	}
	type rec struct {
		Sequence  int    `json:"sequence"`
		Timestamp int64  `json:"timestamp"`
		SHA256    string `json:"sha256"`
		Source    string `json:"source"`
	}
	buf := mustJSON(h{sequence.Version, track, tps, 8, 8})
	for i, t := range ticks {
		buf = append(buf, mustJSON(rec{i, t, emptyHash, fmt.Sprintf("%s/%d.png", track, i)})...)
	}
	return buf
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}
