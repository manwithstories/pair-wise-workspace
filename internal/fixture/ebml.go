package fixture

// EBML writer helpers and the deterministic WebM sample builder.

// vintID encodes an element ID keeping the marker bit.
func vintID(id uint64) []byte {
	switch {
	case id < 0x100:
		return []byte{byte(id)}
	case id < 0x10000:
		return []byte{byte(id >> 8), byte(id)}
	case id < 0x1000000:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	}
}

// vintSize encodes a size (or track number) in shortest form.
func vintSize(v uint64) []byte {
	for n := uint(1); n <= 8; n++ {
		if v < (uint64(1)<<(7*n))-1 {
			out := make([]byte, n)
			for i := int(n) - 1; i >= 0; i-- {
				out[i] = byte(v)
				v >>= 8
			}
			out[0] |= 1 << (8 - n)
			return out
		}
	}
	return nil
}

func elem(id uint64, payload []byte) []byte {
	out := vintID(id)
	out = append(out, vintSize(uint64(len(payload)))...)
	return append(out, payload...)
}

func uintBytes(v uint64) []byte {
	var tmp [8]byte
	n := 8
	for v > 0 {
		n--
		tmp[n] = byte(v)
		v >>= 8
	}
	if n == 8 {
		n--
	}
	return tmp[n:]
}

func simpleBlock(track uint64, tcMs int64, payload []byte) []byte {
	p := append(vintSize(track), byte(uint16(tcMs)>>8), byte(uint16(tcMs)), 0x80)
	return elem(0xA3, append(p, payload...))
}

const (
	idEBMLHeader = 0x1A45DFA3
	idSegment    = 0x18538067
	idTracks     = 0x1654AE6B
	idCluster    = 0x1F43B675
	idTimestamp  = 0xE7
	idDocType    = 0x4282
)

// buildEBML builds the deterministic WebM archive: one cluster per
// second, 30 video + 50 audio SimpleBlocks per cluster, interleaved by
// timecode. When truncate is set the file is cut mid-element at 60% and
// the per-track block limits before the cut are returned (0,0 otherwise).
func buildEBML(seconds int, truncate bool) (doc []byte, vLimit, aLimit int) {
	header := elem(idEBMLHeader, elem(idDocType, []byte("webm")))
	tracks := elem(idTracks, nil)
	// Segment with unknown length: 0xFF size.
	doc = append(header, append(vintID(idSegment), 0xFF)...)
	doc = append(doc, tracks...)

	var vEnds, aEnds []int // block end offsets per track
	for s := 0; s < seconds; s++ {
		cluster := elem(idTimestamp, uintBytes(uint64(s*1000)))
		type blk struct {
			tc  int64
			raw []byte
			vid bool
		}
		var blks []blk
		for i := 0; i < VideoFPS; i++ {
			blks = append(blks, blk{int64(i * 1000 / VideoFPS), simpleBlock(1, int64(i*1000/VideoFPS), payload("video", s*VideoFPS+i, VideoPayload)), true})
		}
		for j := 0; j < AudioFPS; j++ {
			blks = append(blks, blk{int64(j * 1000 / AudioFPS), simpleBlock(2, int64(j*1000/AudioFPS), payload("audio", s*AudioFPS+j, AudioPayload)), false})
		}
		// interleave by timecode (stable: video first on ties)
		for i := 1; i < len(blks); i++ {
			for k := i; k > 0 && blks[k].tc < blks[k-1].tc; k-- {
				blks[k], blks[k-1] = blks[k-1], blks[k]
			}
		}
		for _, b := range blks {
			cluster = append(cluster, b.raw...)
			end := len(doc) + len(cluster)
			if b.vid {
				vEnds = append(vEnds, end)
			} else {
				aEnds = append(aEnds, end)
			}
		}
		doc = append(doc, elem(idCluster, cluster)...)
	}
	if !truncate {
		return doc, 0, 0
	}
	cut := len(doc)*3/5 + 7 // mid-element: SimpleBlocks are ~520 bytes
	vLimit = countBelow(vEnds, cut)
	aLimit = countBelow(aEnds, cut)
	return doc[:cut], vLimit, aLimit
}

func countBelow(ends []int, cut int) int {
	n := 0
	for n < len(ends) && ends[n] <= cut {
		n++
	}
	return n
}
