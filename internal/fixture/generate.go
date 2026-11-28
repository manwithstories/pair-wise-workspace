// Package fixture generates self-contained sample batches with a fixed
// seed: a clean reference MPEG-TS, an RTP trace carrying it with injected
// faults (duplicates, reordering, burst loss, sawtooth bandwidth, truncated
// datagrams), a bounded local repair record and a supplier manifest.
package fixture

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"

	"bcast/internal/fault"
	"bcast/internal/ingest"
)

// Options controls fixture generation.
type Options struct {
	Seed         int64
	Dir          string
	Faults       []string // duplicate,reorder,burst-loss,burst-loss-large,bandwidth-saw,truncated,bad-duration
	DurationSec  float64  // default 4
	AudioRate    int      // 44100, 48000 or 96000; default 48000
	VideoBitrate int      // default 1.3 Mbps
	AudioBitrate int      // default 160 kbps
	AudioCodec   string   // "aac" (default) or "mp3" (unsupported-codec fixture)
}

// Result locates the generated artifacts and reports injected fault counts.
type Result struct {
	TSPath               string
	TracePath            string
	RepairPath           string
	SupplierManifestPath string
	DurationUs           int64
	Stats                map[string]int
}

// SupplierManifest is the delivery note accompanying a trace; the pipeline
// cross-checks it against the probed container.
type SupplierManifest struct {
	DurationUs int64    `json:"duration_us"`
	Tracks     []string `json:"tracks"`
}

func (o *Options) defaults() {
	if o.DurationSec <= 0 {
		o.DurationSec = 4
	}
	if o.AudioRate == 0 {
		o.AudioRate = 48000
	}
	if o.VideoBitrate == 0 {
		o.VideoBitrate = 1_300_000
	}
	if o.AudioBitrate == 0 {
		o.AudioBitrate = 160_000
	}
}

func (o Options) has(f string) bool {
	for _, x := range o.Faults {
		if x == f {
			return true
		}
	}
	return false
}

// repairCap is the maximum number of lost packets the local repair record
// can hold; larger bursts are unrecoverable by design.
const repairCap = 4

// Generate builds the full fixture set.
func Generate(o Options) (*Result, error) {
	o.defaults()
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, fault.Wrap(fault.KindIO, "fixture", err, "fixture dir")
	}
	rng := rand.New(rand.NewSource(o.Seed))
	res := &Result{Stats: map[string]int{}}

	// 1. Clean reference TS.
	res.TSPath = filepath.Join(o.Dir, "reference.ts")
	enc, err := encodeTS(res.TSPath, o)
	if err != nil {
		return nil, err
	}
	res.DurationUs = enc.durationUs

	// 2. RTP trace with faults.
	tsBytes, err := os.ReadFile(res.TSPath)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "fixture", err, "read reference")
	}
	res.TracePath = filepath.Join(o.Dir, "delivery.rtp")
	repair, err := packetize(res.TracePath, tsBytes, o, rng, res.Stats)
	if err != nil {
		return nil, err
	}

	// 3. Bounded repair record.
	res.RepairPath = filepath.Join(o.Dir, "repair.bin")
	if err := writeRepairRecord(res.RepairPath, repair); err != nil {
		return nil, err
	}

	// 4. Supplier manifest (optionally with a wrong duration).
	declared := res.DurationUs
	if o.has("bad-duration") {
		declared = declared * 3 / 2
		res.Stats["bad_duration"] = 1
	}
	res.SupplierManifestPath = filepath.Join(o.Dir, "supplier_manifest.json")
	sm := SupplierManifest{DurationUs: declared, Tracks: []string{"h264", "aac"}}
	b, _ := json.MarshalIndent(sm, "", "  ")
	if err := os.WriteFile(res.SupplierManifestPath, b, 0o644); err != nil {
		return nil, fault.Wrap(fault.KindIO, "fixture", err, "supplier manifest")
	}
	return res, nil
}

// packetize chunks the TS into RTP payloads and writes the trace, applying
// the configured faults. It returns the lost packets eligible for repair.
func packetize(tracePath string, ts []byte, o Options, rng *rand.Rand, stats map[string]int) ([]repairEntry, error) {
	f, err := os.Create(tracePath)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "fixture", err, "create trace")
	}
	defer f.Close()
	w, err := ingest.NewTraceWriter(f)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "fixture", err, "trace header")
	}

	const payloadSize = 7 * 188 // 7 TS packets per RTP datagram
	var payloads [][]byte
	for off := 0; off < len(ts); off += payloadSize {
		end := off + payloadSize
		if end > len(ts) {
			end = len(ts)
		}
		payloads = append(payloads, ts[off:end])
	}

	baseSeq := uint16(rng.Intn(30000))
	ssrc := uint32(0x1badb000 | uint32(rng.Intn(256)))
	n := len(payloads)

	// Choose fault positions deterministically from the seed.
	dupAt := map[int]bool{}
	if o.has("duplicate") {
		dupAt = choosePositions(rng, n, max(1, n/50))
	}
	reorderAt := map[int]bool{}
	if o.has("reorder") {
		reorderAt = choosePositions(rng, n, max(1, n/50))
	}
	burstStart, burstLen := -1, 0
	switch {
	case o.has("burst-loss-large"):
		burstLen = 8
	case o.has("burst-loss"):
		burstLen = 2
	}
	if burstLen > 0 && n > burstLen+10 {
		burstStart = 10 + rng.Intn(n-burstLen-10)
	}
	truncAt := -1
	if o.has("truncated") && n > 20 {
		truncAt = 5 + rng.Intn(n-10)
	}

	var repair []repairEntry
	skip := map[int]bool{}
	for i := burstStart; i >= 0 && i < burstStart+burstLen; i++ {
		skip[i] = true
		repair = append(repair, repairEntry{seq: baseSeq + uint16(i), payload: payloads[i]})
	}
	stats["burst_missing"] = burstLen

	var arrival int64
	pkt := func(i int) ingest.Packet {
		p := ingest.Packet{Seq: baseSeq + uint16(i), Timestamp: uint32(i) * 3000,
			SSRC: ssrc, Payload: payloads[i], ArrivalUs: arrival}
		if o.has("bandwidth-saw") {
			arrival += 20000 + int64(i%25)*4000 // sawtooth bandwidth profile
		} else {
			arrival += 40000
		}
		return p
	}
	emit := func(i int) error { return w.Write(pkt(i)) }

	emitted := make([]bool, n)
	for i := 0; i < n; i++ {
		if emitted[i] || skip[i] {
			continue
		}
		if i == truncAt {
			raw := pkt(i).Marshal()
			if err := w.WriteRaw(arrival, raw[:8]); err != nil { // truncated datagram
				return nil, fault.Wrap(fault.KindIO, "fixture", err, "write truncated")
			}
			emitted[i] = true
			stats["truncated"] = 1
			continue
		}
		if reorderAt[i] && i+1 < n && !skip[i+1] && !emitted[i+1] {
			if err := emit(i + 1); err != nil {
				return nil, err
			}
			emitted[i+1] = true
			stats["reordered_packets"]++
		}
		if dupAt[i] {
			if err := emit(i); err != nil { // same sequence number twice
				return nil, err
			}
			stats["duplicate_packets"]++
		}
		if err := emit(i); err != nil {
			return nil, err
		}
		emitted[i] = true
	}
	return repair, nil
}

// choosePositions picks up to k deterministic pseudo-random positions.
func choosePositions(rng *rand.Rand, n, k int) map[int]bool {
	out := make(map[int]bool)
	if n <= 0 {
		return out
	}
	for len(out) < k {
		out[rng.Intn(n)] = true
	}
	return out
}

// repairEntry is one lost packet eligible for the local repair record.
type repairEntry struct {
	seq     uint16
	payload []byte
}

// writeRepairRecord stores up to repairCap lost packets with their wire
// sequence numbers.
func writeRepairRecord(path string, repair []repairEntry) error {
	f, err := os.Create(path)
	if err != nil {
		return fault.Wrap(fault.KindIO, "fixture", err, "create repair record")
	}
	defer f.Close()
	if _, err := f.Write([]byte(ingest.RepairMagic)); err != nil {
		return err
	}
	n := min(len(repair), repairCap)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(n))
	if _, err := f.Write(hdr[:]); err != nil {
		return err
	}
	for i := 0; i < n; i++ {
		var eh [4]byte
		binary.BigEndian.PutUint16(eh[0:2], repair[i].seq)
		binary.BigEndian.PutUint16(eh[2:4], uint16(len(repair[i].payload)))
		if _, err := f.Write(eh[:]); err != nil {
			return err
		}
		if _, err := f.Write(repair[i].payload); err != nil {
			return err
		}
	}
	return nil
}

// SupplierDuration reads the declared duration from a supplier manifest.
func SupplierDuration(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, fault.Wrap(fault.KindIO, "fixture", err, "read supplier manifest")
	}
	var sm SupplierManifest
	if err := json.Unmarshal(b, &sm); err != nil {
		return 0, fault.Wrap(fault.KindCorrupt, "fixture", err, "parse supplier manifest")
	}
	if sm.DurationUs <= 0 {
		return 0, fault.New(fault.KindCorrupt, "fixture", -1, -1,
			fmt.Sprintf("supplier declares non-positive duration %d", sm.DurationUs))
	}
	return sm.DurationUs, nil
}
