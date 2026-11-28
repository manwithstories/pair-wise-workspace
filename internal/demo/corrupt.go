package demo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"relayforge/internal/timebase"
)

// InjectedFault is a knowingly broken manifest item: code, location and a
// human-readable explanation of what was damaged and why.
type InjectedFault struct {
	Code      string
	Track     string
	Rendition string
	Segment   int64
	Detail    string
}

// Corrupt-case injection. Every fault is isolated to one item so the rest of
// the bundle still produces a catalog; each is listed in Bundle.Corrupt and
// re-reported by the CLI rather than silently repaired.
func (b *Bundle) injectCorruption(spec Spec) error {
	if len(b.Renditions) == 0 {
		return timebase.New(timebase.StageInput, "no-renditions", "corrupt case needs at least one rendition")
	}
	victim := b.Renditions[0]

	// 1) Duplicate media reference inside v3's media playlist. The duplicate
	//    keeps its duration, so it becomes an empty slot rather than shifting
	//    everything after it.
	playlist := "hls/" + victim + ".m3u8"
	dup := int64(1)
	if err := b.rewrite(playlist, func(text string) string {
		first := fmt.Sprintf("../segments/%s/seg-%05d.m4s\n", victim, dup-1)
		second := fmt.Sprintf("../segments/%s/seg-%05d.m4s\n", victim, dup)
		return strings.Replace(text, second, first, 1)
	}); err != nil {
		return err
	}
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "hls-seq-duplicate", Track: trackFor(victim), Rendition: victim, Segment: dup,
		Detail: "EXTINF pair references the previous media file twice",
	})

	// 2) Missing segment reference: delete a referenced file so streaming
	//    verification must report it.
	if len(b.Tasks) > 0 {
		task := b.Tasks[len(b.Tasks)/2]
		if err := os.Remove(task.Abs); err != nil {
			return timebase.Wrap(err, timebase.StageInput, "inject-missing", "remove %s", task.URI)
		}
		b.MissingAbs = task.Abs
		b.Corrupt = append(b.Corrupt, InjectedFault{
			Code: "segment-missing", Track: task.Track, Rendition: task.Rendition, Segment: task.Number,
			Detail: "referenced segment absent from disk",
		})
	}

	// 3) Truncated media playlist: drop the ENDLIST and append a dangling URI
	//    with no EXTINF. Parsing must reject it as truncated.
	tName := b.Renditions[len(b.Renditions)-1]
	truncRel := "hls/truncated-" + tName + ".m3u8"
	body, err := os.ReadFile(filepath.Join(b.Root, "hls", tName+".m3u8"))
	if err != nil {
		return timebase.Wrap(err, timebase.StageInput, "inject-truncated", "read %s", tName)
	}
	text := strings.Replace(string(body), "#EXT-X-ENDLIST\n", "", 1)
	text += fmt.Sprintf("../segments/%s/seg-%05d.m4s\n", tName, spec.Segments)
	if err := b.write(truncRel, []byte(text)); err != nil {
		return err
	}
	b.SideFiles = append(b.SideFiles, truncRel)
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "hls-truncated", Track: trackFor(tName), Rendition: tName,
		Detail: "playlist ends with a URI that has no EXTINF",
	})

	// 4) Non-integer timebase boundary: a DASH MPD whose segment duration is
	//    540541 ticks (6.0060111...s) drifts 11.1us per slot, crossing 2 ms by
	//    slot 180. Use a shorter timeline where the drift is visible at once:
	//    540540 + 225 ticks = 2.5 ms too long.
	skewRel := "dash/skewed.mpd"
	if err := b.write(skewRel, []byte(skewedMPD(b.Renditions[0]))); err != nil {
		return err
	}
	b.SideFiles = append(b.SideFiles, skewRel)
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "align-skew", Track: "video", Rendition: b.Renditions[0], Segment: 1,
		Detail: "segment declared 2.5 ms longer than its slot",
	})

	// 5) Slow consumer: reported by the pipeline run, not a file fault.
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "queue-backpressure", Track: "video", Rendition: victim,
		Detail: "consumer deliberately slower than the reader",
	})
	return nil
}

// rewrite applies fn to a bundle file and writes it back.
func (b *Bundle) rewrite(rel string, fn func(string) string) error {
	abs := filepath.Join(b.Root, filepath.FromSlash(rel))
	data, err := os.ReadFile(abs)
	if err != nil {
		return timebase.Wrap(err, timebase.StageInput, "rewrite-read", "read %s", rel)
	}
	if err := os.WriteFile(abs, []byte(fn(string(data))), 0o644); err != nil {
		return timebase.Wrap(err, timebase.StageInput, "rewrite-write", "write %s", rel)
	}
	return nil
}

// skewedMPD drifts one rendition by 2.5 ms per slot using a non-dividing tick
// duration at 90000 Hz: 540765 ticks = 6.0085 s, exactly 2.5 ms long.
func skewedMPD(name string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT12.017S">
  <Period id="p0">
    <AdaptationSet id="1" contentType="video" mimeType="video/mp4">
      <SegmentTemplate timescale="90000" media="../segments/%s/seg-$Number%%05d$.m4s" startNumber="0">
        <SegmentTimeline><S t="0" d="540765" r="1"/></SegmentTimeline>
      </SegmentTemplate>
      <Representation id="%s" bandwidth="400000"/>
    </AdaptationSet>
  </Period>
</MPD>
`, name, name)
}

// describeCorruption renders the injected list for terminal output.
func describeCorruption(list []InjectedFault) string {
	var b strings.Builder
	for i, f := range list {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "  injected %-20s track=%-5s rendition=%-4s segment=%-3d %s",
			f.Code, f.Track, f.Rendition, f.Segment, f.Detail)
	}
	return b.String()
}
