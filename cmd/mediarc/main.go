// mediarc is the acceptance adapter for the media-archive repair pipeline.
// It is a pure terminal tool: all functions are driven by run parameters
// and terminal output.
//
// Usage:
//
//	mediarc demo   --seed N --profile clean,damaged --work DIR
//	mediarc repair --in FILE --work DIR
//	mediarc query  --index FILE --src FILE --at SECONDS
//
// Exit codes: 0 = fully recovered, 2 = unresolved gaps but manifest
// written, 1 = parameter, input or invariant error.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mediarc/internal/audit"
	"mediarc/internal/fixture"
	"mediarc/internal/index"
	"mediarc/internal/media"
	"mediarc/internal/repair"
	"mediarc/internal/scan"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 1
	}
	switch args[0] {
	case "demo":
		return cmdDemo(args[1:])
	case "repair":
		return cmdRepair(args[1:])
	case "query":
		return cmdQuery(args[1:])
	default:
		usage()
		return 1
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  mediarc demo   --seed N --profile clean,damaged --work DIR
  mediarc repair --in FILE --work DIR
  mediarc query  --index FILE --src FILE --at SECONDS`)
}

// cmdDemo generates fixtures, runs the full pipeline twice per profile and
// verifies every acceptance metric against the fixture manifest.
func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 417, "fixture seed")
	profiles := fs.String("profile", "clean,damaged", "comma-separated profiles")
	work := fs.String("work", "", "work directory")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *work == "" {
		fmt.Fprintln(os.Stderr, "demo: --work is required")
		return 1
	}
	ok := true
	for _, p := range strings.Split(*profiles, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := demoProfile(*seed, p, filepath.Join(*work, p)); err != nil {
			fmt.Fprintf(os.Stderr, "profile=%s error=%v\n", p, err)
			ok = false
		}
	}
	if !ok {
		fmt.Println("demo_status=fail")
		return 1
	}
	fmt.Println("demo_status=ok")
	return 0
}


// pipelineResult holds the metrics of one pipeline run.
type pipelineResult struct {
	roundtripOK, roundtripTotal int
	keyframeHit, keyframeTotal  int
	fragHashOK, fragHashTotal   int
	gaps, recovered, unresolved int
	digest                      [32]byte
	fragLines                   []string
	gapLines                    []string
	gapCodes                    map[string]bool
}

// runPipeline executes scan -> repair -> index -> audit over the fixture
// source and writes the index into workDir.
func runPipeline(m *fixture.Manifest, workDir string) (*pipelineResult, error) {
	sc, err := scan.Scan(m.Source)
	if err != nil {
		return nil, err
	}
	tl, err := repair.Solve(sc)
	if err != nil {
		return nil, err
	}
	ix := index.Build(tl, sc.Fingerprint)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	ixPath := filepath.Join(workDir, "index.mri")
	if err := ix.WriteFile(ixPath); err != nil {
		return nil, err
	}
	// The written index must round-trip through version and fingerprint checks.
	if _, err := index.ReadFile(ixPath, sc.Fingerprint); err != nil {
		return nil, err
	}

	res := &pipelineResult{gapCodes: map[string]bool{}}
	src, err := os.Open(m.Source)
	if err != nil {
		return nil, err
	}
	defer src.Close()

	manifestHash := map[int]string{}
	for _, fe := range m.Fragments {
		manifestHash[fe.ID] = fe.SHA256
	}
	for _, fh := range audit.HashFragments(src, sc.Fragments) {
		if !fh.Complete {
			continue
		}
		got := hex.EncodeToString(fh.SHA256[:])
		match := "no"
		if manifestHash[fh.ID] == got {
			match = "yes"
			res.fragHashOK++
		}
		res.fragHashTotal++
		res.fragLines = append(res.fragLines,
			fmt.Sprintf("fragment[%d].sha256=%s match=%s", fh.ID, got, match))
	}

	// Roundtrip: re-read every recovered video sample through its scanned
	// byte boundary and verify the hash; sample bytes are never modified.
	for _, t := range sc.Tracks {
		if t.Handler != "vide" {
			continue
		}
		for _, s := range t.Samples {
			buf := make([]byte, s.Size)
			if _, err := src.ReadAt(buf, s.Offset); err != nil {
				continue
			}
			res.roundtripTotal++
			if sha256.Sum256(buf) == s.SHA256 {
				res.roundtripOK++
			}
		}
	}

	// One random-access keyframe query per located event.
	for _, e := range ix.LocatedEvents() {
		res.keyframeTotal++
		if _, ok := ix.PrecedingKeyframe(e.Tick); ok {
			res.keyframeHit++
		}
	}

	res.gaps = tl.Faults.Total()
	res.recovered = tl.Faults.Count(media.GapRecovered)
	res.unresolved = tl.Faults.Count(media.GapUnresolved)
	res.digest = ix.Digest()
	for _, g := range tl.Faults.All() {
		res.gapCodes[g.Code.String()] = true
		res.gapLines = append(res.gapLines, fmt.Sprintf(
			"gap=%s code=%s state=%s fragment=%d offset=%d length=%d detail=%q",
			g.ID, g.Code, g.State, g.Fragment, g.Offset, g.Length, g.Detail))
	}
	return res, nil
}

func pct(ok, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(ok) / float64(total)
}

// demoProfile runs one profile end to end and checks every metric against
// the fixture manifest.
func demoProfile(seed int64, profile, dir string) error {
	m, err := fixture.Generate(fixture.Spec{Seed: seed, Profile: profile, Dir: dir})
	if err != nil {
		return err
	}
	fmt.Printf("profile=%s seed=%d\n", profile, seed)
	r1, err := runPipeline(m, filepath.Join(dir, "run1"))
	if err != nil {
		return err
	}
	r2, err := runPipeline(m, filepath.Join(dir, "run2"))
	if err != nil {
		return err
	}
	for _, l := range r1.fragLines {
		fmt.Println(l)
	}
	fmt.Printf("roundtrip=%d/%d(%.2f%%)\n", r1.roundtripOK, r1.roundtripTotal,
		pct(r1.roundtripOK, r1.roundtripTotal))
	fmt.Printf("keyframe_hit=%d/%d(%.2f%%)\n", r1.keyframeHit, r1.keyframeTotal,
		pct(r1.keyframeHit, r1.keyframeTotal))
	fmt.Printf("fragment_hash=%d/%d\n", r1.fragHashOK, r1.fragHashTotal)
	fmt.Printf("gaps=%d recovered=%d unresolved=%d\n", r1.gaps, r1.recovered, r1.unresolved)
	for _, l := range r1.gapLines {
		fmt.Println(l)
	}
	fmt.Printf("index_digest=%s\n", hex.EncodeToString(r1.digest[:]))
	rerun := "no"
	if r1.digest == r2.digest {
		rerun = "yes"
	}
	fmt.Printf("rerun_digest_match=%s\n", rerun)

	ok := r1.roundtripOK == m.Expected.Roundtrip &&
		r1.roundtripTotal == m.Expected.Roundtrip &&
		r1.keyframeHit == m.Expected.KeyframeQueries &&
		r1.keyframeTotal == m.Expected.KeyframeQueries &&
		r1.fragHashOK == m.Expected.FragmentsOK &&
		r1.fragHashTotal == m.Expected.FragmentsOK &&
		r1.gaps == m.Expected.Gaps &&
		r1.recovered == m.Expected.Recovered &&
		r1.unresolved == m.Expected.Unresolved &&
		rerun == "yes"
	for _, c := range m.Expected.GapCodes {
		if !r1.gapCodes[c] {
			ok = false
		}
	}
	if !ok {
		fmt.Println("profile_ok=no")
		return fmt.Errorf("profile %s: metrics mismatch", profile)
	}
	fmt.Println("profile_ok=yes")
	return nil
}

// cmdRepair runs the pipeline over one input file. Exit codes: 0 fully
// recovered, 2 unresolved gaps but manifest written, 1 on errors.
func cmdRepair(args []string) int {
	fs := flag.NewFlagSet("repair", flag.ContinueOnError)
	in := fs.String("in", "", "input MP4/MOV file")
	work := fs.String("work", "", "work directory")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *in == "" || *work == "" {
		fmt.Fprintln(os.Stderr, "repair: --in and --work are required")
		return 1
	}
	sc, err := scan.Scan(*in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	tl, err := repair.Solve(sc)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	ix := index.Build(tl, sc.Fingerprint)
	if err := os.MkdirAll(*work, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	if err := ix.WriteFile(filepath.Join(*work, "index.mri")); err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	// The gap manifest lists every defect, unresolved intervals explicitly.
	data, err := json.MarshalIndent(tl.Faults.All(), "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(*work, "gaps.json"), data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	gaps := tl.Faults.Total()
	recovered := tl.Faults.Count(media.GapRecovered)
	unresolved := tl.Faults.Count(media.GapUnresolved)
	fmt.Printf("gaps=%d recovered=%d unresolved=%d\n", gaps, recovered, unresolved)
	for _, g := range tl.Faults.All() {
		fmt.Printf("gap=%s code=%s state=%s fragment=%d offset=%d length=%d detail=%q\n",
			g.ID, g.Code, g.State, g.Fragment, g.Offset, g.Length, g.Detail)
	}
	digest := ix.Digest()
	fmt.Printf("index_digest=%s\n", hex.EncodeToString(digest[:]))
	if unresolved > 0 {
		return 2
	}
	return 0
}

// cmdQuery looks up events and the nearest preceding keyframe at a time.
func cmdQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	ixPath := fs.String("index", "", "index file")
	src := fs.String("src", "", "source media file")
	at := fs.Float64("at", 0, "query time in seconds")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *ixPath == "" || *src == "" {
		fmt.Fprintln(os.Stderr, "query: --index and --src are required")
		return 1
	}
	f, err := os.Open(*src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "query:", err)
		return 1
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		f.Close()
		fmt.Fprintln(os.Stderr, "query:", err)
		return 1
	}
	f.Close()
	var fp [32]byte
	copy(fp[:], h.Sum(nil))
	ix, err := index.ReadFile(*ixPath, fp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "query:", err)
		return 1
	}
	t := media.Ticks(*at * float64(media.GlobalScale))
	if kf, ok := ix.PrecedingKeyframe(t); ok {
		fmt.Printf("keyframe tick=%d track=%d offset=%d\n", kf.Tick, kf.Sample.TrackID, kf.Sample.Offset)
	} else {
		fmt.Println("keyframe=none")
	}
	window := media.Ticks(media.GlobalScale)
	for _, e := range ix.EventsInWindow(t, t+window) {
		fmt.Printf("event=%s kind=%s tick=%d track=%d label=%q\n",
			e.ID, e.Kind, e.Tick, e.TrackID, e.Label)
	}
	return 0
}
