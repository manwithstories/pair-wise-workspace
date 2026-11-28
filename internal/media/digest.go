package media

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
)

// DigestBytes returns the lowercase hex sha256 of raw input bytes. It is the
// single source of truth binding derived artifacts to their exact input.
func DigestBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// CanonicalSourceDigest returns a content-based, container-independent
// source digest. MXF muxers embed freshly generated random UMID/UID values
// in their KLV index on every write even when the essence is identical;
// hashing those raw bytes would break reproducibility. This function hashes
// the demuxed coded essence instead, so byte-identical content always has a
// stable identity regardless of container wrapper or packaging time. MP4
// fixtures are already byte-stable, and hashing their essence yields the
// same content-bound semantics. A demux failure falls back to the raw digest
// so a corrupt source still gets a distinct, non-panicking identity.
func CanonicalSourceDigest(path string, raw []byte, declared TrackDeclSet) string {
	probe, err := ProbeBytes(path, raw, declared)
	if err != nil || len(probe.Packets) == 0 {
		return DigestBytes(raw)
	}
	h := sha256.New()
	// Order packets by (stream, dts, pos) so the hash is independent of any
	// interleaving variation while staying fully deterministic.
	pkts := append([]Packet(nil), probe.Packets...)
	sort.SliceStable(pkts, func(i, j int) bool {
		if pkts[i].StreamIndex != pkts[j].StreamIndex {
			return pkts[i].StreamIndex < pkts[j].StreamIndex
		}
		if pkts[i].Dts != pkts[j].Dts {
			return pkts[i].Dts < pkts[j].Dts
		}
		return pkts[i].Pos < pkts[j].Pos
	})
	var lenBuf [8]byte
	for _, pkt := range pkts {
		binary.BigEndian.PutUint32(lenBuf[:4], uint32(pkt.StreamIndex))
		h.Write(lenBuf[:4])
		binary.BigEndian.PutUint32(lenBuf[:4], uint32(len(pkt.Data)))
		h.Write(lenBuf[:4])
		h.Write(pkt.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}
