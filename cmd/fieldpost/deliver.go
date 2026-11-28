package main

// Pipeline phases 4-5 (ledger, quality), atomic commit, and the deliver /
// resume drivers.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"fieldpost/internal/manifest"
	"fieldpost/internal/metadata"
	store "fieldpost/internal/store"
	"fieldpost/internal/timeline"
)

type qualityDoc struct {
	TargetBPS       float64 `json:"target_bps"`
	ActualBPS       float64 `json:"actual_bps"`
	DeltaPct        float64 `json:"delta_pct"`
	Recovered       int     `json:"recovered_packets"`
	Unrecoverable   int     `json:"unrecoverable_packets"`
	PCMSRmsDBFS     float64 `json:"pcm_rms_dbfs"`
	ClipPct         float64 `json:"clip_pct"`
	AVSyncP95Ms     float64 `json:"av_sync_p95_ms"`
	ManifestAlignMs float64 `json:"manifest_align_max_ms"`
}

var finalNames = map[string]string{
	fProxy:      "proxy.bin",
	fLedger:     "ledger.json",
	fTimeline:   "timeline.jsonl",
	fEvents:     "events.jsonl",
	fQuarantine: "quarantine.jsonl",
	fQuality:    "quality.json",
}

func deliver(cfg *config) int {
	capture, index, events, err := generate(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate: %v\n", err)
		return exitInvalidArgs
	}
	st, err := store.OpenStore(cfg.out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "store: %v\n", err)
		return exitInvalidArgs
	}
	cleanPreviousRun(st)
	for name, data := range map[string][]byte{
		"capture.bin": capture, "index.bin": index, "events-src.jsonl": events,
	} {
		if err := os.WriteFile(filepath.Join(st.Dir, name), data, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", name, err)
			return exitVerifyFail
		}
	}
	runCfg, _ := json.Marshal(map[string]any{"seed": cfg.seed, "case": cfg.caseName, "target_bps": cfg.targetBPS})
	if err := os.WriteFile(filepath.Join(st.Dir, "run.json"), runCfg, 0o644); err != nil {
		return exitVerifyFail
	}
	p := &pipeline{cfg: cfg, store: st, wal: store.OpenWAL(filepath.Join(st.Dir, "wal.log"))}
	return p.execute(0)
}

func cleanPreviousRun(st *store.Store) {
	_ = os.RemoveAll(filepath.Join(st.Dir, ".staging"))
	_ = os.MkdirAll(filepath.Join(st.Dir, ".staging"), 0o755)
	for _, n := range []string{"wal.log", "commit.json", "proxy.bin", "ledger.json",
		"timeline.jsonl", "events.jsonl", "quarantine.jsonl", "quality.json"} {
		_ = os.Remove(filepath.Join(st.Dir, n))
	}
}

func (p *pipeline) execute(from int) int {
	phases := []struct {
		name string
		fn   func() (map[string][]byte, error)
	}{
		{"ingest", p.phaseIngest},
		{"restore", p.phaseRestore},
		{"sync", p.phaseSync},
		{"ledger", p.phaseLedger},
		{"quality", p.phaseQuality},
	}
	for i := from; i < len(phases); i++ {
		if err := p.runPhase(phases[i].name, phases[i].fn); err != nil {
			if errors.Is(err, timeline.ErrMediaHalt) {
				fmt.Fprintf(os.Stderr, "media cannot continue: %v\n", err)
				return exitMediaHalt
			}
			fmt.Fprintf(os.Stderr, "phase %s: %v\n", phases[i].name, err)
			return exitVerifyFail
		}
		if p.cfg.crashAfter == phases[i].name {
			fmt.Fprintf(os.Stderr, "simulated crash after phase %s\n", phases[i].name)
			return exitCrash
		}
	}
	return p.commitAndReport()
}

// phaseLedger builds the proxy stream, ledger and merged timeline list.
func (p *pipeline) phaseLedger() (map[string][]byte, error) {
	data, err := p.store.ReadStaged(fSync)
	if err != nil {
		return nil, err
	}
	var in syncOut
	if err := gobLoad(data, &in); err != nil {
		return nil, err
	}
	// End times tile per track: each entry ends where the next begins.
	endOf := make([]int64, len(in.Media))
	nominal := map[uint8]int64{
		trackAudio: 20_000_000,
		trackVideo: durationNs / videoFrames / int64(p.chunksPerFrame()),
	}
	for i, cm := range in.Media {
		endOf[i] = cm.MediaNs + nominal[cm.Track]
	}
	for i, cm := range in.Media {
		for j := i + 1; j < len(in.Media); j++ {
			if in.Media[j].Track == cm.Track {
				endOf[i] = in.Media[j].MediaNs
				break
			}
		}
	}
	var proxy bytes.Buffer
	led := &manifest.Ledger{}
	trackName := map[uint8]string{trackAudio: "audio", trackVideo: "video"}
	for i, cm := range in.Media {
		start := int64(proxy.Len())
		flags := byte(0)
		kind := manifest.KindMedia
		if cm.Payload == nil {
			flags |= 1
			kind = manifest.KindHole
		}
		if cm.Recovered {
			flags |= 2
		}
		var hdr [14]byte
		hdr[0] = cm.Track
		hdr[1] = flags
		binary.LittleEndian.PutUint64(hdr[2:10], uint64(cm.MediaNs))
		binary.LittleEndian.PutUint32(hdr[10:14], uint32(len(cm.Payload)))
		proxy.Write(hdr[:])
		proxy.Write(cm.Payload)
		chunk := proxy.Bytes()[start:proxy.Len()]
		if err := led.Append(manifest.Entry{
			Kind: kind, Track: trackName[cm.Track],
			StartNs: cm.MediaNs, EndNs: endOf[i],
			ByteStart: start, ByteEnd: int64(proxy.Len()),
			SHA256: store.Hash(append([]byte(nil), chunk...)),
		}); err != nil {
			return nil, err
		}
	}
	timelineRows, err := buildTimeline(led, in.Events)
	if err != nil {
		return nil, err
	}
	var ledBuf, tlBuf bytes.Buffer
	if err := led.Encode(&ledBuf); err != nil {
		return nil, err
	}
	enc := json.NewEncoder(&tlBuf)
	for _, r := range timelineRows {
		if err := enc.Encode(r); err != nil {
			return nil, err
		}
	}
	return map[string][]byte{fProxy: proxy.Bytes(), fLedger: ledBuf.Bytes(), fTimeline: tlBuf.Bytes()}, nil
}

type tlRow struct {
	TimeNs    int64  `json:"time_ns"`
	Kind      string `json:"kind"`
	Track     string `json:"track"`
	ByteStart int64  `json:"byte_start"`
	ByteEnd   int64  `json:"byte_end"`
	Detail    string `json:"detail,omitempty"`
}

// buildTimeline merges media entries and events into one timeline list;
// every row resolves to a committed byte range.
func buildTimeline(led *manifest.Ledger, events []metadata.Event) ([]tlRow, error) {
	var rows []tlRow
	for _, e := range led.Entries {
		rows = append(rows, tlRow{
			TimeNs: e.StartNs, Kind: e.Kind, Track: e.Track,
			ByteStart: e.ByteStart, ByteEnd: e.ByteEnd,
		})
	}
	for _, ev := range events {
		e, ok := led.Trace(ev.TimeNs)
		if !ok {
			return nil, fmt.Errorf("event at %d ns outside committed timeline", ev.TimeNs)
		}
		rows = append(rows, tlRow{
			TimeNs: ev.TimeNs, Kind: "event:" + ev.Kind, Track: ev.Track,
			ByteStart: e.ByteStart, ByteEnd: e.ByteEnd, Detail: ev.Payload,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].TimeNs < rows[j].TimeNs })
	return rows, nil
}
