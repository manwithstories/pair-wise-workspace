package transcode

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/asticode/go-astiav"

	"archivectl/internal/model"
)

// wrapClassError turns an astiav failure into a classified encode error.
func wrapClassError(stage string, err error) error {
	if err == nil {
		return nil
	}
	f := model.NewFault(model.ClassEncodeError, nil, stage+": "+err.Error())
	return &model.UnrecoverableError{Fault: f, Err: err}
}

// float32ToBytes serialises planar float32 samples little endian.
func float32ToBytes(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return b
}

// bytesToFloat32 parses little endian float32 samples.
func bytesToFloat32(b []byte) []float32 {
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

// InterleavePlanar converts planar float32 audio frames to interleaved.
func InterleavePlanar(planes [][]float32, channels int) []float32 {
	if len(planes) == 0 {
		return nil
	}
	n := len(planes[0])
	out := make([]float32, n*channels)
	for c := 0; c < channels && c < len(planes); c++ {
		p := planes[c]
		for i := 0; i < n && i < len(p); i++ {
			out[i*channels+c] = p[i]
		}
	}
	return out
}

// PcmToFloat converts a decoded audio frame to interleaved float32 at the
// analysis format. Sample rates and layouts must already match.
func PcmToFloat(f *astiav.Frame, channels int) ([]float32, error) {
	if f == nil {
		return nil, fmt.Errorf("transcode: nil audio frame")
	}
	raw, err := f.Data().Bytes(0)
	if err != nil {
		return nil, err
	}
	n := f.NbSamples()
	ch := channels
	if ch <= 0 {
		ch = f.ChannelLayout().Channels()
	}
	switch f.SampleFormat() {
	case astiav.SampleFormatFltp:
		planes := make([][]float32, ch)
		off := 0
		for c := 0; c < ch; c++ {
			planes[c] = bytesToFloat32(raw[off : off+n*4])
			off += n * 4
		}
		return InterleavePlanar(planes, ch), nil
	case astiav.SampleFormatFlt:
		return bytesToFloat32(raw[:n*ch*4]), nil
	default:
		return nil, fmt.Errorf("transcode: unsupported sample format %s", f.SampleFormat())
	}
}
