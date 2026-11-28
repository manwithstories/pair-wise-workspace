package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorCarriesContext(t *testing.T) {
	e := New(KindUnknownCodec, "probe", 2, -1, "codec=vp9")
	s := e.Error()
	for _, want := range []string{"unknown_codec", "probe", "track=2", "vp9"} {
		if !contains(s, want) {
			t.Fatalf("%q missing %q", s, want)
		}
	}
	if e.Track != 2 || e.Seq != -1 {
		t.Fatal("context fields not preserved")
	}
}

func TestIsThroughWrapping(t *testing.T) {
	base := New(KindLoss, "ingest", -1, 4711, "gap")
	wrapped := fmt.Errorf("node failed: %w", base)
	if !Is(wrapped, KindLoss) {
		t.Fatal("Is must see through fmt wrapping")
	}
	if Is(wrapped, KindIO) {
		t.Fatal("Is must not match other kinds")
	}
	if KindOf(wrapped) != KindLoss {
		t.Fatal("KindOf mismatch")
	}
}

func TestWrapKeepsCause(t *testing.T) {
	cause := errors.New("disk full")
	e := Wrap(KindIO, "mux", cause, "write failed")
	if !errors.Is(e, cause) {
		t.Fatal("Unwrap must expose cause")
	}
}

func TestKindString(t *testing.T) {
	if Kind(999).String() != "unknown" {
		t.Fatal("unknown kind must stringify as unknown")
	}
	if KindSSRCConflict.String() != "ssrc_conflict" {
		t.Fatal("kind name mismatch")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
