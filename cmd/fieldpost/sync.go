package main

// Restore helpers and phase 3 (sync): rational clock mapping from Sender
// Reports, shared commit watermark, event commit/quarantine.

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"

	"fieldpost/internal/jitter"
	"fieldpost/internal/metadata"
	"fieldpost/internal/recovery"
	barrier "fieldpost/internal/sync"
	"fieldpost/internal/timeline"
)

// handleEntry folds one drained jitter entry into the restore state.
func (p *pipeline) handleEntry(e jitter.Entry, ssrc uint32, audioItems, videoHoles *[]mediaItem, videoGot map[int64]pktRec) {
	track := uint8(trackAudio)
	if ssrc == videoSSRC {
		track = trackVideo
	}
	if e.Lost {
		item := mediaItem{Track: track, ExtSeq: e.ExtSeq}
		if track == trackAudio {
			item.TS = uint32(e.ExtSeq * audioSamplesPerPkt)
			*audioItems = append(*audioItems, item)
		} else {
			*videoHoles = append(*videoHoles, item)
		}
		return
	}
	pkt := e.Value.(pktRec)
	if track == trackAudio {
		*audioItems = append(*audioItems, mediaItem{
			Track: track, ExtSeq: e.ExtSeq, TS: pkt.TS,
			ArrivalNs: pkt.ArrivalNs, Payload: pkt.Payload,
		})
	} else {
		videoGot[e.ExtSeq] = pkt
	}
}

// recoverVideo applies XOR FEC per group and builds the video item list.
func (p *pipeline) recoverVideo(got map[int64]pktRec, parity map[uint16][]byte, holes []mediaItem, out *restoreOut) []mediaItem {
	cpf := int64(p.chunksPerFrame())
	maxExt := int64(-1)
	for ext := range got {
		if ext > maxExt {
			maxExt = ext
		}
	}
	for _, h := range holes {
		if h.ExtSeq > maxExt {
			maxExt = h.ExtSeq
		}
	}
	var items []mediaItem
	for g := int64(0); g*fecGroupSize <= maxExt; g++ {
		start := g * fecGroupSize
		gotMap := map[int64][]byte{}
		tsByExt := map[int64]uint32{}
		arrByExt := map[int64]int64{}
		for i := int64(0); i < fecGroupSize; i++ {
			if pkt, ok := got[start+i]; ok {
				gotMap[start+i] = pkt.Payload
				tsByExt[start+i] = pkt.TS
				arrByExt[start+i] = pkt.ArrivalNs
			}
		}
		res := recovery.RecoverGroup(start, fecGroupSize, parity[uint16(g)], gotMap)
		out.Recovered += len(res.Recovered)
		out.Unrecoverable += len(res.Unrecoverable)
		for i := int64(0); i < fecGroupSize; i++ {
			ext := start + i
			if ext > maxExt {
				break
			}
			item := mediaItem{Track: trackVideo, ExtSeq: ext}
			switch {
			case res.Payloads[i] != nil && gotMap[ext] != nil:
				// Original packet: timestamp kept verbatim, never overwritten.
				item.TS = tsByExt[ext]
				item.ArrivalNs = arrByExt[ext]
				item.Payload = res.Payloads[i]
			case res.Payloads[i] != nil:
				item.TS = uint32(ext / cpf * (videoRate / 30))
				item.Payload = res.Payloads[i]
				item.Recovered = true
			default:
				item.TS = uint32(ext / cpf * (videoRate / 30)) // hole keeps its time slot
			}
			items = append(items, item)
		}
	}
	return items
}

// clockMaps builds rational clock maps from the first Sender Report anchors.
func clockMaps(srs map[uint32]srAnchor) (audio, video, meta timeline.ClockMap) {
	mk := func(ssrc uint32, rate int64) timeline.ClockMap {
		a := srs[ssrc]
		return timeline.MapSenderReport(a.NTPNs-baseUnixNs, a.TS, rate)
	}
	return mk(audioSSRC, audioRate), mk(videoSSRC, videoRate), mk(metaSSRC, videoRate)
}

// phaseSync maps every track onto the shared timeline and runs the barrier.
func (p *pipeline) phaseSync() (map[string][]byte, error) {
	data, err := p.store.ReadStaged(fRestore)
	if err != nil {
		return nil, err
	}
	var in restoreOut
	if err := gobLoad(data, &in); err != nil {
		return nil, err
	}
	srcEvents, err := os.ReadFile(filepath.Join(p.store.Dir, "events-src.jsonl"))
	if err != nil {
		return nil, err
	}
	events, err := metadata.DecodeJSONL(bytes.NewReader(srcEvents))
	if err != nil {
		return nil, err
	}
	audioMap, videoMap, metaMap := clockMaps(in.SRs)

	out := syncOut{}
	for _, it := range in.Items {
		cm := committedMedia{Track: it.Track, TS: it.TS, Payload: it.Payload, Recovered: it.Recovered}
		if it.Track == trackAudio {
			cm.MediaNs = audioMap.Map(int64(it.TS))
		} else {
			cm.MediaNs = videoMap.Map(int64(it.TS))
		}
		out.Media = append(out.Media, cm)
	}
	sort.SliceStable(out.Media, func(i, j int) bool {
		if out.Media[i].MediaNs != out.Media[j].MediaNs {
			return out.Media[i].MediaNs < out.Media[j].MediaNs
		}
		return out.Media[i].Track < out.Media[j].Track
	})

	bar := barrier.New()
	bar.Register("audio", 150_000_000)
	bar.Register("video", 150_000_000)
	bar.Register("meta", 150_000_000)
	// Merge media arrivals and event arrivals in capture order.
	type arrival struct {
		ns    int64
		media *committedMedia
		event *metadata.Event
	}
	var arrivals []arrival
	for i := range out.Media {
		arrivals = append(arrivals, arrival{ns: out.Media[i].MediaNs, media: &out.Media[i]})
	}
	for i := range events {
		arrivals = append(arrivals, arrival{ns: events[i].ArrivalNs, event: &events[i]})
	}
	sort.SliceStable(arrivals, func(i, j int) bool { return arrivals[i].ns < arrivals[j].ns })
	for _, a := range arrivals {
		if a.media != nil {
			name := "audio"
			if a.media.Track == trackVideo {
				name = "video"
			}
			bar.Advance(name, a.media.MediaNs)
			out.Events = append(out.Events, drainEvents(bar)...)
			continue
		}
		ev := *a.event
		ev.TimeNs = metaMap.Map(ev.SrcTS)
		// The metadata track's frontier is its arrival progress on the
		// shared timeline, so a late-arriving event cannot hold the
		// watermark back and is quarantined once the watermark has
		// passed its timestamp.
		bar.Advance("meta", a.ns)
		bar.SubmitEvent(ev.TimeNs, ev)
		out.Events = append(out.Events, drainEvents(bar)...)
	}
	for _, fev := range bar.Flush() {
		out.Events = append(out.Events, fev.Value.(metadata.Event))
	}
	for _, q := range bar.Quarantine {
		out.Quarantine = append(out.Quarantine, q.Value.(metadata.Event))
	}
	var evBuf, qBuf bytes.Buffer
	if err := metadata.EncodeJSONL(&evBuf, out.Events); err != nil {
		return nil, err
	}
	if err := metadata.EncodeJSONL(&qBuf, out.Quarantine); err != nil {
		return nil, err
	}
	return map[string][]byte{
		fSync:       gobBytes(out),
		fEvents:     evBuf.Bytes(),
		fQuarantine: qBuf.Bytes(),
	}, nil
}

func drainEvents(bar *barrier.Barrier) []metadata.Event {
	var out []metadata.Event
	for _, ev := range bar.DrainCommitted() {
		out = append(out, ev.Value.(metadata.Event))
	}
	return out
}
