package fixture

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

// GenerateDASH writes the same synthesized segments as Generate but describes
// them through a DASH MPD with a SegmentTemplate + SegmentTimeline, exercising
// the stdlib XML parser and the $Number$ substitution path.
func GenerateDASH(root string, spec Spec) (string, error) {
	dir := filepath.Join(root, spec.Name+"-dash")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	const timescale = 90000
	const clockWrapModulus int64 = 1 << 33
	frameTicks := uint64(nominalStep())
	segmentTicks := uint64(SegmentFrames) * frameTicks

	basePTS := int64(0)
	if spec.Wrap {
		basePTS = clockWrapModulus - int64(SegmentFrames)*nominalStep()*2
	}
	var timeline bytes.Buffer
	for seg := 0; seg < SegmentCount; seg++ {
		name := fmt.Sprintf("chunk-%d.m4s", seg+1)
		frames := buildSegment(spec, seg, basePTS)
		basePTS = frames.nextPTS
		if seg == spec.TruncateSegment {
			frames.data = frames.data[:len(frames.data)-40]
		}
		if seg != spec.MissingSegment {
			if err := os.WriteFile(filepath.Join(dir, name), frames.data, 0o644); err != nil {
				return "", err
			}
		}
		t := uint64(seg) * segmentTicks
		timeline.WriteString(fmt.Sprintf("      <S t=\"%d\" d=\"%d\"/>\n", t, segmentTicks))
	}

	mpd := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT%dS">
  <Period>
    <AdaptationSet contentType="video" segmentAlignment="true">
      <Representation id="v0" bandwidth="800000">
        <SegmentTemplate timescale="%d" initialization="init.mp4" media="chunk-$Number$.m4s" startNumber="1">
          <SegmentTimeline>
%s    </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>
`, SegmentCount*4, timescale, timeline.String())
	if err := os.WriteFile(filepath.Join(dir, "init.mp4"), []byte("init-section"), 0o644); err != nil {
		return "", err
	}
	mpdPath := filepath.Join(dir, "manifest.mpd")
	if err := os.WriteFile(mpdPath, []byte(mpd), 0o644); err != nil {
		return "", err
	}
	return mpdPath, nil
}
