// Package report computes deterministic output checksums and verifies that a
// completed run matches its persisted index. A fresh full run and an
// interrupted-then-resumed run over identical inputs therefore produce the
// same SHA-256.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"pairflow/internal/index"
	"pairflow/internal/model"
)

// Checksum is the verification result for one output directory.
type Checksum struct {
	// Segments hashes the ordered concatenation of per-segment outputs.
	Segments string `json:"segments_sha256"`
	// Report hashes the merged report's canonical bytes.
	Report string `json:"report_sha256"`
	// SegmentCount is the number of output files included.
	SegmentCount int `json:"segment_count"`
}

// ComputeSegments hashes every per-segment output file in manifest order.
// Only *.out files are considered, and their names are sorted numerically by
// index so the result never depends on filesystem readdir ordering.
func ComputeSegments(outDir string) (Checksum, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return Checksum{}, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".out" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	h := sha256.New()
	for _, name := range names {
		f, err := os.Open(filepath.Join(outDir, name))
		if err != nil {
			return Checksum{}, err
		}
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return Checksum{}, err
		}
		f.Close()
	}
	return Checksum{
		Segments:     hex.EncodeToString(h.Sum(nil)),
		SegmentCount: len(names),
	}, nil
}

// ComputeReport hashes the merged report file.
func ComputeReport(outDir string) (string, error) {
	path := filepath.Join(outDir, "report.json")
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

// VerifyResult is the verdict returned by Verify.
type VerifyResult struct {
	Checksum       Checksum
	SegmentsTotal  int
	SegmentsDone   int
	SegmentsBad    int
	FirstBad       *model.FirstBadPacket
	Complete       bool
	Consistent     bool
}

// Verify checks that every non-missing segment reached StateDone, recomputes
// output hashes and summarizes damage. Consistent means all outputs exist and
// the index carries no failed state; it does not require a damage-free stream.
func Verify(idx *index.Index, outDir string) (*VerifyResult, error) {
	res := &VerifyResult{}
	for i := range idx.Segments {
		rec := &idx.Segments[i]
		res.SegmentsTotal++
		switch rec.State {
		case model.StateDone:
			res.SegmentsDone++
		case model.StateFailed:
			res.Consistent = false
		}
		if len(rec.Issues) > 0 {
			res.SegmentsBad++
		}
		for _, is := range rec.Issues {
			if is.PacketOffset < 0 {
				continue
			}
			if res.FirstBad == nil || is.SegmentIndex < res.FirstBad.SegmentIndex ||
				(is.SegmentIndex == res.FirstBad.SegmentIndex &&
					is.PacketOffset < res.FirstBad.PacketOffset) {
				res.FirstBad = &model.FirstBadPacket{
					SegmentURI:   is.SegmentURI,
					SegmentIndex: is.SegmentIndex,
					PacketOffset: is.PacketOffset,
					PacketIndex:  is.PacketIndex,
					Class:        is.Class,
				}
			}
		}
	}

	sum, err := ComputeSegments(outDir)
	if err != nil {
		return nil, err
	}
	reportHash, err := ComputeReport(outDir)
	if err != nil {
		return nil, err
	}
	sum.Report = reportHash
	res.Checksum = sum

	missingDone := 0
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateDone {
			if _, err := os.Stat(filepath.Join(outDir, outputName(i))); err != nil {
				missingDone++
			}
		}
	}
	res.Complete = res.SegmentsDone+countMissing(idx) == res.SegmentsTotal
	res.Consistent = missingDone == 0 && !hasFailed(idx)
	return res, nil
}

func countMissing(idx *index.Index) int {
	n := 0
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateMissing {
			n++
		}
	}
	return n
}

func hasFailed(idx *index.Index) bool {
	for i := range idx.Segments {
		if idx.Segments[i].State == model.StateFailed {
			return true
		}
	}
	return false
}

// outputName mirrors runner.segmentOutputName without importing the runner
// (avoiding an import cycle); keep the two in sync.
func outputName(i int) string {
	return fmt.Sprintf("%06d.out", i)
}

// Marshal renders a checksum as stable JSON for terminal output.
func (c Checksum) Marshal() string {
	data, _ := json.Marshal(c)
	return string(data)
}
