package pipeline

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sort"

	"archive/internal/clock"
	"archive/internal/index"
	"archive/internal/metadata"
	"archive/internal/model"
	"archive/internal/probe"
)

// assetProcessor implements probe.Handler: canonicalises track records,
// repairs clocks per stream window, hashes segments and feeds keyframes
// to the index builder.
type assetProcessor struct {
	cfg       Config
	assetID   string
	report    *Report
	builder   *index.Builder // nil: dry run (no index writes)
	repairers map[int]*clock.Repairer
	segIndex  map[int]int
	stopped   error
}

func (p *assetProcessor) Tracks(tracks []model.TrackRecord) {
	p.repairers = map[int]*clock.Repairer{}
	p.segIndex = map[int]int{}
	for i := range tracks {
		tr := tracks[i]
		if tr.MediaType == model.MediaVideo {
			p.report.Errors = append(p.report.Errors, metadata.Canonicalize(&tr)...)
		}
		p.report.Tracks = append(p.report.Tracks, tr)
		p.repairers[tr.StreamIndex] = clock.NewRepairer(p.assetID, tr.StreamIndex, p.cfg.SegmentWindow,
			tr.MediaType == model.MediaVideo)
	}
}

func (p *assetProcessor) Packet(pkt model.PacketRecord) {
	if p.stopped != nil {
		return
	}
	r := p.repairers[pkt.StreamIndex]
	if r == nil {
		return
	}
	if w := r.Add(pkt); w != nil {
		p.handleWindow(pkt.StreamIndex, w)
	}
}

func (p *assetProcessor) flush() {
	streams := make([]int, 0, len(p.repairers))
	for s := range p.repairers {
		streams = append(streams, s)
	}
	sort.Ints(streams)
	for _, stream := range streams {
		if w := p.repairers[stream].Flush(); w != nil {
			p.handleWindow(stream, w)
		}
	}
}

func (p *assetProcessor) handleWindow(stream int, w *clock.Window) {
	if p.stopped != nil {
		return
	}
	p.report.Errors = append(p.report.Errors, w.Events...)
	idx := p.segIndex[stream]
	p.segIndex[stream] = idx + 1
	seg := Segment{
		AssetID:     p.assetID,
		StreamIndex: stream,
		Index:       idx,
		Quarantined: w.Quarantined,
		Packets:     len(w.Packets),
		SHA256:      hashWindow(w),
	}
	p.report.Segments = append(p.report.Segments, seg)
	if w.Quarantined {
		p.report.Quarantined++
		return // quarantined packets are never indexed
	}
	if p.builder == nil {
		return
	}
	for _, pkt := range w.Packets {
		if !pkt.Keyframe {
			continue
		}
		if err := p.builder.Add(p.assetID, index.Entry{
			StreamIndex: pkt.StreamIndex,
			Keyframe:    true,
			PTS:         pkt.PTS,
			DTS:         pkt.DTS,
			Offset:      pkt.Offset,
			Size:        int64(pkt.Size),
			PacketIndex: pkt.PacketIndex,
		}); err != nil {
			p.stopped = err
			return
		}
	}
}

// hashWindow hashes the canonical binary form of a repair window.
func hashWindow(w *clock.Window) string {
	h := sha256.New()
	var flags byte
	if w.Quarantined {
		flags = 1
	}
	h.Write([]byte{flags})
	var buf [8]byte
	for _, pkt := range w.Packets {
		h.Write([]byte(pkt.AssetID))
		binary.BigEndian.PutUint64(buf[:], uint64(pkt.StreamIndex))
		h.Write(buf[:2])
		for _, v := range []int64{pkt.PacketIndex, pkt.PTS, pkt.DTS, pkt.Duration, pkt.Offset, int64(pkt.Size)} {
			binary.BigEndian.PutUint64(buf[:], uint64(v))
			h.Write(buf[:])
		}
		if pkt.Keyframe {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// process runs the full deterministic chain over assets. When builder
// is nil the index is not written (dry run for verification).
func process(cfg Config, assets []string, rep *Report, builder *index.Builder) error {
	for _, asset := range assets {
		p := &assetProcessor{
			cfg: cfg, assetID: asset, report: rep, builder: builder,
		}
		res, err := probe.Probe(asset, filepath.Join(cfg.AssetsDir, asset), p)
		if res != nil {
			rep.Errors = append(rep.Errors, res.Errors...)
		}
		if err != nil {
			return err
		}
		p.flush()
		if p.stopped != nil {
			return p.stopped
		}
		if builder != nil {
			if err := builder.Finish(); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run executes the pipeline over the assets in cfg.AssetsDir, resuming
// from any existing checkpoint. The returned exit code follows the
// Exit* constants.
func Run(cfg Config) (*Report, int, error) {
	cfg = cfg.withDefaults()
	if err := cfg.contained(); err != nil {
		return nil, ExitInputRejected, err
	}
	assets, err := ListAssets(cfg.AssetsDir)
	if err != nil || len(assets) == 0 {
		return nil, ExitInputRejected, errors.New("no assets to process")
	}
	inputSHA, err := InputDigest(cfg.AssetsDir, assets)
	if err != nil {
		return nil, ExitInputRejected, err
	}
	configSHA := ConfigDigest(cfg)
	cs, ckpt, code, err := openStore(cfg, inputSHA, configSHA)
	if err != nil {
		return nil, code, err
	}
	builder := index.NewBuilder(cs, ckpt, cfg.ChunkSize)
	builder.OnCommit = func(no int) bool {
		return cfg.StopAfterChunk <= 0 || no+1 < cfg.StopAfterChunk
	}
	rep := &Report{
		InputSHA256:  inputSHA,
		ConfigSHA256: configSHA,
		Assets:       assets,
	}
	err = process(cfg, assets, rep, builder)
	if errors.Is(err, index.ErrCommitAborted) {
		return nil, ExitStopped, nil // clean interrupt: resumable
	}
	if err != nil {
		return nil, ExitOK, err
	}
	rep.ChunkDigests = ckpt.Chunks
	if err := SaveReport(cfg.ReportPath, rep); err != nil {
		return nil, ExitOK, err
	}
	return rep, ExitOK, nil
}
