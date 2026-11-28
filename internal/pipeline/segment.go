package pipeline

import (
	"relay/internal/clock"
	"relay/internal/fanout"
	"relay/internal/proof"
	"relay/internal/wavio"
)

// segmentize groups one layer's packets into 100 ms segments and hashes the
// concatenated payload of each. The final segment may be shorter; it is
// zero-padded to the padded length of a full interval so sender and receiver
// hash identical byte ranges for it.
func segmentize(k fanout.Kind, pkts []fanout.Packet, end int64, channels int, hash func(fanout.Kind, int64, int, []byte) uint64) []proof.Segment {
	bits := LayerBitDepth(k)
	var out []proof.Segment
	for start := int64(0); start < end; start += clock.KeyframeEvery {
		stop := start + clock.KeyframeEvery
		if stop > end {
			stop = end
		}
		var buf []byte
		for _, p := range pkts {
			if p.IsParity || p.Layer != k {
				continue
			}
			if p.RelayStart >= start && p.RelayStart < stop {
				buf = append(buf, p.Payload...)
			}
		}
		out = append(out, proof.Segment{
			Layer: k, Seq: uint64(len(out)), RelayStart: start, Frames: int(stop - start),
			BitDepth: bits, Hash: hash(k, start, bits, padSegment(buf, bits, stop-start, channels)),
		})
	}
	return out
}

// segmentizeBlocks hashes the receiver's decoded blocks for each 100 ms
// interval. Silence inserted for an unrecoverable hole hashes differently
// from the sender's payload, which is exactly what a segment mismatch should
// show.
func segmentizeBlocks(k fanout.Kind, blocks []wavio.Block, end int64, channels int) []proof.Segment {
	bits := LayerBitDepth(k)
	var out []proof.Segment
	for start := int64(0); start < end; start += clock.KeyframeEvery {
		stop := start + clock.KeyframeEvery
		if stop > end {
			stop = end
		}
		samples := make([]float64, 0, (stop-start)*4)
		for _, b := range blocks {
			from := b.RelayStart
			to := b.RelayStart + int64(b.Frames)
			if to <= start || from >= stop {
				continue
			}
			lo, hi := start, stop
			if from > lo {
				lo = from
			}
			if to < hi {
				hi = to
			}
			off := int(lo-from) * b.Channels
			n := int(hi-lo) * b.Channels
			samples = append(samples, b.Samples[off:off+n]...)
		}
		payload := fanout.Quantize(samples, bits)
		out = append(out, proof.Segment{
			Layer: k, Seq: uint64(len(out)), RelayStart: start, Frames: int(stop - start),
			BitDepth: bits, Hash: proof.Hash64(k, start, bits, padSegment(payload, bits, stop-start, channels)),
		})
	}
	return out
}

// padSegment zero-extends payload to exactly frames * channels * perSample
// bytes so a final short interval is compared over a fixed range and every
// channel's samples are covered by the hash.
func padSegment(payload []byte, bits int, frames int64, channels int) []byte {
	want := int(frames) * channels * bits / 8
	if want < 0 {
		want = 0
	}
	if len(payload) >= want {
		return payload[:want]
	}
	out := make([]byte, want)
	copy(out, payload)
	return out
}
