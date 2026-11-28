package align

import (
	"sort"
	"strings"

	"relayforge/internal/timebase"
)

// SlotForStart returns the slot index containing start, or -1.
func (r *Result) SlotForStart(start timebase.Instant) int {
	for i := range r.Groups {
		if start >= r.Groups[i].Start && start < r.Groups[i].End {
			return i
		}
	}
	return -1
}

// FaultSummary counts faults by code, sorted by code for stable output.
func (r *Result) FaultSummary() []string {
	counts := map[string]int{}
	for _, f := range r.Faults {
		counts[f.Code]++
	}
	codes := make([]string, 0, len(counts))
	for c := range counts {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		out = append(out, c+"="+itoa(counts[c]))
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// String renders the alignment compactly for logs.
func (r *Result) String() string {
	var b strings.Builder
	b.WriteString("anchor=")
	b.WriteString(r.Anchor)
	b.WriteString(" groups=")
	b.WriteString(itoa(len(r.Groups)))
	b.WriteString(" aligned=")
	b.WriteString(itoa(r.Aligned))
	b.WriteString(" max_skew=")
	b.WriteString(r.MaxSkew.String())
	b.WriteString("s")
	return b.String()
}
