package selftest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"

	"github.com/clearliu/archivectl/clock"
	"github.com/clearliu/archivectl/manifest"
	"github.com/clearliu/archivectl/pipeline"
	"github.com/clearliu/archivectl/transport"
)

// PathResult is the outcome of driving one link path (success/damaged/
// recovered). Failed is non-nil when damage exceeded recovery budget.
type PathResult struct {
	Name       string
	Segments   map[string][]*pipeline.LayerSegment
	Report     *pipeline.AlignmentReport
	MasterPL   *manifest.RenderedPlaylist
	MediaPL    []*manifest.RenderedPlaylist
	ManifestID [32]byte
	Recovered  int
	FirstFail  int64
	Failed     error
	// SegmentHashes lists every segment hash in stable order for printing.
	SegmentHashes []string
	// RoundtripOK counts segments whose recovered bytes match the source.
	RoundtripOK    int
	RoundtripTotal int
}

type engine struct {
	seed      int64
	cfg       pipeline.SegmentConfig
	rendition []pipeline.Rendition
	pktSize   int
	groupSize int
}

func newEngine(seed int64) *engine {
	return &engine{
		seed:      seed,
		cfg:       pipeline.DefaultSegmentConfig(),
		rendition: pipeline.DefaultRenditions(),
		pktSize:   transport.DefaultPacketSize,
		groupSize: 4,
	}
}

// layerSeed derives an independent but deterministic RNG seed per layer so
// renditions see independent damage while the whole run stays reproducible.
func layerSeed(base int64, layerIndex int) int64 {
	return base*1_000_003 + int64(layerIndex*7919) + 17
}

// damagedBurstSegment is the first segment index on which the over-limit
// burst is applied; earlier segments run clean and are retained.
const damagedBurstSegment = 2

// runPath fans out the master into real HLS segment files, then pushes each
// segment independently through packetize -> seeded damage -> recovery.
// Recovered bytes are compared to the original segment so roundtrip_rate
// measures true byte-level restoration.
func (e *engine) runPath(ctx context.Context, tc *pipeline.Transcoder, master, dir, name string, plan transport.DamagePlan) (*PathResult, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, ioFault(err)
	}
	res := &PathResult{Name: name, Segments: map[string][]*pipeline.LayerSegment{}, FirstFail: -1}

	for li, rd := range e.rendition {
		produced, err := tc.FanOutSegments(ctx, master, dir, rd.Name, rd, e.cfg)
		if err != nil {
			return nil, err
		}
		var layerSegs []*pipeline.LayerSegment
		for _, seg := range produced {
			raw, err := os.ReadFile(seg.Path)
			if err != nil {
				return nil, ioFault(err)
			}
			// For the over-limit demonstration, suppress damage on early
			// segments so complete assets are committed before the burst;
			// the failure then lands mid-stream with a retained prefix.
			segPlan := plan
			if name == "damaged" && seg.Index < damagedBurstSegment {
				segPlan = transport.DamagePlan{MaxLossPerGroup: transport.MaxRecoverableLoss}
			}
			recovered, nRec, failSeq, ferr := e.transportSegment(
				layerSeed(e.seed, li)+int64(seg.Index), raw, segPlan)
			res.RoundtripTotal++
			if ferr != nil && res.Failed == nil {
				// First unrecoverable boundary: retain prior segments and
				// anchor the failure for the resume/damage report.
				res.Failed = ferr
				res.FirstFail = failSeq
			}
			res.Recovered += nRec
			// Only commit segments that fully round-trip; an over-limit
			// segment is withheld so the playlist never points at a
			// partial asset across the boundary.
			body := recovered
			if ferr == nil && bytesEqual(body, raw) {
				res.RoundtripOK++
			}
			if ferr == nil {
				layerSegs = append(layerSegs, &pipeline.LayerSegment{
					Rendition: rd.Name,
					Index:    seg.Index,
					Start:    clockSec(seg.Index),
					Duration: seg.Duration,
					Bytes:    body,
					Hash:     sha256.Sum256(body),
				})
			}
		}
		res.Segments[rd.Name] = layerSegs
	}

	common := e.commonSegmentCount(res.Segments)
	trimmed := e.trimToCommon(res.Segments, common)
	keyframes := e.keyframeInstants(common)
	report, err := pipeline.FanIn(trimmed, keyframes, e.cfg)
	if err != nil && res.Failed == nil {
		return nil, err
	}
	res.Report = report

	bundle := manifest.FromReport(trimmed, e.rendition, uint(e.cfg.SegmentSeconds))
	mpl, media, err := bundle.Render()
	if err != nil {
		return nil, err
	}
	res.MasterPL, res.MediaPL = mpl, media
	res.ManifestID = manifest.ManifestSHA256(mpl, media)
	res.SegmentHashes = e.collectHashes(trimmed)
	if err := e.writePlaylists(dir, mpl, media); err != nil {
		return nil, err
	}
	return res, nil
}

// writePlaylists persists the rendered master and media playlists next to
// the recovered segment files so the output directory is a self-contained
// HLS set. All writes are local and deterministic.
func (e *engine) writePlaylists(dir string, master *manifest.RenderedPlaylist, media []*manifest.RenderedPlaylist) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ioFault(err)
	}
	if err := os.WriteFile(filepath.Join(dir, master.Filename), []byte(master.Content), 0o644); err != nil {
		return ioFault(err)
	}
	for _, mp := range media {
		if err := os.WriteFile(filepath.Join(dir, mp.Filename), []byte(mp.Content), 0o644); err != nil {
			return ioFault(err)
		}
	}
	return nil
}

// transportSegment runs the full sender/receiver cycle over one segment's
// bytes and returns the reassembled payload, recovered packet count, the
// first failure sequence (or -1) and any unrecoverable fault.
func (e *engine) transportSegment(seed int64, raw []byte, plan transport.DamagePlan) ([]byte, int, int64, error) {
	pz := transport.NewPacketizer(e.pktSize, e.groupSize)
	groups, err := pz.Push(raw)
	if err != nil {
		return nil, 0, -1, err
	}
	last, err := pz.Flush()
	if err != nil {
		return nil, 0, -1, err
	}
	if last != nil {
		groups = append(groups, last)
	}
	var flat []*transport.Packet
	for _, g := range groups {
		flat = append(flat, transport.Flatten(g)...)
	}
	inj := transport.NewInjector(seed, plan)
	damaged := inj.Apply(flat)

	rc := transport.NewReceiver(e.groupSize)
	for _, p := range damaged {
		if err := rc.Ingest(p); err != nil {
			return nil, 0, -1, err
		}
	}
	// Pad metadata is applied after ingestion so every group state exists.
	for _, g := range groups {
		rc.SetPadLen(g.GroupID, g.PadLen)
	}
	recoveredGroups, ferr := rc.Finalize()
	if ferr != nil {
		// Return whatever committed prefix exists alongside the fault.
		return transport.Reassemble(recoveredGroups), rc.RecoveredCount, rc.FirstFailure, ferr
	}
	return transport.Reassemble(recoveredGroups), rc.RecoveredCount, -1, nil
}

func (e *engine) commonSegmentCount(layers map[string][]*pipeline.LayerSegment) int {
	n := -1
	names := make([]string, 0, len(layers))
	for k := range layers {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		c := len(layers[k])
		if n < 0 || c < n {
			n = c
		}
	}
	if n < 0 {
		return 0
	}
	return n
}

func (e *engine) trimToCommon(layers map[string][]*pipeline.LayerSegment, common int) map[string][]*pipeline.LayerSegment {
	out := map[string][]*pipeline.LayerSegment{}
	for k, segs := range layers {
		c := common
		if c > len(segs) {
			c = len(segs)
		}
		out[k] = segs[:c]
	}
	return out
}

func (e *engine) keyframeInstants(n int) []clock.Nanosecond {
	out := make([]clock.Nanosecond, n)
	for i := 0; i < n; i++ {
		out[i] = clockSec(i)
	}
	return out
}

func (e *engine) collectHashes(layers map[string][]*pipeline.LayerSegment) []string {
	var out []string
	names := make([]string, 0, len(layers))
	for k := range layers {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, s := range layers[name] {
			out = append(out, name+":seg-"+pad(s.Index)+" "+hex.EncodeToString(s.Hash[:]))
		}
	}
	return out
}

func clockSec(n int) clock.Nanosecond {
	return clock.Nanosecond(int64(n) * clock.NanosecondsPerSecond)
}

func pad(i int) string {
	d := []byte("00000")
	v := i
	for k := 4; k >= 0; k-- {
		d[k] = byte('0' + v%10)
		v /= 10
	}
	return string(d)
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func ioFault(err error) error {
	return clock.NewFault(clock.FaultIO, -1, "selftest", "%v", err)
}
