package fixture

import (
	"context"
	"path/filepath"
	"testing"

	"pairflow/internal/manifest"
	"pairflow/internal/model"
	"pairflow/internal/runner"
)

func TestGenerateDASHParsesAndScans(t *testing.T) {
	root := t.TempDir()
	mpdPath, err := GenerateDASH(root, mustSpec(t, CaseClean))
	if err != nil {
		t.Fatal(err)
	}
	m, issues, err := manifest.ParseDASH(mpdPath)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "dash" || len(m.Segments) != SegmentCount {
		t.Fatalf("kind=%s segments=%d", m.Kind, len(m.Segments))
	}
	for _, is := range issues {
		t.Fatalf("unexpected manifest issue: %+v", is)
	}
	if m.Segments[0].InitPath == "" {
		t.Fatal("DASH init section path not resolved")
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "dash-idx.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.FirstBad != nil {
		t.Fatalf("clean DASH stream reports damage: %+v", res.FirstBad)
	}
}

func TestGenerateDASHMissingSegment(t *testing.T) {
	root := t.TempDir()
	mpdPath, err := GenerateDASH(root, mustSpec(t, CaseMissing))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := manifest.ParseDASH(mpdPath)
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Scan(context.Background(), m, filepath.Join(root, "dash-idx-miss.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Index.Segments[1].State != model.StateMissing {
		t.Fatalf("seg 1 = %s, want missing", res.Index.Segments[1].State)
	}
}
