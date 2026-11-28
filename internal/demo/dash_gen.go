package demo

import (
	"fmt"
	"strings"
)

// DASH generation. At 90000 Hz, 6.006 s is exactly 540540 ticks, so no
// rounding occurs. $Number$ is zero-padded to five digits by the template.

func dashTicks() int64 { return 540540 }

func (b *Bundle) writeDASH(spec Spec) error {
	body := buildMPD(spec, b.Renditions, "")
	if spec.Case == CaseCorrupt && len(b.Renditions) > 0 {
		// Drift the lowest-bitrate representation by 2.5 ms at slot 1 so a
		// DASH-driven run exercises the same misalignment path.
		body = buildMPD(spec, b.Renditions, b.lowestVideo())
	}
	if err := b.write(b.EntryDASH, []byte(body)); err != nil {
		return err
	}
	if spec.Case == CaseCorrupt {
		// A second MPD with a zero timescale: it must be rejected outright.
		rel := "dash/broken-zero-timescale.mpd"
		if err := b.write(rel, []byte(brokenMPD())); err != nil {
			return err
		}
		b.SideFiles = append(b.SideFiles, rel)
		// A timescale that does not divide nanoseconds evenly: 180182 ticks at
		// 30000 Hz is 6.0060666... s, so integer-nanosecond rounding is
		// unavoidable. This file is expected to PARSE; the runner then proves
		// starts equal exact per-timestamp rounding and measures the residual
		// drift against the 6.006 s grid.
		rel = "dash/non-integer-timescale.mpd"
		if err := b.write(rel, []byte(nonIntegerMPD(b.Renditions))); err != nil {
			return err
		}
		b.BoundaryFiles = append(b.BoundaryFiles, rel)
	}
	return nil
}

// nonIntegerMPD carries a SegmentTimeline whose tick duration has no exact
// nanosecond representation. It is used to prove the parser rounds once per
// timestamp instead of accumulating float error, and that alignment reports
// the resulting drift.
func nonIntegerMPD(names []string) string {
	if len(names) == 0 {
		names = []string{"v1"}
	}
	name := names[0]
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT288.2912S">
  <Period id="p0">
    <AdaptationSet id="1" contentType="video" mimeType="video/mp4">
      <SegmentTemplate timescale="30000" media="../segments/%s/seg-$Number%%05d$.m4s" startNumber="0">
        <SegmentTimeline><S t="0" d="180182" r="47"/></SegmentTimeline>
      </SegmentTemplate>
      <Representation id="%s" bandwidth="400000" width="854" height="480"/>
    </AdaptationSet>
  </Period>
</MPD>
`, name, name)
}

// dashTotalSeconds renders the exact presentation duration of segCount slots
// (segCount * 6.006 s) without floating point.
func dashTotalSeconds(segments int) string {
	total := segments * 6006
	return fmt.Sprintf("%d.%03d", total/1000, total%1000)
}

func buildMPD(spec Spec, names []string, skewName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" profiles="urn:mpeg:dash:profile:isoff-live:2011" mediaPresentationDuration="PT%sS" minBufferTime="PT2S">
  <Period id="p0" start="PT0S">
`, dashTotalSeconds(spec.Segments))
	for i, name := range names {
		track := trackFor(name)
		mime, codecs := "video/mp4", "avc1.4d401f"
		if track == "audio" {
			mime, codecs = "audio/mp4", "mp4a.40.2"
		}
		fmt.Fprintf(&b, "    <AdaptationSet id=\"%d\" contentType=\"%s\" mimeType=\"%s\" codecs=\"%s\" lang=\"en\">\n",
			i+1, track, mime, codecs)
		fmt.Fprintf(&b, "      <SegmentTemplate timescale=\"90000\" media=\"../segments/%s/seg-$Number%%05d$.m4s\"\n", name)
		fmt.Fprintf(&b, "                       initialization=\"../segments/%s/init.mp4\" startNumber=\"0\">\n", name)
		if name == skewName && spec.Segments >= 4 {
			// Slot 1 is 2.5 ms long and slot 2 2.5 ms short: exactly one
			// boundary is outside tolerance, and later slots re-sync.
			fmt.Fprintf(&b, "        <SegmentTimeline><S t=\"0\" d=\"%d\" r=\"0\"/><S d=\"%d\" r=\"0\"/><S d=\"%d\" r=\"0\"/><S d=\"%d\" r=\"%d\"/></SegmentTimeline>\n",
				dashTicks(), dashTicks()+225, dashTicks()-225, dashTicks(), spec.Segments-4)
		} else {
			fmt.Fprintf(&b, "        <SegmentTimeline><S t=\"0\" d=\"%d\" r=\"%d\"/></SegmentTimeline>\n",
				dashTicks(), spec.Segments-1)
		}
		b.WriteString("      </SegmentTemplate>\n")
		if track == "audio" {
			fmt.Fprintf(&b, "      <Representation id=\"%s\" bandwidth=\"%d\"/>\n", name, bandwidthFor(name))
		} else {
			w, h := resolutionWH(name)
			fmt.Fprintf(&b, "      <Representation id=\"%s\" bandwidth=\"%d\" width=\"%d\" height=\"%d\"/>\n",
				name, bandwidthFor(name), w, h)
		}
		b.WriteString("    </AdaptationSet>\n")
	}
	b.WriteString("  </Period>\n</MPD>\n")
	return b.String()
}

func brokenMPD() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT6.006S">
  <Period id="p0">
    <AdaptationSet id="1" contentType="video" mimeType="video/mp4">
      <SegmentTemplate timescale="0" media="seg-$Number$00000.m4s" startNumber="0">
        <SegmentTimeline><S t="0" d="540540" r="0"/></SegmentTimeline>
      </SegmentTemplate>
      <Representation id="v1" bandwidth="400000"/>
    </AdaptationSet>
  </Period>
</MPD>
`
}
