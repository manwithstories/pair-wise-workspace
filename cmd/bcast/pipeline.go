package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"bcast/internal/dag"
	"bcast/internal/fixture"
)

// pipelineOpts parameterizes one batch run.
type pipelineOpts struct {
	workDir  string // per-case work directory (intermediate artifacts)
	outDir   string // per-case output directory (output.ts, manifest.json)
	cacheDir string // retry-cache directory holding the journal
	fixture  *fixture.Result

	targetKbps int
	failMux    bool // test hook: mux node fails persistently (recover case)
}

// paths collects every artifact location for one case.
type paths struct {
	repairedTS   string
	ingestStats  string
	probeJSON    string
	decodedPCM   string
	decodedJSON  string
	planJSON     string
	normalPCM    string
	audioStats   string
	outputTS     string
	muxStats     string
	manifestJSON string
	verifyJSON   string
}

func newPaths(o pipelineOpts) paths {
	w := o.workDir
	return paths{
		repairedTS:   filepath.Join(w, "repaired.ts"),
		ingestStats:  filepath.Join(w, "ingest_stats.json"),
		probeJSON:    filepath.Join(w, "probe.json"),
		decodedPCM:   filepath.Join(w, "decoded.pcm"),
		decodedJSON:  filepath.Join(w, "decoded.json"),
		planJSON:     filepath.Join(w, "plan.json"),
		normalPCM:    filepath.Join(w, "normalized.pcm"),
		audioStats:   filepath.Join(w, "audio_stats.json"),
		outputTS:     filepath.Join(o.outDir, "output.ts"),
		muxStats:     filepath.Join(w, "mux_stats.json"),
		manifestJSON: filepath.Join(o.outDir, "manifest.json"),
		verifyJSON:   filepath.Join(w, "verify.json"),
	}
}

// nodeIDs in topological (here: linear) order.
var nodeIDs = []string{
	"ingest", "probe", "decode", "timeline", "audio-normalize", "mux", "manifest", "verify",
}

// contentKeys chains content hashes: each node's key covers its own name,
// its parameters and its predecessor's key, so any upstream change
// invalidates every downstream node.
func contentKeys(o pipelineOpts) (map[string]string, error) {
	traceHash, err := hashFile(o.fixture.TracePath)
	if err != nil {
		return nil, err
	}
	repairHash, err := hashFile(o.fixture.RepairPath)
	if err != nil {
		return nil, err
	}
	keys := make(map[string]string)
	prev := fmt.Sprintf("trace=%s repair=%s target=%d", traceHash, repairHash, o.targetKbps)
	for _, id := range nodeIDs {
		k := sha256.Sum256([]byte(id + "|" + prev))
		keys[id] = hex.EncodeToString(k[:])
		prev = keys[id]
	}
	return keys, nil
}

// buildPipeline assembles the DAG for one case.
func buildPipeline(o pipelineOpts, j *dag.Journal) (*dag.Scheduler, error) {
	p := newPaths(o)
	keys, err := contentKeys(o)
	if err != nil {
		return nil, err
	}
	mk := func(id string, deps []string, run func(context.Context) (string, error)) dag.Node {
		return dag.Node{ID: id, Deps: deps, Key: keys[id], MaxAttempts: 3, Run: run}
	}
	nodes := []dag.Node{
		mk("ingest", nil, nodeIngest(o, p)),
		mk("probe", []string{"ingest"}, nodeProbe(o, p)),
		mk("decode", []string{"probe"}, nodeDecode(o, p)),
		mk("timeline", []string{"decode"}, nodeTimeline(o, p)),
		mk("audio-normalize", []string{"timeline"}, nodeNormalize(o, p)),
		mk("mux", []string{"audio-normalize"}, nodeMux(o, p)),
		mk("manifest", []string{"mux"}, nodeManifest(o, p)),
		mk("verify", []string{"manifest"}, nodeVerify(o, p)),
	}
	return dag.NewScheduler(j, 4, 3, nodes...)
}

// hashFile streams a file through SHA-256.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeJSONAtomic persists a small JSON document via temp file + rename.
func writeJSONAtomic(path string, v any) error {
	b, err := jsonMarshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
