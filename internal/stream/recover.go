package stream

import (
	"context"
	"fmt"

	"mediascan/internal/fault"
)

// TransportPlan describes how a simulated edge link degrades the stream.
// All probabilities are integer parts-per-million, so the plan itself is
// exact and reproduces identically for a given seed.
type TransportPlan struct {
	Seed int64
	// LossPPM is the chance that any single copy of a unit is dropped.
	LossPPM int
	// Duplicates is how many redundant copies each unit carries. Zero
	// means a single copy and any drop is unrecoverable.
	Duplicates int
	// ReorderPPM is the chance that copies of a unit arrive out of order,
	// modelled by the redundant copy arriving before the primary.
	ReorderPPM int
	// TruncateAt, when positive, makes every unit whose bytes start at or
	// beyond this offset unavailable.
	TruncateAt uint64
}

// CopyPlan is the resolved availability of one unit's copies.
type CopyPlan struct {
	Available []bool
	// Reordered is set when copy order was permuted by the link.
	Reordered bool
}

// splitmix64 is a small deterministic generator so results depend only on
// the seed and the unit number, never on map iteration or scheduling.
type splitmix64 struct{ state uint64 }

func (s *splitmix64) next() uint64 {
	s.state += 0x9E3779B97F4A7C15
	z := s.state
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// roll returns a value in [0, 1_000_000).
func (s *splitmix64) roll() int { return int(s.next() % 1_000_000) }

// Resolve returns the copy plan for a unit. The generator is seeded by the
// plan seed mixed with the unit number, so unit plans are independent of
// the order in which they are requested.
func (p TransportPlan) Resolve(u Unit) CopyPlan {
	copies := 1 + p.Duplicates
	if copies < 1 {
		copies = 1
	}
	cp := CopyPlan{Available: make([]bool, copies)}
	if p.TruncateAt > 0 && u.Offset >= p.TruncateAt {
		return cp
	}
	rng := splitmix64{state: uint64(p.Seed) ^ (uint64(u.Number) * 0x100000001B3) ^ (uint64(u.TrackID) << 32)}
	for i := range cp.Available {
		cp.Available[i] = rng.roll() >= p.LossPPM
	}
	if rng.roll() < p.ReorderPPM && len(cp.Available) > 1 && cp.Available[0] {
		// Deliver the redundant copy first.
		cp.Available[0], cp.Available[1] = false, true
		cp.Reordered = true
	}
	return cp
}

// ByteSource serves unit bodies from an in-memory file image under a
// transport plan. Bodies always hold the true bytes: this models parity or
// duplicate delivery, not corruption.
type ByteSource struct {
	Data  []byte
	Units []Unit
	Plan  TransportPlan
}

// Fetch returns the body for copy c, or an error when that copy is gone.
func (s *ByteSource) Fetch(_ context.Context, u Unit, c int) ([]byte, error) {
	cp := s.Plan.Resolve(u)
	if c >= len(cp.Available) || !cp.Available[c] {
		return nil, fmt.Errorf("stream: unit %d copy %d unavailable", u.Number, c)
	}
	end := u.Offset + uint64(u.Size)
	if end > uint64(len(s.Data)) {
		return nil, fmt.Errorf("stream: unit %d ends at %d past data %d", u.Number, end, len(s.Data))
	}
	return s.Data[u.Offset:end], nil
}

// Copies reports the number of copies the plan allocates.
func (s *ByteSource) Copies(u Unit) int {
	return len(s.Plan.Resolve(u).Available)
}

// RecoveryRecord describes one unit's fate under transport.
type RecoveryRecord struct {
	Number    int
	TrackID   uint32
	Offset    uint64
	Size      uint32
	Lost      bool
	Recovered bool
	// Reordered is set when the primary copy arrived after a redundant
	// copy; the unit was still delivered by its primary.
	Reordered bool
	// DroppedPrimary is set when the primary copy was unavailable.
	DroppedPrimary bool
	// Source is the copy index that supplied the body.
	Source int
}

// RecoveryReport is the deterministic outcome of a transport plan over a
// unit list, plus the corrupt ranges the losses imply.
type RecoveryReport struct {
	Records []RecoveryRecord
	// Recovered is the number of units whose primary copy was dropped but
	// a redundant copy survived.
	Recovered int
	// Lost is the number of units unavailable in every copy.
	Lost int
	// Reordered is the number of units whose copies arrived out of order.
	Reordered int
	// DroppedPrimary counts units whose first copy was unavailable.
	DroppedPrimary int
	// CorruptRanges are merged error ranges for lost units.
	CorruptRanges []fault.ByteRange
}

// Rate returns the fraction of primary drops that were recovered, as an
// exact ratio of integers. When nothing was dropped it returns 1 and
// defined=false.
func (r RecoveryReport) Rate() (num, den int, defined bool) {
	if r.DroppedPrimary == 0 {
		return 1, 1, false
	}
	return r.Recovered, r.DroppedPrimary, true
}

// Percent returns the recovery rate in hundredths of a percent, using
// integer arithmetic only.
func (r RecoveryReport) Percent() int {
	num, den, defined := r.Rate()
	if !defined {
		return 10000
	}
	return num * 10000 / den
}

// Simulate walks the unit list and records each unit's recovery fate
// without reading any bytes.
func (p TransportPlan) Simulate(units []Unit) RecoveryReport {
	rep := RecoveryReport{}
	for _, u := range units {
		cp := p.Resolve(u)
		rec := RecoveryRecord{Number: u.Number, TrackID: u.TrackID, Offset: u.Offset, Size: u.Size, Reordered: cp.Reordered}
		if !cp.Available[0] {
			rep.DroppedPrimary++
			rec.DroppedPrimary = true
		}
		if cp.Reordered {
			rep.Reordered++
		}
		found := -1
		for i, ok := range cp.Available {
			if ok {
				found = i
				break
			}
		}
		switch {
		case found < 0:
			rec.Lost = true
			rep.Lost++
		case found > 0:
			// A non-primary copy means the primary was missing, whatever
			// the reason (loss or reordering); the unit counts as recovered.
			rec.Recovered = true
			rec.Source = found
			rep.Recovered++
		}
		rep.Records = append(rep.Records, rec)
	}
	var l fault.List
	for _, rec := range rep.Records {
		if !rec.Lost {
			continue
		}
		l.Add(fault.New(fault.KindGap, fmt.Sprintf("unit %d unrecoverable", rec.Number)).
			At(rec.TrackID, "", fault.ByteRange{Start: rec.Offset, End: rec.Offset + uint64(rec.Size)}).AsError())
	}
	rep.CorruptRanges = l.CorruptRanges()
	return rep
}

// ResumeHint is the restart instruction after an interrupted run: begin
// with the unit after the last confirmed one.
type ResumeHint struct {
	AfterUnit int
	Reason    string
}

// ResumeFrom builds a resume hint from a run's stats and final frontier.
func ResumeFrom(stats Stats, frontier int, reason string) ResumeHint {
	return ResumeHint{AfterUnit: frontier, Reason: reason}
}

// UnitsAfter returns the suffix of units strictly after number.
func UnitsAfter(units []Unit, number int) []Unit {
	for i, u := range units {
		if u.Number > number {
			return units[i:]
		}
	}
	return nil
}
