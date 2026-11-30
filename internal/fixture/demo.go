package fixture

// DemoOptions parameterises the accepted demo workload: 60 seconds of
// video and audio with cross-track metadata, a chapter list and an emsg.
type DemoOptions struct {
	Seed int64
	// DurationSeconds is the nominal content length.
	DurationSeconds int
	// TruncateAt cuts the finished file, when positive.
	TruncateAt int
	// InjectOversized appends a box whose declared size exceeds the
	// scanner ceiling, to demonstrate structural rejection.
	InjectOversized bool
}

// DemoVideoTimescale and DemoAudioTimescale are the sample rates used by
// the demo fixtures.
const (
	DemoVideoTimescale = 90000
	DemoAudioTimescale = 48000
	DemoVideoDelta     = 3000 // 30 fps
	DemoAudioDelta     = 1024 // 46.875 fps at 48 kHz
	DemoSyncEvery      = 30   // one keyframe per second
)

// demoUUID is the SEI user_data_unregistered identifier for ad cues.
var demoUUID = [16]byte{'M', 'E', 'D', 'I', 'A', 'S', 'C', 'A', 'N', 0, 0, 0, 0, 0, 0, 1}

// Demo builds a deterministic 60-second transport sample. Every SEI and
// emsg carries the same wall-clock cue so A/V sync can be checked, and a
// chapter list marks each ten-second boundary.
func Demo(opts DemoOptions) ([]byte, error) {
	if opts.DurationSeconds <= 0 {
		opts.DurationSeconds = 60
	}
	videoSamples := opts.DurationSeconds * 30
	audioSamples := opts.DurationSeconds * DemoAudioTimescale / DemoAudioDelta

	// The seed perturbs only payload padding, never table structure, so
	// scan offsets stay stable while the input digest changes with the
	// seed. This is what makes index reuse rejection demonstrable.
	noise := splitmix64{state: uint64(opts.Seed) ^ 0xA5A5A5A5}
	padding := func(n int) []byte {
		out := make([]byte, n)
		for i := range out {
			out[i] = byte(noise.next())
		}
		return out
	}

	video := TrackSpec{
		ID: 1, Handler: "vide", Timescale: DemoVideoTimescale, SampleCount: videoSamples,
		Delta: DemoVideoDelta, SyncEvery: DemoSyncEvery,
		Payload: func(i int) []byte {
			if i%DemoSyncEvery == 0 {
				// One cubicle of padding plus an SEI advertising the cue.
				msg := "cue@" + itoa(i/DemoSyncEvery)
				sei := SEIAVCC(UserDataUnregistered(demoUUID, msg))
				return append(sei, padding(64)...)
			}
			return padding(96)
		},
	}
	audio := TrackSpec{
		ID: 2, Handler: "soun", Timescale: DemoAudioTimescale, SampleCount: audioSamples,
		Delta: DemoAudioDelta, SyncEvery: 0,
		Payload: func(i int) []byte {
			return padding(40)
		},
	}
	// A metadata track carries one ID3 tag per second, the way a timed
	// ad-cue track would arrive alongside the media.
	metaSamples := opts.DurationSeconds
	meta := TrackSpec{
		ID: 3, Handler: "meta", Timescale: 1000, SampleCount: metaSamples,
		Delta: 1000, SyncEvery: 0,
		Payload: func(i int) []byte {
			return ID3Tag("cue-" + itoa(i+1))
		},
	}

	var chapters []ChapterEntry
	for s := 0; s < opts.DurationSeconds; s += 10 {
		chapters = append(chapters, ChapterEntry{
			Start100ns: uint64(s) * 10_000_000,
			Title:      "chapter-" + itoa(s/10+1),
		})
	}
	extra := [][]byte{
		EmsgBox(EmsgOptions{
			Scheme: "urn:mediascan:cue", Value: "demo", Timescale: DemoVideoTimescale,
			Presentation: 30 * uint64(DemoVideoTimescale), // 30 s
			Duration:     uint32(2 * DemoVideoTimescale), Data: []byte("mid-roll"),
		}),
		EmsgBox(EmsgOptions{
			Scheme: "urn:mediascan:chapters", Value: "demo", Timescale: DemoVideoTimescale,
			Presentation: 0, Duration: uint32(opts.DurationSeconds * DemoVideoTimescale),
			Data: []byte("chapters"),
		}),
	}
	if opts.InjectOversized {
		extra = append(extra, OversizedBox(1<<40))
	}
	return Generate(MP4Options{
		Seed: opts.Seed, MovieTimescale: 1000,
		Tracks:          []TrackSpec{video, audio, meta},
		ExtraMovieLevel: [][]byte{ChapterList(chapters)},
		ExtraTopLevel:   extra,
		TruncateAt:      opts.TruncateAt,
	})
}

// splitmix64 mirrors the stream package's generator so fixture noise is a
// pure function of the seed.
type splitmix64 struct{ state uint64 }

func (s *splitmix64) next() uint64 {
	s.state += 0x9E3779B97F4A7C15
	z := s.state
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
