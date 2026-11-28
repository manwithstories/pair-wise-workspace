// Run-level helpers: atomic manifest publication, diagnostic wrapping and
// artifact verification. They are separated from recover.go so the run
// sequence stays readable.

package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archivist/internal/align"
	"archivist/internal/diag"
	"archivist/internal/ingest"
	"archivist/internal/model"
)

// stageDir creates a fresh sibling staging directory next to outDir so a
// manifest set is only visible once fully written.
func stageDir(outDir string) (string, error) {
	parent := filepath.Dir(outDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	staged, err := os.MkdirTemp(parent, filepath.Base(outDir)+".staging-")
	if err != nil {
		return "", err
	}
	return staged, nil
}

// publishDir atomically replaces outDir with staged. The previous set is moved
// aside first so the visible directory is never a mixture of both runs.
func publishDir(staged, outDir string) error {
	old := outDir + ".previous"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(outDir); err == nil {
		if err := os.Rename(outDir, old); err != nil {
			return fmt.Errorf("stage old manifests: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staged, outDir); err != nil {
		// Restore the previous set so a failed publish is a no-op.
		_ = os.Rename(old, outDir)
		return fmt.Errorf("publish manifests: %w", err)
	}
	return os.RemoveAll(old)
}

// moduleErr wraps an operational error from a subsystem so every surfaced
// failure carries the shared diagnostic fields (track, offset, range,
// recoverability). Errors already in diagnostic form are preserved.
func moduleErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := diag.As(err); ok {
		return err
	}
	return diag.Wrap(err, op, diag.KindIO, "", diag.UnknownOffset)
}

// chunkEvents splits events into consecutive fixed-size batches.
func chunkEvents(events []model.Event, size int) [][]model.Event {
	if size <= 0 || len(events) == 0 {
		return nil
	}
	var out [][]model.Event
	for start := 0; start < len(events); start += size {
		end := start + size
		if end > len(events) {
			end = len(events)
		}
		out = append(out, events[start:end])
	}
	return out
}

// offsetErrorBytes counts bytes of admitted events that start at or beyond the
// first bad offset within their own source file, i.e. artifacts recovered from
// a damaged region. Offsets are compared only within a file: the same offset in
// a different source is unrelated. The acceptance report requires this to be
// zero, so damaged regions must be isolated rather than admitted.
func offsetErrorBytes(scan ingest.ScanResult, admitted []model.Event) int64 {
	firstByFile := make(map[string]int64)
	for _, f := range scan.Findings {
		if f.Offset == diag.UnknownOffset || f.File == "" {
			continue
		}
		if cur, ok := firstByFile[f.File]; !ok || f.Offset < cur {
			firstByFile[f.File] = f.Offset
		}
	}
	var total int64
	for _, ev := range admitted {
		first, ok := firstByFile[ev.File]
		if !ok {
			continue
		}
		if ev.Offset >= first {
			total += int64(len(ev.Text))
		}
	}
	return total
}

// Verify compares a resumed work directory's manifests against a clean run's.
type VerifyResult struct {
	Equal         bool
	ResumedSHA256 string
	CleanSHA256   string
	ResumedEvents int
	CleanEvents   int
	Differences   []string
}

// VerifyAgainst compares the manifests under resumedDir with those under
// cleanDir. Both must contain the same file set with identical contents. The
// reported event counts are recovered from the audit fragment lists so the
// comparison covers timeline content, not just file hashes.
func VerifyAgainst(resumedDir, cleanDir string) (VerifyResult, error) {
	var vr VerifyResult
	rd, err := align.DirectoryDigest(resumedDir)
	if err != nil {
		return vr, err
	}
	cd, err := align.DirectoryDigest(cleanDir)
	if err != nil {
		return vr, err
	}
	vr.ResumedSHA256, vr.CleanSHA256 = rd, cd
	vr.ResumedEvents = auditEventCount(resumedDir)
	vr.CleanEvents = auditEventCount(cleanDir)
	vr.Equal = rd == cd && vr.ResumedEvents == vr.CleanEvents
	if !vr.Equal {
		vr.Differences = diffDirectories(resumedDir, cleanDir)
		if vr.ResumedEvents != vr.CleanEvents {
			vr.Differences = append(vr.Differences,
				fmt.Sprintf("event counts differ: resumed %d clean %d", vr.ResumedEvents, vr.CleanEvents))
		}
	}
	return vr, nil
}

// auditEventCount reads segments.json and sums the distinct event keys per
// fragment for one representation (metadata is replicated per rendition).
func auditEventCount(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, align.AuditFile))
	if err != nil {
		return 0
	}
	var doc struct {
		Segments []struct {
			Representation string   `json:"representation"`
			SubtitleEvents []string `json:"subtitle_event_keys"`
			MetadataEvents []string `json:"metadata_event_keys"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return 0
	}
	seen := make(map[string]struct{})
	for _, seg := range doc.Segments {
		for _, k := range seg.SubtitleEvents {
			seen[k] = struct{}{}
		}
		for _, k := range seg.MetadataEvents {
			seen[k] = struct{}{}
		}
	}
	return len(seen)
}

func diffDirectories(a, b string) []string {
	relA := listFiles(a)
	relB := listFiles(b)
	setA := make(map[string]struct{}, len(relA))
	for _, r := range relA {
		setA[r] = struct{}{}
	}
	setB := make(map[string]struct{}, len(relB))
	for _, r := range relB {
		setB[r] = struct{}{}
	}
	var out []string
	for _, r := range relA {
		if _, ok := setB[r]; !ok {
			out = append(out, "only in resumed: "+r)
		}
	}
	for _, r := range relB {
		if _, ok := setA[r]; !ok {
			out = append(out, "only in clean: "+r)
		}
	}
	sort.Strings(out)
	return out
}

func listFiles(dir string) []string {
	var out []string
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(dir, path); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}
