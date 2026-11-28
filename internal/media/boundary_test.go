package media

import (
	"errors"
	"os"
	"testing"
)

// TestBoundaryFixtures exercises the four self-generated edge cases required
// by the spec: truncated box, illegal crop, timestamp overflow and tampered
// cache, asserting single-byte localization and cross-stage provenance.
func TestBoundaryTruncatedBoxSingleByte(t *testing.T) {
	full, err := GenerateFixture(FixtureSpec{
		Name: "edge-trunc.mp4", Format: "mp4", Width: 48, Height: 32,
		FPS: 25, Frames: 16, Seed: 23,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Several truncation points must all localize within one byte.
	for _, frac := range []int{2, 3, 4} {
		cut := len(full) / frac
		res, perr := ProbeBytes("edge-trunc.mp4", full[:cut], nil)
		if perr == nil {
			t.Fatalf("frac=1/%d: expected demux error", frac)
		}
		se, ok := AsError(perr)
		if !ok || se.Stage != StageDemux || se.Kind != KindCorrupt {
			t.Fatalf("frac=1/%d: wrong error identity: %v", frac, perr)
		}
		delta := res.FailOff - int64(cut)
		if delta < 0 {
			delta = -delta
		}
		if delta > 1 {
			t.Fatalf("frac=1/%d: localization delta=%d, want <=1 (failoff=%d cut=%d)",
				frac, delta, res.FailOff, cut)
		}
	}
}

func TestBoundaryIllegalCropProvenance(t *testing.T) {
	tm := TrackMeta{
		Index: 4, MediaType: "video", Width: 64, Height: 48,
		Crop: []Scalar[Crop]{
			{Value: Crop{X: 60, Y: 0, Width: 20, Height: 10}, Origin: OriginTrack},
			{Value: Crop{X: 0, Y: 0, Width: 64, Height: 48}, Origin: OriginInferred},
		},
	}
	_, err := NormalizeTrack(tm, DefaultNormalizeConfig())
	if err == nil {
		t.Fatal("expected illegal crop rejection")
	}
	se, ok := AsError(err)
	if !ok || se.Kind != KindInvalidCrop || se.Stage != StageNormalize || se.Track != 4 {
		t.Fatalf("illegal crop lost stage/track provenance: %+v", err)
	}
	// Wrapping into a later stage must preserve the origin.
	wrapped := WrapError(StageSegment, KindCorrupt, "downstream failure", err)
	se2, _ := AsError(wrapped)
	if se2.Track != 4 || se2.Kind != KindCorrupt {
		t.Fatalf("cross-stage provenance not inherited: %+v", se2)
	}
	if !errors.Is(wrapped, err) {
		t.Fatal("wrapped error chain broken")
	}
}

func TestBoundaryTimestampOverflowAcrossStages(t *testing.T) {
	tb, _ := NewRational(1, 90000)
	tm := TrackMeta{Index: 7, TimeBase: tb}
	_, _, err := MapPacketToUs(tm, 1<<62, 1)
	if err == nil {
		t.Fatal("expected timestamp overflow")
	}
	se, ok := AsError(err)
	if !ok || se.Kind != KindTimestamp || se.Stage != StageSegment || se.Track != 7 {
		t.Fatalf("overflow error missing stage/track: %+v", err)
	}
	// Segment planning must also surface overflow rather than wrap. After the
	// first cut lands at (max-100), still below duration (max-50), the next
	// boundary step computes (max-100)+(max-100), crossing the int64 ceiling.
	maxMinus := func(n int64) int64 { return int64(1<<63-1) - n }
	tm2 := TrackMeta{Index: 7, DurationUs: maxMinus(50)}
	_, perr := PlanSegments("x.mp4", tm2, nil, SegmentConfig{CutIntervalUs: maxMinus(100)})
	if perr == nil {
		t.Fatal("planning whose end crosses int64 ceiling must detect overflow")
	}
	if se, ok := AsError(perr); !ok || se.Kind != KindTimestamp {
		t.Fatalf("planning overflow wrong kind: %v", perr)
	}
}

func TestBoundaryTamperedCacheAndCheckpoint(t *testing.T) {
	dir := t.TempDir()
	// Cache tampering.
	cache, _ := OpenCache(dir + "/cache")
	norm := Normalization{TrackIndex: 0, Rotation: 90}
	fp, _ := ComputeFingerprint(sampleInput("seg", "a.mp4", 0, norm, 2), "src")
	if err := cache.Store("seg", fp); err != nil {
		t.Fatal(err)
	}
	entry, ok := cache.Entry("seg")
	if !ok {
		t.Fatal("entry missing")
	}
	// Forging the fingerprint while keeping the stale digest tag must fail.
	forged := entry
	forged.Fingerprint.Hash = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := cache.Store("forged", forged.Fingerprint); err != nil {
		t.Fatal(err)
	}
	// Rewrite the forged entry's on-disk bytes by hand to break its tag.
	// Reopening must reject any entry whose recomputed digest mismatches.
	p := entryPath(dir+"/cache", "forged")
	tamperFileByte(t, p)
	reopened, err := OpenCache(dir + "/cache")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Lookup("forged", "src", 0, norm); ok {
		t.Fatal("tampered cache entry must be rejected on reopen")
	}

	// Checkpoint tampering must classify as unrecoverable source mismatch.
	stateDir := dir + "/state"
	cp := NewCheckpoint(stateDir)
	if err := cp.Commit(CheckpointState{CommittedIDs: []string{"seg0"}, TimeBaseUs: 1}); err != nil {
		t.Fatal(err)
	}
	cpPath := stateDir + "/checkpoint.json"
	cpRaw := readFileForTest(t, cpPath)
	// Flip a byte inside the committed id body (which the checksum covers),
	// never the trailing checksum field itself.
	marker := []byte("seg0")
	idx := bytesIndex(cpRaw, marker)
	if idx < 0 {
		t.Fatal("committed id marker not found in checkpoint")
	}
	cpOut := append([]byte(nil), cpRaw...)
	cpOut[idx] = 'X'
	writeFileForTest(t, cpPath, cpOut)
	if _, err := cp.Load(); err == nil {
		t.Fatal("tampered checkpoint must fail verification")
	}
}

func readFileForTest(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFileForTest(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// tamperFileByte flips the first lowercase hex letter it finds, guaranteeing
// a content change inside a checksummed region.
func tamperFileByte(t *testing.T, path string) {
	t.Helper()
	out := append([]byte(nil), readFileForTest(t, path)...)
	for i, b := range out {
		if b >= 'a' && b <= 'f' {
			if b == 'a' {
				out[i] = 'b'
			} else {
				out[i] = 'a'
			}
			writeFileForTest(t, path, out)
			return
		}
	}
	t.Fatal("no mutable hex byte found in " + path)
}
