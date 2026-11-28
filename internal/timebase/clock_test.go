package timebase

import (
	"errors"
	"strings"
	"testing"
)

func TestParseDecimalSecondsExact(t *testing.T) {
	cases := []struct {
		lit  string
		want Duration
	}{
		{"6", 6 * Duration(NanosPerSecond)},
		{"6.006", 6*Duration(NanosPerSecond) + 6*Duration(NanosPerMilli)},
		{"0.000000001", 1},
		{"0.1", 100 * Duration(NanosPerMilli)},
		{"3600.000001", 3600*Duration(NanosPerSecond) + 1000},
		{"0", 0},
		{"00.5", 500 * Duration(NanosPerMilli)},
	}
	for _, c := range cases {
		got, err := ParseDecimalSeconds(c.lit)
		if err != nil {
			t.Fatalf("ParseDecimalSeconds(%q): %v", c.lit, err)
		}
		if got != c.want {
			t.Errorf("ParseDecimalSeconds(%q) = %d, want %d", c.lit, got, c.want)
		}
	}
}

func TestParseDecimalSecondsRejects(t *testing.T) {
	cases := map[string]string{
		"":              "duration-empty",
		"abc":           "duration-format",
		"1.2.3":         "duration-format",
		"-1":            "duration-format",
		"1,5":           "duration-format",
		"0.1234567891":  "duration-precision",
		"9999999999999": "duration-overflow",
	}
	for lit, code := range cases {
		_, err := ParseDecimalSeconds(lit)
		var f *Fault
		if !errors.As(err, &f) {
			t.Fatalf("ParseDecimalSeconds(%q) error = %v, want *Fault", lit, err)
		}
		if f.Code != code {
			t.Errorf("ParseDecimalSeconds(%q) code = %q, want %q", lit, f.Code, code)
		}
	}
}

func TestSumOfDurationsIsExact(t *testing.T) {
	// 0.1s ten thousand times is not 1000s in float64; in nanoseconds it is.
	step, err := ParseDecimalSeconds("0.1")
	if err != nil {
		t.Fatal(err)
	}
	var total Duration
	for i := 0; i < 10000; i++ {
		total += step
	}
	if total != 1000*Duration(NanosPerSecond) {
		t.Fatalf("accumulated %d ns, want 1000000000000", total)
	}
}

func TestFromTicks(t *testing.T) {
	cases := []struct {
		ticks, timescale int64
		want             Duration
	}{
		{90000, 90000, Duration(NanosPerSecond)},
		{1, 90000, 11111}, // 11111.11 ns rounds to 11111
		{3, 2, Duration(NanosPerSecond) + 500*Duration(NanosPerMilli)},
		{1, 3, 333333333}, // 333333333.33 rounds down
		{2, 3, 666666667}, // rounds up
		{0, 48000, 0},
		{96000, 48000, 2 * Duration(NanosPerSecond)},
	}
	for _, c := range cases {
		got, err := FromTicks(c.ticks, c.timescale)
		if err != nil {
			t.Fatalf("FromTicks(%d,%d): %v", c.ticks, c.timescale, err)
		}
		if got != c.want {
			t.Errorf("FromTicks(%d,%d) = %d, want %d", c.ticks, c.timescale, got, c.want)
		}
	}
}

func TestFromTicksRejects(t *testing.T) {
	for _, tc := range []struct {
		ticks, timescale int64
		code             string
	}{
		{10, 0, "timescale-invalid"},
		{10, -90000, "timescale-invalid"},
		{-1, 90000, "ticks-negative"},
		{1 << 62, 1, "ticks-overflow"},
	} {
		_, err := FromTicks(tc.ticks, tc.timescale)
		var f *Fault
		if !errors.As(err, &f) || f.Code != tc.code {
			t.Errorf("FromTicks(%d,%d) err = %v, want code %q", tc.ticks, tc.timescale, err, tc.code)
		}
	}
}

func TestMillisecondsRoundsHalfAway(t *testing.T) {
	cases := map[Duration]int64{
		0:                        0,
		1_499_999:                1,
		1_500_000:                2,
		-1_500_000:               -2,
		Duration(NanosPerSecond): 1000,
	}
	for d, want := range cases {
		if got := d.Milliseconds(); got != want {
			t.Errorf("%d.Milliseconds() = %d, want %d", int64(d), got, want)
		}
	}
}

func TestFaultFormattingAndWrapping(t *testing.T) {
	base := errors.New("disk full")
	f := Wrap(base, StageWrite, "short-write", "segment %d", 7).
		WithLocation("video", "1080p", 7)
	got := f.Error()
	for _, want := range []string{"write[short-write]", "track=video", "rendition=1080p", "segment=7", "disk full"} {
		if !strings.Contains(got, want) {
			t.Errorf("Fault.Error() = %q, missing %q", got, want)
		}
	}
	if !errors.Is(f, base) {
		t.Error("Fault should unwrap to the base error")
	}
	if !IsFault(f) {
		t.Error("IsFault should report true for a wrapped Fault")
	}
}

func TestWithLocationDoesNotMutateSentinel(t *testing.T) {
	sentinel := New(StageAlign, "misaligned", "drift")
	located := sentinel.WithLocation("audio", "aac", 3)
	if sentinel.Track != "" || sentinel.Rendition != "" || sentinel.Segment != 0 {
		t.Fatalf("sentinel was mutated: %+v", sentinel)
	}
	if located.Track != "audio" || located.Segment != 3 {
		t.Fatalf("copy not populated: %+v", located)
	}
}
