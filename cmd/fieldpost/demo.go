package main

// Deterministic sample generation: a 4-second multi-track capture (PCM16
// audio, lossless video frames, FEC parity, RTCP Sender Reports) plus the
// source metadata event list. Everything derives from --seed so reruns and
// resume produce byte-identical results.

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

const (
	audioSSRC = 0xA0A001
	videoSSRC = 0xB0B001
	fecSSRC   = 0xF0C001
	metaSSRC  = 0x9E7A01

	audioRate          = 48000
	videoRate          = 90000
	audioSamplesPerPkt = 960 // 20 ms
	audioPktCount      = 200
	videoFrames        = 120 // 30 fps x 4 s
	videoChunk         = 1200
	fecGroupSize       = 8
	durationNs         = 4_000_000_000
	baseUnixNs         = 1_767_225_600_000_000_000 // 2026-01-01T00:00:00Z
)

// rng is a deterministic xorshift64* generator.
type rng struct{ s uint64 }

func newRNG(seed int64) *rng { return &rng{s: uint64(seed)*2654435761 + 1} }

func (r *rng) next() uint64 {
	r.s ^= r.s << 13
	r.s ^= r.s >> 7
	r.s ^= r.s << 17
	return r.s * 2685821657736338717
}

func (r *rng) intn(n int64) int64 { return int64(r.next() % uint64(n)) }

type rawRecord struct {
	arrival int64
	payload []byte
	order   int
}

func rtpBytes(seq uint16, ts uint32, ssrc uint32, payload []byte) []byte {
	p := rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: ts, SSRC: ssrc},
		Payload: payload,
	}
	b, err := p.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}

// senderReport builds a 28-byte RTCP SR for unix nanos + RTP timestamp.
func senderReport(ssrc uint32, unixNs int64, rtpTS uint32) []byte {
	b := make([]byte, 28)
	b[0] = 0x80 // V=2
	b[1] = 200  // PT=SR
	binary.BigEndian.PutUint16(b[2:4], 6)
	binary.BigEndian.PutUint32(b[4:8], ssrc)
	sec := unixNs / 1_000_000_000
	frac := unixNs % 1_000_000_000
	binary.BigEndian.PutUint32(b[8:12], uint32(sec)+2208988800)
	binary.BigEndian.PutUint32(b[12:16], uint32(frac<<32/1_000_000_000))
	binary.BigEndian.PutUint32(b[16:20], rtpTS)
	return b
}

// pcmSine returns 960 PCM16 samples of a 440 Hz tone at -24 dBFS RMS.
func pcmSine(pktIdx int) []byte {
	const amp = 2923.0 // 32767 * 10^(-24/20) * sqrt(2)
	out := make([]byte, audioSamplesPerPkt*2)
	for i := 0; i < audioSamplesPerPkt; i++ {
		n := pktIdx*audioSamplesPerPkt + i
		// sin table via integer math: 440 Hz at 48 kHz -> period 1200/11 samples
		v := sineSample(n)
		s := int16(v * amp)
		binary.LittleEndian.PutUint16(out[2*i:], uint16(s))
	}
	return out
}

// sineSample approximates sin(2*pi*440*n/48000) deterministically.
func sineSample(n int) float64 {
	// 440/48000 = 11/1200 cycles per sample; use a 1200-entry lut scaled by 1<<20.
	return float64(sineLUT[n%1200]) / (1 << 20)
}

var sineLUT = func() [1200]int32 {
	var lut [1200]int32
	// sin(2*pi*k*11/1200) computed via Taylor around 0 with integer steps is
	// overkill; use math once at init (deterministic, no runtime input).
	for k := range lut {
		lut[k] = int32(sin2pi(k, 11, 1200) * (1 << 20))
	}
	return lut
}()

func sin2pi(k, num, den int) float64 {
	// sin(2*pi*num*k/den) via repeated Taylor on the reduced angle.
	x := float64((num*k)%den) / float64(den) * 2 * 3.141592653589793
	if x > 3.141592653589793 {
		x -= 2 * 3.141592653589793
	}
	term, sum := x, x
	for i := 1; i < 12; i++ {
		term *= -x * x / float64((2*i)*(2*i+1))
		sum += term
	}
	return sum
}

// videoFrame returns a deterministic lossless-frame chunk payload.
func videoFrame(r *rng, size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(r.next())
	}
	return b
}
