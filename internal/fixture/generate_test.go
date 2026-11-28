package fixture

import (
	"testing"

	"mediasync/internal/model"
	"mediasync/internal/parse"
)

func TestBuildHealthyAndParseable(t *testing.T) {
	spec := Spec{Seed: 7, Renditions: 3, Segments: 60, Events: 1000}
	var total int
	for r := 0; r < spec.Renditions; r++ {
		files, err := Build(spec, r)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 5 {
			t.Fatalf("rendition %d files %d", r, len(files))
		}
		for _, f := range files {
			evs, err := parse.Parse(f.Kind, f.Name, f.Data)
			if err != nil {
				t.Fatalf("parse %s: %v", f.Name, err)
			}
			if len(evs) == 0 {
				t.Fatalf("%s produced no events", f.Name)
			}
			for _, ev := range evs {
				if err := ev.Validate(); err != nil {
					t.Fatalf("invalid event in %s: %v", f.Name, err)
				}
				// SEI uses deliberately constrained safe bytes rather than
				// grid-aligned values, so it is exempt from the bound.
				if f.Kind != model.KindSEI &&
					ev.EndTick > int64(spec.Segments)*90000 {
					t.Fatalf("event beyond timeline in %s", f.Name)
				}
			}
			total += len(evs)
		}
	}
	if total == 0 {
		t.Fatal("no events generated")
	}
}

func TestDeterministicOutput(t *testing.T) {
	spec := Spec{Seed: 7, Renditions: 1, Segments: 10, Events: 50}
	a, err := Build(spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range a {
		if string(a[i].Data) != string(b[i].Data) {
			t.Fatalf("%s not deterministic", a[i].Name)
		}
	}
	c, _ := Build(Spec{Seed: 8, Renditions: 1, Segments: 10, Events: 50}, 0)
	if string(c[0].Data) == string(a[0].Data) {
		t.Fatal("different seed must change output")
	}
}

func TestEMSGTruncatedAt73(t *testing.T) {
	spec := Spec{
		Seed: 7, Renditions: 1, Segments: 60, Events: 1000,
		Case: "emsg-truncated", FaultOffset: 73,
	}
	files, err := Build(spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Kind != model.KindEMSG {
			continue
		}
		if len(f.Data) != 73 {
			t.Fatalf("emsg length %d, want 73", len(f.Data))
		}
		_, err := parse.ParseEMSG(f.Name, f.Data)
		me, ok := model.AsError(err)
		if !ok {
			t.Fatalf("want structured error, got %v", err)
		}
		if me.BadByte != 73 || me.ExpectedByte <= 73 {
			t.Fatalf("bad=%d expected=%d, want 73 and >73", me.BadByte, me.ExpectedByte)
		}
		if me.Code != model.ErrCodeTruncatedFrame || me.ExitCode() != 3 {
			t.Fatalf("code=%s exit=%d", me.Code, me.ExitCode())
		}
		return
	}
	t.Fatal("emsg track missing")
}

func TestFaultCases(t *testing.T) {
	cases := []struct {
		name string
		kind string
		code model.ErrorCode
	}{
		{"id3-truncated", model.KindID3, model.ErrCodeTruncatedFrame},
		{"sei-bad-escape", model.KindSEI, model.ErrCodeInvalidSEI},
		{"subtitle-zero-duration", model.KindSubtitle, model.ErrCodeZeroDuration},
	}
	for _, c := range cases {
		spec := Spec{
			Seed: 7, Renditions: 1, Segments: 30, Events: 200,
			Case: c.name, FaultOffset: 30,
		}
		files, err := Build(spec, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, f := range files {
			if f.Kind != c.kind {
				continue
			}
			_, err := parse.Parse(f.Kind, f.Name, f.Data)
			me, ok := model.AsError(err)
			if !ok || me.Code != c.code {
				t.Fatalf("%s: got %v, want %s", c.name, err, c.code)
			}
		}
	}
}

func TestZeroTimescaleFault(t *testing.T) {
	spec := Spec{
		Seed: 1, Renditions: 1, Segments: 10, Events: 50,
		Case: "zero-timescale",
	}
	files, err := Build(spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	var failed int
	for _, f := range files {
		_, err := parse.Parse(f.Kind, f.Name, f.Data)
		if err != nil {
			me, ok := model.AsError(err)
			if !ok || me.Code != model.ErrCodeZeroTimescale {
				t.Fatalf("%s: got %v", f.Name, err)
			}
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("zero-timescale must fail exactly one track, got %d", failed)
	}
}

func TestInvalidSpecRejected(t *testing.T) {
	for _, bad := range []Spec{
		{Seed: 1, Renditions: 0, Segments: 1, Events: 1},
		{Seed: 1, Renditions: 1, Segments: 0, Events: 1},
		{Seed: 1, Renditions: 1, Segments: 1, Events: 0},
	} {
		if _, err := Build(bad, 0); err == nil {
			t.Fatalf("spec %+v must fail", bad)
		}
	}
	spec := Spec{Seed: 1, Renditions: 1, Segments: 5, Events: 5, Case: "nope"}
	if _, err := Build(spec, 0); err == nil {
		t.Fatal("unknown fault case must fail")
	}
}

func TestSafeName(t *testing.T) {
	if err := SafeName("r0/sub.bin"); err != nil {
		t.Fatalf("safe relative path rejected: %v", err)
	}
	for _, bad := range []string{"../escape", "/abs/path", "a/../../b"} {
		if err := SafeName(bad); err == nil {
			t.Fatalf("unsafe path %q accepted", bad)
		}
	}
}
