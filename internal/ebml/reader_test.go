package ebml

import (
	"bytes"
	"testing"
)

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

// vintSize encodes a known size in the shortest form.
func vintSize(size uint64) []byte {
	for n := uint(1); n <= 8; n++ {
		if size < (uint64(1)<<(7*n))-1 {
			out := make([]byte, n)
			for i := int(n) - 1; i >= 0; i-- {
				out[i] = byte(size)
				size >>= 8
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

// unknownElem emits an element header with unknown (all-ones) size.
func unknownElem(id uint64, payload []byte) []byte {
	out := append(vintID(id), 0xFF)
	return append(out, payload...)
}

func simpleBlock(track uint64, tc int16) []byte {
	p := append(vintSize(track), byte(uint16(tc)>>8), byte(uint16(tc)), 0x80)
	return elem(IDSimpleBlock, append(p, 0xAA, 0xBB))
}

func TestParseNestedWithUnknownSize(t *testing.T) {
	cluster := elem(IDTimestamp, []byte{0x01, 0x00}) // cluster ts = 256
	cluster = append(cluster, simpleBlock(1, 30)...)
	cluster = append(cluster, simpleBlock(2, -10)...)
	doc := elem(IDEBMLHeader, []byte{0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'})
	doc = append(doc, unknownElem(IDSegment, unknownElem(IDCluster, cluster))...)

	els, perr := NewReader().Parse(doc)
	if perr != nil {
		t.Fatalf("parse: %v", perr)
	}
	blocks := ExtractBlocks(doc, els)
	if len(blocks) != 2 {
		t.Fatalf("blocks=%d, want 2", len(blocks))
	}
	if blocks[0].Track != 1 || blocks[0].Timecode != 256+30 {
		t.Fatalf("block0: %+v", blocks[0])
	}
	if blocks[1].Track != 2 || blocks[1].Timecode != 256-10 {
		t.Fatalf("block1: %+v", blocks[1])
	}
}

func TestUnknownSizeRespectsParentBoundary(t *testing.T) {
	inner := unknownElem(IDCluster, simpleBlock(1, 0))
	// Segment declares a size that ends exactly after the cluster.
	seg := append(vintID(IDSegment), vintSize(uint64(len(inner)))...)
	seg = append(seg, inner...)
	els, perr := NewReader().Parse(seg)
	if perr != nil {
		t.Fatalf("parse: %v", perr)
	}
	var cluster *Element
	for i := range els {
		if els[i].ID == IDCluster {
			cluster = &els[i]
		}
	}
	if cluster == nil {
		t.Fatal("cluster not found")
	}
	if cluster.DataOff+cluster.DataLen != int64(len(seg)) {
		t.Fatalf("unknown-size cluster overran parent: end=%d file=%d",
			cluster.DataOff+cluster.DataLen, len(seg))
	}
}

func TestTruncationReportsFirstMissingOffset(t *testing.T) {
	full := elem(IDCluster, bytes.Repeat([]byte{0x41}, 100))
	cut := 40 // keep header + partial payload
	trunc := full[:cut]
	_, perr := NewReader().Parse(trunc)
	if perr == nil {
		t.Fatal("expected parse error")
	}
	if perr.Offset != int64(cut) {
		t.Fatalf("first missing offset=%d, want %d (%v)", perr.Offset, cut, perr)
	}
}

func TestTruncatedVINT(t *testing.T) {
	// Element ID 0x1A45DFA3 needs 4 bytes; give 2.
	_, perr := NewReader().Parse([]byte{0x1A, 0x45})
	if perr == nil || perr.Offset != 2 {
		t.Fatalf("perr=%v, want offset 2", perr)
	}
}

func TestDepthLimit(t *testing.T) {
	r := &Reader{MaxDepth: 2, MaxElem: MaxElementSize}
	// Segment(0) > Cluster(1) > BlockGroup(2) > BlockGroup(3) exceeds 2.
	deep := elem(IDSegment, elem(IDCluster, elem(IDBlockGroup, elem(IDBlockGroup, []byte{1}))))
	_, perr := r.Parse(deep)
	if perr == nil {
		t.Fatal("expected depth limit error")
	}
}

func TestElementSizeLimit(t *testing.T) {
	r := &Reader{MaxDepth: MaxDepth, MaxElem: 8}
	_, perr := r.Parse(elem(IDCluster, bytes.Repeat([]byte{0x41}, 100)))
	if perr == nil {
		t.Fatal("expected size limit error")
	}
}

func TestExtractBlocksNegativeTimecode(t *testing.T) {
	doc := append(elem(IDCluster, append(elem(IDTimestamp, []byte{0x0A}), simpleBlock(3, -5)...)))
	els, perr := NewReader().Parse(doc)
	if perr != nil {
		t.Fatalf("parse: %v", perr)
	}
	blocks := ExtractBlocks(doc, els)
	if len(blocks) != 1 || blocks[0].Timecode != 5 {
		t.Fatalf("blocks=%+v", blocks)
	}
}
