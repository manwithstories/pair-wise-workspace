package pipeline

import (
	"errors"
	"testing"

	"mediad/internal/ingest"
)

func TestCheckResourceLimits(t *testing.T) {
	if err := checkResourceLimits(64 << 20); err != nil {
		t.Fatalf("normal capture rejected: %v", err)
	}
	// 512 MiB / 8 = 64 MiB, so 100 MiB is over the projected ceiling.
	err := checkResourceLimits(100 << 20)
	if err == nil {
		t.Fatal("expected memory ceiling error")
	}
	if !IsInputError(err) {
		t.Fatalf("limit violation should map to input error, got %T", err)
	}
	var me *ingest.MemoryError
	if !errors.As(errors.Unwrap(err), &me) {
		// inputf wraps with %s, so the type is flattened; text check follows.
		if !contains(err.Error(), "512 MiB") {
			t.Fatalf("error text = %v", err)
		}
	}
	// Segment ceiling.
	if err := checkResourceLimits(ingest.MaxSegmentBytes + 1); err == nil || !contains(err.Error(), "2 GiB") {
		t.Fatalf("segment ceiling error = %v", err)
	}
}

func TestCheckLimitsDirect(t *testing.T) {
	if err := ingest.CheckLimits(1<<20, 0); err != nil {
		t.Fatalf("small capture rejected: %v", err)
	}
	var se *ingest.SegmentError
	if err := ingest.CheckLimits(ingest.MaxSegmentBytes+1, 0); !errors.As(err, &se) {
		t.Fatalf("want SegmentError, got %v", err)
	}
	var me *ingest.MemoryError
	if err := ingest.CheckLimits(ingest.MaxMemoryBytes/4+1, 8); !errors.As(err, &me) {
		t.Fatalf("want MemoryError, got %v", err)
	}
	if n := memoryNote(1 << 20); !contains(n, "working set") {
		t.Fatalf("memory note = %q", n)
	}
}
