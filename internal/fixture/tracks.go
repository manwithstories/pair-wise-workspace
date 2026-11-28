package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"

	"metaflow/internal/manifest"
)

// splitTimes distributes n strictly increasing millisecond timestamps from 0
// up to spanMs, jittered deterministically by the seed.
func splitTimes(rng *rand.Rand, n int, spanMs int64) []int64 {
	out := make([]int64, n)
	step := spanMs / int64(n)
	for i := range out {
		base := int64(i) * step
		j := int64(0)
		if step > 2 {
			j = rng.Int63n(step / 2)
		}
		out[i] = base + j
		if out[i] >= spanMs {
			out[i] = spanMs - 1
		}
	}
	return out
}

func writeCues(path string, opt Options, t manifest.Track) error {
	rng := rand.New(rand.NewSource(opt.Seed + 11))
	times := splitTimes(rng, cueCount, 3_600_000)
	var b bytes.Buffer
	b.WriteString("WEBVTT\n\n")
	for i, ms := range times {
		fmt.Fprintf(&b, "cue-%d\n", i+1)
		fmt.Fprintf(&b, "%s --> %s\n", vttStamp(ms), vttStamp(ms+400))
		fmt.Fprintf(&b, "Interview line %d\n\n", i+1)
	}
	data := b.Bytes()
	if opt.Damage == "vtt-truncate" && opt.DamageAt < int64(len(data)) {
		data = data[:opt.DamageAt]
	}
	return os.WriteFile(path, data, 0o644)
}

func vttStamp(ms int64) string {
	h := ms / 3_600_000
	ms -= h * 3_600_000
	m := ms / 60_000
	ms -= m * 60_000
	s := ms / 1000
	ms -= s * 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

func writeChapters(path string, opt Options, t manifest.Track) error {
	rng := rand.New(rand.NewSource(opt.Seed + 22))
	times := splitTimes(rng, chapterCount, 2_400_000)
	var b bytes.Buffer
	for i, ms := range times {
		fmt.Fprintf(&b, "{\"start_tick\":%d,\"end_tick\":%d,\"title\":\"segment %d\"}\n",
			ms, ms+rng.Int63n(2000)+500, i+1)
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func syncsafe(n int) []byte {
	return []byte{byte(n>>21) & 0x7f, byte(n>>14) & 0x7f, byte(n>>7) & 0x7f, byte(n) & 0x7f}
}

func writeID3(path string, opt Options, t manifest.Track) error {
	rng := rand.New(rand.NewSource(opt.Seed + 33))
	times := splitTimes(rng, id3Count, 2_400_000)
	var body bytes.Buffer
	for i, ms := range times {
		id := "TIT2"
		if i%2 == 1 {
			id = "TXXX"
		}
		var payload [4]byte
		binary.BigEndian.PutUint32(payload[:], uint32(ms))
		body.WriteString(id)
		body.Write(syncsafe(4))
		body.Write([]byte{0, 0})
		body.Write(payload[:])
	}
	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{4, 0, 0})
	out.Write(syncsafe(body.Len()))
	out.Write(body.Bytes())
	return os.WriteFile(path, out.Bytes(), 0o644)
}

func emsgBoxV1(timescale uint32, ms int64, id uint32) []byte {
	var payload bytes.Buffer
	payload.Write([]byte{1, 0, 0, 0})
	var n [8]byte
	binary.BigEndian.PutUint32(n[:4], timescale)
	payload.Write(n[:4])
	binary.BigEndian.PutUint64(n[:], uint64(ms))
	payload.Write(n[:])
	binary.BigEndian.PutUint32(n[:4], 400)
	payload.Write(n[:4])
	binary.BigEndian.PutUint32(n[:4], id)
	payload.Write(n[:4])
	payload.WriteString("urn:metaflow:event\x00v1\x00")
	out := make([]byte, 8, 8+payload.Len())
	binary.BigEndian.PutUint32(out, uint32(8+payload.Len()))
	copy(out[4:8], "emsg")
	return append(out, payload.Bytes()...)
}

func freeBox(n int) []byte {
	out := make([]byte, 8+n)
	binary.BigEndian.PutUint32(out, uint32(8+n))
	copy(out[4:8], "free")
	return out
}

func writeEmsg(path string, opt Options, t manifest.Track) error {
	rng := rand.New(rand.NewSource(opt.Seed + 44))
	times := splitTimes(rng, emsgCount, 1_800_000)
	var b bytes.Buffer
	b.Write(freeBox(16))
	var offsets []int
	for i, ms := range times {
		offsets = append(offsets, b.Len())
		b.Write(emsgBoxV1(1000, ms, uint32(i+1)))
	}
	data := b.Bytes()
	if opt.Damage == "emsg-overflow" {
		// Corrupt the box closest to the requested offset by inflating its
		// declared size past the end of the file.
		target := nearest(offsets, opt.DamageAt)
		if target >= 0 {
			binary.BigEndian.PutUint32(data[target:target+4], uint32(len(data)-target+64))
		}
	}
	return os.WriteFile(path, data, 0o644)
}

// seiNAL encodes one user_data_unregistered SEI with a 4-byte start code.
func seiNAL(ms int64) []byte {
	var payload bytes.Buffer
	for i := 0; i < 16; i++ {
		payload.WriteByte(byte(i))
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(ms))
	payload.Write(n[:])
	body := []byte{0x06, seiPayloadUserData, byte(payload.Len())}
	body = append(body, payload.Bytes()...)
	body = append(body, 0x80)
	return append([]byte{0, 0, 0, 1}, body...)
}

const seiPayloadUserData = 5

func writeSEI(path string, opt Options, t manifest.Track) error {
	rng := rand.New(rand.NewSource(opt.Seed + 55))
	times := splitTimes(rng, seiCount, 1_800_000)
	var b bytes.Buffer
	var sizeOffsets []int
	writeSEIWithGap := func(ms int64, gap int) {
		if gap > 0 {
			// A filler NAL of the requested size keeps the next size byte at
			// the required absolute offset.
			filler := make([]byte, gap)
			if gap >= 5 {
				filler[0], filler[1], filler[2], filler[3] = 0, 0, 0, 1
				filler[4] = 0x09
			}
			b.Write(filler)
		}
		at := b.Len()
		nal := seiNAL(ms)
		b.Write(nal)
		sizeOffsets = append(sizeOffsets, at+6)
	}
	for i, ms := range times {
		gap := 0
		if opt.Damage == "sei-length" && i == 0 {
			// Place the first SEI NAL's size byte exactly at DamageAt.
			if g := int(opt.DamageAt) - b.Len() - 6; g > 0 {
				gap = g
			}
		}
		_ = i
		writeSEIWithGap(ms, gap)
	}
	data := b.Bytes()
	if opt.Damage == "sei-length" {
		target := -1
		for _, off := range sizeOffsets {
			if int64(off) <= opt.DamageAt {
				target = off
			}
		}
		if int64(target) == opt.DamageAt && target >= 0 {
			data[target] = 200 // declared length overruns the NAL
		}
	}
	return os.WriteFile(path, data, 0o644)
}

// nearest returns the largest offset <= at, or -1.
func nearest(offsets []int, at int64) int {
	best := -1
	for _, o := range offsets {
		if int64(o) <= at {
			best = o
		}
	}
	return best
}
