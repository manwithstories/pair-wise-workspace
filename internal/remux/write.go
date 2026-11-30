// Package remux writes elementary samples back into a transport stream without
// re-encoding them. Sample payloads are emitted byte for byte; only framing
// (PES headers and TS packet headers) is regenerated, so payload SHA-256 over
// the ordered sample bytes is stable across runs.
package remux

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"sort"

	"github.com/asticode/go-astits"

	"mediad/internal/demux"
)

// Lane is one elementary stream to be written.
type Lane struct {
	PID        uint16
	StreamType astits.StreamType
	Kind       demux.Kind
	Samples    []demux.Sample
}

// Options controls remux behaviour.
type Options struct {
	// PCRPID selects the PID carrying program clock references.
	PCRPID uint16
}

// Result summarises a remux run.
type Result struct {
	Bytes          int64
	Packets        int
	SamplesWritten int
	SHA256         string
}

// PayloadDigest computes a stable digest over the ordered lane samples. It is
// the strongest guarantee that the elementary bytes were not rewritten.
func PayloadDigest(lanes []Lane) string {
	h := sha256.New()
	pids := make([]uint16, 0, len(lanes))
	byPID := make(map[uint16]Lane, len(lanes))
	for _, l := range lanes {
		pids = append(pids, l.PID)
		byPID[l.PID] = l
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	for _, pid := range pids {
		l := byPID[pid]
		fmt.Fprintf(h, "pid=%04x n=%d\n", l.PID, len(l.Samples))
		for _, s := range l.Samples {
			fmt.Fprintf(h, "%d:%d:%d:", s.PTS, s.DTS, len(s.Data))
			h.Write(s.Data)
			h.Write([]byte{'\n'})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// OrderedSamples merges all lanes back into stream order using the original
// packet position, which preserves the demuxer's packet ordering exactly.
func OrderedSamples(lanes []Lane) []demux.Sample {
	var out []demux.Sample
	for _, l := range lanes {
		out = append(out, l.Samples...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	return out
}

// Write emits the lanes as an MPEG-TS stream. Samples are written in original
// arrival order; PCRs are attached to the first sample of the PCR lane and
// whenever the observed PCR drifts from the sample PTS by more than a second.
func Write(ctx context.Context, w io.Writer, lanes []Lane, opt Options) (*Result, error) {
	if len(lanes) == 0 {
		return nil, fmt.Errorf("remux: no lanes to write")
	}
	cw := &countingWriter{w: w, h: sha256.New()}
	m := astits.NewMuxer(ctx, cw)
	pcrPID := opt.PCRPID
	if pcrPID == 0 {
		pcrPID = lanes[0].PID
	}
	seen := map[uint16]bool{}
	for _, l := range lanes {
		if seen[l.PID] {
			return nil, fmt.Errorf("remux: duplicate PID 0x%04x", l.PID)
		}
		seen[l.PID] = true
		st := l.StreamType
		if st == 0 {
			st = defaultStreamType(l.Kind)
		}
		if err := m.AddElementaryStream(astits.PMTElementaryStream{ElementaryPID: l.PID, StreamType: st}); err != nil {
			return nil, fmt.Errorf("remux: adding PID 0x%04x: %w", l.PID, err)
		}
	}
	m.SetPCRPID(pcrPID)
	// Emit PAT/PMT before any PES.
	if _, err := m.WriteTables(); err != nil {
		return nil, fmt.Errorf("remux: writing tables: %w", err)
	}

	res := &Result{}
	lastPCR := int64(0)
	havePCR := false
	for _, s := range OrderedSamples(lanes) {
		af := &astits.PacketAdaptationField{}
		useAF := false
		if s.PID == pcrPID && s.PTS >= 0 {
			if !havePCR || s.PTS-lastPCR >= astitsTicksPerSecond {
				af.HasPCR = true
				af.PCR = &astits.ClockReference{Base: s.PTS % (1 << 33)}
				lastPCR = s.PTS
				havePCR = true
				useAF = true
			}
		}
		oh := &astits.PESOptionalHeader{}
		if s.PTS >= 0 {
			oh.PTS = &astits.ClockReference{Base: s.PTS % (1 << 33)}
			if s.DTS >= 0 && s.DTS != s.PTS {
				oh.PTSDTSIndicator = astits.PTSDTSIndicatorBothPresent
				oh.DTS = &astits.ClockReference{Base: s.DTS % (1 << 33)}
			} else {
				oh.PTSDTSIndicator = astits.PTSDTSIndicatorOnlyPTS
			}
		}
		data := &astits.MuxerData{
			PID: s.PID,
			PES: &astits.PESData{
				Header: &astits.PESHeader{
					StreamID:       streamIDFor(s.Kind, s.PID, s.PTS),
					OptionalHeader: oh,
				},
				Data: s.Data,
			},
		}
		if useAF {
			data.AdaptationField = af
		}
		if _, err := m.WriteData(data); err != nil {
			return nil, fmt.Errorf("remux: writing PID 0x%04x sample %d: %w", s.PID, s.Position, err)
		}
		res.SamplesWritten++
	}
	// The muxer retransmits tables periodically; force one final PAT/PMT so
	// the tail of the stream is self-describing.
	if _, err := m.WriteTables(); err != nil {
		return nil, fmt.Errorf("remux: writing closing tables: %w", err)
	}
	res.Bytes = cw.n
	res.Packets = int(cw.n / astits.MpegTsPacketSize)
	res.SHA256 = hex.EncodeToString(cw.h.Sum(nil))
	return res, nil
}

const astitsTicksPerSecond int64 = 90000

// countingWriter hashes and counts everything written downstream.
type countingWriter struct {
	w io.Writer
	n int64
	h hash.Hash
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.n += int64(n)
		c.h.Write(p[:n])
	}
	return n, err
}

func defaultStreamType(k demux.Kind) astits.StreamType {
	switch k {
	case demux.KindVideo:
		return astits.StreamTypeH264Video
	case demux.KindAudio:
		return astits.StreamTypeAACAudio
	case demux.KindSubtitle:
		return astits.StreamTypePrivateData
	}
	return astits.StreamTypePrivateData
}

func streamIDFor(k demux.Kind, pid uint16, pts int64) uint8 {
	switch k {
	case demux.KindVideo:
		return 0xe0
	case demux.KindAudio:
		return 0xc0
	case demux.KindSubtitle:
		return 0xfc
	}
	if pid&0x100 != 0 {
		return 0xe0
	}
	return 0xbd
}
