package pipeline

import (
	"testing"

	"relay/internal/fanin"
	"relay/internal/fanout"
	"relay/internal/link"
	"relay/internal/proof"
	"relay/internal/wavio"
)

// A link that drops two packets from the same parity group leaves a hole that
// FEC cannot repair. The segment hash must then disagree and a gap must be
// counted, proving the hash check and gap accounting are live rather than
// trivially satisfied.
func TestUnrecoverableLossBreaksSegmentHash(t *testing.T) {
	layer := fanout.KindHigh
	bits := LayerBitDepth(layer)
	chans := 2
	var all []fanout.Packet
	enc, _ := fanout.NewEncoder(layer, bits)
	total := int64(0)
	for i := 0; i < 12; i++ {
		b := wavio.Block{StartFrame: total, RelayStart: total, Frames: 4800, Channels: chans,
			Samples: make([]float64, 4800*chans)}
		for j := range b.Samples {
			b.Samples[j] = 0.2
		}
		ps, err := enc.Encode(b)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, ps...)
		total += 4800
	}
	all = append(all, enc.Close()...)

	// Drop the two data packets of group 1 by hand, keeping parity.
	var kept []fanout.Packet
	for _, p := range all {
		if !p.IsParity && (p.Seq == 5 || p.Seq == 6) {
			continue
		}
		kept = append(kept, p)
	}

	j, _ := fanin.NewJoiner(fanin.Config{Kind: layer, BitDepth: bits, Channels: chans, ExpectedEnd: total})
	for _, p := range kept {
		if err := j.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	jr, err := j.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if jr.Stats.Gaps == 0 {
		t.Fatal("expected an unrecoverable gap")
	}
	if jr.Stats.Recovered != 0 {
		t.Fatalf("recovered %d packets from a two-loss group", jr.Stats.Recovered)
	}

	sent := segmentize(layer, all, total, chans, hashForTest)
	recv := segmentizeBlocks(layer, jr.Blocks, total, chans)
	var mismatched int
	for i := range sent {
		if sent[i].Hash != recv[i].Hash {
			mismatched++
		}
	}
	if mismatched == 0 {
		t.Fatal("segment hash did not detect an unrecoverable hole")
	}
	// And the link must still deliver the surviving packets.
	ds, rep, err := link.Simulate(kept, link.Profile{Seed: 1})
	if err != nil || len(ds) != len(kept) || rep.Delivered != len(kept) {
		t.Fatalf("clean link lost packets: %d/%d", len(ds), len(kept))
	}
}

func hashForTest(k fanout.Kind, start int64, bits int, payload []byte) uint64 {
	return proof.Hash64(k, start, bits, payload)
}

// The segment hash must cover every channel, not just the first. Mutating a
// sample on the last channel must change the hash.
func TestSegmentHashCoversAllChannels(t *testing.T) {
	layer := fanout.KindHigh
	bits := LayerBitDepth(layer)
	chans := 4
	payload := make([]float64, 4800*chans)
	for i := range payload {
		payload[i] = 0.1
	}
	mk := func(samples []float64) []fanout.Packet {
		e, _ := fanout.NewEncoder(layer, bits)
		ps, _ := e.Encode(wavio.Block{StartFrame: 0, RelayStart: 0, Frames: 4800, Channels: chans, Samples: samples})
		return append(ps, e.Close()...)
	}
	base := segmentize(layer, mk(payload), 4800, chans, proof.Hash64)
	mutated := append([]float64(nil), payload...)
	mutated[4799*chans+3] = 0.9 // last frame, last channel
	alt := segmentize(layer, mk(mutated), 4800, chans, proof.Hash64)
	if base[0].Hash == alt[0].Hash {
		t.Fatal("hash ignored a change on the last channel")
	}
}
