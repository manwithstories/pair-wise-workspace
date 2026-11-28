package pipeline

import "metaaudit/internal/segfile"

// validSeg builds a minimal decodable segment container for tests that craft
// their own playlists rather than using the fixture generator.
func validSeg() []byte {
	frames := []segfile.Frame{
		{Tag: segfile.TagVTT, PTS: 90000,
			Payload: []byte("00:00:01.000 --> 00:00:02.000\nx")},
		{Tag: segfile.TagFILL, PTS: 90000, Payload: segfile.MakeFiller(1, 32)},
	}
	b, err := segfile.Encode(frames)
	if err != nil {
		panic(err)
	}
	return b
}
