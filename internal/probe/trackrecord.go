package probe

import (
	"fmt"
	"strings"

	"github.com/asticode/go-astiav"

	"archive/internal/model"
)

// trackRecord builds the unified track record for one stream, gathering
// raw rotation/crop/colour observations from every available source.
func trackRecord(assetID string, idx int, s *astiav.Stream, fc *astiav.FormatContext, infos []TrackInfo) model.TrackRecord {
	cp := s.CodecParameters()
	tb := s.TimeBase()
	tr := model.TrackRecord{
		AssetID:     assetID,
		StreamIndex: idx,
		MediaType:   mediaType(cp.MediaType()),
		Codec:       cp.CodecID().Name(),
		TimeBase:    model.Rational{Num: int64(tb.Num()), Den: int64(tb.Den())},
		Width:       cp.Width(),
		Height:      cp.Height(),
	}
	if tr.MediaType != model.MediaVideo {
		return tr
	}
	// Rotation: display matrix (container) vs rotate tag.
	if dm, ok := cp.SideData().DisplayMatrix().Get(); ok {
		tr.RotationObs = append(tr.RotationObs, model.Observation{
			Source: model.SrcDisplayMatrix,
			Value:  formatDegrees(dm.Rotation()),
		})
	}
	var info *TrackInfo
	if vi := videoTrackIndex(idx, fc, infos); vi >= 0 {
		info = &infos[vi]
		if _, ok := cp.SideData().DisplayMatrix().Get(); !ok {
			if rot := MatrixRotation(info.Matrix); rot != 0 {
				tr.RotationObs = append(tr.RotationObs, model.Observation{
					Source: model.SrcDisplayMatrix,
					Value:  formatDegrees(rot),
				})
			}
		}
	}
	if e := s.Metadata().Get("rotate", nil, 0); e != nil {
		tr.RotationObs = append(tr.RotationObs, model.Observation{
			Source: model.SrcRotateTag, Value: e.Value(),
		})
	}
	if e := fc.Metadata().Get("rotate", nil, 0); e != nil {
		tr.RotationObs = append(tr.RotationObs, model.Observation{
			Source: model.SrcRotateTag, Value: e.Value(),
		})
	}
	// Crop: clean aperture side data vs coded size.
	if info != nil && info.HasClap {
		w := info.Clap[0] / max1(info.Clap[1])
		h := info.Clap[2] / max1(info.Clap[3])
		tr.CropObs = append(tr.CropObs, model.Observation{
			Source: model.SrcClap,
			Value:  fmt.Sprintf("%dx%d", w, h),
		})
	}
	tr.CropObs = append(tr.CropObs, model.Observation{
		Source: model.SrcCodedSize,
		Value:  fmt.Sprintf("%dx%d", cp.Width(), cp.Height()),
	})
	// Colour: codec parameters vs container tag.
	tr.ColorObs = append(tr.ColorObs, model.Observation{
		Source: model.SrcCodecColor,
		Value: colorTriple(
			colorPrimariesName(cp.ColorPrimaries()),
			colorTransferName(cp.ColorTransferCharacteristic()),
			cp.ColorSpace().String(),
		),
	})
	if e := fc.Metadata().Get("color_primaries", nil, 0); e != nil {
		tr.ColorObs = append(tr.ColorObs, model.Observation{
			Source: model.SrcColorTag, Value: colorTriple(e.Value(), "-", "-"),
		})
	}
	return tr
}

// videoTrackIndex maps a video stream index to its container track
// (matching video-handler tracks in order). Returns -1 if unknown.
func videoTrackIndex(streamIdx int, fc *astiav.FormatContext, infos []TrackInfo) int {
	if len(infos) == 0 {
		return -1
	}
	videoStream := -1
	for i, s := range fc.Streams() {
		if s.CodecParameters().MediaType() == astiav.MediaTypeVideo {
			videoStream++
		}
		if i == streamIdx {
			break
		}
	}
	videoTrak := -1
	for j, ti := range infos {
		if ti.Handler == "vide" {
			videoTrak++
			if videoTrak == videoStream {
				return j
			}
		}
	}
	return -1
}

func mediaType(mt astiav.MediaType) string {
	switch mt {
	case astiav.MediaTypeVideo:
		return model.MediaVideo
	case astiav.MediaTypeAudio:
		return model.MediaAudio
	default:
		return model.MediaOther
	}
}

// colorTriple normalises a colour triple; unspecified fields become "-".
func colorTriple(p, t, s string) string {
	norm := func(v string) string {
		if v == "" || strings.HasPrefix(v, "unspecified") || v == "unknown" {
			return "-"
		}
		return v
	}
	return norm(p) + "/" + norm(t) + "/" + norm(s)
}

func formatDegrees(v float64) string {
	return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.2f", v), "0"), ".")
}

// colorPrimariesName maps the codec enum to a canonical tag name.
func colorPrimariesName(p astiav.ColorPrimaries) string {
	switch p {
	case astiav.ColorPrimariesBt709:
		return "bt709"
	case astiav.ColorPrimariesBt470M:
		return "bt470m"
	case astiav.ColorPrimariesBt470Bg:
		return "bt470bg"
	case astiav.ColorPrimariesSmpte170M:
		return "smpte170m"
	case astiav.ColorPrimariesBt2020:
		return "bt2020"
	case astiav.ColorPrimariesSmpte432:
		return "smpte432"
	default:
		return ""
	}
}

// colorTransferName maps the codec enum to a canonical tag name.
func colorTransferName(t astiav.ColorTransferCharacteristic) string {
	switch t {
	case astiav.ColorTransferCharacteristicBt709:
		return "bt709"
	case astiav.ColorTransferCharacteristicGamma22:
		return "gamma22"
	case astiav.ColorTransferCharacteristicGamma28:
		return "gamma28"
	case astiav.ColorTransferCharacteristicSmpte170M:
		return "smpte170m"
	case astiav.ColorTransferCharacteristicBt202010:
		return "bt2020-10"
	case astiav.ColorTransferCharacteristicBt202012:
		return "bt2020-12"
	case astiav.ColorTransferCharacteristicSmpte2084:
		return "smpte2084"
	case astiav.ColorTransferCharacteristicAribStdB67:
		return "arib-std-b67"
	default:
		return ""
	}
}

func max1(v uint32) uint32 {
	if v == 0 {
		return 1
	}
	return v
}
