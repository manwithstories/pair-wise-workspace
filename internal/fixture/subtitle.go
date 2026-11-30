package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"mediad/internal/clock"
)

// buildSubtitles writes an SRT or WebVTT file whose cues map onto the same
// nominal timeline as the video. Cue boundaries intentionally land a few
// ticks off the frame grid so the alignment stage has work to do.
func (f *Fixture) buildSubtitles(rng *rand.Rand, startRaw int64, devTick func(int64) int64, nominal []int64) {
	vtt := f.HasFault(FaultBadVTT)
	if vtt {
		f.SubsName = "captions.vtt"
	} else {
		f.SubsName = "captions.srt"
	}
	// Pick cue windows every 4 seconds.
	start := int64(4 * clock.TicksPerSecond)
	// A 2.4s window keeps cue ends near a 25fps frame boundary (2.5s would sit
	// exactly halfway between frames); at 24/29.97 fps it may sit up to half a
	// frame away, which the 20 ms tolerance absorbs.
	span := int64(2400 * clock.TicksPerSecond / 1000)
	end := nominal[len(nominal)-1]
	var b strings.Builder
	if vtt {
		b.WriteString("WEBVTT\n\n")
	}
	idx := 0
	for t := start; t+span < end; t += int64(4 * clock.TicksPerSecond) {
		idx++
		// Jitter boundaries by up to 12 ms (1080 ticks) off the frame grid.
		j1 := int64(rng.Intn(1080)) - 540
		j2 := int64(rng.Intn(1080)) - 540
		s := padZero(t + j1)
		e := padZero(t + span + j2)
		text := fmt.Sprintf("cue %d seed %d", idx, f.Opts.Seed)
		switch {
		case vtt && idx == 2:
			// Malformed WebVTT timestamp in the middle of the file.
			badSec := t/clock.TicksPerSecond + 4
			b.WriteString(fmt.Sprintf("00:00:%02d.000 --> not-a-time\n%s\n\n", badSec%60, text))
		case vtt:
			b.WriteString(fmt.Sprintf("%s --> %s\n%s\n\n", vttTime(s), vttTime(e), text))
		default:
			b.WriteString(fmt.Sprintf("%d\n%s --> %s\n%s\n\n", idx, srtTime(s), srtTime(e), text))
		}
		f.GoodCues++
	}
	// The corrupted WebVTT cue is not parseable, so it is not a good cue.
	if f.HasFault(FaultBadVTT) {
		f.GoodCues--
	}
	f.Subs = []byte(b.String())
}

func padZero(ticks int64) time.Duration {
	return time.Duration(clock.NewRat(ticks*int64(time.Second), clock.TicksPerSecond).Int())
}

func srtTime(d time.Duration) string {
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func vttTime(d time.Duration) string {
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// Digest returns the SHA-256 of the generated capture, log and subtitles.
func (f *Fixture) Digest() string {
	h := sha256.New()
	h.Write(f.TS)
	h.Write([]byte(f.Log))
	h.Write(f.Subs)
	return hex.EncodeToString(h.Sum(nil))
}
