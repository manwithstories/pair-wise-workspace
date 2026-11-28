package fault_test

import (
	"errors"
	"testing"

	"pairflow/internal/fault"
)

func TestErrorCarriesContext(t *testing.T) {
	err := fault.New(fault.StageParse, "E_TIME", "eng.srt", 42, "eng", "bad cue %d", 3)
	if got := err.Error(); got == "" || err.Code != "E_TIME" ||
		err.Offset != 42 || err.Stage != fault.StageParse || err.Track != "eng" {
		t.Errorf("error context = %+v (%q)", err, got)
	}
	if err.Unwrap() != nil {
		t.Error("unexpected cause")
	}
}

func TestWithDetailAndTrack(t *testing.T) {
	base := fault.New(fault.StageCompose, "E_OVERLAP", "chi.vtt", 9, "", "overlap")
	md := base.WithDetail("see line 9").WithTrack("chi")
	if md.Detail != "see line 9" || md.Track != "chi" {
		t.Errorf("copy = %+v", md)
	}
	if base.Detail != "" || base.Track != "" {
		t.Error("WithDetail/WithTrack mutated the receiver")
	}
}

func TestAsAndIs(t *testing.T) {
	inner := fault.New(fault.StageCache, "E_CACHE_INVALID", "cache", 0, "", "invalid")
	if !fault.Is(inner, "E_CACHE_INVALID") {
		t.Error("Is failed on a direct fault")
	}
	cause := &caused{inner: inner}
	got, ok := fault.As(cause)
	if !ok || got != inner {
		t.Errorf("As through Unwrap = %+v, %v", got, ok)
	}
	if _, ok := fault.As(errors.New("plain")); ok {
		t.Error("plain error unexpectedly classified")
	}
}

type caused struct{ inner error }

func (c *caused) Error() string { return "cause" }
func (c *caused) Unwrap() error { return c.inner }

func TestFirstOffsetPrefersEarliest(t *testing.T) {
	a := fault.New(fault.StageRender, "E_R", "src", 500, "", "late")
	b := fault.New(fault.StageParse, "E_P", "src", 10, "", "early")
	c := fault.New(fault.StageCompose, "E_C", "src", 10, "", "tie")
	off, stage, ok := fault.FirstOffset([]error{a, b, c})
	if !ok || off != 10 {
		t.Fatalf("first offset = %d %v %v", off, stage, ok)
	}
	// Ties resolve to the earlier slice position: parse (index 1).
	if stage != fault.StageParse {
		t.Errorf("stage = %s, want parse", stage)
	}
	if _, _, ok := fault.FirstOffset(nil); ok {
		t.Error("empty slice reported an offset")
	}
	if _, _, ok := fault.FirstOffset([]error{errors.New("plain")}); ok {
		t.Error("unclassified errors reported an offset")
	}
}
