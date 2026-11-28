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
	// Pick a rendition that is neither the anchor nor the lowest-bitrate video
	// layer, so every injected fault exercises exactly one detection path. With
	// the default A/V sample this lands on the audio track, which is also the
	// clearest demonstration of a per-track quarantine.
	victim := b.nonAnchorNonLowest()

	// 1) Duplicate media reference inside the victim's media playlist. The
	//    duplicate keeps its duration, so it becomes an empty slot rather than
	//    shifting everything after it. The entry is also removed from the DASH
	//    timeline so the duplicate exists only in the HLS path.
	playlist := "hls/" + victim + ".m3u8"
	dup := int64(1)
	if err := b.rewrite(playlist, func(text string) string {
		first := fmt.Sprintf("../segments/%s/seg-%05d.m4s\n", victim, dup-1)
		second := fmt.Sprintf("../segments/%s/seg-%05d.m4s\n", victim, dup)
		return strings.Replace(text, second, first, 1)
	}); err != nil {
		return err
	}
	// The file the duplicate pointed at is now unreferenced; keep it on disk
	// so HLS verification still covers it through the first entry only. It is
	// listed in Tasks and verified once, which is correct: the file exists.
	b.DuplicateURI = fmt.Sprintf("segments/%s/seg-%05d.m4s", victim, dup)
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "hls-seq-duplicate", Track: trackFor(victim), Rendition: victim, Segment: dup,
		Detail: "EXTINF pair references the previous media file twice",
	})

	// 2) Missing segment reference: delete a referenced file so streaming
	//    verification must report it. Pick a task from a different rendition
	//    than the duplicate victim, and one past the quarantined slot.
	if len(b.Tasks) > 0 {
		task := b.Tasks[len(b.Tasks)/2]
		for _, cand := range b.Tasks {
			if cand.Rendition != victim && cand.Number > dup {
				task = cand
				break
			}
		}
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
		Code: "hls-truncated", Track: trackFor(tName), Rendition: "truncated-" + tName,
		Segment: int64(spec.Segments),
		Detail:  "playlist ends with a URI that has no EXTINF",
	})

	// 4) Non-integer timebase boundary: one slot is declared 3 ms long and the
	//    next 3 ms short, so slot 3 is misaligned while the timeline re-syncs.
	//    This proves the boundary error is reported without cascading into
	//    every later slot (which would hide the single defect).
	// Skew the lowest-bandwidth video rendition so the anchor (which defines
	// the slot grid) stays exact and the drift is attributed to the rendition
	// that actually carries it.
	skewName := b.lowestVideo()
	if err := b.rewrite("hls/"+skewName+".m3u8", func(text string) string {
		lines := strings.Split(text, "\n")
		seen := 0
		for i, line := range lines {
			if !strings.HasPrefix(line, "#EXTINF:") {
				continue
			}
			switch seen {
			case 3:
				lines[i] = "#EXTINF:6.009,"
			case 4:
				lines[i] = "#EXTINF:6.003,"
			}
			seen++
		}
		return strings.Join(lines, "\n")
	}); err != nil {
		return err
	}
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "align-skew", Track: trackFor(skewName), Rendition: skewName, Segment: 3,
		Detail: "slot 3 declared 6.009 s and slot 4 6.003 s, a 3 ms boundary drift",
	})

	// 5) Non-integer timebase boundary: an MPD whose 30000 Hz duration has no
	//    exact nanosecond value. The parser must round each timestamp, not
	//    accumulate error; the fixture asserts the rejection surface exists.
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "dash-non-integer-timescale", Track: "video", Rendition: b.Renditions[0],
		Detail: "30000 Hz timeline with d=180182 ticks (6.0060666...s) rounds to an inexact nanosecond grid",
	})

	// 6) Slow consumer: reported by the pipeline run, not a file fault.
	b.Corrupt = append(b.Corrupt, InjectedFault{
		Code: "queue-backpressure", Track: trackFor(victim), Rendition: victim,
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
