package clock

import (
	"errors"
	"math"
	"testing"
)

func TestNewRateRejectsZero(t *testing.T) {
	if _, err := NewRate(0); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want ErrInvalidRate, got %v", err)
	}
	if _, err := NewRate(-1); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want ErrInvalidRate for negative, got %v", err)
	}
	r := MustRate(90_000)
	if r.Ticks() != 90_000 {
		t.Fatalf("ticks = %d", r.Ticks())
	}
}

func TestRescaleIsExactAndReported(t *testing.T) {
	// 1 tick at 90000 Hz is not a whole microsecond.
	d, err := NewDuration(1, MustRate(90_000))
	if err != nil {
		t.Fatal(err)
	}
	got, exact, err := d.Rescale(MicrosecondRate)
	if err != nil {
		t.Fatal(err)
	}
	if exact {
		t.Fatal("1/90000s should not be exactly a microsecond")
	}
	if got.Ticks() != 11 {
		t.Fatalf("truncated micros = %d, want 11", got.Ticks())
	}
	// 2 ticks at 90000 Hz * 1e6 / 90000 = 22.222.. -> 22.
	got, _, _ = (Duration{ticks: 2, rate: MustRate(90_000)}).Rescale(MicrosecondRate)
	if got.Ticks() != 22 {
		t.Fatalf("got %d", got.Ticks())
	}
}

func TestRescaleExact(t *testing.T) {
	d := Duration{ticks: 9000, rate: MustRate(90_000)} // 100 ms
	got, exact, err := d.Rescale(MicrosecondRate)
	if err != nil {
		t.Fatal(err)
	}
	if !exact || got.Ticks() != 100_000 {
		t.Fatalf("got %d exact=%v", got.Ticks(), exact)
	}
}

func TestRescaleNegative(t *testing.T) {
	d := Duration{ticks: -9000, rate: MustRate(90_000)}
	got, _, err := d.Rescale(MicrosecondRate)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ticks() != -100_000 {
		t.Fatalf("got %d", got.Ticks())
	}
}

func TestDurationAddOverflow(t *testing.T) {
	d := Duration{ticks: math.MaxInt64, rate: MustRate(1000)}
	if _, err := d.Add(Duration{ticks: 1, rate: MustRate(1000)}); !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
}

func TestDurationAddRateMismatch(t *testing.T) {
	a := Duration{ticks: 1, rate: MustRate(1000)}
	b := Duration{ticks: 1, rate: MustRate(90000)}
	if _, err := a.Add(b); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want rate mismatch, got %v", err)
	}
	if _, err := a.Sub(b); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want rate mismatch, got %v", err)
	}
	if _, err := a.Cmp(b); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want rate mismatch, got %v", err)
	}
}

func TestDurationSub(t *testing.T) {
	a := Duration{ticks: 10, rate: MustRate(1000)}
	b := Duration{ticks: 4, rate: MustRate(1000)}
	d, err := a.Sub(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Ticks() != 6 {
		t.Fatalf("got %d", d.Ticks())
	}
	order, err := a.Cmp(b)
	if err != nil {
		t.Fatal(err)
	}
	if order <= 0 {
		t.Fatal("10 should be greater than 4")
	}
}

func TestDurationSubMayBeNegative(t *testing.T) {
	a := Duration{ticks: 4, rate: MustRate(1000)}
	b := Duration{ticks: 10, rate: MustRate(1000)}
	d, err := a.Sub(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Ticks() != -6 {
		t.Fatalf("got %d, want -6", d.Ticks())
	}
}

func TestTimelineAt(t *testing.T) {
	tl, err := NewTimeline(MustRate(90_000))
	if err != nil {
		t.Fatal(err)
	}
	tl = tl.WithOrigin(-2_000_000)                                    // two seconds before zero
	p, err := tl.At(Duration{ticks: 180_000, rate: MustRate(90_000)}) // +2s
	if err != nil {
		t.Fatal(err)
	}
	if p.Micros != 0 {
		t.Fatalf("micros = %d, want 0", p.Micros)
	}
	if !p.Exact {
		t.Fatal("2s at 90k is exact in micros")
	}
	if p.MediaTicks != 180_000 || p.Rate != MustRate(90_000) {
		t.Fatalf("ticks/rate not preserved: %+v", p)
	}
}

func TestTimelineRateMismatch(t *testing.T) {
	tl, _ := NewTimeline(MustRate(48_000))
	if _, err := tl.At(Duration{ticks: 1, rate: MustRate(90_000)}); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("want rate mismatch, got %v", err)
	}
}

func TestTimelineRejectsZero(t *testing.T) {
	if _, err := NewTimeline(0); !errors.Is(err, ErrZeroTimescale) {
		t.Fatalf("want zero timescale, got %v", err)
	}
}

func TestSubMicros(t *testing.T) {
	a := Point{Micros: 1_500_000}
	b := Point{Micros: 1_000_000}
	if SubMicros(a, b) != 500_000 {
		t.Fatal("expected 500ms gap")
	}
}

func TestMicros(t *testing.T) {
	d := Duration{ticks: 48000, rate: MustRate(48_000)}
	m, err := d.Micros()
	if err != nil {
		t.Fatal(err)
	}
	if m != 1_000_000 {
		t.Fatalf("got %d", m)
	}
}
