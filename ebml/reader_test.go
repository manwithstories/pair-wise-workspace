package ebml

import (
	"bytes"
	"io"
	"testing"

	"github.com/clearliu/archivectl/clock"
)

// ---- in-test EBML fixture builders (fixtures are generated in Go code) ----

func elem(id ElementID, payload []byte) []byte {
	var b bytes.Buffer
	b.Write(idBytes(uint32(id)))
	b.Write(EncodeVINT(uint64(len(payload))))
	b.Write(payload)
	return b.Bytes()
}

func elemUnknown(id ElementID, payload []byte) []byte {
	var b bytes.Buffer
	b.Write(idBytes(uint32(id)))
	b.Write(EncodeUnknownVINT(4))
	b.Write(payload)
	return b.Bytes()
}

func idBytes(id uint32) []byte {
	switch {
	case id&0xFF000000 != 0:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id&0x00FF0000 != 0:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id&0x0000FF00 != 0:
		return []byte{byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id)}
	}
}

func uintBE(v uint64, width int) []byte {
	out := make([]byte, width)
	for i := width - 1; i >= 0; i-- {
		out[i] = byte(v)
		v >>= 8
	}
	return out
}

// simpleBlock builds a SimpleBlock payload: track VINT, int16 tc, flags, data.
func simpleBlock(track uint64, tc int16, keyframe bool, data []byte) []byte {
	var b bytes.Buffer
	b.Write(EncodeVINT(track))
	b.WriteByte(byte(uint16(tc) >> 8))
	b.WriteByte(byte(uint16(tc)))
	flags := byte(0)
	if keyframe {
		flags = 0x80
	}
	b.WriteByte(flags)
	b.Write(data)
	return b.Bytes()
}

// buildSegment assembles a minimal Matroska-like segment with an Info,
// one Cluster containing interleaved blocks on two tracks.
func buildSegment(unknownLen bool) []byte {
	info := elem(IDTimecodeScale, uintBE(1_000_000, 4))
	infoElem := elem(IDSegmentInfo, info)

	var cluster bytes.Buffer
	cluster.Write(elem(IDTimecode, uintBE(0, 2)))
	cluster.Write(elem(IDSimpleBlock, simpleBlock(1, 0, true, []byte("video-key-0"))))
	cluster.Write(elem(IDSimpleBlock, simpleBlock(2, 5, false, []byte("audio-0"))))
	cluster.Write(elem(IDSimpleBlock, simpleBlock(1, 40, false, []byte("video-p-1"))))
	cluster.Write(elem(IDSimpleBlock, simpleBlock(1, 1000, true, []byte("video-key-1"))))
	clusterElem := elem(IDCluster, cluster.Bytes())

	body := append(infoElem, clusterElem...)
	if unknownLen {
		return elemUnknown(IDSegment, body)
	}
	return elem(IDSegment, body)
}

func TestVINTRoundTrip(t *testing.T) {
	cases := []uint64{0, 1, 0x7e, 0x7f, 0x80, 0x3ffe, 0x3fff, 1 << 28, 1 << 40}
	for _, v := range cases {
		enc := EncodeVINT(v)
		dec, err := DecodeVINT(enc)
		if err != nil {
			t.Fatalf("decode %d: %v", v, err)
		}
		if dec.Value != v || dec.Width != len(enc) || dec.Unknown {
			t.Fatalf("round trip mismatch for %d: %+v", v, dec)
		}
	}
	// A 4-octet all-ones marker must decode as unknown length.
	u := DecodeVINTMust(EncodeUnknownVINT(4))
	if !u.Unknown || u.Width != 4 {
		t.Fatalf("unknown VINT not recognized: %+v", u)
	}
	// A single 0xFF is likewise the width-1 unknown marker.
	one := DecodeVINTMust([]byte{0xff})
	if !one.Unknown || one.Width != 1 {
		t.Fatalf("width-1 unknown VINT not recognized: %+v", one)
	}
}

func DecodeVINTMust(b []byte) VINT {
	v, err := DecodeVINT(b)
	if err != nil {
		panic(err)
	}
	return v
}

func TestParseKnownLengthSegment(t *testing.T) {
	r, err := NewReader(bytes.NewReader(buildSegment(false)), -1)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Walk(WalkConfig{}, nil)
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if sum.TimecodeScale != 1_000_000 {
		t.Fatalf("scale = %d", sum.TimecodeScale)
	}
	if len(sum.Blocks) != 4 {
		t.Fatalf("block count = %d, want 4", len(sum.Blocks))
	}
	if len(sum.KeyframeTimes) != 2 {
		t.Fatalf("keyframes = %d, want 2", len(sum.KeyframeTimes))
	}
	// First keyframe at t=0, second at cluster 0 + 1000ms = 1e9 ns.
	if sum.KeyframeTimes[1] != clock.Nanosecond(1_000_000_000) {
		t.Fatalf("second keyframe at %d", sum.KeyframeTimes[1])
	}
	if got := sum.Blocks[1].Track; got != 2 {
		t.Fatalf("interleaved track = %d, want 2", got)
	}
}

func TestUnknownLengthParentWalksToBoundary(t *testing.T) {
	r, err := NewReader(bytes.NewReader(buildSegment(true)), -1)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Walk(WalkConfig{}, nil)
	if err != nil {
		t.Fatalf("unknown-length segment should walk to EOF: %v", err)
	}
	if len(sum.Blocks) != 4 {
		t.Fatalf("blocks = %d", len(sum.Blocks))
	}
}

func TestTruncationReportsFirstMissingOffset(t *testing.T) {
	// Known-length segment whose final block payload is physically cut.
	// The block header still declares a concrete payload length, so the
	// bounded read reports the physical EOF as the first missing offset.
	full := buildSegment(false)
	cutAt := len(full) - 3
	truncated := full[:cutAt]
	r, err := NewReader(bytes.NewReader(truncated), int64(cutAt))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Walk(WalkConfig{}, nil)
	f := clock.AsFault(err)
	if f == nil || f.Class != clock.FaultInvalidInput {
		t.Fatalf("want invalid-input fault, got %v", err)
	}
	if f.FirstMissingOffset() != int64(cutAt) {
		t.Fatalf("first missing offset = %d, want physical EOF %d", f.FirstMissingOffset(), cutAt)
	}
}

func TestChildOverflowRejectedAtParentBoundary(t *testing.T) {
	// Declare a block payload larger than the enclosing cluster.
	bad := simpleBlock(1, 0, true, []byte("x"))
	cluster := elem(IDTimecode, uintBE(0, 2))
	// Hand-craft a SimpleBlock header claiming 200 bytes but providing 4.
	var bogus bytes.Buffer
	bogus.Write(idBytes(uint32(IDSimpleBlock)))
	bogus.Write(EncodeVINT(200))
	bogus.Write(bad[:4])
	clusterElem := elem(IDCluster, append(cluster, bogus.Bytes()...))
	segment := elem(IDSegment, clusterElem)
	r, err := NewReader(bytes.NewReader(segment), -1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Walk(WalkConfig{}, nil)
	if clock.AsFault(err) == nil {
		t.Fatal("expected boundary fault, got nil")
	}
}

func TestObserveFeedsNormalizedEvents(t *testing.T) {
	r, err := NewReader(bytes.NewReader(buildSegment(false)), -1)
	if err != nil {
		t.Fatal(err)
	}
	tl := clock.NewTimeline()
	if _, err := r.Walk(WalkConfig{}, tl.Observe); err != nil {
		t.Fatal(err)
	}
	if tl.TrackCount() != 2 {
		t.Fatalf("tracks observed = %d, want 2", tl.TrackCount())
	}
	if err := tl.DurationConflict(clock.Nanosecond(5_000_000_000)); err != nil {
		t.Fatalf("duration conflict on healthy fixture: %v", err)
	}
}

func TestBlockReaderStreamsPayloadInChunks(t *testing.T) {
	payload := []byte("streamed-block-payload-bytes")
	cluster := elem(IDTimecode, uintBE(0, 2))
	cluster = append(cluster, elem(IDSimpleBlock, simpleBlock(1, 20, true, payload))...)
	segment := elem(IDSegment, elem(IDCluster, cluster))
	r, err := NewReader(bytes.NewReader(segment), -1)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.Walk(WalkConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Blocks) != 1 || sum.Blocks[0].PayloadBytes != int64(len(payload)) {
		t.Fatalf("block summary wrong: %+v", sum.Blocks)
	}
	// Re-open the block by its recorded element offset and stream it
	// through a small chunk buffer to prove payloads are not materialized.
	info := sum.Blocks[0]
	r3, _ := NewReader(bytes.NewReader(segment), -1)
	_, br, err := r3.OpenBlockAt(info.ElementOffset)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	chunk := make([]byte, 7)
	for {
		n, _, rerr := br.Read(chunk)
		got.Write(chunk[:n])
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("streamed payload = %q, want %q", got.Bytes(), payload)
	}
}
