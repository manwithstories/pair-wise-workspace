// Package model defines the shared nanosecond time base and error vocabulary
// used by every subsystem of the metadata timing kernel.
package model

import (
	"errors"
	"math/big"
	"strconv"
)

// NsPerSecond is the fixed program time base used by the whole kernel.
const NsPerSecond int64 = 1_000_000_000

// ErrOverflow reports an integer/rational conversion that cannot be
// represented in an int64 nanosecond value.
var ErrOverflow = errors.New("integer overflow")

// MediaTime is a point on the program timeline, in nanoseconds.
// It is deliberately a concrete integer type so that no float ever enters
// the calibration path.
type MediaTime struct {
	Ns int64
}

// Add returns t shifted by d nanoseconds.
func (t MediaTime) Add(d int64) MediaTime { return MediaTime{Ns: t.Ns + d} }

// Sub returns t-u in nanoseconds.
func (t MediaTime) Sub(u MediaTime) int64 { return t.Ns - u.Ns }

// String renders the value as seconds with nanosecond precision.
func (t MediaTime) String() string {
	neg := t.Ns < 0
	n := t.Ns
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n/NsPerSecond, 10)
	frac := n % NsPerSecond
	buf := make([]byte, 0, 24)
	if neg {
		buf = append(buf, '-')
	}
	buf = append(buf, s...)
	buf = append(buf, '.')
	fs := strconv.FormatInt(frac, 10)
	for i := len(fs); i < 9; i++ {
		buf = append(buf, '0')
	}
	buf = append(buf, fs...)
	buf = append(buf, 's')
	return string(buf)
}

// MulDiv computes a*b/c exactly with arbitrary-precision integers and
// truncates toward zero. The result must fit in int64.
func MulDiv(a, b, c int64) (int64, error) {
	if c == 0 {
		return 0, errors.New("division by zero")
	}
	p := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	q := new(big.Int).Quo(p, big.NewInt(c))
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// TicksToNs maps ticks at the given timescale onto the nanosecond timeline.
// The conversion is exact integer rational arithmetic (ticks * 1e9 /
// timescale) with an overflow check; no accumulated floating point is used.
func TicksToNs(ticks int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, errors.New("zero timescale")
	}
	return MulDiv(ticks, NsPerSecond, int64(timescale))
}

// NsToTicks is the inverse of TicksToNs, truncating toward zero.
func NsToTicks(ns int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, errors.New("zero timescale")
	}
	return MulDiv(ns, int64(timescale), NsPerSecond)
}

// CheckedAdd returns a+b and reports overflow.
func CheckedAdd(a, b int64) (int64, error) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, ErrOverflow
	}
	return s, nil
}

// CheckedSub returns a-b and reports overflow.
func CheckedSub(a, b int64) (int64, error) { return CheckedAdd(a, -b) }
