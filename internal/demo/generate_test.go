package demo

import (
	"testing"

	"archivist/internal/demux"
)

func baseParams(fault FaultSet) Params {
	return Params{Seed: 17, Frames: 24, Rates: 2, WindowSize: 4, AudioBlocks: 3, Fault: fault}
}

func TestGenerateAllFaultSets(t *testing.T) {
	for _, f := range []FaultSet{FaultNormal, FaultTruncated, FaultCorrupt, FaultMissingIndex, FaultOverBudget} {
		pkg, err := Generate(baseParams(f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(pkg.Archive) == 0 || len(pkg.Originals) == 0 {
			t.Fatalf("%s: empty fixture", f)
		}
		// Every generated fixture must round-trip through the demux layer.
		b, err := open(pkg)
		if err != nil {
			t.Fatalf("%s: demux open: %v", f, err)
		}
		if err := demux.BuildIndex(b); err != nil {
			t.Fatalf("%s: index: %v", f, err)
		}
	}
}

func TestDeterministicGeneration(t *testing.T) {
	p1, err := Generate(baseParams(FaultNormal))
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Generate(baseParams(FaultNormal))
	if err != nil {
		t.Fatal(err)
	}
	if string(p1.Archive) != string(p2.Archive) {
		t.Fatal("same seed must produce byte-identical archives")
	}
}

func TestOverBudgetLosesTwoBlocks(t *testing.T) {
	pkg, err := Generate(baseParams(FaultOverBudget))
	if err != nil {
		t.Fatal(err)
	}
	b, err := open(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if err := demux.BuildIndex(b); err != nil {
		t.Fatal(err)
	}
	present := map[int64]bool{}
	for _, r := range b.Records {
		if r.Kind == demux.KindFrame && r.Rendition == "master" {
			present[r.Seq] = true
		}
	}
	if present[0] || present[1] {
		t.Fatal("over-budget fixture must drop seqs 0 and 1")
	}
}

func open(pkg *Package) (*demux.Bundle, error) {
	if pkg.Format == "zip" {
		return demux.ReadZIP(pkg.Archive, demux.DefaultLimits())
	}
	return demux.ReadTAR(pkg.Archive, demux.DefaultLimits())
}
