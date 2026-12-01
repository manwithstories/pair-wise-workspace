package audio

// #cgo pkg-config: libavfilter libavutil
import "C"

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/asticode/go-astiav"
)

// FFmpegBridge performs the final sample-format conversion through the
// real FFmpeg 9.x libavfilter graph (abuffer -> aformat -> abuffersink):
// planar float 48 kHz stereo becomes interleaved signed 16-bit, matching
// the delivery specification. The Go side owns resampling, channel layout
// and loudness; FFmpeg owns the authoritative PCM format conversion.
type FFmpegBridge struct {
	graph *astiav.FilterGraph
	src   *astiav.BuffersrcFilterContext
	sink  *astiav.BuffersinkFilterContext
}

// NewFFmpegBridge builds a configured stereo 48 kHz audio filter graph.
func NewFFmpegBridge() (*FFmpegBridge, error) {
	g := astiav.AllocFilterGraph()
	if g == nil {
		return nil, errors.New("audio: cannot allocate filter graph")
	}
	b := &FFmpegBridge{graph: g}

	srcFilter := astiav.FindFilterByName("abuffer")
	sinkFilter := astiav.FindFilterByName("abuffersink")
	if srcFilter == nil || sinkFilter == nil {
		g.Free()
		return nil, errors.New("audio: abuffer/abuffersink unavailable")
	}
	sink, err := g.NewBuffersinkFilterContext(sinkFilter, "out")
	if err != nil {
		g.Free()
		return nil, err
	}
	b.sink = sink

	inputs := astiav.AllocFilterInOut()
	defer inputs.Free()
	inputs.SetName("out")
	inputs.SetFilterContext(sink.FilterContext())
	inputs.SetPadIdx(0)

	src, err := g.NewBuffersrcFilterContext(srcFilter, "src")
	if err != nil {
		g.Free()
		return nil, err
	}
	b.src = src
	params := astiav.AllocBuffersrcFilterContextParameters()
	defer params.Free()
	params.SetChannelLayout(astiav.ChannelLayoutStereo)
	params.SetSampleFormat(astiav.SampleFormatFltp)
	params.SetSampleRate(48000)
	params.SetTimeBase(astiav.NewRational(1, 48000))
	if err := src.SetParameters(params); err != nil {
		g.Free()
		return nil, err
	}
	if err := src.Initialize(nil); err != nil {
		g.Free()
		return nil, err
	}

	outputs := astiav.AllocFilterInOut()
	defer outputs.Free()
	outputs.SetName("input_1")
	outputs.SetFilterContext(src.FilterContext())
	outputs.SetPadIdx(0)

	chain := "[input_1]aformat=sample_fmts=s16:channel_layouts=stereo:sample_rates=48000[out]"
	if err := g.Parse(chain, inputs, outputs); err != nil {
		g.Free()
		return nil, err
	}
	if err := g.Configure(); err != nil {
		g.Free()
		return nil, err
	}
	return b, nil
}

// Free releases the graph.
func (b *FFmpegBridge) Free() {
	if b.graph != nil {
		b.graph.Free()
	}
}

// Convert32To streams planar float32 stereo through FFmpeg and writes each
// converted s16le chunk straight to w, avoiding a whole-file PCM buffer.
func (b *FFmpegBridge) Convert32To(w io.Writer, left, right []float32) (int64, error) {
	if len(right) != len(left) {
		return 0, errors.New("audio: stereo channel length mismatch")
	}
	var total int64
	const chunk = 1024
	emit := func() error {
		pcm, err := b.drainFrames()
		if err != nil {
			return err
		}
		n, err := w.Write(pcm)
		total += int64(n)
		return err
	}
	for start := 0; start < len(left); start += chunk {
		end := start + chunk
		if end > len(left) {
			end = len(left)
		}
		if err := b.pushFrame32(left[start:end], right[start:end], start); err != nil {
			return total, err
		}
		if err := emit(); err != nil {
			return total, err
		}
	}
	if err := b.src.AddFrame(nil, 0); err != nil {
		return total, err
	}
	return total, emit()
}

// Convert pushes planar float stereo frames through FFmpeg and returns
// interleaved s16le bytes. Frames are chunked to keep peak memory bounded.
func (b *FFmpegBridge) Convert(left, right []float64) ([]byte, error) {
	if len(right) != len(left) {
		return nil, errors.New("audio: stereo channel length mismatch")
	}
	var out []byte
	const chunk = 1024
	for start := 0; start < len(left); start += chunk {
		end := start + chunk
		if end > len(left) {
			end = len(left)
		}
		if err := b.pushFrame(left[start:end], right[start:end], start); err != nil {
			return nil, err
		}
		pcm, err := b.drainFrames()
		if err != nil {
			return nil, err
		}
		out = append(out, pcm...)
	}
	if err := b.src.AddFrame(nil, 0); err != nil {
		return nil, err
	}
	pcm, err := b.drainFrames()
	if err != nil {
		return nil, err
	}
	return append(out, pcm...), nil
}

// Convert32 is the float32 variant of Convert: it streams planar stereo
// 48 kHz samples through FFmpeg and returns interleaved s16le bytes.
func (b *FFmpegBridge) Convert32(left, right []float32) ([]byte, error) {
	if len(right) != len(left) {
		return nil, errors.New("audio: stereo channel length mismatch")
	}
	var out []byte
	const chunk = 1024
	for start := 0; start < len(left); start += chunk {
		end := start + chunk
		if end > len(left) {
			end = len(left)
		}
		if err := b.pushFrame32(left[start:end], right[start:end], start); err != nil {
			return nil, err
		}
		pcm, err := b.drainFrames()
		if err != nil {
			return nil, err
		}
		out = append(out, pcm...)
	}
	if err := b.src.AddFrame(nil, 0); err != nil {
		return nil, err
	}
	pcm, err := b.drainFrames()
	if err != nil {
		return nil, err
	}
	return append(out, pcm...), nil
}

func (b *FFmpegBridge) pushFrame32(left, right []float32, pts int) error {
	f := astiav.AllocFrame()
	if f == nil {
		return errors.New("audio: frame allocation failed")
	}
	defer f.Free()
	f.SetChannelLayout(astiav.ChannelLayoutStereo)
	f.SetSampleFormat(astiav.SampleFormatFltp)
	f.SetSampleRate(48000)
	f.SetNbSamples(len(left))
	f.SetPts(int64(pts))
	if err := f.AllocBuffer(0); err != nil {
		return err
	}
	plane := make([]byte, 2*len(left)*4)
	for i, v := range left {
		binary.LittleEndian.PutUint32(plane[i*4:], math.Float32bits(v))
	}
	off := len(left) * 4
	for i, v := range right {
		binary.LittleEndian.PutUint32(plane[off+i*4:], math.Float32bits(v))
	}
	if err := f.Data().SetBytes(plane, 0); err != nil {
		return err
	}
	return b.src.AddFrame(f, 0)
}

func (b *FFmpegBridge) pushFrame(left, right []float64, pts int) error {
	f := astiav.AllocFrame()
	if f == nil {
		return errors.New("audio: frame allocation failed")
	}
	defer f.Free()
	f.SetChannelLayout(astiav.ChannelLayoutStereo)
	f.SetSampleFormat(astiav.SampleFormatFltp)
	f.SetSampleRate(48000)
	f.SetNbSamples(len(left))
	f.SetPts(int64(pts))
	if err := f.AllocBuffer(0); err != nil {
		return err
	}
	// Planar layout: concatenate the two float planes; SetBytes splits them
	// according to the frame's per-plane line size.
	plane := make([]byte, 2*len(left)*4)
	for i, v := range left {
		binary.LittleEndian.PutUint32(plane[i*4:], math.Float32bits(float32(v)))
	}
	off := len(left) * 4
	for i, v := range right {
		binary.LittleEndian.PutUint32(plane[off+i*4:], math.Float32bits(float32(v)))
	}
	if err := f.Data().SetBytes(plane, 0); err != nil {
		return err
	}
	return b.src.AddFrame(f, 0)
}

func (b *FFmpegBridge) drainFrames() ([]byte, error) {
	var out []byte
	for {
		f := astiav.AllocFrame()
		err := b.sink.GetFrame(f, 0)
		if err != nil {
			f.Free()
			var ae astiav.Error
			if errors.As(err, &ae) {
				if ae == astiav.ErrEagain || ae == astiav.ErrEof {
					return out, nil
				}
			}
			return nil, err
		}
		size, err := f.SamplesBufferSize(1)
		if err != nil {
			f.Free()
			return nil, err
		}
		buf := make([]byte, size)
		if _, err := f.SamplesCopyToBuffer(buf, 1); err != nil {
			f.Free()
			return nil, err
		}
		out = append(out, buf...)
		f.Free()
	}
}
