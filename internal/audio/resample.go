package audio

import (
	"encoding/binary"
	"math"

	"bcast/internal/fault"

	"github.com/asticode/go-astiav"
)

// FrameToPCM deinterleaves a decoded planar-float frame into a PCM buffer
// at the frame's own sample rate.
func FrameToPCM(f *astiav.Frame) (*PCM, error) {
	if f.SampleFormat() != astiav.SampleFormatFltp {
		return nil, fault.New(fault.KindCorrupt, "audio-normalize", -1, -1,
			"expected fltp decoder output, got "+f.SampleFormat().String())
	}
	ch := f.ChannelLayout().Channels()
	n := f.NbSamples()
	raw, err := f.Data().Bytes(0)
	if err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "frame data unreadable")
	}
	p := &PCM{Rate: f.SampleRate(), Channels: ch, Samples: make([]float64, n*ch)}
	// Planes are tightly packed in the returned buffer; derive the stride
	// from its length rather than the (possibly stale) linesize.
	plane := len(raw) / ch
	for c := 0; c < ch; c++ {
		for i := 0; i < n; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(raw[c*plane+i*4:]))
			p.Samples[i*ch+c] = float64(v)
		}
	}
	return p, nil
}

// PCMToFrames chunks p into planar-float frames of frameSize samples with
// monotonically increasing PTS starting at pts0, in sample units.
func PCMToFrames(p *PCM, frameSize int, pts0 int64) ([]*astiav.Frame, error) {
	layout := astiav.ChannelLayoutStereo
	if p.Channels == 1 {
		layout = astiav.ChannelLayoutMono
	}
	var frames []*astiav.Frame
	total := int(p.Frames())
	for off := 0; off < total; off += frameSize {
		n := frameSize
		if off+n > total {
			n = total - off
		}
		f := astiav.AllocFrame()
		f.SetChannelLayout(layout)
		f.SetSampleFormat(astiav.SampleFormatFltp)
		f.SetSampleRate(p.Rate)
		f.SetNbSamples(n)
		f.SetPts(pts0 + int64(off))
		if err := f.AllocBuffer(0); err != nil {
			return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "frame buffer alloc")
		}
		raw := make([]byte, f.Linesize()[0]*p.Channels)
		for c := 0; c < p.Channels; c++ {
			for i := 0; i < n; i++ {
				v := float32(p.Samples[(off+i)*p.Channels+c])
				binary.LittleEndian.PutUint32(raw[c*f.Linesize()[0]+i*4:], math.Float32bits(v))
			}
		}
		if err := f.Data().SetBytes(raw, 0); err != nil {
			f.Free()
			return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "frame data write")
		}
		frames = append(frames, f)
	}
	return frames, nil
}

// Resample converts p to outRate via libswresample, keeping the channel
// count. It is a no-op copy when the rate already matches.
func Resample(p *PCM, outRate int) (*PCM, error) {
	if p.Rate == outRate {
		out := &PCM{Rate: p.Rate, Channels: p.Channels, Samples: make([]float64, len(p.Samples))}
		copy(out.Samples, p.Samples)
		return out, nil
	}
	src, err := PCMToFrames(p, 4096, 0)
	if err != nil {
		return nil, err
	}
	defer func() {
		for _, f := range src {
			f.Free()
		}
	}()
	swr := astiav.AllocSoftwareResampleContext()
	defer swr.Free()

	layout := astiav.ChannelLayoutStereo
	if p.Channels == 1 {
		layout = astiav.ChannelLayoutMono
	}
	est := int(p.Frames())*outRate/p.Rate + 4096
	dst := astiav.AllocFrame()
	defer dst.Free()
	dst.SetChannelLayout(layout)
	dst.SetSampleFormat(astiav.SampleFormatFltp)
	dst.SetSampleRate(outRate)
	dst.SetNbSamples(est)
	if err := dst.AllocBuffer(0); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "resample buffer alloc")
	}

	out := &PCM{Rate: outRate, Channels: p.Channels}
	collect := func() error {
		piece, err := FrameToPCM(dst)
		if err != nil {
			return err
		}
		out.Samples = append(out.Samples, piece.Samples...)
		return nil
	}
	for _, f := range src {
		if err := swr.ConvertFrame(f, dst); err != nil {
			return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "resample convert")
		}
		if dst.NbSamples() > 0 {
			if err := collect(); err != nil {
				return nil, err
			}
		}
	}
	for {
		if err := swr.ConvertFrame(nil, dst); err != nil {
			return nil, fault.Wrap(fault.KindCorrupt, "audio-normalize", err, "resample flush")
		}
		if dst.NbSamples() == 0 {
			break
		}
		if err := collect(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
