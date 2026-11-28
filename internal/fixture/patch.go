// Package fixture synthesises the demo assets from scratch with the
// local ffmpeg CLI and derives fault samples (drift jump, wrap
// ambiguity, VFR, metadata conflicts, truncated box) by deterministic
// binary patching. No external files are referenced.
package fixture

import (
	"encoding/binary"
	"fmt"
	"os"

	"archive/internal/probe"
)

// rotation90 is the tkhd display matrix for a 90-degree rotation.
var rotation90 = [9]int32{0, 65536, 0, -65536, 0, 0, 0, 0, 1 << 30}

// patchTkhdRotation rewrites the display matrix of the first video
// track's tkhd box, creating a container-level rotation that conflicts
// with any rotate tag.
func patchTkhdRotation(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	infos, err := probe.Tracks(data)
	if err != nil {
		return err
	}
	video := -1
	for i, ti := range infos {
		if ti.Handler == "vide" {
			video = i
			break
		}
	}
	if video < 0 {
		return fmt.Errorf("no video track in %s", path)
	}
	trak := -1
	var moff int64
	err = probe.Walk(data, func(b probe.Box, depth int) bool {
		if b.Type != "tkhd" {
			return true
		}
		trak++
		if trak != video {
			return true
		}
		off, _ := b.Payload()
		moff = off + 40
		if data[off] == 1 {
			moff = off + 52
		}
		return true
	})
	if err != nil || moff == 0 {
		return fmt.Errorf("tkhd not found: %v", err)
	}
	for i, v := range rotation90 {
		binary.BigEndian.PutUint32(data[moff+int64(4*i):], uint32(v))
	}
	return os.WriteFile(path, data, 0o644)
}

// insertClap appends a clean-aperture box to the first video sample
// entry, growing every ancestor box. Requires moov to be the last
// top-level box so chunk offsets stay valid.
func insertClap(path string, w, h uint32) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Track the ancestor stack to find the video sample entry.
	var stack []probe.Box
	var target *probe.Box
	var ancestors []probe.Box
	err = probe.Walk(data, func(b probe.Box, depth int) bool {
		for len(stack) > depth {
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, b)
		if (b.Type == "avc1" || b.Type == "mp4v") && target == nil {
			bb := b
			target = &bb
			ancestors = append(ancestors, stack...)
		}
		return true
	})
	if err != nil {
		return err
	}
	if target == nil {
		return fmt.Errorf("no video sample entry in %s", path)
	}
	// moov must be the last top-level box.
	var lastTop probe.Box
	_ = probe.Walk(data, func(b probe.Box, depth int) bool {
		if depth == 0 {
			lastTop = b
		}
		return false
	})
	if lastTop.Type != "moov" {
		return fmt.Errorf("moov is not the last box in %s", path)
	}
	clap := make([]byte, 40)
	binary.BigEndian.PutUint32(clap[0:], 40)
	copy(clap[4:], "clap")
	for i, v := range [8]uint32{w, 1, h, 1, 0, 1, 0, 1} {
		binary.BigEndian.PutUint32(clap[8+4*i:], v)
	}
	insertAt := target.Offset + target.Size
	out := make([]byte, 0, len(data)+40)
	out = append(out, data[:insertAt]...)
	out = append(out, clap...)
	out = append(out, data[insertAt:]...)
	for _, anc := range ancestors {
		size := binary.BigEndian.Uint32(out[anc.Offset:])
		binary.BigEndian.PutUint32(out[anc.Offset:], size+40)
	}
	return os.WriteFile(path, out, 0o644)
}

// patchTfdt rewrites every tfdt base decode time; fn maps (fragment
// index, old value) to the new value.
func patchTfdt(path string, fn func(moof int, old uint64) uint64) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	moof := -1
	err = probe.Walk(data, func(b probe.Box, depth int) bool {
		if depth == 0 && b.Type == "moof" {
			moof++
		}
		if b.Type != "tfdt" {
			return true
		}
		off, _ := b.Payload()
		if data[off] == 1 {
			old := binary.BigEndian.Uint64(data[off+4:])
			binary.BigEndian.PutUint64(data[off+4:], fn(moof, old))
		} else {
			old := uint64(binary.BigEndian.Uint32(data[off+4:]))
			binary.BigEndian.PutUint32(data[off+4:], uint32(fn(moof, old)))
		}
		return true
	})
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// truncateFile keeps only the leading ratio of the file, producing a
// box whose declared size exceeds the file bounds.
func truncateFile(path string, ratio float64) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	keep := int64(float64(len(data)) * ratio)
	if keep < 64 {
		keep = 64
	}
	return os.WriteFile(path, data[:keep], 0o644)
}
