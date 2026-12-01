package audio

import (
	"encoding/binary"
	"os"

	"mediad/internal/mpx"
)

// SourcePlayer streams one mpx audio source packet by packet, so a long
// recording never has to be fully resident in memory.
type SourcePlayer struct {
	packets  []mpx.Packet
	cursor   int
	channels int
	rate     int
}

// NewSourcePlayer indexes the audio packets of one stream from a scan.
func NewSourcePlayer(packets []mpx.Packet, stream uint8, channels, rate int) *SourcePlayer {
	p := &SourcePlayer{channels: channels, rate: rate}
	for _, pkt := range packets {
		if pkt.Stream == stream {
			p.packets = append(p.packets, pkt)
		}
	}
	return p
}

// NextFrame returns the next packet decoded to planar float, or false at
// end of stream. Corrupt packets are simply absent (probe already reported
// them); the caller fills the gap with silence at the timeline level.
func (p *SourcePlayer) NextFrame() (planar [][]float64, pts int64, ok bool) {
	for p.cursor < len(p.packets) {
		pkt := p.packets[p.cursor]
		p.cursor++
		planar, frames := DecodeInterleavedS16(pkt.Payload, p.channels)
		if frames == 0 {
			continue
		}
		return planar, int64(pkt.Pts), true
	}
	return nil, 0, false
}

// Reset rewinds to the first packet for deterministic replay/recovery.
func (p *SourcePlayer) Reset() { p.cursor = 0 }

// SilencePlanar allocates a zeroed planar buffer of the given shape.
func SilencePlanar(channels, frames int) [][]float64 {
	out := make([][]float64, channels)
	for c := range out {
		out[c] = make([]float64, frames)
	}
	return out
}

// WAVWriter emits a canonical 48 kHz stereo s16le RIFF/WAVE stream.
type WAVWriter struct {
	f        *os.File
	dataLen  int64
	rate     uint32
	channels uint16
}

// NewWAVWriter creates the file and writes a placeholder header.
func NewWAVWriter(path string, rate int, channels int) (*WAVWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := &WAVWriter{f: f, rate: uint32(rate), channels: uint16(channels)}
	if err := w.writeHeader(0); err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

func (w *WAVWriter) writeHeader(dataLen uint32) error {
	var b [44]byte
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], 36+dataLen)
	copy(b[8:12], "WAVE")
	copy(b[12:16], "fmt ")
	binary.LittleEndian.PutUint32(b[16:20], 16)
	binary.LittleEndian.PutUint16(b[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:24], w.channels)
	binary.LittleEndian.PutUint32(b[24:28], w.rate)
	blockAlign := w.channels * 2
	binary.LittleEndian.PutUint32(b[28:32], w.rate*uint32(blockAlign))
	binary.LittleEndian.PutUint16(b[32:34], blockAlign)
	binary.LittleEndian.PutUint16(b[34:36], 16)
	copy(b[36:40], "data")
	binary.LittleEndian.PutUint32(b[40:44], dataLen)
	_, err := w.f.Write(b[:])
	return err
}

// WritePCM appends interleaved s16le bytes.
func (w *WAVWriter) WritePCM(pcm []byte) error {
	n, err := w.f.Write(pcm)
	w.dataLen += int64(n)
	return err
}

// Write implements io.Writer so the FFmpeg bridge can stream PCM directly.
func (w *WAVWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	w.dataLen += int64(n)
	return n, err
}

// Close patches the data-size fields at the front and fsyncs before close.
func (w *WAVWriter) Close() error {
	if _, err := w.f.Seek(0, 0); err != nil {
		return err
	}
	if err := w.writeHeader(uint32(w.dataLen)); err != nil {
		return err
	}
	if err := w.f.Sync(); err != nil {
		return err
	}
	return w.f.Close()
}
