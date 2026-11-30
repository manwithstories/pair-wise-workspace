// Package transcode decodes and re-encodes media elements into Matroska
// segments through go-astiav. Every resource allocated for a segment is owned
// by a session and released when the segment finishes or the caller cancels,
// so memory does not grow with the length of the source material.
package transcode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/asticode/go-astiav"

	"archivectl/internal/media"
)

// Options configure segment encoding.
type Options struct {
	TargetBitrate int
	AudioBitrate  int
	AudioCodec    string
	VideoPreset   string
	Threads       int
}

// DefaultOptions target 1.2 Mbit/s with Opus audio.
func DefaultOptions() Options {
	return Options{TargetBitrate: 1_200_000, AudioBitrate: 96_000, AudioCodec: "opus", VideoPreset: "veryfast", Threads: 1}
}

// Validate clamps the options into supported ranges.
func (o *Options) Validate() error {
	if o.TargetBitrate < 50_000 || o.TargetBitrate > 50_000_000 {
		return fmt.Errorf("transcode: target bitrate %d outside supported range", o.TargetBitrate)
	}
	if o.AudioBitrate <= 0 {
		o.AudioBitrate = 96_000
	}
	if o.Threads <= 0 {
		o.Threads = 1
	}
	if o.Threads > 8 {
		o.Threads = 8
	}
	if o.VideoPreset == "" {
		o.VideoPreset = "veryfast"
	}
	return nil
}

// AudioFrame is one PCM frame in the analysis format.
type AudioFrame struct {
	PTS     int64
	Samples int
	Data    []float32
	Missing bool
}

// VideoFrame is a decoded picture supplied by the engine's decoder.
type VideoFrame struct {
	Frame    *astiav.Frame
	PTS      int64
	Keyframe bool
}

// Result summarises an encoded segment.
type Result struct {
	Path          string
	Bytes         int64
	SHA256        string
	VideoBytes    int64
	AudioBytes    int64
	VideoPackets  int
	AudioPackets  int
	FirstVideoPTS int64
	LastVideoPTS  int64
	FirstAudioPTS int64
	LastAudioPTS  int64
	Error         error
}

// ErrClosed reports use of an engine after Close.
var ErrClosed = errors.New("transcode: engine closed")

// Engine owns the encoder state and temporary directory for one run.
type Engine struct {
	opts   Options
	video  media.VideoSpec
	audio  media.AudioSpec
	closed bool
	tmpDir string
}

// NewEngine creates an engine bound to the decoded formats.
func NewEngine(opts Options, video media.VideoSpec, audio media.AudioSpec, tmpDir string) (*Engine, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	return &Engine{opts: opts, video: video, audio: audio, tmpDir: tmpDir}, nil
}

// Close marks the engine closed; later Encode calls fail cleanly.
func (e *Engine) Close() {
	e.closed = true
}

// tmpPath builds a unique temporary segment name in the engine's temp dir.
func (e *Engine) tmpPath(name string) string {
	return filepath.Join(e.tmpDir, name)
}

// MuxPacket is an encoded packet awaiting interleaving.
type muxPacket struct {
	data      []byte
	pts       int64
	key       bool
	streamIdx int
}

// Encode writes one Matroska segment. The video frames must start with a
// keyframe; callers obtain them from the clock-ordered segment range. Audio is
// optional; when absent the segment still carries a decodable video track.
func (e *Engine) Encode(name string, vframes []media.VideoElement, aframes []AudioFrame) (*Result, error) {
	if e.closed {
		return nil, ErrClosed
	}
	if len(vframes) == 0 {
		return nil, errors.New("transcode: no video frames")
	}
	res := &Result{Path: name}
	tmp := e.tmpPath(name + ".part")
	defer os.Remove(tmp)

	ofc, err := astiav.AllocOutputFormatContext(nil, "matroska", tmp)
	if err != nil {
		return nil, wrapClassError("allocate output", err)
	}
	defer ofc.Free()
	ofc.SetFlags(ofc.Flags().Add(astiav.FormatContextFlagBitexact))

	tb := astiav.NewRational(1, 1000)
	fps := e.video.FPS
	if fps <= 0 {
		fps = 24
	}
	// The encoder follows the decoded picture size so any source resolution
	// round-trips without configuration drift.
	spec := e.video
	if fr, ok := vframes[0].Frame.(*astiav.Frame); ok && fr != nil && fr.Width() > 0 && fr.Height() > 0 {
		spec.Width = fr.Width()
		spec.Height = fr.Height()
	}
	// Encoder time base is exactly one frame; frames are fed with their
	// ordinal so CFR output never sees duplicate timestamps.
	encTB := astiav.NewRational(1, fps)

	venc, vstream, err := e.openVideo(ofc, spec, tb, encTB)
	if err != nil {
		return nil, err
	}
	defer venc.Free()

	var aenc *astiav.CodecContext
	var astream *astiav.Stream
	if len(aframes) > 0 {
		aenc, astream, err = e.openAudio(ofc)
		if err != nil {
			return nil, err
		}
		defer aenc.Free()
	}

	io, err := astiav.OpenIOContext(tmp, astiav.NewIOContextFlags(astiav.IOContextFlagWrite), nil, nil)
	if err != nil {
		return nil, wrapClassError("open output", err)
	}
	defer io.Close()
	ofc.SetPb(io)
	if err := ofc.WriteHeader(nil); err != nil {
		return nil, wrapClassError("write header", err)
	}

	var pkts []muxPacket
	collect := func(cc *astiav.CodecContext, streamIdx int, srcTB, dstTB astiav.Rational) error {
		p := astiav.AllocPacket()
		for {
			err := cc.ReceivePacket(p)
			if err != nil {
				p.Free()
				if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
					return nil
				}
				return wrapClassError("receive packet", err)
			}
			if p.StreamIndex() >= 0 {
				p.SetStreamIndex(streamIdx)
			}
			p.RescaleTs(srcTB, dstTB)
			data := append([]byte(nil), p.Data()...)
			pkts = append(pkts, muxPacket{data: data, pts: p.Pts(), key: p.Flags().Has(astiav.PacketFlagKey), streamIdx: streamIdx})
			p.Unref()
		}
	}

	// Video: re-encode every decoded frame with its unified PTS.
	for i := range vframes {
		vf := vframes[i]
		frame, ok := vf.Frame.(*astiav.Frame)
		if !ok || frame == nil {
			return nil, errors.New("transcode: video element without decoded frame")
		}
		if i == 0 && !vf.Keyframe {
			return nil, errors.New("transcode: segment does not start with a keyframe")
		}
		frame.SetPts(int64(i))
		if err := venc.SendFrame(frame); err != nil {
			return nil, wrapClassError("send video frame", err)
		}
		if err := collect(venc, vstream.Index(), encTB, tb); err != nil {
			return nil, err
		}
		res.LastVideoPTS = int64(i) * 1000 / int64(fps)
	}
	if err := venc.SendFrame(nil); err != nil {
		return nil, wrapClassError("flush video encoder", err)
	}
	if err := collect(venc, vstream.Index(), encTB, tb); err != nil {
		return nil, err
	}

	if aenc != nil {
		abin := &audioBin{e: e, enc: aenc, dst: astream.TimeBase()}
		var audioBase int64
		if len(aframes) > 0 {
			audioBase = aframes[0].PTS
		}
		for _, af := range aframes {
			// Audio shares the segment clock, starting at zero.
			af.PTS -= audioBase
			if af.PTS < 0 {
				af.PTS = 0
			}
			if err := abin.push(af, &pkts, collect); err != nil {
				return nil, err
			}
		}
		res.FirstAudioPTS = abin.base
		res.LastAudioPTS = abin.base + abin.pos*1_000_000/int64(e.audio.SampleRate)
		if err := abin.flush(&pkts, collect); err != nil {
			return nil, err
		}
	}

	sort.SliceStable(pkts, func(i, j int) bool {
		if pkts[i].pts != pkts[j].pts {
			return pkts[i].pts < pkts[j].pts
		}
		return pkts[i].streamIdx < pkts[j].streamIdx
	})
	for _, mp := range pkts {
		p := astiav.AllocPacket()
		if err := p.FromData(mp.data); err != nil {
			p.Free()
			return nil, wrapClassError("build packet", err)
		}
		p.SetStreamIndex(mp.streamIdx)
		p.SetPts(mp.pts)
		p.SetDts(mp.pts)
		if mp.key {
			p.SetFlags(p.Flags().Add(astiav.PacketFlagKey))
		}
		if mp.streamIdx == vstream.Index() {
			res.VideoPackets++
			res.VideoBytes += int64(len(mp.data))
		} else {
			res.AudioPackets++
			res.AudioBytes += int64(len(mp.data))
		}
		err := ofc.WriteInterleavedFrame(p)
		p.Free()
		if err != nil {
			return nil, wrapClassError("write frame", err)
		}
	}
	if err := ofc.WriteTrailer(); err != nil {
		return nil, wrapClassError("write trailer", err)
	}
	if err := io.Close(); err != nil {
		return nil, wrapClassError("close output", err)
	}
	if err := os.Rename(tmp, e.tmpPath(name)); err != nil {
		return nil, wrapClassError("finalize segment", err)
	}
	info, err := os.Stat(e.tmpPath(name))
	if err != nil {
		return nil, wrapClassError("stat segment", err)
	}
	res.Bytes = info.Size()
	res.Path = e.tmpPath(name)
	return res, nil
}

// openVideo configures the H.264 encoder and its output stream.
func (e *Engine) openVideo(ofc *astiav.FormatContext, spec media.VideoSpec, tb, encTB astiav.Rational) (*astiav.CodecContext, *astiav.Stream, error) {
	codec := astiav.FindEncoder(astiav.CodecIDH264)
	if codec == nil {
		return nil, nil, errors.New("transcode: h264 encoder unavailable")
	}
	cc := astiav.AllocCodecContext(codec)
	cc.SetWidth(spec.Width)
	cc.SetHeight(spec.Height)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetTimeBase(encTB)
	cc.SetFramerate(astiav.NewRational(spec.FPS, 1))
	cc.SetGopSize(spec.FPS * 2)
	cc.SetMaxBFrames(0)
	cc.SetThreadCount(e.opts.Threads)
	// The target bitrate covers video plus the audio track, so the video
	// encoder is budgeted with the audio rate reserved.
	videoRate := e.opts.TargetBitrate - e.opts.AudioBitrate
	if videoRate < e.opts.TargetBitrate/4 {
		videoRate = e.opts.TargetBitrate * 3 / 4
	}
	cc.SetBitRate(int64(videoRate))
	cc.SetRateControlMaxRate(int64(videoRate))
	cc.SetRateControlMinRate(int64(videoRate))
	cc.SetRateControlBufferSize(videoRate)
	cc.SetFlags(cc.Flags().Add(astiav.CodecContextFlagGlobalHeader))
	d := astiav.NewDictionary()
	defer d.Free()
	d.Set("preset", e.opts.VideoPreset, astiav.NewDictionaryFlags())
	keyint := spec.FPS * 2
	d.Set("x264-params", fmt.Sprintf("nal-hrd=cbr:force-cfr=1:keyint=%d:min-keyint=%d:scenecut=0:rc-lookahead=0:filler=1", keyint, keyint), astiav.NewDictionaryFlags())
	if err := cc.Open(codec, d); err != nil {
		cc.Free()
		return nil, nil, wrapClassError("open video encoder", err)
	}
	st := ofc.NewStream(codec)
	if st == nil {
		cc.Free()
		return nil, nil, errors.New("transcode: cannot create video stream")
	}
	if err := cc.ToCodecParameters(st.CodecParameters()); err != nil {
		cc.Free()
		return nil, nil, wrapClassError("video parameters", err)
	}
	st.SetTimeBase(tb)
	st.SetAvgFrameRate(astiav.NewRational(spec.FPS, 1))
	return cc, st, nil
}

// openAudio configures the Opus encoder and its output stream.
func (e *Engine) openAudio(ofc *astiav.FormatContext) (*astiav.CodecContext, *astiav.Stream, error) {
	codec := astiav.FindEncoderByName("libopus")
	if codec == nil {
		codec = astiav.FindEncoder(astiav.CodecIDOpus)
	}
	if codec == nil {
		return nil, nil, errors.New("transcode: opus encoder unavailable")
	}
	cc := astiav.AllocCodecContext(codec)
	cc.SetSampleRate(e.audio.SampleRate)
	cc.SetChannelLayout(channelLayout(e.audio.Channels))
	cc.SetSampleFormat(astiav.SampleFormatFlt)
	cc.SetTimeBase(astiav.NewRational(1, e.audio.SampleRate))
	cc.SetBitRate(int64(e.opts.AudioBitrate))
	d := astiav.NewDictionary()
	defer d.Free()
	d.Set("application", "audio", astiav.NewDictionaryFlags())
	d.Set("frame_duration", "20", astiav.NewDictionaryFlags())
	d.Set("vbr", "off", astiav.NewDictionaryFlags())
	if err := cc.Open(codec, d); err != nil {
		cc.Free()
		return nil, nil, wrapClassError("open audio encoder", err)
	}
	st := ofc.NewStream(codec)
	if st == nil {
		cc.Free()
		return nil, nil, errors.New("transcode: cannot create audio stream")
	}
	if err := cc.ToCodecParameters(st.CodecParameters()); err != nil {
		cc.Free()
		return nil, nil, wrapClassError("audio parameters", err)
	}
	st.SetTimeBase(astiav.NewRational(1, e.audio.SampleRate))
	return cc, st, nil
}

func channelLayout(ch int) astiav.ChannelLayout {
	if ch >= 2 {
		return astiav.ChannelLayoutStereo
	}
	return astiav.ChannelLayoutMono
}

// audioBin re-chunks PCM into the encoder's fixed frame size.
type audioBin struct {
	e    *Engine
	enc  *astiav.CodecContext
	dst  astiav.Rational
	buf  []float32
	base int64
	have bool
	pos  int64
}

func (b *audioBin) push(af AudioFrame, pkts *[]muxPacket, collect func(*astiav.CodecContext, int, astiav.Rational, astiav.Rational) error) error {
	if af.Missing || len(af.Data) == 0 {
		return nil
	}
	if !b.have {
		b.base = af.PTS
		b.pos = 0
		b.have = true
	}
	b.buf = append(b.buf, af.Data...)
	ch := b.e.audio.Channels
	size := b.e.audio.FrameSize
	if size <= 0 {
		size = 960
	}
	for len(b.buf) >= size*ch {
		if err := b.emit(b.buf[:size*ch], pkts, collect); err != nil {
			return err
		}
		b.buf = append(b.buf[:0], b.buf[size*ch:]...)
	}
	return nil
}

func (b *audioBin) flush(pkts *[]muxPacket, collect func(*astiav.CodecContext, int, astiav.Rational, astiav.Rational) error) error {
	ch := b.e.audio.Channels
	size := b.e.audio.FrameSize
	if len(b.buf) > 0 {
		pad := make([]float32, size*ch)
		copy(pad, b.buf)
		if err := b.emit(pad, pkts, collect); err != nil {
			return err
		}
		b.buf = nil
	}
	if err := b.enc.SendFrame(nil); err != nil {
		return wrapClassError("flush audio encoder", err)
	}
	return collect(b.enc, 1, astiav.NewRational(1, b.e.audio.SampleRate), astiav.NewRational(1, 1000))
}

func (b *audioBin) emit(data []float32, pkts *[]muxPacket, collect func(*astiav.CodecContext, int, astiav.Rational, astiav.Rational) error) error {
	ch := b.e.audio.Channels
	size := b.e.audio.FrameSize
	frame := astiav.AllocFrame()
	frame.SetNbSamples(size)
	frame.SetSampleRate(b.e.audio.SampleRate)
	frame.SetSampleFormat(astiav.SampleFormatFlt)
	frame.SetChannelLayout(channelLayout(ch))
	frame.SetPts(b.pos)
	if err := frame.AllocBuffer(0); err != nil {
		frame.Free()
		return wrapClassError("allocate audio buffer", err)
	}
	raw := float32ToBytes(data)
	if err := frame.Data().SetBytes(raw, 0); err != nil {
		frame.Free()
		return wrapClassError("fill audio buffer", err)
	}
	err := b.enc.SendFrame(frame)
	frame.Free()
	if err != nil {
		return wrapClassError("send audio frame", err)
	}
	b.pos += int64(size)
	// The muxer wants monotonic timestamps; PTS is rewritten relative later.
	return collect(b.enc, 1, astiav.NewRational(1, b.e.audio.SampleRate), astiav.NewRational(1, 1000))
}
