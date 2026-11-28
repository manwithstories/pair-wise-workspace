package model

import (
	"testing"

	"archivist/internal/clock"
)

func ev(track string, start, end clock.Ticks, text string) Event {
	r := clock.Range{Start: start, End: end}
	return Event{Key: NewKey("digest", track, TypeSubtitle, r), Track: track, Type: TypeSubtitle, Range: r, Text: text}
}

func TestNewKeyBindsAllParts(t *testing.T) {
	r := clock.Range{Start: 1, End: 2}
	base := NewKey("d", "t", TypeEmsg, r)
	variants := []string{
		NewKey("d2", "t", TypeEmsg, r),
		NewKey("d", "t2", TypeEmsg, r),
		NewKey("d", "t", TypeSEI, r),
		NewKey("d", "t", TypeEmsg, clock.Range{Start: 1, End: 3}),
		NewKey("d", "t", TypeEmsg, clock.Range{Start: 0, End: 2}),
	}
	seen := map[string]bool{base: true}
	for _, v := range variants {
		if seen[v] {
			t.Fatalf("key collision: %q", v)
		}
		seen[v] = true
	}
	if got := NewKey("d", "t", TypeEmsg, r); got != base {
		t.Fatal("key is not deterministic")
	}
}

func TestSortAndDedupe(t *testing.T) {
	a := ev("a", 0, 10, "first")
	b := ev("b", 5, 15, "second")
	c := ev("a", 20, 30, "third")
	dup := a
	dup.Text = "duplicate payload but same key"
	got, removed := SortAndDedupe([]Event{c, b, a, dup})
	if removed != 1 {
		t.Fatalf("removed=%d", removed)
	}
	if len(got) != 3 {
		t.Fatalf("len=%d", len(got))
	}
	if got[0].Text != "first" || got[1].Text != "second" || got[2].Text != "third" {
		t.Fatalf("order: %v %v %v", got[0].Text, got[1].Text, got[2].Text)
	}
	if out, n := SortAndDedupe(nil); out != nil || n != 0 {
		t.Fatal("empty input")
	}
}

func TestSortDeterministicWithMany(t *testing.T) {
	var events []Event
	for i := 0; i < 2000; i++ {
		events = append(events, ev("t", clock.Ticks(2000-i), clock.Ticks(2001-i), "x"))
	}
	sorted, _ := SortAndDedupe(events)
	for i := 1; i < len(sorted); i++ {
		if sorted[i].Range.Start <= sorted[i-1].Range.Start {
			t.Fatalf("not strictly ordered at %d", i)
		}
	}
}
