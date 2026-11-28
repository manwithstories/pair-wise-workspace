package fixture

import (
	"errors"
	"math"

	"bcast/internal/audio"
	"bcast/internal/fault"
	"bcast/internal/packager"

	"github.com/asticode/go-astiav"
)

// encodeResult reports what went into the reference TS.
type encodeResult struct {
	durationUs   int64
	videoPackets int
	audioPackets int
	audioSamples int64
}

const (
	videoWidth, videoHeight = 640, 360
	videoFPS                = 25
)

// encodeTS encodes a deterministic test pattern (moving block over a
// gradient) and a 1 kHz tone into an MPEG-TS file via libx264 and the
// native AAC encoder.
func encodeTS(path string, o Options) (*encodeResult, error) {
	mux, err := packager.New(path)
	if err != nil {
		return nil, err
	}

	streamTB := astiav.NewRational(1, 90000)

	// --- video encoder ---
	vcodec := astiav.FindEncoderByName("libx264")
	if vcodec == nil {
		return nil, fault.New(fault.KindUnknown, "fixture", -1, -1, "libx264 not available")
	}
	vcc := astiav.AllocCodecContext(vcodec)
	defer vcc.Free()
	vcc.SetWidth(videoWidth)
	vcc.SetHeight(videoHeight)
	vcc.SetPixelFormat(astiav.PixelFormatYuv420P)
	vcc.SetTimeBase(astiav.NewRational(1, videoFPS))
	vcc.SetFramerate(astiav.NewRational(videoFPS, 1))
	vcc.SetBitRate(int64(o.VideoBitrate))
	vcc.SetGopSize(videoFPS * 2)
	vcc.SetMaxBFrames(0)
	vcc.SetFlags(astiav.NewCodecContextFlags(astiav.CodecContextFlagGlobalHeader))
	opts := astiav.NewDictionary()
	defer opts.Free()
	if err := opts.Set("preset", "veryfast", 0); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "x264 preset")
	}
	if err := vcc.Open(vcodec, opts); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "open libx264")
	}
	vst, err := mux.AddStream(vcc, streamTB)
	if err != nil {
		return nil, err
	}

	// --- audio encoder ---
	var acodec *astiav.Codec
	if o.AudioCodec == "mp3" {
		acodec = astiav.FindEncoderByName("libmp3lame") // unsupported downstream
	} else {
		acodec = astiav.FindEncoder(astiav.CodecIDAac)
	}
	if acodec == nil {
		return nil, fault.New(fault.KindUnknown, "fixture", -1, -1, "audio encoder not available")
	}
	acc := astiav.AllocCodecContext(acodec)
	defer acc.Free()
	acc.SetSampleRate(o.AudioRate)
	acc.SetChannelLayout(astiav.ChannelLayoutStereo)
	acc.SetSampleFormat(astiav.SampleFormatFltp)
	acc.SetBitRate(int64(o.AudioBitrate))
	acc.SetTimeBase(astiav.NewRational(1, o.AudioRate))
	acc.SetFlags(astiav.NewCodecContextFlags(astiav.CodecContextFlagGlobalHeader))
	if err := acc.Open(acodec, nil); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "open aac encoder")
	}
	ast, err := mux.AddStream(acc, streamTB)
	if err != nil {
		return nil, err
	}

	if err := mux.WriteHeader(); err != nil {
		return nil, err
	}

	// --- encode video frames ---
	nFrames := int(o.DurationSec * videoFPS)
	type pkt struct {
		data     *astiav.Packet
		stream   int
		dts90k   int64
		duration int64
	}
	var packets []pkt
	collect := func(cc *astiav.CodecContext, tb astiav.Rational, streamIdx int) error {
		for {
			p := astiav.AllocPacket()
			err := cc.ReceivePacket(p)
			if err != nil {
				p.Free()
				if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
					return nil
				}
				return fault.Wrap(fault.KindUnknown, "fixture", err, "receive packet")
			}
			p.RescaleTs(tb, streamTB)
			q := pkt{data: p, stream: streamIdx, dts90k: p.Dts(), duration: p.Duration()}
			packets = append(packets, q)
		}
	}

	vf := astiav.AllocFrame()
	defer vf.Free()
	vf.SetWidth(videoWidth)
	vf.SetHeight(videoHeight)
	vf.SetPixelFormat(astiav.PixelFormatYuv420P)
	if err := vf.AllocBuffer(1); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "video frame buffer")
	}
	for i := 0; i < nFrames; i++ {
		fillVideoFrame(vf, i)
		vf.SetPts(int64(i))
		if err := vcc.SendFrame(vf); err != nil {
			return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "send video frame")
		}
		if err := collect(vcc, vcc.TimeBase(), vst.Index()); err != nil {
			return nil, err
		}
	}
	if err := vcc.SendFrame(nil); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "flush video")
	}
	if err := collect(vcc, vcc.TimeBase(), vst.Index()); err != nil {
		return nil, err
	}

	// --- encode audio (1 kHz tone at about -25 LUFS) ---
	nSamples := int(o.DurationSec * float64(o.AudioRate))
	pcm := &audio.PCM{Rate: o.AudioRate, Channels: 2, Samples: make([]float64, nSamples*2)}
	for i := 0; i < nSamples; i++ {
		v := 0.0562 * math.Sin(2*math.Pi*1000*float64(i)/float64(o.AudioRate))
		pcm.Samples[2*i], pcm.Samples[2*i+1] = v, v
	}
	frameSize := acc.FrameSize()
	if frameSize <= 0 {
		frameSize = 1024
	}
	aframes, err := audio.PCMToFrames(pcm, frameSize, 0)
	if err != nil {
		return nil, err
	}
	for _, af := range aframes {
		if err := acc.SendFrame(af); err != nil {
			af.Free()
			return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "send audio frame")
		}
		af.Free()
		if err := collect(acc, acc.TimeBase(), ast.Index()); err != nil {
			return nil, err
		}
	}
	if err := acc.SendFrame(nil); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "fixture", err, "flush audio")
	}
	if err := collect(acc, acc.TimeBase(), ast.Index()); err != nil {
		return nil, err
	}

	// --- interleave by 90 kHz DTS and write ---
	for i := 0; i < len(packets); i++ { // insertion sort: lists are nearly sorted
		for j := i + 1; j < len(packets); j++ {
			if packets[j].dts90k < packets[i].dts90k {
				packets[i], packets[j] = packets[j], packets[i]
			}
		}
	}
	res := &encodeResult{audioSamples: int64(nSamples)}
	var maxEnd int64
	for _, q := range packets {
		q.data.SetStreamIndex(q.stream)
		if err := mux.WritePacket(q.data); err != nil {
			mux.Abort()
			return nil, err
		}
		if end := q.dts90k + q.duration; end > maxEnd {
			maxEnd = end
		}
		if q.stream == vst.Index() {
			res.videoPackets++
		} else {
			res.audioPackets++
		}
		q.data.Free()
	}
	if err := mux.Close(); err != nil {
		return nil, err
	}
	res.durationUs = maxEnd * 1_000_000 / 90_000
	return res, nil
}

// fillVideoFrame paints a scrolling gradient with a moving bright box.
func fillVideoFrame(f *astiav.Frame, idx int) {
	ls := f.Linesize()
	w, h := f.Width(), f.Height()
	buf := make([]byte, h*ls[0]+(h/2)*ls[1]+(h/2)*ls[2])
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			buf[y*ls[0]+x] = byte((x + y + idx*4) % 256)
		}
	}
	bx, by := (idx*7)%(w-64), (idx*3)%(h-64)
	for y := by; y < by+64; y++ {
		for x := bx; x < bx+64; x++ {
			buf[y*ls[0]+x] = 235
		}
	}
	uOfs := h * ls[0]
	vOfs := uOfs + (h/2)*ls[1]
	for y := 0; y < h/2; y++ {
		for x := 0; x < w/2; x++ {
			buf[uOfs+y*ls[1]+x] = 128
			buf[vOfs+y*ls[2]+x] = byte(96 + (x+idx)%64)
		}
	}
	f.Data().SetBytes(buf, 1) //nolint:errcheck // buffer is built to the frame layout
}
