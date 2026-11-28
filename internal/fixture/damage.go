package fixture

import (
	"os"
	"path/filepath"
	"sort"

	"relay/internal/clock"
	"relay/internal/fault"
	"relay/internal/wavio"
)

// DamageSummary counts how each scenario was classified by the reader.
type DamageSummary struct {
	Rejected        int
	Truncated       int
	BadAlign        int
	ClockRegression int
	Classes         []string
}

// RunDamaged writes each damaged scenario into dir as a WAV and opens it back
// with the production reader, recording the classified fault code. A
// clock-regression sample is produced by running a shared monotonic clock
// backwards, which exercises the same check every pipeline stage uses.
func RunDamaged(seed int64, dir string) (DamageSummary, error) {
	var sum DamageSummary
	base := DefaultSpec(seed, 4800*4) // 400 ms at 44.1 kHz
	valid, err := Encode(base)
	if err != nil {
		return sum, err
	}
	scenarios := []struct {
		name   string
		damage Damage
	}{
		{"truncated", DamageTruncate},
		{"bad_align", DamageBadAlign},
		{"partial_frame", DamagePartialData},
		{"float_format", DamageFloatFormat},
		{"too_many_channels", DamageTooManyCh},
	}
	for _, s := range scenarios {
		b, err := Apply(valid, s.damage)
		if err != nil {
			return sum, err
		}
		path := filepath.Join(dir, "damaged-"+s.name+".wav")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return sum, fault.New(fault.ClassUsage, fault.CodeUnsafePath, "fixture.damaged", "cannot write scenario").WithPath(path).Wrap(err)
		}
		r, err := wavio.Open(path)
		if err == nil {
			r.Close()
		}
		code := fault.CodeOf(err)
		if code == "" || code == "internal" {
			// A scenario that opened cleanly is not a rejection; classify
			// it so the absence is obvious.
			code = "accepted"
		}
		if err != nil {
			sum.Rejected++
		}
		// Classify by the reader's stable code. Truncation is the case where
		// the file is shorter than the container it declares; a partial
		// final frame and a bad block align are reported separately.
		switch code {
		case string(fault.CodeTruncated):
			sum.Truncated++
		case string(fault.CodeBlockAlign):
			sum.BadAlign++
		}
		sum.Classes = append(sum.Classes, s.name+"="+code)
	}

	// Clock regression: a strict monotonic clock must reject going back.
	var mono clock.Monotonic
	base0 := clock.NewTimestamp(clock.KeyframeEvery * 4)
	if err := mono.Observe(base0); err != nil {
		return sum, err
	}
	err = mono.Observe(clock.NewTimestamp(clock.KeyframeEvery * 3))
	if err != nil && fault.CodeOf(err) == string(fault.CodeClockRegression) {
		sum.ClockRegression++
	}
	sum.Classes = append(sum.Classes, "clock_regression="+fault.CodeOf(err))
	sort.Strings(sum.Classes)
	return sum, nil
}

// EncodeAll returns every fixture variant used by tests and demos.
func EncodeAll(seed int64) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, bits := range []int{16, 24, 32} {
		s := DefaultSpec(seed, 4800)
		s.BitDepth = bits
		b, err := Encode(s)
		if err != nil {
			return nil, err
		}
		out["pcm"+itoa(bits)+".wav"] = b
	}
	return out, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [4]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
