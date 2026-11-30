package scan

import (
	"bytes"
	"errors"
	"testing"

	"mediascan/internal/fault"
	"mediascan/internal/fixture"
)

func TestBuildIndexDeterministic(t *testing.T) {
	data := twoTrackFile(t, 20)
	var ix1, ix2 []byte
	for i := 0; i < 2; i++ {
		res, err := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Index.Complete {
			t.Fatalf("clean file should index completely, faults=%v", res.Faults.Items())
		}
		enc, err := res.Index.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			ix1 = enc
		} else {
			ix2 = enc
		}
	}
	if !bytes.Equal(ix1, ix2) {
		t.Fatal("same input must produce byte-identical indexes")
	}
}

func TestBuildDigestBindsInput(t *testing.T) {
	a := twoTrackFile(t, 20)
	resA, err := Build(bytes.NewReader(a), int64(len(a)), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte(nil), a...)
	b[len(b)-1] ^= 0xff
	resB, err := Build(bytes.NewReader(b), int64(len(b)), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resA.Index.Input == resB.Index.Input {
		t.Fatal("different inputs produced the same digest")
	}
	encA, _ := resA.Index.Encode()
	ix, outcome, err := LoadOrReject(encA, mustDigest(t, b), int64(len(b)))
	if outcome != ReuseRejected || ix != nil {
		t.Fatalf("expected rejection, got outcome=%s err=%v", outcome, err)
	}
	if !errors.Is(err, ErrIndexStale) {
		t.Fatalf("want ErrIndexStale, got %v", err)
	}
}

func TestLoadOrRejectAcceptsMatching(t *testing.T) {
	data := twoTrackFile(t, 20)
	res, err := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := res.Index.Encode()
	ix, outcome, err := LoadOrReject(enc, mustDigest(t, data), int64(len(data)))
	if err != nil || outcome != ReuseOK {
		t.Fatalf("outcome=%s err=%v", outcome, err)
	}
	if ix.Input != res.Index.Input {
		t.Fatal("round trip changed digest")
	}
}

func TestLoadOrRejectTruncatedIndex(t *testing.T) {
	data := twoTrackFile(t, 20)
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	enc, _ := res.Index.Encode()
	ix, outcome, err := LoadOrReject(enc[:len(enc)-10], mustDigest(t, data), int64(len(data)))
	if outcome != ReuseRejected || ix != nil {
		t.Fatalf("expected rejection, got %s", outcome)
	}
	if !errors.Is(err, ErrIndexTruncated) {
		t.Fatalf("want ErrIndexTruncated, got %v", err)
	}
}

func TestLoadOrRejectVersionMismatch(t *testing.T) {
	data := twoTrackFile(t, 20)
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	enc, _ := res.Index.Encode()
	// Overwrite the envelope version word.
	enc[len(indexMagic)] = 0
	enc[len(indexMagic)+1] = 99
	_, outcome, err := LoadOrReject(enc, mustDigest(t, data), int64(len(data)))
	if outcome != ReuseRejected {
		t.Fatalf("expected rejection, got %s", outcome)
	}
	if !errors.Is(err, ErrIndexVersion) {
		t.Fatalf("want ErrIndexVersion, got %v", err)
	}
}

func TestLoadOrRejectAbsent(t *testing.T) {
	ix, outcome, err := LoadOrReject(nil, Digest{}, 0)
	if ix != nil || outcome != ReuseNoIndex || err != nil {
		t.Fatalf("absent: ix=%v outcome=%s err=%v", ix, outcome, err)
	}
}

func TestBuildTruncatedInputKeepsDiagnostics(t *testing.T) {
	big := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 60, Delta: 3000, SyncEvery: 10,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 120) },
	}
	data, _ := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{big}, TruncateAt: 4096})
	res, err := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Index.Complete {
		t.Fatal("truncated input must not be marked complete")
	}
	f, ok := res.Faults.First(fault.KindTruncated)
	if !ok {
		t.Fatalf("want truncated fault, got %v", res.Faults.Items())
	}
	if f.Bytes.End != 4096 {
		t.Fatalf("fault end = %d, want 4096", f.Bytes.End)
	}
	if len(res.Index.Damaged) == 0 {
		t.Fatal("expected damaged ranges in index")
	}
}

func TestKeyframeIntervals(t *testing.T) {
	v := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 40, Delta: 3000, SyncEvery: 10,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 100) },
	}
	data, _ := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{v}})
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	if len(res.Keyframes) != 1 {
		t.Fatalf("keyframe reports = %d", len(res.Keyframes))
	}
	kf := res.Keyframes[0]
	if kf.SyncSamples != 4 {
		t.Fatalf("sync samples = %d, want 4", kf.SyncSamples)
	}
	if len(kf.Intervals) != 3 {
		t.Fatalf("intervals = %v", kf.Intervals)
	}
	for _, iv := range kf.Intervals {
		if iv != 30000 {
			t.Fatalf("interval = %d, want 30000 (10 samples x 3000)", iv)
		}
	}
	if kf.MedianTicks != 30000 || kf.MinTicks != 30000 || kf.MaxTicks != 30000 {
		t.Fatalf("min/median/max = %d/%d/%d", kf.MinTicks, kf.MedianTicks, kf.MaxTicks)
	}
}

func TestKeyframeMissingSyncTable(t *testing.T) {
	// A video track with samples but no stss: the marker is genuinely
	// missing. Audio omission is expected and must not be flagged.
	v := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 90000, SampleCount: 10, Delta: 3000,
		Payload: func(i int) []byte { return []byte{byte(i)} },
	}
	data, _ := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{v}})
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	if len(res.Keyframes) != 1 || !res.Keyframes[0].MissingMarker {
		t.Fatalf("expected missing marker, got %+v", res.Keyframes)
	}
	if _, ok := res.Faults.First(fault.KindMissingMarker); !ok {
		t.Fatal("expected a missing-marker fault")
	}
}

func TestKeyframeAudioOmissionNotFlagged(t *testing.T) {
	a := fixture.TrackSpec{
		ID: 2, Handler: "soun", Timescale: 48000, SampleCount: 10, Delta: 1024,
		Payload: func(i int) []byte { return bytes.Repeat([]byte{1}, 40) },
	}
	data, _ := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{a}})
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	if res.Keyframes[0].MissingMarker {
		t.Fatal("audio without stss must not be flagged as a missing marker")
	}
	if _, ok := res.Faults.First(fault.KindMissingMarker); ok {
		t.Fatal("audio omission produced a spurious missing-marker fault")
	}
}

func TestKeyframeLongGapFlagged(t *testing.T) {
	// 30 sync samples spaced one second, then one 30-second gap, achieved by
	// a variable stts is out of scope here; instead use a track whose
	// sync interval is 20 samples of 2s each => 40s gaps.
	v := fixture.TrackSpec{
		ID: 1, Handler: "vide", Timescale: 1000, SampleCount: 60, Delta: 2000, SyncEvery: 20,
		Payload: func(i int) []byte { return []byte{byte(i)} },
	}
	data, _ := fixture.Generate(fixture.MP4Options{Tracks: []fixture.TrackSpec{v}})
	res, _ := Build(bytes.NewReader(data), int64(len(data)), BuildOptions{})
	kf := res.Keyframes[0]
	if kf.MaxTicks != 40000 {
		t.Fatalf("max gap = %d, want 40000", kf.MaxTicks)
	}
	f, ok := res.Faults.First(fault.KindKeyframe)
	if !ok {
		t.Fatal("expected keyframe interval fault")
	}
	if f.Time.Micros != 0 {
		// First gap starts at DTS 0.
		t.Fatalf("fault time = %d, want 0", f.Time.Micros)
	}
}

func mustDigest(t *testing.T, data []byte) Digest {
	t.Helper()
	d, n, err := DigestInput(bytes.NewReader(data))
	if err != nil || n != int64(len(data)) {
		t.Fatalf("digest: %v n=%d", err, n)
	}
	return d
}
