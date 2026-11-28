package align

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	m3u8 "github.com/Eyevinn/hls-m3u8/m3u8"

	"archivist/internal/clock"
	"archivist/internal/diag"
	"archivist/internal/ingest"
	"archivist/internal/model"
)

func TestBuildSegments(t *testing.T) {
	segs, err := BuildSegments(36, 450000)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 36 || segs[0].Start != 0 || segs[35].End != 16200000 {
		t.Fatalf("segs: first=%+v last=%+v", segs[0], segs[35])
	}
	for i := 1; i < len(segs); i++ {
		if segs[i].Start != segs[i-1].End {
			t.Fatalf("gap at %d", i)
		}
	}
	if _, err := BuildSegments(0, 1); err == nil {
		t.Fatal("zero count accepted")
	}
	if _, err := BuildSegments(2, 0); err == nil {
		t.Fatal("zero duration accepted")
	}
	if _, err := BuildSegments(2, clock.Ticks(1)<<62); err == nil {
		t.Fatal("overflow not detected")
	}
}

func mkEvent(track string, typ model.EventType, start, end clock.Ticks, offset int64) model.Event {
	r := clock.Range{Start: start, End: end}
	return model.Event{
		Key:   model.NewKey("d", track, typ, r),
		Track: track, Type: typ, Range: r, Offset: offset, Text: "x",
	}
}

func TestAssignHalfOpenWindows(t *testing.T) {
	segs, _ := BuildSegments(4, 100)
	events := []model.Event{
		mkEvent("t", model.TypeEmsg, 0, 10, 0),    // segment 0
		mkEvent("t", model.TypeEmsg, 99, 99, 1),   // segment 0 (last tick before boundary)
		mkEvent("t", model.TypeEmsg, 100, 150, 2), // segment 1 exactly at boundary
		mkEvent("t", model.TypeEmsg, 400, 410, 3), // out of range
		mkEvent("t", model.TypeEmsg, 50, 40, 4),   // invalid range
	}
	as, findings := Assign(events, segs)
	if len(as) != 3 {
		t.Fatalf("assigned %d", len(as))
	}
	if as[0].Segment != 0 || as[1].Segment != 0 || as[2].Segment != 1 {
		t.Fatalf("segments %d %d %d", as[0].Segment, as[1].Segment, as[2].Segment)
	}
	if len(findings) != 2 {
		t.Fatalf("findings %d", len(findings))
	}
	if findings[0].Kind != diag.KindOutOfRange || findings[0].Offset != 3 {
		t.Fatalf("first finding %+v", findings[0])
	}
	if findings[1].Kind != diag.KindRegression {
		t.Fatalf("second finding %+v", findings[1])
	}
	counts := EventCounts(as, len(segs))
	if counts[0] != 2 || counts[1] != 1 || counts[2] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

func TestBoundaryDeviation(t *testing.T) {
	segs, _ := BuildSegments(3, 100)
	exact := []clock.Ticks{100, 200, 300}
	d, err := BoundaryDeviation(segs, exact)
	if err != nil || d != 0 {
		t.Fatalf("deviation %d err %v", d, err)
	}
	skewed := []clock.Ticks{101, 198, 300}
	d, err = BoundaryDeviation(segs, skewed)
	if err != nil || d != 2 {
		t.Fatalf("deviation %d err %v", d, err)
	}
	if _, err := BoundaryDeviation(segs, []clock.Ticks{100}); err == nil {
		t.Fatal("count mismatch accepted")
	}
}

func TestWriteManifests(t *testing.T) {
	dir := t.TempDir()
	segs, _ := BuildSegments(36, 450000)
	reps := []ingest.Representation{
		{ID: "r0", Name: "360p", Bandwidth: 800000, Width: 640, Height: 360, Codecs: "avc1.4d401e"},
		{ID: "r1", Name: "720p", Bandwidth: 2800000, Width: 1280, Height: 720, Codecs: "avc1.4d401f"},
		{ID: "r2", Name: "1080p", Bandwidth: 5000000, Width: 1920, Height: 1080, Codecs: "hvc1.1.6.L120.90"},
	}
	subs := []model.Event{
		mkEvent(ingest.TrackSubtitles, model.TypeSubtitle, 1000, 2000, 0),
		mkEvent(ingest.TrackSubtitles, model.TypeSubtitle, 450000, 460000, 10),
	}
	subAssign, _ := Assign(subs, segs)
	meta := []model.Event{mkEvent(ingest.TrackEmsg, model.TypeEmsg, 900000, 900100, 0)}
	metaAssign, _ := Assign(meta, segs)

	spec := ManifestSpec{
		OutputDir: dir, Segments: segs, Representations: reps,
		Subtitles: subs, SubtitleEvents: subAssign, Metadata: metaAssign,
		SourceDigest: "sha256:abc",
	}
	res, err := WriteManifests(spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.SegmentCount != 108 {
		t.Fatalf("segment count %d", res.SegmentCount)
	}
	if !strings.HasPrefix(res.SHA256, "sha256:") {
		t.Fatalf("digest %q", res.SHA256)
	}
	// The master must list every rendition and the subtitle group.
	raw := mustRead(t, filepath.Join(dir, MasterFile))
	if strings.Count(raw, "#EXT-X-STREAM-INF") != 3 {
		t.Fatalf("master variants:\n%s", raw)
	}
	if !strings.Contains(raw, `TYPE=SUBTITLES`) {
		t.Fatalf("missing subtitle media:\n%s", raw)
	}
	for _, rep := range reps {
		media := mustRead(t, filepath.Join(dir, mediaURI(rep.ID)))
		if strings.Count(media, "#EXTINF:") != 36 {
			t.Fatalf("%s segments %d", rep.ID, strings.Count(media, "#EXTINF:"))
		}
		if !strings.Contains(media, "#EXT-X-ENDLIST") {
			t.Fatalf("%s not closed", rep.ID)
		}
	}
	subsRaw := mustRead(t, filepath.Join(dir, SubtitleFile))
	if strings.Count(subsRaw, "#EXTINF:") != 36 {
		t.Fatalf("subtitle segments %d", strings.Count(subsRaw, "#EXTINF:"))
	}
	if !strings.Contains(subsRaw, "subs/seg-000.vtt") {
		t.Fatalf("subtitle uri missing:\n%s", subsRaw)
	}
	// Boundary deviation across representations must be zero.
	for _, rep := range reps {
		boundaries := parseBoundaries(t, filepath.Join(dir, mediaURI(rep.ID)))
		d, err := BoundaryDeviation(segs, boundaries)
		if err != nil {
			t.Fatal(err)
		}
		if d != 0 {
			t.Fatalf("%s deviation %d", rep.ID, d)
		}
	}
}

func TestWriteManifestsDeterministic(t *testing.T) {
	segs, _ := BuildSegments(4, 90000)
	reps := []ingest.Representation{{ID: "r0", Name: "a", Bandwidth: 1, Width: 2, Height: 2, Codecs: "avc1"}}
	spec := ManifestSpec{Segments: segs, Representations: reps, SourceDigest: "d"}
	spec.OutputDir = t.TempDir()
	r1, err := WriteManifests(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.OutputDir = t.TempDir()
	r2, err := WriteManifests(spec)
	if err != nil {
		t.Fatal(err)
	}
	if r1.SHA256 != r2.SHA256 {
		t.Fatalf("digest not stable: %s vs %s", r1.SHA256, r2.SHA256)
	}
}

func TestAuditKeysInTimelineOrder(t *testing.T) {
	segs, _ := BuildSegments(1, 90000)
	reps := []ingest.Representation{{ID: "r0", Name: "a", Bandwidth: 1, Width: 1, Height: 1, Codecs: "avc1"}}
	// Insert events out of order on purpose.
	events := []model.Event{
		mkEvent("t", model.TypeEmsg, 5000, 6000, 0),
		mkEvent("t", model.TypeEmsg, 1000, 2000, 0),
		mkEvent("t", model.TypeEmsg, 3000, 4000, 0),
	}
	assignments, _ := Assign(events, segs)
	dir := t.TempDir()
	if _, err := WriteManifests(ManifestSpec{
		OutputDir: dir, Segments: segs, Representations: reps,
		Metadata: assignments, SourceDigest: "d",
	}); err != nil {
		t.Fatal(err)
	}
	raw := mustRead(t, filepath.Join(dir, AuditFile))
	first := strings.Index(raw, "|1000-2000")
	second := strings.Index(raw, "|3000-4000")
	third := strings.Index(raw, "|5000-6000")
	if first < 0 || second < 0 || third < 0 || !(first < second && second < third) {
		t.Fatalf("audit keys not in timeline order: %d %d %d", first, second, third)
	}
}

func TestWriteManifestsRejectsEmpty(t *testing.T) {
	if _, err := WriteManifests(ManifestSpec{OutputDir: t.TempDir(), Representations: []ingest.Representation{{ID: "r0"}}}); err == nil {
		t.Fatal("empty segments accepted")
	}
	segs, _ := BuildSegments(1, 1)
	if _, err := WriteManifests(ManifestSpec{OutputDir: t.TempDir(), Segments: segs}); err == nil {
		t.Fatal("no representations accepted")
	}
}

func readPlaylist(t *testing.T, path string) *m3u8.MediaPlaylist {
	t.Helper()
	p, err := m3u8.NewMediaPlaylist(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.DecodeFrom(strings.NewReader(mustRead(t, path)), true); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return p
}

func parseBoundaries(t *testing.T, path string) []clock.Ticks {
	t.Helper()
	p := readPlaylist(t, path)
	var out []clock.Ticks
	var acc clock.Ticks
	for _, seg := range p.Segments {
		if seg == nil {
			continue
		}
		acc += clock.Ticks(seg.Duration * float64(clock.Timescale))
		out = append(out, acc)
	}
	return out
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
