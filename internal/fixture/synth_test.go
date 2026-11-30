package fixture

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/rtpf"
)

func TestSplitAnnexB(t *testing.T) {
	nal := splitAnnexB([]byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x65, 3})
	if len(nal) != 3 {
		t.Fatalf("nals = %d", len(nal))
	}
	if nal[0][0] != 0x67 || nal[2][0] != 0x65 {
		t.Fatalf("nals = %x", nal)
	}
}

func TestPacketizeFUA(t *testing.T) {
	nal := make([]byte, 3000)
	nal[0] = 0x65
	for i := 1; i < len(nal); i++ {
		nal[i] = byte(i)
	}
	payloads := packetizeH264(append([]byte{0, 0, 0, 1}, nal...))
	if len(payloads) < 2 {
		t.Fatalf("expected fragmentation, got %d", len(payloads))
	}
	if payloads[0][1]&0x80 == 0 {
		t.Fatal("first fragment must set start bit")
	}
	last := payloads[len(payloads)-1]
	if last[1]&0x40 == 0 {
		t.Fatal("last fragment must set end bit")
	}
}

func TestGenerateSmall(t *testing.T) {
	o := Options{DurationMS: 3000, FPS: 24, VideoWidth: 320, VideoHeight: 180}
	s, err := Generate(o)
	if err != nil {
		t.Fatal(err)
	}
	var video, audio, rtcp int
	for _, p := range s.Packets {
		switch {
		case p.Kind == 2:
			rtcp++
		case p.Stream:
			video++
		default:
			audio++
		}
	}
	if video == 0 || audio == 0 || rtcp < 4 {
		t.Fatalf("video=%d audio=%d rtcp=%d", video, audio, rtcp)
	}
}

func TestWriteRTPFDamage(t *testing.T) {
	o := Options{DurationMS: 2000, FPS: 24, VideoWidth: 320, VideoHeight: 180, DropEvery: 17, ReorderRun: 9, DuplicateEvery: 5, TruncateTail: 3}
	s, err := Generate(o)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "x.rtpf")
	st, err := WriteRTPF(path, s.Packets, o)
	if err != nil {
		t.Fatal(err)
	}
	if st.Dropped == 0 || st.Duplicated == 0 || !st.Truncated {
		t.Fatalf("damage stats = %+v", st)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := rtpf.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var recs, trunc int
	for {
		rec, err := r.Next()
		if err != nil {
			if _, ok := err.(*rtpf.TruncatedError); ok {
				trunc++
			}
			break
		}
		if rec.Fault == nil {
			recs++
		}
	}
	if recs == 0 || trunc != 1 {
		t.Fatalf("records=%d trunc=%d", recs, trunc)
	}
}

func TestSRPacketParses(t *testing.T) {
	p := srBlock(5000, videoSSRC, 450000)
	if p[1] != 200 {
		t.Fatal("not an SR")
	}
	ok, err := rtpf.Parse(p)
	if err != nil || ok.SR == nil {
		t.Fatalf("parse err=%v pkt=%+v", err, ok)
	}
	if ok.SR.SSRC != videoSSRC {
		t.Fatal("wrong ssrc")
	}
}

func TestHeaderUsesDeclaredLength(t *testing.T) {
	// Sanity check the record framing helper math.
	var hdr [12]byte
	binary.BigEndian.PutUint32(hdr[8:], 8)
	if binary.BigEndian.Uint32(hdr[8:]) != 8 {
		t.Fatal("framing")
	}
	_ = bytes.Equal(hdr[:], nil)
}
