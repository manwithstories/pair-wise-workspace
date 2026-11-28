package adapter

import (
	"testing"

	"archivecheck/internal/media"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	r := NewRegistry()
	err := r.Register("vtest", func(raw []byte, env Envelope, name string) (Manifest, error) {
		return Manifest{Version: "vtest", Timebase: media.Timebase{TicksPerSecond: env.TicksPerSecond},
			Width: env.Width, Height: env.Height, Track: "t"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRegistryRoute(t *testing.T) {
	r := testRegistry(t)
	raw := []byte(`{"version":"vtest","ticks_per_second":24,"width":4,"height":4}`)
	m, err := r.DecodeRoute(raw, "m.jsonl")
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m.Version != "vtest" || m.Manifest != "m.jsonl" || m.Checksum != media.SHA256Bytes(raw) {
		t.Fatalf("manifest=%+v", m)
	}
	if got := r.Versions(); len(got) != 1 || got[0] != "vtest" {
		t.Fatalf("versions=%v", got)
	}
}

func TestRegistryUnknownAndMalformed(t *testing.T) {
	r := testRegistry(t)
	cases := []struct {
		name string
		raw  string
		code media.FaultCode
		rec  bool
	}{
		{"unknown", `{"version":"v9"}`, media.FaultUnknownVersion, false},
		{"no version", `{"width":1}`, media.FaultUnknownVersion, false},
		{"garbage", `{`, media.FaultInvalidManifest, true},
		{"bad tps", `{"version":"vtest","ticks_per_second":0,"width":4,"height":4}`, media.FaultTimebaseInvalid, false},
		{"bad dims", `{"version":"vtest","ticks_per_second":24,"width":0,"height":4}`, media.FaultDimensionMismatch, false},
	}
	for _, c := range cases {
		_, err := r.DecodeRoute([]byte(c.raw), "m")
		f, ok := media.AsFault(err)
		if !ok || f.Code != c.code {
			t.Errorf("%s: want %s got %v", c.name, c.code, err)
			continue
		}
		if f.Recoverable != c.rec {
			t.Errorf("%s: recoverable=%t want %t", c.name, f.Recoverable, c.rec)
		}
		if f.Source != "m" {
			t.Errorf("%s: source=%q", c.name, f.Source)
		}
	}
}

func TestRegistryRejectsDuplicateAndEmpty(t *testing.T) {
	r := testRegistry(t)
	if err := r.Register("vtest", func([]byte, Envelope, string) (Manifest, error) { return Manifest{}, nil }); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	if err := r.Register("", func([]byte, Envelope, string) (Manifest, error) { return Manifest{}, nil }); err == nil {
		t.Fatal("empty registration accepted")
	}
}

func TestCheckSortedErrors(t *testing.T) {
	good := []media.FrameRef{
		{Track: "a", Sequence: 0, TimestampNs: 10, Source: "0.png"},
		{Track: "a", Sequence: 1, TimestampNs: 20, Source: "1.png"},
	}
	if err := CheckSorted("a", good); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   []media.FrameRef
		code media.FaultCode
	}{
		{"dup seq", []media.FrameRef{good[0], {Track: "a", Sequence: 0, TimestampNs: 20}}, media.FaultDuplicateSequence},
		{"dup time", []media.FrameRef{good[0], {Track: "a", Sequence: 1, TimestampNs: 10}}, media.FaultDuplicateTimestamp},
		{"backwards", []media.FrameRef{good[1], {Track: "a", Sequence: 2, TimestampNs: 15}}, media.FaultTimeRegression},
		{"wrong track", []media.FrameRef{{Track: "b", Sequence: 0}}, media.FaultInvalidManifest},
	}
	for _, c := range cases {
		err := CheckSorted("a", c.in)
		f, ok := media.AsFault(err)
		if !ok || f.Code != c.code {
			t.Errorf("%s: want %s got %v", c.name, c.code, err)
		}
	}
}
