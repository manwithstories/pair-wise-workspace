// Package fixture synthesizes RTPF v1 archives without external media. Source
// video is generated procedurally, encoded to H.264, packetized into RFC 6184
// RTP and interleaved with Opus RTP packets and RTCP sender reports. Damage
// (drops, reordering, duplicates and a truncated tail) is injected after the
// clean stream is built so the reader and recovery paths see realistic input.
package fixture

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/asticode/go-astiav"

	"archivectl/internal/media"
)

// Case selects a fixture profile.
type Case string

const (
	CaseNormal  Case = "normal"
	CaseDamaged Case = "damaged"
	CaseResume  Case = "resume"
)

// Options describe a synthetic archive.
type Options struct {
	Case           Case
	DurationMS     int
	DropEvery      int
	ReorderRun     int
	DuplicateEvery int
	TruncateTail   int
	// Fixed seed keeps repeated generation byte identical.
	VideoWidth  int
	VideoHeight int
	FPS         int
	SamplingKey uint32
}

// Validate clamps options into supported ranges.
func (o *Options) Validate() error {
	if o.DurationMS <= 0 {
		return fmt.Errorf("fixture: duration must be positive")
	}
	if o.FPS <= 0 {
		o.FPS = 24
	}
	if o.VideoWidth <= 0 {
		o.VideoWidth = 640
	}
	if o.VideoHeight <= 0 {
		o.VideoHeight = 360
	}
	if o.VideoWidth%2 != 0 || o.VideoHeight%2 != 0 {
		return fmt.Errorf("fixture: dimensions must be even")
	}
	if o.SamplingKey == 0 {
		o.SamplingKey = 0x5eed
	}
	return nil
}

const (
	videoSSRC uint32 = 0x0badcafe
	audioSSRC uint32 = 0x0badf00d
	videoPT   uint8  = 96
	audioPT   uint8  = 111
	keyInt           = 48 // two seconds at 24 fps
)

// Packet is one RTP or RTCP record with a logical order key. Wire holds the
// complete packet bytes including the RTP or RTCP header.
type Packet struct {
	Kind    byte // 1 RTP, 2 RTCP
	Wire    []byte
	Seq     uint16
	TS      uint32
	SortKey int64
	Stream  bool // true for video
}

// Synthetic is the generated archive before damage is applied.
type Synthetic struct {
	Packets   []Packet
	VideoSpec media.VideoSpec
	Frames    int
}

// Generate encodes the source and builds the packet stream.
func Generate(o Options) (*Synthetic, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	vspec := media.VideoSpec{Width: o.VideoWidth, Height: o.VideoHeight, FPS: o.FPS, Codec: "h264", PixelFormat: "yuv420p"}
	vframes, err := encodeVideo(vspec, o.DurationMS, o.SamplingKey)
	if err != nil {
		return nil, err
	}
	aframes, err := encodeAudio(o.DurationMS)
	if err != nil {
		return nil, err
	}
	packets := interleave(vframes, aframes, o.FPS, o.DurationMS)
	return &Synthetic{Packets: packets, VideoSpec: vspec, Frames: len(vframes)}, nil
}

// videoFrame is one encoded video access unit with its unified PTS.
type videoFrame struct {
	data []byte
	pts  int64
	key  bool
}

// encodeVideo generates and encodes the procedural source.
func encodeVideo(spec media.VideoSpec, durationMS int, seed uint32) ([]videoFrame, error) {
	codec := astiav.FindEncoder(astiav.CodecIDH264)
	if codec == nil {
		return nil, fmt.Errorf("fixture: h264 encoder unavailable")
	}
	cc := astiav.AllocCodecContext(codec)
	defer cc.Free()
	cc.SetWidth(spec.Width)
	cc.SetHeight(spec.Height)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetTimeBase(astiav.NewRational(1, 1000))
	cc.SetFramerate(astiav.NewRational(spec.FPS, 1))
	cc.SetGopSize(keyInt)
	cc.SetMaxBFrames(0)
	cc.SetThreadCount(1)
	const srcBitrate = 2_400_000
	cc.SetBitRate(srcBitrate)
	cc.SetRateControlMaxRate(srcBitrate)
	cc.SetRateControlBufferSize(srcBitrate)
	cc.SetFlags(cc.Flags().Add(astiav.CodecContextFlagGlobalHeader))
	d := astiav.NewDictionary()
	defer d.Free()
	d.Set("preset", "veryfast", astiav.NewDictionaryFlags())
	d.Set("x264-params", fmt.Sprintf("nal-hrd=cbr:force-cfr=1:keyint=%d:min-keyint=%d:scenecut=0:rc-lookahead=0:repeat-headers=1", keyInt, keyInt), astiav.NewDictionaryFlags())
	if err := cc.Open(codec, d); err != nil {
		return nil, fmt.Errorf("fixture: open encoder: %w", err)
	}
	total := durationMS * spec.FPS / 1000
	var out []videoFrame
	collect := func() error {
		p := astiav.AllocPacket()
		defer p.Free()
		for {
			if err := cc.ReceivePacket(p); err != nil {
				if err == astiav.ErrEagain || err == astiav.ErrEof {
					return nil
				}
				return fmt.Errorf("fixture: receive packet: %w", err)
			}
			data := append([]byte(nil), p.Data()...)
			out = append(out, videoFrame{data: data, pts: p.Pts(), key: p.Flags().Has(astiav.PacketFlagKey)})
			p.Unref()
		}
	}
	rnd := seed
	for i := 0; i < total; i++ {
		rnd = rnd*1664525 + 1013904223
		img := renderFrame(spec, i, total, rnd)
		f := astiav.AllocFrame()
		f.SetWidth(spec.Width)
		f.SetHeight(spec.Height)
		f.SetPixelFormat(astiav.PixelFormatYuv420P)
		f.SetPts(int64(i) * 1000 / int64(spec.FPS))
		if err := f.AllocBuffer(1); err != nil {
			f.Free()
			return nil, fmt.Errorf("fixture: alloc frame: %w", err)
		}
		if err := f.Data().FromImage(img); err != nil {
			f.Free()
			return nil, fmt.Errorf("fixture: fill frame: %w", err)
		}
		err := cc.SendFrame(f)
		f.Free()
		if err != nil {
			return nil, fmt.Errorf("fixture: send frame: %w", err)
		}
		if err := collect(); err != nil {
			return nil, err
		}
	}
	if err := cc.SendFrame(nil); err != nil {
		return nil, fmt.Errorf("fixture: flush encoder: %w", err)
	}
	if err := collect(); err != nil {
		return nil, err
	}
	prefixKeyframes(out)
	return out, nil
}

// prefixKeyframes prepends the stream's SPS and PPS to every keyframe access
// unit. The encoder runs with a global header and therefore emits parameter
// sets only into extradata; archives must carry them in band so a decoder can
// start at any keyframe without external state.
func prefixKeyframes(frames []videoFrame) {
	var params []byte
	for _, f := range frames {
		for _, nal := range splitAnnexB(f.data) {
			if len(nal) == 0 {
				continue
			}
			if t := nal[0] & 0x1f; t == 7 || t == 8 {
				params = append(params, 0, 0, 0, 1)
				params = append(params, nal...)
			}
		}
		if len(params) > 0 {
			break
		}
	}
	if len(params) == 0 {
		return
	}
	for i := range frames {
		if frames[i].key {
			frames[i].data = append(append([]byte(nil), params...), frames[i].data...)
		}
	}
}

// contentCycle is the period of the synthetic programme. Every cycle is
// byte-identical, so a 120 s archive contains two copies of the same minute
// and the fingerprint stage has real repeats to collapse. The cycle is a whole
// multiple of the default 6 s segment length, so duplicates align to cuts.
const contentCycle = 60.0

// sceneAt classifies a position within the cycle into a visual scene.
func sceneAt(sec int) int {
	switch {
	case sec < 20:
		return 0
	case sec < 24:
		return 9 // static card
	case sec < 44:
		return 1
	default:
		return 2
	}
}

// renderFrame produces a deterministic YCbCr picture. Content is smooth so it
// resembles archived programme material and compresses predictably, with
// distinct scenes and slowly moving objects for meaningful segmentation.
func renderFrame(spec media.VideoSpec, idx, total int, rnd uint32) image.Image {
	w, h := spec.Width, spec.Height
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	abs := float64(idx) / float64(spec.FPS)
	t := math.Mod(abs, contentCycle)
	sec := int(t)
	scene := sceneAt(sec)
	// A moving object ellipse per scene.
	cx := 0.5 + 0.25*math.Sin(t*0.7+float64(scene))
	cy := 0.5 + 0.18*math.Cos(t*0.5+float64(scene)*1.3)
	rObj := 40.0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx := float64(x) / float64(w)
			fy := float64(y) / float64(h)
			var base, dx, dy float64
			switch scene {
			case 0:
				base = 90 + 60*fy + 25*math.Sin(6.0*fx+1.1*t)
				dx, dy = 0.55, 0.35
			case 1:
				base = 60 + 90*fx + 30*math.Cos(5.0*fy-0.9*t)
				dx, dy = 0.25, 0.75
			case 2:
				base = 70 + 40*math.Sin(4.0*(fx+fy)+0.6*t) + 35*fy
				dx, dy = 0.7, 0.6
			default: // static card: blocky test pattern
				base = 80 + 40*float64((x/32+y/32)%4)
				dx, dy = 0.5, 0.5
			}
			v := base
			ox := (fx - cx) / (rObj / float64(w))
			oy := (fy - cy) / (rObj / float64(h))
			if ox*ox+oy*oy < 1 {
				v = 200 - 40*fy
			}
			img.Y[y*img.YStride+x] = clampByte(v)
			_ = dx
			_ = dy
			_ = rnd
		}
	}
	for y := 0; y < h/2; y++ {
		for x := 0; x < w/2; x++ {
			fx := float64(x*2) / float64(w)
			fy := float64(y*2) / float64(h)
			switch scene {
			case 0:
				img.Cb[y*img.CStride+x] = clampByte(110 + 25*math.Sin(3.0*fx+0.4*t))
				img.Cr[y*img.CStride+x] = clampByte(140 + 20*math.Cos(3.0*fy))
			case 1:
				img.Cb[y*img.CStride+x] = clampByte(130 + 20*math.Cos(4.0*fy+0.3*t))
				img.Cr[y*img.CStride+x] = clampByte(120 + 25*math.Sin(4.0*fx))
			case 2:
				img.Cb[y*img.CStride+x] = clampByte(100 + 30*math.Sin(5.0*(fx+fy)))
				img.Cr[y*img.CStride+x] = clampByte(150 + 20*math.Cos(3.0*fx+0.5*t))
			default:
				img.Cb[y*img.CStride+x] = 96
				img.Cr[y*img.CStride+x] = 160
			}
		}
	}
	return img
}

func sceneOf(sec float64) int { return sceneAt(int(sec)) }

func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// audioFrame is one encoded audio access unit.
type audioFrame struct {
	data []byte
	pts  int64
}

// encodeAudio produces Opus frames with dialogue-tone and silence patterns.
func encodeAudio(durationMS int) ([]audioFrame, error) {
	codec := astiav.FindEncoderByName("libopus")
	if codec == nil {
		codec = astiav.FindEncoder(astiav.CodecIDOpus)
	}
	if codec == nil {
		return nil, fmt.Errorf("fixture: opus encoder unavailable")
	}
	spec := media.DefaultAudioSpec()
	cc := astiav.AllocCodecContext(codec)
	defer cc.Free()
	cc.SetSampleRate(spec.SampleRate)
	cc.SetChannelLayout(astiav.ChannelLayoutStereo)
	cc.SetSampleFormat(astiav.SampleFormatFlt)
	cc.SetTimeBase(astiav.NewRational(1, spec.SampleRate))
	cc.SetBitRate(96_000)
	d := astiav.NewDictionary()
	defer d.Free()
	d.Set("application", "audio", astiav.NewDictionaryFlags())
	d.Set("frame_duration", "20", astiav.NewDictionaryFlags())
	d.Set("vbr", "off", astiav.NewDictionaryFlags())
	if err := cc.Open(codec, d); err != nil {
		return nil, fmt.Errorf("fixture: open opus: %w", err)
	}
	var out []audioFrame
	collect := func() error {
		p := astiav.AllocPacket()
		defer p.Free()
		for {
			if err := cc.ReceivePacket(p); err != nil {
				if err == astiav.ErrEagain || err == astiav.ErrEof {
					return nil
				}
				return fmt.Errorf("fixture: audio packet: %w", err)
			}
			out = append(out, audioFrame{data: append([]byte(nil), p.Data()...), pts: p.Pts()})
			p.Unref()
		}
	}
	totalSamples := durationMS * spec.SampleRate / 1000
	for off := 0; off < totalSamples; off += 960 {
		f := astiav.AllocFrame()
		f.SetNbSamples(960)
		f.SetSampleRate(spec.SampleRate)
		f.SetSampleFormat(astiav.SampleFormatFlt)
		f.SetChannelLayout(astiav.ChannelLayoutStereo)
		f.SetPts(int64(off))
		if err := f.AllocBuffer(0); err != nil {
			f.Free()
			return nil, fmt.Errorf("fixture: audio buffer: %w", err)
		}
		raw, err := f.Data().Bytes(0)
		if err != nil {
			f.Free()
			return nil, err
		}
		fillAudio(raw, off, spec.SampleRate)
		if err := f.Data().SetBytes(raw, 0); err != nil {
			f.Free()
			return nil, err
		}
		err = cc.SendFrame(f)
		f.Free()
		if err != nil {
			return nil, fmt.Errorf("fixture: send audio: %w", err)
		}
		if err := collect(); err != nil {
			return nil, err
		}
	}
	if err := cc.SendFrame(nil); err != nil {
		return nil, fmt.Errorf("fixture: flush audio: %w", err)
	}
	if err := collect(); err != nil {
		return nil, err
	}
	return out, nil
}

// fillAudio writes interleaved stereo samples with program audio and silence.
func fillAudio(raw []byte, offSamples, rate int) {
	for s := 0; s < 960; s++ {
		abs := offSamples + s
		sec := math.Mod(float64(abs)/float64(rate), contentCycle)
		silent := sec >= 20 && sec < 24
		var v float32
		if !silent {
			// Pitch tracks the scene so different programme sections are
			// distinguishable by their audio fingerprint.
			freq := 180.0 + 40.0*float64(sceneOf(sec))
			v = float32(0.22*math.Sin(2*math.Pi*freq*sec) + 0.12*math.Sin(2*math.Pi*freq*1.5*sec))
		}
		u := math.Float32bits(v)
		for c := 0; c < 2; c++ {
			o := (c*960 + s) * 4
			raw[o] = byte(u)
			raw[o+1] = byte(u >> 8)
			raw[o+2] = byte(u >> 16)
			raw[o+3] = byte(u >> 24)
		}
	}
}

// interleave packetizes video and audio and merges them on the timeline with
// periodic RTCP sender reports.
func interleave(vframes []videoFrame, aframes []audioFrame, fps, durationMS int) []Packet {
	var pkts []Packet
	seq := uint16(1)
	// Video starts at RTP time 0 (90 kHz), audio at a 0.5s offset (48 kHz).
	for _, vf := range vframes {
		units := packetizeH264(vf.data)
		for i, u := range units {
			marker := i == len(units)-1
			pkts = append(pkts, Packet{Kind: 1, Wire: rtpPacket(videoPT, marker, seq, uint32(vf.pts*90), videoSSRC, u), Seq: seq, TS: uint32(vf.pts * 90), SortKey: vf.pts, Stream: true})
			seq++
		}
	}
	aseq := uint16(1)
	for _, af := range aframes {
		pkts = append(pkts, Packet{Kind: 1, Wire: rtpPacket(audioPT, true, aseq, uint32(af.pts), audioSSRC, af.data), Seq: aseq, TS: uint32(af.pts), SortKey: af.pts / 48, Stream: false})
		aseq++
	}
	sort.SliceStable(pkts, func(i, j int) bool {
		if pkts[i].SortKey != pkts[j].SortKey {
			return pkts[i].SortKey < pkts[j].SortKey
		}
		// Within a millisecond keep the original packetization order; the
		// sequence counter below follows this order.
		return false
	})
	// RTCP sender reports for both streams every second, interleaved on the
	// same timeline. Each record carries one sender report block.
	var out []Packet
	nextSR := int64(0)
	emitSRs := func(upto int64) {
		for nextSR <= upto {
			out = append(out, Packet{Kind: 2, Wire: srBlock(nextSR, videoSSRC, uint32(nextSR*90)), SortKey: nextSR, Stream: true})
			out = append(out, Packet{Kind: 2, Wire: srBlock(nextSR, audioSSRC, uint32(nextSR*48)), SortKey: nextSR, Stream: false})
			nextSR += 1000
		}
	}
	for _, p := range pkts {
		emitSRs(p.SortKey)
		out = append(out, p)
	}
	emitSRs(int64(durationMS))
	return out
}

func srBlock(atMS int64, ssrc uint32, rtp uint32) []byte {
	b := make([]byte, 28)
	b[0] = 0x80
	b[1] = 200
	binary.BigEndian.PutUint16(b[2:4], 6)
	binary.BigEndian.PutUint32(b[4:8], ssrc)
	// NTP: 2024-01-01 00:00:00 UTC plus atMS.
	const ntpBase = 3913056000
	secs := uint64(ntpBase) + uint64(atMS/1000)
	frac := (uint64(atMS%1000) << 32) / 1000
	binary.BigEndian.PutUint64(b[8:16], secs<<32|frac)
	binary.BigEndian.PutUint32(b[16:20], rtp)
	return b
}

// packetizeH264 splits an Annex B access unit into RFC 6184 payloads.
func packetizeH264(annexB []byte) [][]byte {
	nals := splitAnnexB(annexB)
	const mtu = 1200
	var out [][]byte
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		if len(nal) <= mtu {
			p := append([]byte(nil), nal...)
			out = append(out, p)
			continue
		}
		// FU-A fragmentation.
		indicator := nal[0]
		hdr := (indicator & 0xe0) | 28
		for off := 1; off < len(nal); {
			chunk := mtu - 2
			if off+chunk > len(nal) {
				chunk = len(nal) - off
			}
			last := off+chunk >= len(nal)
			fu := byte(indicator & 0x1f)
			if off == 1 {
				fu |= 0x80
			}
			if last {
				fu |= 0x40
			}
			p := make([]byte, 2+chunk)
			p[0] = hdr
			p[1] = fu
			copy(p[2:], nal[off:off+chunk])
			out = append(out, p)
			off += chunk
		}
	}
	if len(out) > 0 {
		// Marker is implied by the last packet of the access unit.
	}
	return out
}

// splitAnnexB splits a byte stream on 00 00 00 01 / 00 00 01 start codes.
func splitAnnexB(b []byte) [][]byte {
	var out [][]byte
	start := -1
	i := 0
	for i < len(b) {
		if i+3 < len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				out = append(out, b[start:i])
			}
			i += 3
			start = i
			continue
		}
		if i+4 < len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 {
			if start >= 0 {
				out = append(out, b[start:i])
			}
			i += 4
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// WriteRTPF applies the requested damage and writes the record container.
func WriteRTPF(path string, pkts []Packet, o Options) (Stats, error) {
	st := Stats{}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return st, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-rtpf-*")
	if err != nil {
		return st, err
	}
	clean := func() { os.Remove(tmp.Name()) }
	w := bufio.NewWriterSize(tmp, 1<<16)
	if _, err := w.Write([]byte{'R', 'T', 'P', 'F', 1}); err != nil {
		tmp.Close()
		clean()
		return st, err
	}
	// Build the receive order: apply reordering, duplication, drops and tail
	// truncation with a deterministic schedule derived from the options.
	order := make([]int, len(pkts))
	for i := range order {
		order[i] = i
	}
	if o.ReorderRun > 0 {
		order = reorder(order, o.ReorderRun)
	}
	var recv uint64
	writeRec := func(p Packet) error {
		recv++
		var hdr [12]byte
		binary.BigEndian.PutUint64(hdr[0:8], recv)
		binary.BigEndian.PutUint32(hdr[8:12], uint32(len(p.Wire)))
		if _, err := w.Write(hdr[:]); err != nil {
			return err
		}
		if _, err := w.Write(p.Wire); err != nil {
			return err
		}
		return nil
	}
	var lastWritten []byte
	for idx, srcIdx := range order {
		p := pkts[srcIdx]
		if p.Kind == 1 && p.Stream && o.DropEvery > 0 && idx%o.DropEvery == 0 {
			st.Dropped++
			continue
		}
		if o.TruncateTail > 0 && idx >= len(order)-o.TruncateTail {
			lastWritten = p.Wire
			st.TruncatedCandidate = true
			continue
		}
		if o.DuplicateEvery > 0 && p.Kind == 1 && idx%o.DuplicateEvery == 0 {
			if err := writeRec(p); err != nil {
				tmp.Close()
				clean()
				return st, err
			}
			st.Duplicated++
		}
		if err := writeRec(p); err != nil {
			tmp.Close()
			clean()
			return st, err
		}
		st.Records++
	}
	if o.TruncateTail > 0 && lastWritten != nil {
		// Write a partial final record: header plus half the payload.
		recv++
		var hdr [12]byte
		binary.BigEndian.PutUint64(hdr[0:8], recv)
		binary.BigEndian.PutUint32(hdr[8:12], uint32(len(lastWritten)))
		if _, err := w.Write(hdr[:]); err != nil {
			tmp.Close()
			clean()
			return st, err
		}
		if _, err := w.Write(lastWritten[:len(lastWritten)/2]); err != nil {
			tmp.Close()
			clean()
			return st, err
		}
		st.Truncated = true
	}
	st.Reordered = countReordered(order)
	if err := w.Flush(); err != nil {
		tmp.Close()
		clean()
		return st, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		clean()
		return st, err
	}
	if err := tmp.Close(); err != nil {
		clean()
		return st, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		clean()
		return st, err
	}
	return st, nil
}

// Stats summarise the injected damage.
type Stats struct {
	Records            int
	Dropped            int
	Duplicated         int
	Reordered          int
	Truncated          bool
	TruncatedCandidate bool
}

// reorder swaps adjacent runs of the given length deterministically.
func reorder(order []int, run int) []int {
	out := append([]int(nil), order...)
	for i := 0; i+run <= len(out); i += run * 2 {
		for a, b := i, i+run-1; a < b; a, b = a+1, b-1 {
			out[a], out[b] = out[b], out[a]
		}
	}
	return out
}

// countReordered counts adjacent inversions of the receive order.
func countReordered(order []int) int {
	n := 0
	for i := 1; i < len(order); i++ {
		if order[i] < order[i-1] {
			n++
		}
	}
	return n
}

// rtpPacket builds a complete RFC 3550 packet with a 12 byte header.
func rtpPacket(pt uint8, marker bool, seq uint16, ts, ssrc uint32, payload []byte) []byte {
	b := make([]byte, 12+len(payload))
	b[0] = 0x80
	b[1] = pt
	if marker {
		b[1] |= 0x80
	}
	binary.BigEndian.PutUint16(b[2:4], seq)
	binary.BigEndian.PutUint32(b[4:8], ts)
	binary.BigEndian.PutUint32(b[8:12], ssrc)
	copy(b[12:], payload)
	return b
}
