package clock

import "testing"

// simulateDrift feeds samples where the device tick rate deviates by ppm.
func simulateDrift(d *DriftEstimator, ppm int64, seconds int, stepMs int) {
	for ms := 0; ms <= seconds*1000; ms += stepMs {
		wall := int64(ms) * 1_000_000
		// device ticks elapsed = wall seconds * 90000 * (1+ppm/1e6)
		tick := NewRat(wall*TicksPerSecond, 1_000_000_000).Int() +
			NewRat(ppm*wall*TicksPerSecond, 1_000_000*1_000_000_000).Int()
		d.AddSample(tick, wall)
	}
}

func TestDriftBelowThresholdNoSegments(t *testing.T) {
	d := NewDriftEstimator()
	simulateDrift(d, 50, 60, 40)
	if d.Exceeds() {
		t.Fatalf("50ppm must not be corrected, segments=%v", d.Segments())
	}
}

func TestDriftAboveThresholdSegmented(t *testing.T) {
	d := NewDriftEstimator()
	simulateDrift(d, 400, 120, 40)
	segs := d.Segments()
	if len(segs) == 0 {
		t.Fatal("expected correction segments for 400ppm drift")
	}
	for _, s := range segs {
		if s.PPMActual < 300 || s.PPMActual > 500 {
			t.Fatalf("segment ppm %d out of expected band", s.PPMActual)
		}
		if s.PPMApplied != -s.PPMActual {
			t.Fatalf("applied ppm %d must negate actual %d", s.PPMApplied, s.PPMActual)
		}
		if s.Reason == "" {
			t.Fatal("segment must carry a correction record reason")
		}
		if s.EndTick <= s.StartTick {
			t.Fatalf("segment bounds invalid: %+v", s)
		}
	}
}

func TestDriftCorrectionReducesError(t *testing.T) {
	d := NewDriftEstimator()
	simulateDrift(d, 500, 120, 40)
	if !d.Exceeds() {
		t.Fatal("expected segments")
	}
	end := int64(100 * 90000 * 1000 / 1000) // 100 seconds nominal
	// Input tick at 100s for a 500ppm-fast device.
	in := NewRat(end*500, 1_000_000).Int() + end
	corrected := d.Correct(in)
	// After correction the residual must be far smaller than the raw drift.
	rawErr := in - end
	residual := corrected - end
	if residual >= rawErr/2 {
		t.Fatalf("correction did not reduce error: raw=%d residual=%d segs=%v", rawErr, residual, d.Segments())
	}
	if residual < 0 {
		residual = -residual
	}
	if residual > rawErr/4 {
		t.Fatalf("residual %d too large vs raw %d", residual, rawErr)
	}
}

func TestDriftNegative(t *testing.T) {
	d := NewDriftEstimator()
	simulateDrift(d, -300, 90, 40)
	if !d.Exceeds() {
		t.Fatal("expected segments for slow device")
	}
	segs := d.Segments()
	if segs[0].PPMApplied <= 0 {
		t.Fatalf("slow device needs positive correction, got %d", segs[0].PPMApplied)
	}
}

func TestDriftIgnoresDuplicates(t *testing.T) {
	d := NewDriftEstimator()
	d.AddSample(1000, 10_000_000)
	d.AddSample(1000, 10_000_000)
	d.AddSample(500, 5_000_000) // out of order
	if d.lastTick != 1000 {
		t.Fatalf("duplicate/out-of-order sample moved cursor: %d", d.lastTick)
	}
}

func TestDriftOffsetAt(t *testing.T) {
	d := NewDriftEstimator()
	simulateDrift(d, 200, 60, 40)
	segs := d.Segments()
	if len(segs) == 0 {
		t.Fatal("expected segments")
	}
	first := segs[0]
	if d.OffsetAt(first.StartTick) != 0 {
		t.Fatalf("offset at first segment start = %d, want 0", d.OffsetAt(first.StartTick))
	}
	if d.OffsetAt(first.EndTick) == 0 {
		t.Fatal("offset at first segment end must be non-zero")
	}
}
