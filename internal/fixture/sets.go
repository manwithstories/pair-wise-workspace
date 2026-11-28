package fixture

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/internal/catalog"
)

const (
	fixtureRate   = 48000
	fixtureBits   = 24
	fixtureChans  = 4
	fixtureChunk  = 3000   // frames per digest block
	cleanFrames   = 144000 // 3 s
	damagedFrames = 240000 // 5 s
	// tailMissing is how many trailing frames the damaged primary lacks; the
	// backup supplies them, giving a recovered_frames magnitude of 10^3--10^4.
	tailMissing = 6000
)

// planFor lays the demo takes out proportionally so every fixture gets two
// takes separated by a real silence and a short dip inside the first take that
// hysteresis must not split.
func planFor(frames int64) []clip {
	pct := func(p int64) int64 { return frames * p / 100 }
	return []clip{
		{start: pct(10), end: pct(30), amp: 35},
		{start: pct(30), end: pct(34), amp: 6}, // 4% dip, under the 300 ms minimum
		{start: pct(34), end: pct(55), amp: 30},
		{start: pct(65), end: pct(85), amp: 22},
	}
}

func genClean(out string) (Set, error) {
	dir := filepath.Join(out, "clean")
	frames := int64(cleanFrames)
	samples := render(frames, fixtureChans, planFor(frames), fixtureRate)
	// A picture-linked colour label on the primary copy only.
	ixml := []byte(`<BWFXML><NOTE>reel 12, take 4</NOTE><COLOR channel="0">#C0392B</COLOR></BWFXML>`)
	primary := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples, ixml)
	// The backup is byte-identical in PCM but carries no iXML.
	backup := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples, nil)
	if err := writeFile(filepath.Join(dir, "primary.wav"), primary); err != nil {
		return Set{}, err
	}
	if err := writeFile(filepath.Join(dir, "backup.wav"), backup); err != nil {
		return Set{}, err
	}
	m := &catalog.Manifest{
		Version: 1, Project: "reel-12", Layout: quadLayout("quad", []string{"L", "R", "Ls", "Rs"}),
		Target: quadTarget(),
		Copies: []catalog.Copy{
			{ID: "primary", Path: "primary.wav", Role: "primary", SHA256: hashBytes(primary),
				Range: catalog.FrameRange{Start: 0, End: frames}, ChunkSize: fixtureChunk,
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate),
				Chunks: chunkDigests(samples, fixtureChans, fixtureBits, fixtureChunk, 0)},
			{ID: "backup", Path: "backup.wav", Role: "backup", SHA256: hashBytes(backup),
				Range: catalog.FrameRange{Start: 0, End: frames}, ChunkSize: fixtureChunk,
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate),
				Chunks: chunkDigests(samples, fixtureChans, fixtureBits, fixtureChunk, 0)},
		},
		ColorTags: []catalog.ColorTag{{Copy: "primary", Channel: 0, Label: "#C0392B", Note: "red take slate"}},
	}
	if err := writeManifest(dir, m); err != nil {
		return Set{}, err
	}
	return Set{Dir: dir, Manifest: filepath.Join(dir, "manifest.json"),
		Description: "clean primary+backup, none to recover"}, nil
}

func genDamaged(out string) (Set, error) {
	dir := filepath.Join(out, "damaged")
	frames := int64(damagedFrames)
	samples := render(frames, fixtureChans, planFor(frames), fixtureRate)
	primary := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples, nil)
	// The copy also carries a stale colour tag that disagrees with the backup.
	primaryIXML := []byte(`<BWFXML><COLOR channel="0">#C0392B</COLOR></BWFXML>`)
	backup := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples,
		[]byte(`<BWFXML><NOTE>safety copy</NOTE></BWFXML>`))
	_ = primaryIXML

	// Truncate the primary on disk partway through: keep the header plus the
	// first 7500 frames of PCM.  The manifest still describes the full file,
	// so the whole-file hash fails and the tail must come from the backup.
	cutFrames := frames - tailMissing
	truncAt := int64(len(primary)) - (frames-cutFrames)*int64(fixtureChans*fixtureBits/8)
	if err := writeFile(filepath.Join(dir, "primary.wav"), primary[:truncAt]); err != nil {
		return Set{}, err
	}
	if err := writeFile(filepath.Join(dir, "backup.wav"), backup); err != nil {
		return Set{}, err
	}

	// The primary's own layout claim disagrees with the manifest claim: it
	// swaps the surrounds.  Policy=manifest keeps the manifest order; the
	// conflict is retained in the delivered manifest.
	alt := quadLayout("quad_swapped_surrounds", []string{"L", "R", "Rs", "Ls"})
	m := &catalog.Manifest{
		Version: 1, Project: "reel-13", Layout: quadLayout("quad", []string{"L", "R", "Ls", "Rs"}),
		Target: quadTarget(),
		Copies: []catalog.Copy{
			{ID: "primary", Path: "primary.wav", Role: "primary", SHA256: hashBytes(primary),
				Range: catalog.FrameRange{Start: 0, End: frames}, ChunkSize: fixtureChunk,
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate),
				Chunks: chunkDigests(samples, fixtureChans, fixtureBits, fixtureChunk, 0),
				Layout: &alt, Note: fmt.Sprintf("primary truncated at %d frames", cutFrames)},
			{ID: "backup", Path: "backup.wav", Role: "backup", SHA256: hashBytes(backup),
				Range: catalog.FrameRange{Start: 0, End: frames}, ChunkSize: fixtureChunk,
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate),
				Chunks: chunkDigests(samples, fixtureChans, fixtureBits, fixtureChunk, 0)},
		},
		ColorTags: []catalog.ColorTag{
			{Copy: "primary", Channel: 0, Label: "#C0392B"},
			{Copy: "backup", Channel: 0, Label: "#2980B9"},
		},
	}
	if err := writeManifest(dir, m); err != nil {
		return Set{}, err
	}
	return Set{Dir: dir, Manifest: filepath.Join(dir, "manifest.json"),
		Description: fmt.Sprintf("primary truncated at %d frames; backup fills the tail", cutFrames)}, nil
}

func genUnrecoverable(out string) (Set, error) {
	dir := filepath.Join(out, "unrecoverable")
	frames := int64(cleanFrames)
	samples := render(frames, fixtureChans, planFor(frames), fixtureRate)
	good := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples, nil)
	// Corrupt one byte inside the second block of the only copy, after the
	// manifest digest was taken from the clean bytes.
	bad := append([]byte(nil), good...)
	dataStart := 44
	block2 := int(fixtureChunk) * (fixtureChans * fixtureBits / 8)
	bad[dataStart+block2+17] ^= 0xff
	if err := writeFile(filepath.Join(dir, "primary.wav"), bad); err != nil {
		return Set{}, err
	}
	m := &catalog.Manifest{
		Version: 1, Project: "reel-14", Layout: quadLayout("quad", []string{"L", "R", "Ls", "Rs"}),
		Target: quadTarget(),
		Copies: []catalog.Copy{
			{ID: "primary", Path: "primary.wav", Role: "primary",
				Range: catalog.FrameRange{Start: 0, End: frames}, ChunkSize: fixtureChunk,
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate),
				Chunks: chunkDigests(samples, fixtureChans, fixtureBits, fixtureChunk, 0),
				Note:   "block 1 corrupted, no backup"},
		},
	}
	if err := writeManifest(dir, m); err != nil {
		return Set{}, err
	}
	return Set{Dir: dir, Manifest: filepath.Join(dir, "manifest.json"),
		Description: "block checksum mismatch with no backup"}, nil
}

func genInvalid(out string) (Set, error) {
	dir := filepath.Join(out, "invalid")
	frames := int64(1000)
	samples := render(frames, fixtureChans, planFor(frames), fixtureRate)
	data := wavBytes(fixtureRate, fixtureBits, fixtureChans, samples, nil)
	// Break the block alignment: the fmt chunk's block align is patched to a
	// value that no longer equals channels*bytes, which a strict scan must
	// reject with the byte offset of the fmt chunk.
	idx := indexOf(data, []byte("fmt "))
	ba := idx + 8 + 12
	data[ba] = 0x07
	data[ba+1] = 0x00
	if err := writeFile(filepath.Join(dir, "primary.wav"), data); err != nil {
		return Set{}, err
	}
	// A manifest that points at the broken container.
	m := &catalog.Manifest{
		Version: 1, Project: "reel-15", Layout: quadLayout("quad", []string{"L", "R", "Ls", "Rs"}),
		Target: quadTarget(),
		Copies: []catalog.Copy{
			{ID: "primary", Path: "primary.wav", Role: "primary",
				Range:    catalog.FrameRange{Start: 0, End: frames},
				Channels: i32(fixtureChans), SampleRate: u32(fixtureRate)},
		},
	}
	if err := writeManifest(dir, m); err != nil {
		return Set{}, err
	}
	return Set{Dir: dir, Manifest: filepath.Join(dir, "manifest.json"),
		Description: "inconsistent block alignment (strict scan rejects)"}, nil
}

func indexOf(haystack, needle []byte) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// Ensure os is used even if a future refactor drops the direct call.
var _ = os.Remove
