package transport

import (
	"github.com/clearliu/archivectl/clock"
)

// gfExp/gfLog are the standard GF(256) tables using the irreducible
// polynomial x^8+x^4+x^3+x^2+1 (0x11d), generator 2. They are built once
// at package init and shared by encode and decode paths.
var (
	gfExp = make([]byte, 512)
	gfLog = make([]byte, 256)
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func gfInv(a byte) byte {
	if a == 0 {
		return 0
	}
	return gfExp[255-int(gfLog[a])]
}

// gfDiv returns a/b in the field.
func gfDiv(a, b byte) byte {
	if b == 0 {
		return 0
	}
	if a == 0 {
		return 0
	}
	return gfExp[(int(gfLog[a])-int(gfLog[b])+255)%255]
}

// parityCoeff returns the coefficient applied to data packet i when
// building parity row r (r in 0..1). Row 0 is plain XOR (all coefficients
// 1); row 1 uses distinct powers of the generator so any two erasures
// remain linearly independent.
func parityCoeff(row, i int) byte {
	if row == 0 {
		return 1
	}
	return gfExp[(i + 1) % 255]
}

// EncodeParity builds n parity packets from k equal-length data packets.
// n is normally MaxRecoverableLoss; the function is generic over n to keep
// the algebra testable.
func EncodeParity(data [][]byte, n int) ([][]byte, error) {
	if len(data) == 0 {
		return nil, clock.NewFault(clock.FaultInvalidInput, -1, "transport", "no data packets to encode")
	}
	width := len(data[0])
	for _, d := range data {
		if len(d) != width {
			return nil, clock.NewFault(clock.FaultInvalidInput, -1, "transport",
				"unequal packet widths %d vs %d", len(d), width)
		}
	}
	out := make([][]byte, n)
	for r := 0; r < n; r++ {
		row := make([]byte, width)
		for i, d := range data {
			c := parityCoeff(r, i)
			for off := 0; off < width; off++ {
				row[off] ^= gfMul(c, d[off])
			}
		}
		out[r] = row
	}
	return out, nil
}

// Recover reconstructs up to MaxRecoverableLoss missing data packets from
// surviving data and the parity rows. present marks which data indices are
// available (true) or erased (false). It returns the full data slice with
// erased slots filled, or a FaultUnrecoverable when the erasure count
// exceeds the group budget.
func Recover(data [][]byte, parity [][]byte, present []bool) ([][]byte, error) {
	var missing []int
	for i, ok := range present {
		if !ok {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return data, nil
	}
	if len(missing) > MaxRecoverableLoss || len(parity) < len(missing) {
		return nil, clock.NewFault(clock.FaultUnrecoverable, -1, "transport",
			"%d missing packets exceeds recovery budget %d", len(missing), MaxRecoverableLoss)
	}
	width := len(parity[0])
	// Allocate erased slots so the algebra can write into them.
	for _, idx := range missing {
		if data[idx] == nil {
			data[idx] = make([]byte, width)
		}
	}
	switch len(missing) {
	case 1:
		if err := recoverOne(data, parity[0], present, missing[0], width); err != nil {
			return nil, err
		}
	case 2:
		if err := recoverTwo(data, parity, present, missing, width); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// recoverOne solves the single-erasure case straight from parity row 0:
// P0 = XOR(c0_i * D_i), so D_x = P0 XOR (all known contributions).
func recoverOne(data [][]byte, p0 []byte, present []bool, x, width int) error {
	dx := make([]byte, width)
	copy(dx, p0)
	for i, d := range data {
		if i == x || !present[i] {
			continue
		}
		c := parityCoeff(0, i)
		for off := 0; off < width; off++ {
			dx[off] ^= gfMul(c, d[off])
		}
	}
	// Divide out the coefficient of the erased packet.
	cx := parityCoeff(0, x)
	inv := gfInv(cx)
	for off := 0; off < width; off++ {
		data[x][off] = gfMul(dx[off], inv)
	}
	return nil
}

// recoverTwo solves the two-erasure 2x2 linear system per byte using both
// parity rows. The determinant is non-zero because row-1 coefficients are
// distinct generator powers.
func recoverTwo(data, parity [][]byte, present []bool, missing []int, width int) error {
	x, y := missing[0], missing[1]
	// Syndromes: parity XOR all known contributions, leaving only the
	// unknown terms.
	s0 := append([]byte(nil), parity[0]...)
	s1 := append([]byte(nil), parity[1]...)
	for i, d := range data {
		if i == x || i == y || !present[i] {
			continue
		}
		c0, c1 := parityCoeff(0, i), parityCoeff(1, i)
		for off := 0; off < width; off++ {
			s0[off] ^= gfMul(c0, d[off])
			s1[off] ^= gfMul(c1, d[off])
		}
	}
	a, b := parityCoeff(0, x), parityCoeff(0, y)
	c, d := parityCoeff(1, x), parityCoeff(1, y)
	// det = a*d - b*c in GF(256), subtraction is XOR.
	det := gfMul(a, d) ^ gfMul(b, c)
	if det == 0 {
		return clock.NewFault(clock.FaultUnrecoverable, -1, "transport",
			"singular recovery matrix for erasures %d,%d", x, y)
	}
	invDet := gfInv(det)
	dx, dy := data[x], data[y]
	for off := 0; off < width; off++ {
		// Cramer's rule over the field.
		numX := gfMul(s0[off], d) ^ gfMul(b, s1[off])
		numY := gfMul(a, s1[off]) ^ gfMul(s0[off], c)
		dx[off] = gfMul(numX, invDet)
		dy[off] = gfMul(numY, invDet)
	}
	return nil
}
