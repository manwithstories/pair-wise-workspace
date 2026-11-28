package fixture

import (
	"os"
	"path/filepath"
	"testing"

	"relay/internal/fault"
	"relay/internal/wavio"
)

func TestEncodedFixtureIsReadableAtEveryDepth(t *testing.T) {
	for _, bits := range []int{16, 24, 32} {
		s := DefaultSpec(9, 1000)
		s.BitDepth = bits
		b, err := Encode(s)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "f.wav")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := wavio.Open(path)
		if err != nil {
			t.Fatalf("bits=%d: %v", bits, err)
		}
		fs := r.Format()
		if fs.BitDepth != bits || fs.Channels != 2 || fs.SampleRate != 44100 || fs.Frames != 1000 {
			t.Fatalf("bits=%d format %+v", bits, fs)
		}
		r.Close()
	}
}

func TestEncodeValidatesSpec(t *testing.T) {
	bad := []Spec{
		{SampleRate: 0, BitDepth: 16, Channels: 1},
		{SampleRate: 44100, BitDepth: 8, Channels: 1},
		{SampleRate: 44100, BitDepth: 16, Channels: 9},
		{SampleRate: 44100, BitDepth: 16, Channels: 1, Frames: -1},
	}
	for i, s := range bad {
		if _, err := Encode(s); err == nil || fault.ExitCode(err) != 2 {
			t.Fatalf("case %d: want usage error, got %v", i, err)
		}
	}
}

func TestWriteRejectsMissingDirectory(t *testing.T) {
	err := Write(filepath.Join(t.TempDir(), "missing", "x.wav"), DefaultSpec(1, 10))
	if err == nil || fault.ExitCode(err) != 2 {
		t.Fatalf("want usage error, got %v", err)
	}
}

func TestDamagedScenariosAreClassified(t *testing.T) {
	sum, err := RunDamaged(731, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Rejected != 5 {
		t.Fatalf("rejected=%d want 5", sum.Rejected)
	}
	if sum.Truncated != 1 || sum.BadAlign != 1 || sum.ClockRegression != 1 {
		t.Fatalf("classification %+v", sum)
	}
}

func TestDamageDeterminism(t *testing.T) {
	base, _ := Encode(DefaultSpec(3, 4800))
	for _, d := range Damages() {
		a, err := Apply(base, d)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Apply(base, d)
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Fatalf("damage %s is not deterministic", d)
		}
	}
}
