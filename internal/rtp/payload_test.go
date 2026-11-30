package rtp

import (
	"bytes"
	"testing"

	"archivectl/internal/rtpf"
)

var nextPT byte = 96

func pkt(seq uint16, ts uint32, marker bool, payload []byte) *rtpf.Packet {
	b1 := nextPT
	if marker {
		b1 |= 0x80
	}
	return &rtpf.Packet{Kind: rtpf.KindRTP, PT: nextPT, Marker: marker, Seq: seq, Timestamp: ts, SSRC: 1, Payload: payload}
}

func rec(recv uint64, p *rtpf.Packet) *rtpf.Record { return &rtpf.Record{RecvSeq: recv, Packet: p} }

func TestSingleNAL(t *testing.T) {
	d := NewDepacketizer(Video, 96)
	// An IDR NAL
	nal := []byte{0x65, 0x88, 0x84, 0x00}
	aus, err := d.Push(rec(1, pkt(1, 100, true, nal)))
	if err != nil {
		t.Fatal(err)
	}
	if len(aus) != 1 || !aus[0].Key {
		t.Fatalf("aus = %+v", aus)
	}
	if !bytes.HasPrefix(aus[0].Data, []byte{0, 0, 0, 1, 0x65}) {
		t.Fatalf("data = %x", aus[0].Data)
	}
}

func TestFUAAssembly(t *testing.T) {
	d := NewDepacketizer(Video, 96)
	nal := []byte{0x65, 1, 2, 3, 4, 5, 6, 7}
	// FU-A start, then end.
	start := append([]byte{0x7c, 0x85}, nal[1:4]...)
	end := append([]byte{0x7c, 0x45}, nal[4:]...)
	if aus, _ := d.Push(rec(1, pkt(1, 100, false, start))); len(aus) != 0 {
		t.Fatal("premature unit")
	}
	aus, err := d.Push(rec(2, pkt(2, 100, true, end)))
	if err != nil {
		t.Fatal(err)
	}
	if len(aus) != 1 || !aus[0].Key {
		t.Fatalf("aus = %+v", aus)
	}
	if !bytes.Contains(aus[0].Data, nal) {
		t.Fatalf("reassembled = %x", aus[0].Data)
	}
	if len(aus[0].RecvSeqs) != 2 || aus[0].RecvSeqs[1] != 2 {
		t.Fatalf("recv seqs = %v", aus[0].RecvSeqs)
	}
}

func TestSTAPA(t *testing.T) {
	d := NewDepacketizer(Video, 96)
	sps := []byte{0x67, 1, 2}
	pps := []byte{0x68, 3}
	payload := []byte{24}
	payload = append(payload, 0, byte(len(sps)))
	payload = append(payload, sps...)
	payload = append(payload, 0, byte(len(pps)))
	payload = append(payload, pps...)
	aus, _ := d.Push(rec(1, pkt(1, 1, true, payload)))
	if len(aus) != 1 {
		t.Fatalf("aus len = %d", len(aus))
	}
	if !aus[0].Key {
		t.Fatal("SPS/PPS STAP-A must mark a keyframe")
	}
	if !bytes.Contains(aus[0].Data, sps) || !bytes.Contains(aus[0].Data, pps) {
		t.Fatalf("data = %x", aus[0].Data)
	}
}

func TestLostGapPropagates(t *testing.T) {
	d := NewDepacketizer(Video, 96)
	d.Push(rec(1, pkt(1, 100, false, []byte{0x41, 1})))
	// Jump to seq 5: seqs 2-4 lost.
	d.Push(rec(5, pkt(5, 100, false, []byte{0x41, 2})))
	aus, _ := d.Push(rec(6, pkt(6, 100, true, []byte{0x41, 3})))
	if len(aus) != 1 || !aus[0].LostGap {
		t.Fatalf("lost gap not propagated: %+v", aus)
	}
}

func TestAudioPassthrough(t *testing.T) {
	nextPT = 111
	defer func() { nextPT = 96 }()
	d := NewDepacketizer(Audio, 111)
	aus, err := d.Push(rec(1, pkt(1, 48000, true, []byte{1, 2, 3})))
	if err != nil {
		t.Fatal(err)
	}
	if len(aus) != 1 || aus[0].Kind != Audio || aus[0].RTPTS != 48000 {
		t.Fatalf("aus = %+v", aus)
	}
}

func TestIgnoresOtherPayloadType(t *testing.T) {
	nextPT = 96
	d := NewDepacketizer(Video, 96)
	aus, err := d.Push(rec(1, pkt(1, 1, true, []byte{0x65})))
	if err != nil || len(aus) != 1 {
		t.Fatalf("aus=%v err=%v", aus, err)
	}
	p := pkt(2, 2, true, []byte{0x65})
	p.PT = 97
	aus, err = d.Push(rec(2, p))
	if err != nil || len(aus) != 0 {
		t.Fatalf("foreign PT processed: %v %v", aus, err)
	}
}
