package main

// Quality phase, atomic commit, stats output and the resume driver.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"fieldpost/internal/manifest"
	"fieldpost/internal/quality"
	store "fieldpost/internal/store"
)

// phaseQuality computes the delivery statistics from staged outputs.
func (p *pipeline) phaseQuality() (map[string][]byte, error) {
	readGob := func(name string, v any) error {
		data, err := p.store.ReadStaged(name)
		if err != nil {
			return err
		}
		return gobLoad(data, v)
	}
	var sync syncOut
	if err := readGob(fSync, &sync); err != nil {
		return nil, err
	}
	var restore restoreOut
	if err := readGob(fRestore, &restore); err != nil {
		return nil, err
	}
	proxy, err := p.store.ReadStaged(fProxy)
	if err != nil {
		return nil, err
	}
	ledData, err := p.store.ReadStaged(fLedger)
	if err != nil {
		return nil, err
	}
	led, err := manifest.Decode(bytes.NewReader(ledData))
	if err != nil {
		return nil, err
	}

	var minStart, maxEnd int64 = 1 << 62, 0
	var mediaBytes int64
	var pcm []int16
	var syncDiffs []int64
	for _, cm := range sync.Media {
		mediaBytes += int64(len(cm.Payload))
		rate := int64(audioRate)
		if cm.Track == trackVideo {
			rate = videoRate
		}
		syncDiffs = append(syncDiffs, cm.MediaNs-int64(cm.TS)*1_000_000_000/rate)
		if cm.Track == trackAudio {
			for i := 0; i+1 < len(cm.Payload); i += 2 {
				pcm = append(pcm, int16(binary.LittleEndian.Uint16(cm.Payload[i:])))
			}
		}
	}
	for _, e := range led.Entries {
		if e.Kind != manifest.KindMedia && e.Kind != manifest.KindHole {
			continue
		}
		if e.StartNs < minStart {
			minStart = e.StartNs
		}
		if e.EndNs > maxEnd {
			maxEnd = e.EndNs
		}
	}
	alignErrs := led.AlignErrors(func(e manifest.Entry) int64 {
		if int(e.ByteStart)+10 > len(proxy) {
			return e.StartNs
		}
		return int64(binary.LittleEndian.Uint64(proxy[e.ByteStart+2 : e.ByteStart+10]))
	})
	rms, clip := quality.PCM16Stats(pcm)
	actual := quality.Bitrate(mediaBytes, maxEnd-minStart)
	doc := qualityDoc{
		TargetBPS:       p.cfg.targetBPS,
		ActualBPS:       actual,
		DeltaPct:        quality.DeltaPct(actual, p.cfg.targetBPS),
		Recovered:       restore.Recovered,
		Unrecoverable:   restore.Unrecoverable,
		PCMSRmsDBFS:     rms,
		ClipPct:         clip,
		AVSyncP95Ms:     quality.SyncP95Ms(syncDiffs),
		ManifestAlignMs: quality.AlignMaxMs(alignErrs),
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return map[string][]byte{fQuality: body}, nil
}

// commitAndReport verifies staged outputs against the WAL, publishes them
// atomically and prints the delivery stats.
func (p *pipeline) commitAndReport() int {
	recs, err := p.wal.ReadAll()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wal: %v\n", err)
		return exitVerifyFail
	}
	for _, rec := range recs {
		if !p.verifyPayload(string(rec.Payload)) {
			fmt.Fprintf(os.Stderr, "staged verification failed at phase %s\n", rec.Phase)
			return exitVerifyFail
		}
	}
	files := map[string]string{}
	for staged, final := range finalNames {
		data, err := p.store.ReadStaged(staged)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read staged %s: %v\n", staged, err)
			return exitVerifyFail
		}
		files[final] = store.Hash(data)
	}
	doc, err := p.store.Commit(finalNames, files)
	if err != nil {
		fmt.Fprintf(os.Stderr, "commit: %v\n", err)
		return exitVerifyFail
	}
	if err := p.wal.Reset(); err != nil {
		fmt.Fprintf(os.Stderr, "wal reset: %v\n", err)
		return exitVerifyFail
	}
	printReports(p.store)
	return printStats(p.store, doc.SHA256)
}

func (p *pipeline) verifyPayload(payload string) bool {
	for _, line := range strings.Split(strings.TrimSpace(payload), "\n") {
		if line == "" {
			continue
		}
		name, sha, ok := strings.Cut(line, " ")
		if !ok || p.store.VerifyStaged(name, sha) != nil {
			return false
		}
	}
	return true
}

func printReports(st *store.Store) {
	data, err := st.ReadStaged(fIngest)
	if err != nil {
		return
	}
	var in ingestOut
	if gobLoad(data, &in) != nil {
		return
	}
	for _, r := range in.Reports {
		fmt.Fprintf(os.Stderr, "report: %s\n", r)
	}
}

func printStats(st *store.Store, commitSHA string) int {
	data, err := os.ReadFile(filepath.Join(st.Dir, "quality.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "read quality.json: %v\n", err)
		return exitVerifyFail
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return exitVerifyFail
	}
	doc["commit_sha256"] = commitSHA
	out, _ := json.MarshalIndent(doc, "", "  ")
	fmt.Println(string(out))
	return exitOK
}

// resume verifies an interrupted run and finishes delivery.
func resume(out string) int {
	st, err := store.OpenStore(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "store: %v\n", err)
		return exitInvalidArgs
	}
	cfgData, err := os.ReadFile(filepath.Join(st.Dir, "run.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "run.json: %v\n", err)
		return exitInvalidArgs
	}
	var rc struct {
		Seed      int64   `json:"seed"`
		Case      string  `json:"case"`
		TargetBPS float64 `json:"target_bps"`
	}
	if err := json.Unmarshal(cfgData, &rc); err != nil {
		fmt.Fprintf(os.Stderr, "run.json: %v\n", err)
		return exitInvalidArgs
	}
	cfg := &config{seed: rc.Seed, caseName: rc.Case, targetBPS: rc.TargetBPS, out: out, flipCRC: -1}
	p := &pipeline{cfg: cfg, store: st, wal: store.OpenWAL(filepath.Join(st.Dir, "wal.log"))}

	recs, err := p.wal.ReadAll()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wal: %v\n", err)
		return exitVerifyFail
	}
	if doc, _ := st.ReadDocument(); doc != nil {
		if err := st.VerifyDocument(doc); err != nil {
			fmt.Fprintf(os.Stderr, "commit: %v\n", err)
			return exitVerifyFail
		}
		printReports(st)
		return printStats(st, doc.SHA256)
	}
	// Roll back to the last valid phase boundary, then rerun.
	completed := 0
	for i, rec := range recs {
		if i >= len(phaseNames) || rec.Phase != phaseNames[i] || !p.verifyPayload(string(rec.Payload)) {
			rollback(p, i, recs[i:])
			break
		}
		completed++
	}
	next := "commit"
	if completed < len(phaseNames) {
		next = phaseNames[completed]
	}
	fmt.Fprintf(os.Stderr, "resume: %d phase(s) verified, rerunning from %s\n", completed, next)
	return p.execute(completed)
}

// rollback discards staged outputs of the tail records and truncates the
// log back to keep entries.
func rollback(p *pipeline, keep int, tail []store.Record) {
	for _, rec := range tail {
		for _, line := range strings.Split(strings.TrimSpace(string(rec.Payload)), "\n") {
			if name, _, ok := strings.Cut(line, " "); ok && name != "" {
				_ = p.store.Discard(name)
			}
		}
	}
	all, _ := p.wal.ReadAll()
	_ = p.wal.Reset()
	for i := 0; i < keep && i < len(all); i++ {
		_ = p.wal.Append(all[i])
	}
}
