package main

// Capture assembly and damage application for the demo generator.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"fieldpost/internal/metadata"
	"fieldpost/internal/recovery"
	ingest "fieldpost/internal/rtp"
)

// generate builds the capture, its index and the source event list, then
// applies the damage selected by cfg. All outputs are deterministic.
func generate(cfg *config) (capture, index, events []byte, err error) {
	r := newRNG(cfg.seed)
	var recs []rawRecord
	order := 0
	add := func(arrival int64, payload []byte) {
		recs = append(recs, rawRecord{arrival: arrival, payload: payload, order: order})
		order++
	}
	jitter := func() int64 { return r.intn(16001) - 8000 } // +-8 ms in microseconds

	// Audio: 200 packets of 20 ms PCM16.
	for i := 0; i < audioPktCount; i++ {
		mediaNs := int64(i) * 20_000_000
		arr := mediaNs + 20_000_000 + jitter()*1000
		add(arr, rtpBytes(uint16(i), uint32(i*audioSamplesPerPkt), audioSSRC, pcmSine(i)))
	}

	// Video: frames sized so audio+video hits the target bitrate.
	frameBytes := int(cfg.targetBPS/8-audioRate*2) / 30
	if frameBytes < videoChunk {
		return nil, nil, nil, fmt.Errorf("target-bps too low for video track")
	}
	chunksPerFrame := (frameBytes + videoChunk - 1) / videoChunk
	var videoPayloads [][]byte
	for f := 0; f < videoFrames; f++ {
		frame := videoFrame(r, frameBytes)
		for c := 0; c < chunksPerFrame; c++ {
			end := (c + 1) * videoChunk
			if end > len(frame) {
				end = len(frame)
			}
			videoPayloads = append(videoPayloads, frame[c*videoChunk:end])
		}
	}
	// FEC parity per group of fecGroupSize video packets.
	type parityRec struct {
		group   int
		payload []byte
	}
	var parities []parityRec
	for g := 0; g*fecGroupSize < len(videoPayloads); g++ {
		end := (g + 1) * fecGroupSize
		if end > len(videoPayloads) {
			end = len(videoPayloads)
		}
		parities = append(parities, parityRec{g, recovery.BuildParity(uint16(g*fecGroupSize), videoPayloads[g*fecGroupSize:end])})
	}
	// Emit video packets with drops, reorder and duplicates.
	dropped := map[int]bool{}
	for d := cfg.dropStart; d < cfg.dropStart+cfg.dropLen; d++ {
		dropped[d] = true
	}
	for v := 0; v < len(videoPayloads); v++ {
		if dropped[v] {
			continue
		}
		frame := v / chunksPerFrame
		mediaNs := int64(frame) * durationNs / videoFrames
		arr := mediaNs + 20_000_000 + jitter()*1000
		if v%37 == 0 {
			arr += 25_000_000 // arrival spike
		}
		if v%53 == 0 && v+1 < len(videoPayloads) && !dropped[v+1] {
			arr += 2_000_000 // emitted after its successor: reorder
		}
		ts := uint32(frame * (videoRate / 30))
		add(arr, rtpBytes(uint16(v), ts, videoSSRC, videoPayloads[v]))
		if v%127 == 0 {
			add(arr+3_000_000, rtpBytes(uint16(v), ts, videoSSRC, videoPayloads[v]))
		}
	}
	for _, p := range parities {
		lastMedia := int64((p.group*fecGroupSize)/chunksPerFrame) * durationNs / videoFrames
		add(lastMedia+30_000_000+jitter()*1000, rtpBytes(uint16(p.group), 0, fecSSRC, p.payload))
	}
	// RTCP Sender Reports: one per track per second.
	for k := 0; k < 4; k++ {
		ns := baseUnixNs + int64(k)*1_000_000_000
		arr := int64(k)*1_000_000_000 + 5_000_000 + jitter()*1000
		add(arr, senderReport(audioSSRC, ns, uint32(k*audioRate)))
		add(arr, senderReport(videoSSRC, ns, uint32(k*videoRate)))
		add(arr, senderReport(metaSSRC, ns, uint32(k*videoRate)))
	}

	sort.SliceStable(recs, func(i, j int) bool { return recs[i].arrival < recs[j].arrival })
	var capBuf []byte
	for _, rec := range recs {
		capBuf = ingest.AppendRecord(capBuf, rec.arrival, rec.payload)
	}
	parsed, _ := ingest.Scan(capBuf)
	index = ingest.BuildIndex(parsed)

	events, err = genEvents()
	if err != nil {
		return nil, nil, nil, err
	}
	capture = applyDamage(cfg, capBuf, &index)
	return capture, index, events, nil
}

// genEvents builds the source metadata event list on the meta90k clock.
func genEvents() ([]byte, error) {
	mk := func(track, kind string, tNs, durNs int64, payload string) metadata.Event {
		return metadata.Event{
			Track: track, Kind: kind, SrcClock: "meta90k",
			SrcTS: tNs * videoRate / 1_000_000_000, DurNs: durNs,
			ArrivalNs: tNs + 100_000_000, Payload: payload,
		}
	}
	var evs []metadata.Event
	for i := 0; i < 8; i++ {
		evs = append(evs, mk("subs", metadata.KindCaption, int64(i)*500_000_000, 480_000_000,
			fmt.Sprintf("cue %d", i)))
	}
	evs = append(evs, mk("video", metadata.KindChapter, 0, 0, "opening"))
	evs = append(evs, mk("video", metadata.KindChapter, 2_000_000_000, 0, "main"))
	evs = append(evs, mk("video", metadata.KindID3, 1_000_000_000, 0, "PRIV:fieldpost"))
	evs = append(evs, mk("video", metadata.KindEMSG, 1_500_000_000, 0, "urn:fieldpost:emsg"))
	for k := 0; k < 4; k++ {
		evs = append(evs, mk("video", metadata.KindSEI, int64(k)*1_000_000_000+250_000_000, 0,
			fmt.Sprintf("sei-%d", k)))
	}
	// One event arrives far too late and must be quarantined.
	late := mk("subs", metadata.KindCaption, 400_000_000, 200_000_000, "late cue")
	late.ArrivalNs = 3_950_000_000
	evs = append(evs, late)

	var buf bytes.Buffer
	if err := metadata.EncodeJSONL(&buf, evs); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// applyDamage corrupts the capture and index per cfg and returns the
// (possibly truncated) capture.
func applyDamage(cfg *config, capture []byte, index *[]byte) []byte {
	if cfg.flipCRC >= 0 {
		pos := 0
		for i := 0; i <= cfg.flipCRC && pos+ingest.HeaderLen() <= len(capture); i++ {
			n := int(binary.LittleEndian.Uint32(capture[pos : pos+4]))
			if i == cfg.flipCRC {
				capture[pos+12] ^= 0xFF // CRC field
				break
			}
			pos += ingest.HeaderLen() + n
		}
	}
	if cfg.truncateTail > 0 && cfg.truncateTail < len(capture) {
		capture = capture[:len(capture)-cfg.truncateTail]
	}
	if cfg.indexTail > 0 && cfg.indexTail < len(*index) {
		*index = (*index)[:len(*index)-cfg.indexTail]
	}
	return capture
}
