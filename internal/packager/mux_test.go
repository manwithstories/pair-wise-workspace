package packager

import (
	"os"
	"path/filepath"
	"testing"

	"bcast/internal/fault"
)

func TestValidatePath(t *testing.T) {
	base := t.TempDir()
	if _, err := ValidatePath(base, "out/output.ts"); err != nil {
		t.Fatalf("legit path rejected: %v", err)
	}
	if _, err := ValidatePath(base, "../escape.ts"); !fault.Is(err, fault.KindIO) {
		t.Fatalf("traversal not rejected: %v", err)
	}
	if _, err := ValidatePath(base, "/etc/passwd"); !fault.Is(err, fault.KindIO) {
		t.Fatalf("absolute path not rejected: %v", err)
	}
	if _, err := ValidatePath(base, "a/../../escape.ts"); !fault.Is(err, fault.KindIO) {
		t.Fatalf("nested traversal not rejected: %v", err)
	}
}

func TestFailedMuxLeavesNoArtifact(t *testing.T) {
	final := filepath.Join(t.TempDir(), "out.ts")
	m, err := New(final)
	if err != nil {
		t.Fatal(err)
	}
	// Abort before any write: neither the final nor the partial file may
	// remain.
	m.Abort()
	for _, p := range []string{final, final + ".part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("artifact left behind: %s", p)
		}
	}
}
