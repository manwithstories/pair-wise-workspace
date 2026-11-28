package fanout

import (
	"math"
	"testing"

	"relay/internal/fault"
	"relay/internal/wavio"
)

func testBlock(start int64, frames, chans int, gen func(i, c int) float64) wavio.Block {
	samples := make([]float64, frames*chans)
	for i := 0; i < frames; i++ {
		for c := 0; c < chans; c++ {
			samples[i*chans+c] = gen(i, c)
		}
	}
	return wavio.Block{StartFrame: start, RelayStart: start, Frames: frames, Channels: chans, Samples: samples}
}

func gen(i, c int) float64 {
	return 0.5 * math.Sin(float64(i)*0.01+float64(c)) * (1 - float64(c)/8)
}

func encodeN(t *testing.T, e *Encoder, n int) []Packet {
	t.Helper()
	var all []Packet
	start := int64(0)
	for i := 0; i < n; i++ {
		pkts, err := e.Encode(testBlock(start, 3, 2, gen))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, pkts...)
		start += 3
	}
	return append(all, e.Close()...)
}

func dataOnly(pkts []Packet) []Packet {
	var out []Packet
	for _, p := range pkts {
		if !p.IsParity {
			out = append(out, p)
		}
	}
	return out
}

func TestQuantizeRoundTripAllDepths(t *testing.T) {
	samples := []float64{0, 0.5, -0.5, 0.25, -1, 0.999999, -0.999999}
	for _, bits := range []int{16, 24, 32} {
		got := Dequantize(Quantize(samples, bits), bits)
		tol := 1 / float64(int64(1)<<uint(bits-1))
		for i, want := range samples {
			if math.Abs(got[i]-want) > tol*2 {
				t.Fatalf("bits=%d sample %d got %v want %v", bits, i, got[i], want)
			}
		}
	}
}

func TestLayerRecoversSingleLossPerGroup(t *testing.T) {
	for _, kind := range Kinds() {
		bits := 16
		if kind == KindMid {
			bits = 24
		} else if kind == KindLow {
			bits = 16
		}
		e, err := NewEncoder(kind, bits)
		if err != nil {
			t.Fatal(err)
		}
		all := encodeN(t, e, 10) // 10 data packets, 3 parity groups
		dec, _ := NewDecoder(kind, bits, 2)
		lost := 0
		for _, p := range all {
			if !p.IsParity && p.Index == 1 && lost < 2 {
				lost++
				continue // drop the second packet of the first two groups
			}
			if newPkt, err := dec.Add(p); err != nil || !newPkt {
				t.Fatalf("add: new=%v err=%v", newPkt, err)
			}
		}
		var decoded []Packet
		for g := uint64(0); g <= 2; g++ {
			pkts, rec, err := dec.Recover(g)
			if err != nil {
				t.Fatalf("%s recover group %d: %v", kind, g, err)
			}
			if g < 2 && rec == nil {
				t.Fatalf("%s group %d: expected recovery", kind, g)
			}
			decoded = append(decoded, pkts...)
		}
		if len(decoded) != 10 {
			t.Fatalf("%s decoded %d packets, want 10", kind, len(decoded))
		}
		blocks, err := dec.Decode(decoded)
		if err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 10 {
			t.Fatalf("%s blocks %d", kind, len(blocks))
		}
		for _, b := range blocks {
			for i := 0; i < b.Frames; i++ {
				for c := 0; c < b.Channels; c++ {
					want := gen(i, c)
					got := b.Samples[i*b.Channels+c]
					tol := 2 / float64(int64(1)<<uint(bits-1))
					if math.Abs(got-want) > tol {
						t.Fatalf("%s frame %d ch %d got %v want %v", kind, i, c, got, want)
					}
				}
			}
		}
	}
}

func TestDuplicateSequenceIsIdempotent(t *testing.T) {
	e, _ := NewEncoder(KindHigh, 16)
	all := encodeN(t, e, 4)
	dec, _ := NewDecoder(KindHigh, 16, 2)
	newCount := 0
	for _, p := range append(all, all...) { // deliver everything twice
		n, err := dec.Add(p)
		if err != nil {
			t.Fatal(err)
		}
		if n {
			newCount++
		}
	}
	if newCount != len(all) {
		t.Fatalf("accepted %d unique packets, want %d", newCount, len(all))
	}
	pkts, rec, err := dec.Recover(0)
	if err != nil || rec != nil || len(pkts) != 4 {
		t.Fatalf("recover: n=%d rec=%v err=%v", len(pkts), rec, err)
	}
}

func TestTwoLossesInGroupAreNotRecovered(t *testing.T) {
	e, _ := NewEncoder(KindMid, 24)
	all := encodeN(t, e, 4)
	dec, _ := NewDecoder(KindMid, 24, 2)
	for _, p := range all {
		if !p.IsParity && p.Index < 2 {
			continue
		}
		if _, err := dec.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	pkts, rec, err := dec.Recover(0)
	if err != nil {
		t.Fatal(err)
	}
	if rec != nil {
		t.Fatal("unexpectedly recovered two losses")
	}
	if len(pkts) != 2 {
		t.Fatalf("kept %d packets, want 2", len(pkts))
	}
}

func TestEachLayerIsIndependent(t *testing.T) {
	high, _ := NewEncoder(KindHigh, 24)
	low, _ := NewEncoder(KindLow, 16)
	hpk := encodeN(t, high, 4)
	lpk := encodeN(t, low, 4)
	// Every high-layer data packet is lost except its parity; the low layer
	// is intact. The low layer must decode fully on its own.
	dh, _ := NewDecoder(KindHigh, 24, 2)
	dl, _ := NewDecoder(KindLow, 16, 2)
	for _, p := range hpk {
		if p.IsParity {
			if _, err := dh.Add(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range lpk {
		if _, err := dl.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	lp, rec, err := dl.Recover(0)
	if err != nil || rec != nil || len(lp) != 4 {
		t.Fatalf("low layer: n=%d rec=%v err=%v", len(lp), rec, err)
	}
	hp, _, err := dh.Recover(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hp) != 0 {
		t.Fatalf("high layer produced %d packets from parity alone", len(hp))
	}
}

func TestBitDepthValidation(t *testing.T) {
	if _, err := NewEncoder(KindHigh, 8); err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error for 8-bit, got %v", err)
	}
	if _, err := NewDecoder(KindHigh, 16, 9); err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error for 9 channels, got %v", err)
	}
}

// A final group with fewer than GroupSize data packets must be recoverable:
// losing its single data packet is rebuildable from the partial parity.
func TestPartialFinalGroupRecoversSingleLoss(t *testing.T) {
	for nData := 1; nData <= 7; nData++ {
		e, _ := NewEncoder(KindHigh, 16)
		var all []Packet
		for i := 0; i < nData; i++ {
			ps, err := e.Encode(testBlock(int64(i*3), 3, 2, gen))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, ps...)
		}
		all = append(all, e.Close()...)
		for _, p := range all {
			if p.IsParity {
				continue
			}
			dec, _ := NewDecoder(KindHigh, 16, 2)
			lost := p
			for _, q := range all {
				if q.Seq == lost.Seq && !q.IsParity {
					continue
				}
				if _, err := dec.Add(q); err != nil {
					t.Fatalf("n=%d seq=%d add: %v", nData, lost.Seq, err)
				}
			}
			if _, _, err := dec.Recover(p.Group); err != nil {
				t.Fatalf("n=%d seq=%d recover: %v", nData, lost.Seq, err)
			}
		}
	}
}
