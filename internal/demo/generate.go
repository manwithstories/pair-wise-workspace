// Package demo generates deterministic in-memory archive fixtures covering
// normal, truncated, corrupt, missing-index and over-budget fault sets.
package demo

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/color"
	"math/rand"
	"sort"

	"github.com/disintegration/imaging"

	"archivist/internal/demux"
	"archivist/internal/model"
	"archivist/internal/repair"
)

// FaultSet names one injectable archive condition.
type FaultSet string

const (
	FaultNormal       FaultSet = "normal"
	FaultTruncated    FaultSet = "truncated"
	FaultCorrupt      FaultSet = "corrupt"
	FaultMissingIndex FaultSet = "missing-index"
	FaultOverBudget   FaultSet = "over-budget"
)

// Params controls one generated package.
type Params struct {
	Seed        int64
	Frames      int // master frame count on the video track
	Rates       int // rendition count including master
	WindowSize  int // frames per XOR window
	AudioBlocks int
	Fault       FaultSet
}

// Package is one generated archive plus what the pipeline needs to verify it.
type Package struct {
	Name      string
	Fault     FaultSet
	Format    string // "zip" or "tar" (alternated deterministically)
	Archive   []byte
	Originals map[string][]byte // frame path -> pristine master bytes
	Manifest  *demux.Manifest
}

const (
	videoTrack = "v0"
	audioTrack = "a0"
	tickRate   = int64(90000)
	fpsDen     = int64(30)
	frameDur   = int64(3003) // 90000/29.97-style non-integer cadence numerator
	sampleRate = int64(48000)
	samplesPer = int64(1600)
)

// Generate builds one fixture package from the parameters and RNG seed.
func Generate(p Params) (*Package, error) {
	rng := rand.New(rand.NewSource(p.Seed + seedBias(p.Fault)))
	man := &demux.Manifest{Version: 1}
	originals := map[string][]byte{}
	files := map[string][]byte{}
	renditionNames := renditionList(p.Rates)
	width, height := 320, 180

	// ---- Frames + per-rendition payloads ----
	for seq := int64(0); seq < int64(p.Frames); seq++ {
		win := seq / int64(p.WindowSize)
		pts := tickRate + seq*frameDur
		master := drawFrame(width, height, seq, rng)
		originals[fmt.Sprintf("frame/%s/master/%d.png", videoTrack, seq)] = master
		payloads := map[string][]byte{"master": master}
		for _, rn := range renditionNames[1:] {
			payloads[rn] = deriveProxy(master, proxyWidth(rn))
		}
		for _, rn := range renditionNames {
			payload := payloads[rn]
			path := fmt.Sprintf("frame/%s/%s/%d.png", videoTrack, rn, seq)
			sum := sha256.Sum256(payload)
			files[path] = payload
			man.Frames = append(man.Frames, demux.FrameMeta{
				TrackID: videoTrack, Rendition: rn, Seq: seq, Window: win,
				PTS: rat(pts), Duration: rat(frameDur),
				Hash: hex.EncodeToString(sum[:]), Size: int64(len(payload)),
			})
		}
	}

	// ---- Audio blocks (byte-for-byte opaque payloads) ----
	for i := 0; i < p.AudioBlocks; i++ {
		seq := int64(i)
		win := seq
		payload := make([]byte, 256)
		rng.Read(payload)
		path := fmt.Sprintf("audio/%s/%d.bin", audioTrack, seq)
		sum := sha256.Sum256(payload)
		files[path] = payload
		man.Audio = append(man.Audio, demux.AudioMeta{
			TrackID: audioTrack, Seq: seq, Window: win,
			SampleStart: seq * samplesPer, SampleCount: samplesPer,
			PTS:         rat(tickRate + win*(samplesPer*tickRate/sampleRate)),
			Hash:        hex.EncodeToString(sum[:]), Size: int64(len(payload)),
		})
	}

	// ---- XOR parity per window, track and rendition ----
	if err := addParity(files, man, renditionNames, p); err != nil {
		return nil, err
	}

	applyFault(p, files, man, rng)

	manifestBytes, _ := json.MarshalIndent(man, "", "  ")
	if p.Fault != FaultMissingIndex {
		files["manifest.json"] = manifestBytes
	} else {
		writeSidecars(files, man)
	}
	archive, format, err := serialize(p.Seed, files)
	if err != nil {
		return nil, err
	}
	return &Package{
		Name:      string(p.Fault),
		Fault:     p.Fault,
		Format:    format,
		Archive:   archive,
		Originals: originals,
		Manifest:  man,
	}, nil
}

// addParity computes one XOR block per window and rendition, plus audio parity.
func addParity(files map[string][]byte, man *demux.Manifest, rends []string, p Params) error {
	for _, rn := range rends {
		windows := map[int64][][]byte{}
		var order []int64
		for _, fm := range man.Frames {
			if fm.Rendition != rn {
				continue
			}
			path := fmt.Sprintf("frame/%s/%s/%d.png", fm.TrackID, rn, fm.Seq)
			payload := files[path]
			if _, ok := windows[fm.Window]; !ok {
				order = append(order, fm.Window)
			}
			windows[fm.Window] = append(windows[fm.Window], payload)
		}
		for _, win := range order {
			parity := repair.XorParity(windows[win])
			path := fmt.Sprintf("parity/%s/%s/%d.xor", videoTrack, rn, win)
			files[path] = parity
			sum := sha256.Sum256(parity)
			man.Parity = append(man.Parity, demux.ParityMeta{
				TrackID: videoTrack, Rendition: rn, Window: win,
				Hash: hex.EncodeToString(sum[:]), Size: int64(len(parity)),
			})
		}
	}
	// Audio parity: one window per block in the demo layout.
	for _, am := range man.Audio {
		path := fmt.Sprintf("audio/%s/%d.bin", am.TrackID, am.Seq)
		parity := repair.XorParity([][]byte{files[path]})
		pp := fmt.Sprintf("parity/%s/audio/%d.xor", audioTrack, am.Window)
		files[pp] = parity
		sum := sha256.Sum256(parity)
		man.Parity = append(man.Parity, demux.ParityMeta{
			TrackID: audioTrack, Rendition: "audio", Window: am.Window,
			Hash: hex.EncodeToString(sum[:]), Size: int64(len(parity)),
		})
	}
	return nil
}

// applyFault mutates files according to the requested condition.
func applyFault(p Params, files map[string][]byte, man *demux.Manifest, rng *rand.Rand) {
	switch p.Fault {
	case FaultCorrupt:
		// One master frame gets byte corruption; parity makes it recoverable.
		target := fmt.Sprintf("frame/%s/master/1.png", videoTrack)
		if payload, ok := files[target]; ok {
			payload[0] ^= 0xFF
		}
	case FaultOverBudget:
		// Two blocks in one window lost -> beyond single-block XOR capacity.
		delete(files, fmt.Sprintf("frame/%s/master/0.png", videoTrack))
		delete(files, fmt.Sprintf("frame/%s/master/1.png", videoTrack))
	case FaultTruncated:
		// The last master frame is missing while its parity block remains,
		// so the repair stage demonstrates single-block XOR recovery.
		last := int64(p.Frames - 1)
		delete(files, fmt.Sprintf("frame/%s/master/%d.png", videoTrack, last))
	case FaultMissingIndex, FaultNormal:
		// no payload mutation
	}
}

// serialize alternates ZIP/TAR by seed.
func serialize(seed int64, files map[string][]byte) ([]byte, string, error) {
	names := sortedNames(files)
	format := "zip"
	var raw []byte
	if seed%2 == 0 {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, n := range names {
			w, err := zw.Create(n)
			if err != nil {
				return nil, "", err
			}
			if _, err := w.Write(files[n]); err != nil {
				return nil, "", err
			}
		}
		if err := zw.Close(); err != nil {
			return nil, "", err
		}
		raw = buf.Bytes()
	} else {
		format = "tar"
		raw = serializeTar(names, files)
	}
	return raw, format, nil
}

func sortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func writeSidecars(files map[string][]byte, man *demux.Manifest) {
	for _, fm := range man.Frames {
		sc := demux.FrameSidecar{
			TrackID: fm.TrackID, Rendition: fm.Rendition, Seq: fm.Seq,
			Window: fm.Window, PTS: fm.PTS, Duration: fm.Duration, Hash: fm.Hash,
		}
		raw, _ := json.Marshal(sc)
		files[fmt.Sprintf("sidecar/%s/%s/%d.json", fm.TrackID, fm.Rendition, fm.Seq)] = raw
	}
	for _, am := range man.Audio {
		sc := demux.AudioSidecar{
			TrackID: am.TrackID, Seq: am.Seq, Window: am.Window,
			SampleStart: am.SampleStart, SampleCount: am.SampleCount, PTS: am.PTS, Hash: am.Hash,
		}
		raw, _ := json.Marshal(sc)
		files[fmt.Sprintf("sidecar/audio/%s/%d.json", am.TrackID, am.Seq)] = raw
	}
}

func drawFrame(w, h int, seq int64, rng *rand.Rand) []byte {
	base := color.NRGBA{R: uint8(seq * 7), G: uint8(seq * 13), B: uint8(seq * 29), A: 255}
	img := imaging.New(w, h, base)
	// A deterministic moving bar gives every frame distinct, compressible bytes.
	x := int(seq*9) % w
	for y := 0; y < h; y++ {
		img.SetNRGBA(x%w, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	}
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.PNG, imaging.PNGCompressionLevel(6)); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func deriveProxy(master []byte, width int) []byte {
	img, err := imaging.Decode(bytes.NewReader(master))
	if err != nil {
		panic(err)
	}
	resized := imaging.Resize(img, width, 0, imaging.Lanczos)
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, resized, imaging.PNG, imaging.PNGCompressionLevel(6)); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func renditionList(rates int) []string {
	out := []string{"master"}
	for i := 1; i < rates; i++ {
		out = append(out, fmt.Sprintf("proxy%d", 360/(i)))
	}
	return out
}

func proxyWidth(name string) int {
	switch name {
	case "proxy360":
		return 360
	case "proxy180":
		return 180
	default:
		return 120
	}
}

func seedBias(f FaultSet) int64 {
	switch f {
	case FaultNormal:
		return 1
	case FaultTruncated:
		return 2
	case FaultCorrupt:
		return 3
	case FaultMissingIndex:
		return 4
	case FaultOverBudget:
		return 5
	}
	return 0
}

func rat(n int64) model.Rat {
	r, err := model.NewRat(n, 1)
	if err != nil {
		panic(err)
	}
	return r
}
