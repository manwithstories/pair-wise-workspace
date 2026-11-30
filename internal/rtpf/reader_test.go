package rtpf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"archivectl/internal/model"
)

func rtpBytes(seq uint16, ts uint32, payload []byte) []byte {
	b := make([]byte, 12+len(payload))
	b[0] = 0x80
	b[1] = 96
	binary.BigEndian.PutUint16(b[2:4], seq)
	binary.BigEndian.PutUint32(b[4:8], ts)
	binary.BigEndian.PutUint32(b[8:12], 0x1111)
	copy(b[12:], payload)
	return b
}

func srBytes(ntp uint64, ts uint32) []byte {
	b := make([]byte, 28)
	b[0] = 0x80
	b[1] = 200
	binary.BigEndian.PutUint16(b[2:4], 6)
	binary.BigEndian.PutUint32(b[4:8], 0x1111)
	binary.BigEndian.PutUint64(b[8:16], ntp)
	binary.BigEndian.PutUint32(b[16:20], ts)
	return b
}

func fileBytes(recs ...[]byte) []byte {
	var buf bytes.Buffer
	buf.Write(Magic)
	for i, r := range recs {
		var hdr [12]byte
		binary.BigEndian.PutUint64(hdr[0:8], uint64(i+1))
		binary.BigEndian.PutUint32(hdr[8:12], uint32(len(r)))
		buf.Write(hdr[:])
		buf.Write(r)
	}
	return buf.Bytes()
}

func TestReaderRoundTrip(t *testing.T) {
	data := fileBytes(rtpBytes(1, 100, []byte("abc")), srBytes(99, 100))
	r, err := NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	rec1, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	if rec1.RecvSeq != 1 || rec1.Packet.Kind != KindRTP || rec1.Packet.Seq != 1 {
		t.Fatalf("bad first record: %+v", rec1)
	}
	if string(rec1.Packet.Payload) != "abc" {
		t.Fatalf("payload = %q", rec1.Packet.Payload)
	}
	rec2, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	if rec2.Packet.SR == nil || rec2.Packet.SR.NTP != 99 {
		t.Fatalf("bad sr: %+v", rec2.Packet)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestReaderTruncatedTail(t *testing.T) {
	data := fileBytes(rtpBytes(1, 1, []byte("x")), rtpBytes(2, 2, []byte("keepme")))
	r, _ := NewReader(bytes.NewReader(data[:len(data)-3]))
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	_, err := r.Next()
	var te *TruncatedError
	if !errors.As(err, &te) {
		t.Fatalf("want truncation, got %v", err)
	}
	if *te.Fault.RecvSeq != 2 || te.Fault.Class != model.ClassTruncatedTail {
		t.Fatalf("bad fault: %+v", te.Fault)
	}
}

func TestReaderCorruptHeaderRecoverable(t *testing.T) {
	bad := rtpBytes(1, 1, nil)
	bad[0] = 0x00
	r, _ := NewReader(bytes.NewReader(fileBytes(bad, rtpBytes(2, 2, nil))))
	rec, err := r.Next()
	if err != nil || rec.Fault == nil || rec.Packet != nil {
		t.Fatalf("want recoverable fault, got %+v %v", rec, err)
	}
	if rec2, err := r.Next(); err != nil || rec2.Packet == nil {
		t.Fatalf("reader did not continue: %v", err)
	}
}

func TestReaderIllegalLengthAndMagic(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(Magic)
	var hdr [12]byte
	binary.BigEndian.PutUint64(hdr[0:8], 1)
	binary.BigEndian.PutUint32(hdr[8:12], 1<<20+1)
	buf.Write(hdr[:])
	r, _ := NewReader(bytes.NewReader(buf.Bytes()))
	_, err := r.Next()
	if !model.IsUnrecoverable(err) {
		t.Fatalf("want unrecoverable, got %v", err)
	}
	bad := append([]byte("NOPE!"), Magic...)
	if _, err := NewReader(bytes.NewReader(bad)); !model.IsUnrecoverable(err) {
		t.Fatalf("want magic failure, got %v", err)
	}
}

func TestParsePadding(t *testing.T) {
	b := rtpBytes(1, 1, []byte("data"))
	b[0] |= 0x20
	b = append(b, 0, 0, 0, 4)
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Payload) != "data" {
		t.Fatalf("payload = %q", p.Payload)
	}
}
