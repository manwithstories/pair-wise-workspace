package parse

import (
	"mediasync/internal/model"
)

// ParserVersion returns the version string of the parser responsible for a
// given event kind. Versions are part of cache and provenance identity.
func ParserVersion(kind string) string {
	switch kind {
	case model.KindSubtitle:
		return SubtitleParserVersion
	case model.KindChapter:
		return ChapterParserVersion
	case model.KindID3:
		return ID3ParserVersion
	case model.KindEMSG:
		return EMSGParserVersion
	case model.KindSEI:
		return SEIParserVersion
	default:
		return "unknown/v0"
	}
}

// Parse dispatches a source file to the parser matching its event kind.
func Parse(kind, material string, data []byte) ([]model.Event, error) {
	switch kind {
	case model.KindSubtitle:
		return ParseSubtitle(material, data)
	case model.KindChapter:
		return ParseChapter(material, data)
	case model.KindID3:
		return ParseID3(material, data)
	case model.KindEMSG:
		return ParseEMSG(material, data)
	case model.KindSEI:
		return ParseSEI(material, data)
	default:
		return nil, model.NewError(model.ErrCodeArgument, material, kind,
			"no parser registered for kind")
	}
}
