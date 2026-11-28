package pipeline

import (
	"errors"
	"testing"

	"archivist/internal/demo"
	"archivist/internal/mapping"
	"archivist/internal/model"
	"archivist/internal/repair"
	"archivist/internal/rendition"
)

func testConfig(rates int) mapping.Config {
	rends := []string{"master"}
	for i := 1; i < rates; i++ {
		rends = append(rends, proxyNames[i])
	}
	return mapping.Config{Tracks: []mapping.Track{
		{ID: "v0", Kind: mapping.KindVideo, Renditions: rends},
		{ID: "a0", Kind: mapping.KindAudio},
	}}
}

var proxyNames = []string{"", "proxy360", "proxy180", "proxy120"}

func proxySpecs(rates int) []rendition.ProxySpec {
	out := []rendition.ProxySpec{}
	for i := 1; i < rates; i++ {
		out = append(out, rendition.ProxySpec{Name: proxyNames[i], Width: 360 / i})
	}
	return out
}

func runFixture(t *testing.T, fault demo.FaultSet, rates int) (*StageResult, error) {
	t.Helper()
	pkg, err := demo.Generate(demo.Params{
		Seed: 17, Frames: 24, Rates: rates, WindowSize: 4,
		AudioBlocks: 3, Fault: fault,
	})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := repair.NewJournal("")
	return Run(pkg.Name, pkg.Format, pkg.Archive, testConfig(rates), j, proxySpecs(rates), pkg.Originals)
}

func TestPipelineNormalAndRecoverable(t *testing.T) {
	for _, f := range []demo.FaultSet{demo.FaultNormal, demo.FaultTruncated, demo.FaultCorrupt, demo.FaultMissingIndex} {
		res, err := runFixture(t, f, 2)
		if err != nil {
			t.Fatalf("%s: pipeline failed: %v", f, err)
		}
		if !res.Metrics.MasterPayloadMatch {
			t.Fatalf("%s: master payload altered", f)
		}
		if res.Metrics.BoundaryMismatch != 0 {
			t.Fatalf("%s: boundary mismatch %d", f, res.Metrics.BoundaryMismatch)
		}
		if res.Metrics.AVSyncMaxMs > 1.0 {
			t.Fatalf("%s: AV sync %f", f, res.Metrics.AVSyncMaxMs)
		}
	}
}

func TestPipelineOverBudgetSignalsExit3(t *testing.T) {
	res, err := runFixture(t, demo.FaultOverBudget, 2)
	if err == nil {
		t.Fatalf("over-budget must fail, got metrics %+v", res.Metrics)
	}
	if Code(err) != ExitUnrecovered {
		t.Fatalf("over-budget exit = %d, want %d", Code(err), ExitUnrecovered)
	}
	if !errors.Is(err, model.ErrUnrecoverable) {
		t.Fatalf("want unrecoverable fault, got %v", err)
	}
}

func TestPipelineDeterministicDigest(t *testing.T) {
	r1, err := runFixture(t, demo.FaultNormal, 2)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := runFixture(t, demo.FaultNormal, 2)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Metrics.Digest != r2.Metrics.Digest {
		t.Fatal("identical input produced different digests")
	}
}

func TestPipelineUnknownTrackExit2(t *testing.T) {
	pkg, err := demo.Generate(demo.Params{
		Seed: 17, Frames: 12, Rates: 1, WindowSize: 4, AudioBlocks: 1, Fault: demo.FaultNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Config that declares no tracks at all: every record is unknown.
	empty := mapping.Config{}
	j, _ := repair.NewJournal("")
	_, err = Run(pkg.Name, pkg.Format, pkg.Archive, empty, j, nil, pkg.Originals)
	if err == nil || Code(err) != ExitInvalidInput {
		t.Fatalf("unknown track exit = %v (%v)", Code(err), err)
	}
}
