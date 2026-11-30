package transcode

import (
	"errors"
	"fmt"

	"github.com/asticode/go-astiav"

	"archivectl/internal/media"
	"archivectl/internal/rtp"
)

// VideoDecoder decodes Annex B H.264 access units into reusable frames.
type VideoDecoder struct {
	cc      *astiav.CodecContext
	pkt     *astiav.Packet
	pending *astiav.Frame
	width   int
	height  int
}

// NewVideoDecoder opens an H.264 decoder for the stream dimensions.
func NewVideoDecoder(v media.VideoSpec, threads int) (*VideoDecoder, error) {
	codec := astiav.FindDecoder(astiav.CodecIDH264)
	if codec == nil {
		return nil, errors.New("transcode: h264 decoder unavailable")
	}
	cc := astiav.AllocCodecContext(codec)
	cc.SetWidth(v.Width)
	cc.SetHeight(v.Height)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetThreadCount(threads)
	if err := cc.Open(codec, nil); err != nil {
		cc.Free()
		return nil, wrapClassError("open h264 decoder", err)
	}
	return &VideoDecoder{cc: cc, pkt: astiav.AllocPacket(), pending: astiav.AllocFrame(), width: v.Width, height: v.Height}, nil
}

// Close releases the decoder.
func (d *VideoDecoder) Close() {
	if d.cc != nil {
		d.cc.Free()
		d.cc = nil
	}
	if d.pkt != nil {
		d.pkt.Free()
		d.pkt = nil
	}
	if d.pending != nil {
		d.pending.Free()
		d.pending = nil
	}
}

// DecodedFrame is a decoded picture plus its access unit metadata.
type DecodedFrame struct {
	Frame    *astiav.Frame
	Key      bool
	Lost     bool
	RecvSeqs []uint64
}

// Decode feeds an access unit and returns the frames it produced.
func (d *VideoDecoder) Decode(au *rtp.AccessUnit) ([]DecodedFrame, error) {
	if au == nil || len(au.Data) == 0 {
		return nil, nil
	}
	var out []DecodedFrame
	if err := d.pkt.FromData(au.Data); err != nil {
		return nil, wrapClassError("load access unit", err)
	}
	d.pkt.SetPts(int64(au.RTPTS))
	d.pkt.SetDts(int64(au.RTPTS))
	if au.Key {
		d.pkt.SetFlags(d.pkt.Flags().Add(astiav.PacketFlagKey))
	}
	err := d.cc.SendPacket(d.pkt)
	d.pkt.Unref()
	if err != nil && !errors.Is(err, astiav.ErrEagain) {
		// A damaged unit may still be partially decodable; treat as recoverable
		// decode error and continue with the next unit.
		return nil, &decodeError{err: err}
	}
	for {
		err := d.cc.ReceiveFrame(d.pending)
		if err != nil {
			if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
				break
			}
			return out, &decodeError{err: err}
		}
		clone := d.pending.Clone()
		d.pending.Unref()
		out = append(out, DecodedFrame{
			Frame:    clone,
			Key:      clone.Flags().Has(astiav.FrameFlagKey),
			Lost:     au.LostGap,
			RecvSeqs: au.RecvSeqs,
		})
	}
	return out, nil
}

// Flush drains the decoder at end of stream.
func (d *VideoDecoder) Flush() ([]DecodedFrame, error) {
	var out []DecodedFrame
	if err := d.cc.SendPacket(nil); err != nil && !errors.Is(err, astiav.ErrEof) {
		return nil, &decodeError{err: err}
	}
	for {
		err := d.cc.ReceiveFrame(d.pending)
		if err != nil {
			break
		}
		clone := d.pending.Clone()
		d.pending.Unref()
		out = append(out, DecodedFrame{Frame: clone, Key: clone.Flags().Has(astiav.FrameFlagKey)})
	}
	return out, nil
}

// decodeError marks a recoverable decoding problem.
type decodeError struct{ err error }

func (e *decodeError) Error() string { return fmt.Sprintf("transcode: decode: %v", e.err) }
func (e *decodeError) Unwrap() error { return e.err }

// IsDecodeError reports whether err is a recoverable media decode failure.
func IsDecodeError(err error) bool {
	var de *decodeError
	return errors.As(err, &de)
}

// AudioDecoder decodes Opus packets into interleaved float32 PCM.
type AudioDecoder struct {
	cc      *astiav.CodecContext
	pkt     *astiav.Packet
	pending *astiav.Frame
	spec    media.AudioSpec
}

// NewAudioDecoder opens an Opus decoder at the analysis format.
func NewAudioDecoder(spec media.AudioSpec) (*AudioDecoder, error) {
	if spec.SampleRate <= 0 {
		spec = media.DefaultAudioSpec()
	}
	codec := astiav.FindDecoder(astiav.CodecIDOpus)
	if codec == nil {
		return nil, errors.New("transcode: opus decoder unavailable")
	}
	cc := astiav.AllocCodecContext(codec)
	cc.SetSampleRate(spec.SampleRate)
	cc.SetChannelLayout(channelLayout(spec.Channels))
	cc.SetSampleFormat(astiav.SampleFormatFltp)
	if err := cc.Open(codec, nil); err != nil {
		cc.Free()
		return nil, wrapClassError("open opus decoder", err)
	}
	return &AudioDecoder{cc: cc, pkt: astiav.AllocPacket(), pending: astiav.AllocFrame(), spec: spec}, nil
}

// Close releases the decoder.
func (d *AudioDecoder) Close() {
	if d.cc != nil {
		d.cc.Free()
		d.cc = nil
	}
	if d.pkt != nil {
		d.pkt.Free()
		d.pkt = nil
	}
	if d.pending != nil {
		d.pending.Free()
		d.pending = nil
	}
}

// DecodedAudio is one decoded PCM frame.
type DecodedAudio struct {
	Data     []float32
	Samples  int
	Lost     bool
	RecvSeqs []uint64
}

// Decode feeds one Opus packet.
func (d *AudioDecoder) Decode(au *rtp.AccessUnit) ([]DecodedAudio, error) {
	if au == nil || len(au.Data) == 0 {
		return nil, nil
	}
	var out []DecodedAudio
	if err := d.pkt.FromData(au.Data); err != nil {
		return nil, wrapClassError("load opus packet", err)
	}
	d.pkt.SetPts(int64(au.RTPTS))
	err := d.cc.SendPacket(d.pkt)
	d.pkt.Unref()
	if err != nil && !errors.Is(err, astiav.ErrEagain) {
		return nil, &decodeError{err: err}
	}
	for {
		err := d.cc.ReceiveFrame(d.pending)
		if err != nil {
			if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
				break
			}
			return out, &decodeError{err: err}
		}
		pcm, err := PcmToFloat(d.pending, d.spec.Channels)
		if err != nil {
			d.pending.Unref()
			return out, err
		}
		out = append(out, DecodedAudio{Data: pcm, Samples: d.pending.NbSamples(), Lost: au.LostGap, RecvSeqs: au.RecvSeqs})
		d.pending.Unref()
	}
	return out, nil
}

// Flush drains the decoder.
func (d *AudioDecoder) Flush() ([]DecodedAudio, error) {
	var out []DecodedAudio
	if err := d.cc.SendPacket(nil); err != nil && !errors.Is(err, astiav.ErrEof) {
		return nil, &decodeError{err: err}
	}
	for {
		err := d.cc.ReceiveFrame(d.pending)
		if err != nil {
			break
		}
		pcm, err := PcmToFloat(d.pending, d.spec.Channels)
		if err != nil {
			return out, err
		}
		out = append(out, DecodedAudio{Data: pcm, Samples: d.pending.NbSamples()})
		d.pending.Unref()
	}
	return out, nil
}
