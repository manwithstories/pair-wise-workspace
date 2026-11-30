package clock

// WrapModulus is the period of the 33-bit MPEG PTS/DTS counter
// (2^33 ticks at 90 kHz ≈ 26.5 hours).
const WrapModulus int64 = 1 << 33

// halfModulus is half the wrap period: a jump larger than this is treated as a
// backwards wrap rather than forward progress.
const halfModulus = WrapModulus / 2

// Unwapper turns successive raw 33-bit timestamp samples into a monotonically
// increasing, never-wrapping tick axis while tracking encoder clock drift.
//
// The zero value is not usable; create one with NewUnwapper.
type Unwapper struct {
	last        int64 // previous sample placed on the unwrapped axis
	initialized bool
	wraps       int64 // number of forward wraps observed
	base        int64 // unwrapped value of the first accepted sample
	samples     int64
	// driftNum accumulates observed-minus-nominal residuals (ticks) and
	// driftDen the corresponding nominal elapsed time, for ppm reporting.
	driftNum int64
	driftDen int64
}

// NewUnwapper creates an Unwapper. The first sample fed in anchors the axis.
func NewUnwapper() *Unwapper {
	return &Unwapper{}
}

// Unwrap places a raw 33-bit sample on the monotonic axis.
//
// backwards reports whether the sample moved counter-clockwise relative to the
// previous one after wrap accounting. Genuine backwards movement is preserved
// on the axis (the value decreases) so callers can classify it as an issue.
func (u *Unwapper) Unwrap(raw int64) (value int64, backwards bool) {
	raw &= WrapModulus - 1
	if !u.initialized {
		u.initialized = true
		u.last = raw
		u.base = raw
		u.samples = 1
		return raw, false
	}

	delta := raw - (u.last & (WrapModulus - 1))
	switch {
	case delta > halfModulus:
		// Raw value jumped up by more than half a period: backwards wrap.
		delta -= WrapModulus
		backwards = true
	case delta < -halfModulus:
		// Raw value dropped by more than half a period: forward 33-bit wrap.
		delta += WrapModulus
		u.wraps++
	case delta < 0:
		// Small regression without crossing a wrap boundary.
		backwards = true
	}

	value = u.last + delta
	u.last = value
	u.samples++
	return value, backwards
}

// AddDriftObservation records that a segment boundary advanced by observed
// ticks where nominal ticks were expected from the manifest timeline. The
// accumulated residual over accumulated nominal time yields the drift rate.
func (u *Unwapper) AddDriftObservation(observed, nominal int64) {
	if nominal <= 0 {
		return
	}
	u.driftNum += observed - nominal
	u.driftDen += nominal
}

// DriftPPM returns the measured linear clock drift in parts per million. The
// sign follows observed-minus-nominal: positive means the encoder runs fast.
// Returns 0 when no drift observations are available.
func (u *Unwapper) DriftPPM() int64 {
	if u.driftDen == 0 {
		return 0
	}
	return u.driftNum * 1_000_000 / u.driftDen
}

// Wraps reports how many forward 33-bit wraps have been observed.
func (u *Unwapper) Wraps() int64 { return u.wraps }

// Base returns the unwrapped value of the first sample.
func (u *Unwapper) Base() int64 { return u.base }

// Samples returns the number of samples processed.
func (u *Unwapper) Samples() int64 { return u.samples }
