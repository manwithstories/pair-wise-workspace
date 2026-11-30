package silence

import (
	"math"
	"testing"

	"archivectl/internal/media"
)

func spec() media.AudioSpec { return media.DefaultAudioSpec() }

func tone(n int, amp float32) []float32 {
	d := make([]float32, n)
	for i := range d {
		d[i] = amp * float32(math.Sin(float64(i)*0.1))
	}
	return d
}

func silenceData(n int) []float32 { return make([]float32, n) }

func elem(idx int, us int64, data []float32, missing bool) media.AudioElement {
	return media.AudioElement{Index: idx, PTS: us, Samples: len(data), Data: data, Missing: missing}
}

func TestDetectsSilence(t *testing.T) {
	d := New(Config{ThresholdDBFS: -45, MinDurationMS: 500}, spec())
	us := int64(0)
	// 1s tone
	for i := 0; i < 5; i++ {
		d.Push(elem(i, us, tone(9600, 0.25), false))
		us += 200_000
	}
	// 1s silence
	for i := 0; i < 5; i++ {
		d.Push(elem(5+i, us, silenceData(9600), false))
		us += 200_000
	}
	// 1s tone
	for i := 0; i < 5; i++ {
		d.Push(elem(10+i, us, tone(9600, 0.25), false))
		us += 200_000
	}
	res := d.Finish()
	if len(res.Silences) != 1 {
		t.Fatalf("silences = %+v", res.Silences)
	}
	if res.Silences[0].FromUS != 1_000_000 || res.Silences[0].ToUS != 2_000_000 {
		t.Fatalf("interval = %+v", res.Silences[0])
	}
	if res.SilenceMS != 1000 {
		t.Fatalf("silence_ms = %d", res.SilenceMS)
	}
	if res.UnknownMS != 0 {
		t.Fatalf("unknown_ms = %d", res.UnknownMS)
	}
}

func TestShortSilenceIgnored(t *testing.T) {
	d := New(Config{ThresholdDBFS: -45, MinDurationMS: 500}, spec())
	d.Push(elem(0, 0, silenceData(9600), false))
	res := d.Finish()
	if len(res.Silences) != 0 {
		t.Fatalf("short silence reported: %+v", res.Silences)
	}
}

func TestMissingSamplesAreUnknownNotSilent(t *testing.T) {
	d := New(DefaultConfig(), spec())
	d.Push(elem(0, 0, tone(9600, 0.25), false))
	d.Push(media.AudioElement{Index: 1, PTS: 200_000, Samples: 9600, Missing: true})
	d.Push(elem(2, 400_000, tone(9600, 0.25), false))
	res := d.Finish()
	if len(res.Silences) != 0 {
		t.Fatalf("missing audio counted as silence: %+v", res.Silences)
	}
	if res.UnknownMS != 200 {
		t.Fatalf("unknown_ms = %d", res.UnknownMS)
	}
	if res.MissingFrames != 1 {
		t.Fatalf("missing frames = %d", res.MissingFrames)
	}
}

func TestMissingBreaksRun(t *testing.T) {
	d := New(Config{ThresholdDBFS: -45, MinDurationMS: 300}, spec())
	d.Push(elem(0, 0, silenceData(9600), false))
	d.Push(media.AudioElement{Index: 1, PTS: 200_000, Samples: 9600, Missing: true})
	d.Push(elem(2, 400_000, silenceData(9600), false))
	res := d.Finish()
	if len(res.Silences) != 0 {
		t.Fatalf("silence across an unknown gap must not be reported: %+v", res.Silences)
	}
}

func TestMerge(t *testing.T) {
	got := MergeSilences([]Silence{
		{FromUS: 0, ToUS: 1_000_000, DurationMS: 1000, MinRMSDBFS: -80},
		{FromUS: 1_000_000, ToUS: 2_000_000, DurationMS: 1000, MinRMSDBFS: -90},
		{FromUS: 5_000_000, ToUS: 6_000_000, DurationMS: 1000, MinRMSDBFS: -70},
	})
	if len(got) != 2 || got[0].ToUS != 2_000_000 || got[0].MinRMSDBFS != -90 {
		t.Fatalf("merged = %+v", got)
	}
}
