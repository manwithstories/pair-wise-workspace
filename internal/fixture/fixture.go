// Package fixture generates the deterministic archival sample tree used by the
// demonstration and tests. Everything is produced from a seed; no external
// media is referenced. The tree contains three renditions, a subtitle track,
// an ID3 track, an emsg track, an SEI track and, on request, the four damage
// classes plus cross-module anomalies.
package fixture

// Config controls fixture generation.
type Config struct {
	Out          string
	Seed         int64
	Segments     int   // canonical segments per representation
	SegmentTicks int64 // duration of one segment in ticks
	Damage       Damage
}

// Damage selects injected faults. "all" enables every class.
type Damage struct {
	TruncatedSubtitle bool
	EmsgOutOfRange    bool
	SEIOverrun        bool
	ExpiredIndex      bool
	// Cross-module anomalies.
	TimeOverflow     bool
	SourceDigestRift bool
}

// AllDamage returns the full damage set used by the acceptance run.
func AllDamage() Damage {
	return Damage{
		TruncatedSubtitle: true,
		EmsgOutOfRange:    true,
		SEIOverrun:        true,
		ExpiredIndex:      true,
		TimeOverflow:      true,
		SourceDigestRift:  true,
	}
}

// None returns no injected damage.
func None() Damage { return Damage{} }

// Config validation lives in Generate; the zero values select the fixed
// demonstration geometry of twelve 5-second segments per rendition.

// Generated summarizes the produced tree.
type Generated struct {
	Root         string
	SourceDigest string
	SegmentCount int
	Files        []string
	// Injected lists the fixture-level fault names for the report.
	Injected []string
}
