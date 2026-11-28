package main

import (
	"bytes"
	"strings"
	"testing"

	"archivecheck/internal/timeline"
)

func baseReport() *demoReport {
	return &demoReport{
		cfg:         demoConfig{Frames: 10, Keyframes: 2, BudgetBytes: defaultBudget},
		out:         &bytes.Buffer{},
		plan:        timeline.Plan{FrameTotal: 10},
		roundtripOK: 10, roundtripTot: 10,
		keyframeHit: 2, keyframeTot: 2,
		segmentOK: 3, segmentTot: 3,
		peakInFlight: 1,
		faultCases:   map[string]bool{"a": true, "b": true, "c": true, "d": true},
		recovered:    3, quarantine: 1,
		firstDigest: "d", rerunDigest: "d",
	}
}

func TestAcceptanceRejectsLostRoundtrip(t *testing.T) {
	r := baseReport()
	r.roundtripOK = 7 // two samples lost, but only one quarantined layer
	bad := r.acceptance()
	if len(bad) == 0 {
		t.Fatal("lost roundtrip with insufficient quarantine was accepted")
	}
	if !strings.Contains(strings.Join(bad, "|"), "roundtrip lost") {
		t.Fatalf("expected explicit loss reason, got %v", bad)
	}
}

func TestAcceptancePassesWhenAligned(t *testing.T) {
	if bad := baseReport().acceptance(); len(bad) != 0 {
		t.Fatalf("unexpected failures: %v", bad)
	}
}

func TestAcceptanceRejectsWeakSignal(t *testing.T) {
	cases := map[string]func(*demoReport){
		"fault cases": func(r *demoReport) { r.faultCases = map[string]bool{"a": true} },
		"recovered":   func(r *demoReport) { r.recovered = 2 },
		"quarantine":  func(r *demoReport) { r.quarantine = 0 },
		"rerun":       func(r *demoReport) { r.rerunDigest = "x" },
		"segment":     func(r *demoReport) { r.segmentOK = 2 },
		"keyframe":    func(r *demoReport) { r.keyframeHit = 1 },
		"peak":        func(r *demoReport) { r.peakInFlight = defaultBudget + 1 },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			r := baseReport()
			mut(r)
			if len(r.acceptance()) == 0 {
				t.Fatalf("%s: weak signal accepted", name)
			}
		})
	}
}
