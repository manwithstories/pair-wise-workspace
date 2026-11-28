package main

// Pipeline phases 1-3: ingest (capture parse), restore (jitter + FEC),
// sync (clock mapping + commit watermark). Each phase stages its output and
// appends a WAL record so an interrupted run can roll back and rerun.

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"fieldpost/internal/jitter"
	"fieldpost/internal/metadata"
	ingest "fieldpost/internal/rtp"
	store "fieldpost/internal/store"
	"fieldpost/internal/timeline"
)

// staged file names per phase
const (
	fIngest     = "01-ingest.gob"
	fRestore    = "02-restore.gob"
	fSync       = "03-sync.gob"
	fEvents     = "03-events.jsonl"
	fQuarantine = "03-quarantine.jsonl"
	fProxy      = "04-proxy.bin"
	fLedger     = "04-ledger.json"
	fTimeline   = "04-timeline.jsonl"
	fQuality    = "05-quality.json"
)

const (
	trackAudio = 0
	trackVideo = 1
)

type pktRec struct {
	Kind      uint8 // 0=rtp 1=sender-report 2=rtcp-other
	SSRC      uint32
	Seq       uint16
	TS        uint32
	ArrivalNs int64
	Payload   []byte
	NTPNs     int64
	SRTS      uint32
}

type ingestOut struct {
	Packets []pktRec
	Reports []string
}

type mediaItem struct {
	Track     uint8
	ExtSeq    int64
	TS        uint32
	ArrivalNs int64
	Payload   []byte // nil = unrecoverable hole
	Recovered bool
}

type srAnchor struct {
	NTPNs int64
	TS    uint32
}

type restoreOut struct {
	Items         []mediaItem
	SRs           map[uint32]srAnchor
	Recovered     int
	Unrecoverable int
}

type committedMedia struct {
	Track     uint8
	TS        uint32
	MediaNs   int64
	Payload   []byte
	Recovered bool
}

type syncOut struct {
	Media      []committedMedia
	Events     []metadata.Event
	Quarantine []metadata.Event
}

type pipeline struct {
	cfg   *config
	store *store.Store
	wal   *store.WAL
}

func gobBytes(v any) []byte {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func gobLoad(data []byte, v any) error {
	return gob.NewDecoder(bytes.NewReader(data)).Decode(v)
}

// runPhase executes one phase, stages its outputs and appends the WAL
// record binding phase -> staged file hashes.
func (p *pipeline) runPhase(name string, fn func() (map[string][]byte, error)) error {
	files, err := fn()
	if err != nil {
		return err
	}
	var payload bytes.Buffer
	var total int64
	for _, n := range sortedKeys(files) {
		sha, err := p.store.Stage(n, files[n])
		if err != nil {
			return err
		}
		fmt.Fprintf(&payload, "%s %s\n", n, sha)
		total += int64(len(files[n]))
	}
	return p.wal.Append(store.Record{Phase: name, Offset: total, Payload: payload.Bytes()})
}

func sortedKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// phaseIngest reads capture.bin + index.bin, validates and parses records.
func (p *pipeline) phaseIngest() (map[string][]byte, error) {
	dir := p.store.Dir
	capture, err := os.ReadFile(filepath.Join(dir, "capture.bin"))
	if err != nil {
		return nil, err
	}
	var reports []string
	if idx, err := os.ReadFile(filepath.Join(dir, "index.bin")); err == nil {
		_, reps := ingest.ReadIndex(idx, int64(len(capture)))
		for _, r := range reps {
			reports = append(reports, r.Error())
		}
	}
	recs, reps := ingest.Scan(capture)
	for _, r := range reps {
		reports = append(reports, r.Error())
	}
	out := ingestOut{Reports: reports}
	media := 0
	for _, rec := range recs {
		pkt, err := ingest.Parse(rec)
		if err != nil {
			continue
		}
		pr := pktRec{
			SSRC: pkt.SSRC, Seq: pkt.Seq, TS: pkt.Timestamp,
			ArrivalNs: pkt.ArrivalNs, Payload: pkt.Payload,
			NTPNs: pkt.NTPNs, SRTS: pkt.SRTimestamp,
		}
		switch pkt.Kind {
		case ingest.KindRTP:
			pr.Kind = 0
			media++
		case ingest.KindRTCPSenderReport:
			pr.Kind = 1
		default:
			pr.Kind = 2
		}
		out.Packets = append(out.Packets, pr)
	}
	if media == 0 {
		return nil, timeline.ErrMediaHalt
	}
	return map[string][]byte{fIngest: gobBytes(out)}, nil
}

// chunksPerFrame derives the video packetization from the configured target.
func (p *pipeline) chunksPerFrame() int {
	frameBytes := int(p.cfg.targetBPS/8-audioRate*2) / 30
	return (frameBytes + videoChunk - 1) / videoChunk
}

// phaseRestore runs the jitter queues and FEC recovery.
func (p *pipeline) phaseRestore() (map[string][]byte, error) {
	data, err := p.store.ReadStaged(fIngest)
	if err != nil {
		return nil, err
	}
	var in ingestOut
	if err := gobLoad(data, &in); err != nil {
		return nil, err
	}
	out := restoreOut{SRs: make(map[uint32]srAnchor)}
	queues := map[uint32]*jitter.Queue{audioSSRC: jitter.New(), videoSSRC: jitter.New()}
	type ref struct {
		ssrc uint32
		pkt  pktRec
	}
	parity := map[uint16][]byte{}
	videoGot := map[int64]pktRec{}
	var audioItems, videoHoles []mediaItem
	drain := func(q *jitter.Queue, ssrc uint32, now int64) {
		for _, e := range q.Drain(now) {
			p.handleEntry(e, ssrc, &audioItems, &videoHoles, videoGot)
		}
	}
	for _, pkt := range in.Packets {
		switch {
		case pkt.Kind == 1:
			if _, ok := out.SRs[pkt.SSRC]; !ok {
				out.SRs[pkt.SSRC] = srAnchor{NTPNs: pkt.NTPNs, TS: pkt.SRTS}
			}
		case pkt.Kind == 0 && pkt.SSRC == fecSSRC:
			parity[pkt.Seq] = pkt.Payload
		case pkt.Kind == 0 && (pkt.SSRC == audioSSRC || pkt.SSRC == videoSSRC):
			rate := int64(audioRate)
			if pkt.SSRC == videoSSRC {
				rate = videoRate
			}
			sendNs := int64(pkt.TS) * 1_000_000_000 / rate
			q := queues[pkt.SSRC]
			q.Push(pkt.Seq, sendNs, pkt.ArrivalNs, pkt)
			drain(q, pkt.SSRC, pkt.ArrivalNs)
		}
	}
	for ssrc, q := range queues {
		for _, e := range q.Flush() {
			p.handleEntry(e, ssrc, &audioItems, &videoHoles, videoGot)
		}
	}
	out.Items = append(out.Items, audioItems...)
	out.Items = append(out.Items, p.recoverVideo(videoGot, parity, videoHoles, &out)...)
	if len(out.Items) == 0 {
		return nil, timeline.ErrMediaHalt
	}
	return map[string][]byte{fRestore: gobBytes(out)}, nil
}
