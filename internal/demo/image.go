package demo

import (
	"bytes"
	"fmt"
	"image/color"
	"math/rand"

	"github.com/disintegration/imaging"

	"archivist/internal/model"
)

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
