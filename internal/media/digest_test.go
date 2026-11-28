package media

import "testing"

func TestCanonicalDigestStableAcrossMXRewrites(t *testing.T) {
	spec := FixtureSpec{
		Name: "tape.mxf", Format: "mxf", Width: 64, Height: 48,
		FPS: 25, Frames: 20, Seed: 4,
	}
	a, err := GenerateFixture(spec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateFixture(spec)
	if err != nil {
		t.Fatal(err)
	}
	// Raw containers differ (random MXF UIDs) ...
	if DigestBytes(a) == DigestBytes(b) {
		t.Fatal("raw MXF containers unexpectedly identical; test premise broken")
	}
	// ... but the canonical content digest must be stable.
	da := CanonicalSourceDigest("tape.mxf", a, nil)
	db := CanonicalSourceDigest("tape.mxf", b, nil)
	if da != db || len(da) != 64 {
		t.Fatalf("canonical MXF digest not stable: %q vs %q", da, db)
	}
}

func TestCanonicalDigestDistinguishesContent(t *testing.T) {
	base := FixtureSpec{Name: "c.mp4", Format: "mp4", Width: 32, Height: 24, FPS: 25, Frames: 8}
	s1 := base
	s1.Seed = 1
	s2 := base
	s2.Seed = 2
	a, _ := GenerateFixture(s1)
	b, _ := GenerateFixture(s2)
	if CanonicalSourceDigest("c.mp4", a, nil) == CanonicalSourceDigest("c.mp4", b, nil) {
		t.Fatal("different essence produced identical canonical digest")
	}
}

func TestCanonicalDigestCorruptFallsBack(t *testing.T) {
	// A truncated image cannot be demuxed; fallback keeps a stable identity.
	full, _ := GenerateFixture(FixtureSpec{
		Name: "x.mp4", Format: "mp4", Width: 32, Height: 24, FPS: 25, Frames: 8, Seed: 1,
	})
	corrupt := full[:len(full)/3]
	got := CanonicalSourceDigest("x.mp4", corrupt, nil)
	if got != DigestBytes(corrupt) {
		t.Fatal("corrupt source must fall back to raw digest")
	}
}
