package media

import (
	"math"

	"github.com/asticode/go-astiav"
)

// attachContainerDecls pulls container/codec-level declarations: rotation
// from the display-matrix coded side data, color description from the codec
// parameters. These are OriginContainer candidates. Geometry-derived values
// (identity rotation, full-frame crop, unspecified color) are attached
// separately as OriginInferred by the normalization stage.
func attachContainerDecls(tm *TrackMeta, cp *astiav.CodecParameters) {
	if tm.MediaType != "video" {
		return
	}
	// Rotation: MOV/MP4 display matrix carried as coded side data.
	if dm, ok := cp.SideData().DisplayMatrix().Get(); ok {
		angle := dm.Rotation() // degrees, counter-clockwise
		rot := normalizeRotationDegrees(angle)
		tm.Rotation = append(tm.Rotation, Scalar[int]{Value: rot, Origin: OriginContainer})
	}
	// Color description declared by the codec bitstream/container headers.
	desc := ColorDesc{
		Primaries: colorPrimariesName(cp.ColorPrimaries()),
		Transfer:  colorTransferName(cp.ColorTransferCharacteristic()),
		Space:     cp.ColorSpace().Name(),
		Range:     cp.ColorRange().Name(),
	}
	if hasExplicitColor(desc) {
		tm.Color = append(tm.Color, Scalar[ColorDesc]{Value: desc, Origin: OriginContainer})
	}
}

// attachTrackDecl mounts the explicit EDL/manifest declarations at the
// highest-precedence origin.
func attachTrackDecl(tm *TrackMeta, decl TrackDecl) {
	if decl.HasRotation {
		tm.Rotation = append(tm.Rotation, Scalar[int]{
			Value: normalizeRotationDegrees(float64(decl.Rotation)), Origin: OriginTrack,
		})
	}
	if decl.HasCrop {
		tm.Crop = append(tm.Crop, Scalar[Crop]{Value: decl.Crop, Origin: OriginTrack})
	}
	if decl.HasColor {
		tm.Color = append(tm.Color, Scalar[ColorDesc]{Value: decl.Color, Origin: OriginTrack})
	}
}

// normalizeRotationDegrees maps arbitrary angles to the four orthogonal
// presentation rotations FFmpeg/MOV actually express (0/90/180/270).
func normalizeRotationDegrees(angle float64) int {
	// MOV matrix rotation is reported counter-clockwise; normalize to [0,360).
	a := math.Mod(angle, 360)
	if a < 0 {
		a += 360
	}
	// Snap to nearest 90 to absorb float representation noise.
	r := int(math.Round(a/90.0)) * 90
	if r == 360 {
		r = 0
	}
	return r
}

func hasExplicitColor(d ColorDesc) bool {
	return d.Primaries != "" && d.Primaries != "unknown" && d.Primaries != "unspecified"
}

// colorPrimariesName maps the subset of AVColorPrimaries used by the
// fixtures; go-astiav exposes no Name() helper for this enum.
func colorPrimariesName(v astiav.ColorPrimaries) string {
	switch v {
	case astiav.ColorPrimariesUnspecified:
		return "unspecified"
	case astiav.ColorPrimariesBt709:
		return "bt709"
	case astiav.ColorPrimariesBt2020:
		return "bt2020"
	case astiav.ColorPrimariesSmpte170M:
		return "smpte170m"
	case astiav.ColorPrimariesBt470M:
		return "bt470m"
	case astiav.ColorPrimariesFilm:
		return "film"
	default:
		return "other"
	}
}

// colorTransferName maps the subset of AVColorTransferCharacteristic in use.
func colorTransferName(v astiav.ColorTransferCharacteristic) string {
	switch v {
	case astiav.ColorTransferCharacteristicUnspecified:
		return "unspecified"
	case astiav.ColorTransferCharacteristicBt709:
		return "bt709"
	case astiav.ColorTransferCharacteristicSmpte2084:
		return "smpte2084"
	case astiav.ColorTransferCharacteristicSmpte170M:
		return "smpte170m"
	default:
		return "other"
	}
}
