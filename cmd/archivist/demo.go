package main

import (
	"fmt"
	"os"
	"sort"

	"archivist/internal/demo"
	"archivist/internal/mapping"
	"archivist/internal/pipeline"
	"archivist/internal/repair"
	"archivist/internal/rendition"
)

const windowSize = 8

var proxyWidths = map[string]int{"proxy360": 360, "proxy180": 180, "proxy120": 120}

// aggregate collects the worst/aggregate evidence across all fixtures and runs.
type aggregate struct {
	avSyncMax         float64
	recoverableTotal  int
	recoveredTotal    int
	unrecoverable     int
	boundaryMismatch  int
	masterAllMatch    bool
	p95Max            float64
	digestsByFixture  map[string][]string
}

func runDemo(o options) int {
	agg := aggregate{masterAllMatch: true, digestsByFixture: map[string][]string{}}
	// In-memory journals are scoped per fixture so identical runs prove
	// determinism without persisting build artifacts.
	for runIdx := 0; runIdx < o.repeat; runIdx++ {
		for _, fs := range o.faultSets {
			code, res, err := processOne(o, fs)
			if err != nil {
				if code == ExitUnrecovered {
					// Over-budget is an expected, measured condition.
					agg.unrecoverable++
					fmt.Fprintf(os.Stdout, "[%s] expected unrecoverable: %v\n", fs, err)
					continue
				}
				fmt.Fprintf(os.Stderr, "[%s] failed (exit %d): %v\n", fs, code, err)
				return code
			}
			collect(&agg, fs, res)
		}
	}
	return printEvidence(agg)
}

func processOne(o options, fs demo.FaultSet) (int, *pipeline.StageResult, error) {
	pkg, err := demo.Generate(demo.Params{
		Seed: o.seed, Frames: o.frames, Rates: o.rates,
		WindowSize: windowSize, AudioBlocks: o.frames / windowSize, Fault: fs,
	})
	if err != nil {
		return ExitInvalidInput, nil, err
	}
	cfg := buildConfig(o.rates)
	j, err := repair.NewJournal("")
	if err != nil {
		return ExitInvalidInput, nil, err
	}
	res, err := pipeline.Run(pkg.Name, pkg.Format, pkg.Archive, cfg, j, buildProxies(o.rates), pkg.Originals)
	if err != nil {
		return pipeline.Code(err), nil, err
	}
	return ExitOK, res, nil
}

func buildConfig(rates int) mapping.Config {
	rends := []string{"master"}
	proxies := []string{"proxy360", "proxy180", "proxy120"}
	rends = append(rends, proxies[:rates-1]...)
	return mapping.Config{Tracks: []mapping.Track{
		{ID: "v0", Kind: mapping.KindVideo, Renditions: rends},
		{ID: "a0", Kind: mapping.KindAudio},
	}}
}

func buildProxies(rates int) []rendition.ProxySpec {
	names := []string{"proxy360", "proxy180", "proxy120"}
	out := []rendition.ProxySpec{}
	for i := 0; i < rates-1; i++ {
		out = append(out, rendition.ProxySpec{Name: names[i], Width: proxyWidths[names[i]]})
	}
	return out
}

func collect(agg *aggregate, fs demo.FaultSet, res *pipeline.StageResult) {
	m := res.Metrics
	if m.AVSyncMaxMs > agg.avSyncMax {
		agg.avSyncMax = m.AVSyncMaxMs
	}
	agg.recoverableTotal += res.Report.RecoverableMissing
	agg.recoveredTotal += res.Report.RecoveredMissing
	agg.boundaryMismatch += m.BoundaryMismatch
	agg.masterAllMatch = agg.masterAllMatch && m.MasterPayloadMatch
	if m.P95Ms > agg.p95Max {
		agg.p95Max = m.P95Ms
	}
	agg.digestsByFixture[string(fs)] = append(agg.digestsByFixture[string(fs)], m.Digest)
}

func printEvidence(agg aggregate) int {
	recoveryRate := 1.0
	if agg.recoverableTotal > 0 {
		recoveryRate = float64(agg.recoveredTotal) / float64(agg.recoverableTotal)
	}
	digestEqual := true
	for _, ds := range agg.digestsByFixture {
		if len(ds) < 2 {
			continue
		}
		for _, d := range ds[1:] {
			if d != ds[0] {
				digestEqual = false
			}
		}
	}
	names := make([]string, 0, len(agg.digestsByFixture))
	for k := range agg.digestsByFixture {
		names = append(names, k)
	}
	sort.Strings(names)

	fmt.Println("== archivist recovery evidence ==")
	fmt.Printf("FIXTURES=%v\n", names)
	fmt.Printf("AV_SYNC_MAX_MS<=1.000: AV_SYNC_MAX_MS=%.3f\n", agg.avSyncMax)
	fmt.Printf("LOSS_RECOVERY_RATE=%.3f (%d/%d)\n", recoveryRate,
		agg.recoveredTotal, agg.recoverableTotal)
	fmt.Printf("UNRECOVERABLE_GROUPS>=1: UNRECOVERABLE_GROUPS=%d\n", agg.unrecoverable)
	fmt.Printf("BOUNDARY_MISMATCH=0: BOUNDARY_MISMATCH=%d\n", agg.boundaryMismatch)
	fmt.Printf("MASTER_PAYLOAD_MATCH=true: MASTER_PAYLOAD_MATCH=%t\n", agg.masterAllMatch)
	fmt.Printf("P95_MS<=1200: P95_MS=%.3f\n", agg.p95Max)
	fmt.Printf("REPEAT_DIGEST_EQUAL=true: REPEAT_DIGEST_EQUAL=%t\n", digestEqual)

	// Exit 4 when any clock/boundary condition failed; exit 3 semantics were
	// already counted as expected unrecoverable groups.
	if agg.boundaryMismatch != 0 || !digestEqual {
		return ExitClockBoundary
	}
	if !agg.masterAllMatch || agg.avSyncMax > 1.0 || agg.p95Max > 1200 || recoveryRate < 1.0 {
		return ExitClockBoundary
	}
	return ExitOK
}
