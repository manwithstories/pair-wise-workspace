package diag

import (
	"errors"
	"fmt"
	"testing"

	"archivist/internal/clock"
)

func TestErrorStringAndUnwrap(t *testing.T) {
	cause := errors.New("bad sync")
	e := New("vtt.cue", KindCorrupt, "subs:eng", 42, clock.Range{Start: 90, End: 180}, true, true, cause)
	s := e.Error()
	want := "vtt.cue: corrupt_payload track=subs:eng offset=42 range=[90,180) recoverable=true: bad sync"
	if s != want {
		t.Fatalf("got %q want %q", s, want)
	}
	if !errors.Is(e, cause) {
		t.Fatal("unwrap lost cause")
	}
	if !IsRecoverable(e) || !IsKind(e, KindCorrupt) {
		t.Fatal("classification lost")
	}
	got, ok := As(fmt.Errorf("outer: %w", e))
	if !ok || got.Offset != 42 || got.Track != "subs:eng" {
		t.Fatal("nested diagnostic not recovered")
	}
}

func TestUnknownOffsetOmitted(t *testing.T) {
	e := New("align", KindOverflow, "", UnknownOffset, clock.Range{}, false, false, nil)
	if s := e.Error(); s != "align: overflow" {
		t.Fatalf("got %q", s)
	}
}

func TestWrapPreservesExisting(t *testing.T) {
	inner := New("seI", KindTruncated, "video", 7, clock.Range{}, false, true, nil)
	outer := Wrap(inner, "scan", KindIO, "other", 99)
	if outer != inner {
		t.Fatal("wrap replaced existing diagnostic")
	}
	if Wrap(nil, "x", KindIO, "", 0) != nil {
		t.Fatal("wrap nil should be nil")
	}
	plain := Wrap(errors.New("x"), "scan", KindIO, "t", 5)
	e, ok := As(plain)
	if !ok || e.Offset != 5 || e.Recoverable {
		t.Fatalf("plain wrap=%+v", e)
	}
}

func TestCollector(t *testing.T) {
	var c Collector
	c.Add(nil)
	c.Add(New("a", KindCorrupt, "t", 20, clock.Range{}, false, true, nil))
	c.Add(New("b", KindTruncated, "t", 4, clock.Range{}, false, true, nil))
	c.Add(errors.New("raw fatal"))
	c.Add(errors.New("second fatal ignored"))
	if c.Count() != 2 {
		t.Fatalf("count=%d", c.Count())
	}
	off, ok := c.FirstOffset()
	if !ok || off != 4 {
		t.Fatalf("first offset %d,%v", off, ok)
	}
	if c.Fatal == nil || c.Fatal.Error() != "raw fatal" {
		t.Fatalf("fatal=%v", c.Fatal)
	}
}
